package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
)

type createHarnessPresetRequest struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Harness     string         `json:"harness"`
	Params      map[string]any `json:"params"`
}

// handleCreateHarnessPreset handles POST /api/v1/harness-presets.
// Persists a declarative YAML file under <workspace>/adapters/harness-presets/<id>.yaml
// and upserts the asset into SQLite with kind="harness_preset".
func (s *Server) handleCreateHarnessPreset(w http.ResponseWriter, r *http.Request) {
	var req createHarnessPresetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	harnessID := strings.TrimSpace(req.Harness)
	if harnessID == "" {
		writeError(w, http.StatusBadRequest, "harness is required")
		return
	}

	var id string
	if rawID := strings.TrimSpace(req.ID); rawID != "" {
		id = sanitizeSlug(rawID)
		if id == "" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid preset id %q", rawID))
			return
		}
	} else {
		id = sanitizeSlug(name)
		if id == "" {
			short := strings.ReplaceAll(uuid.NewString(), "-", "")[:6]
			prefix := sanitizeSlug(harnessID)
			if prefix == "" {
				prefix = "preset"
			}
			id = prefix + "-" + short
		}
	}

	normParams := domain.NormalizeHarnessParamValues(req.Params)
	paramsSpec := make(map[string]any, len(normParams))
	for k, v := range normParams {
		paramsSpec[k] = v
	}

	asset := domain.Asset{
		ID:          id,
		Kind:        domain.AssetKindHarnessPreset,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Spec: map[string]any{
			"harness": harnessID,
			"params":  paramsSpec,
		},
		UpdatedAt: time.Now().UTC(),
	}
	if err := normalizeDeclarativeAsset(&asset); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if yamlPath, err := s.writeDeclarativeAssetYAML(&asset); err != nil {
		writeError(w, http.StatusInternalServerError, "write harness preset yaml: "+err.Error())
		return
	} else if yamlPath != "" {
		asset.SourcePath = yamlPath
	}

	if err := s.store.UpsertAsset(r.Context(), &asset); err != nil {
		writeError(w, http.StatusInternalServerError, "save harness preset: "+err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, asset)
}

// handleDeleteHarnessPreset handles DELETE /api/v1/harness-presets/{id}.
// Verifies the preset exists with kind=="harness_preset", removes its YAML file strictly
// within adapters/harness-presets/, and deletes the row from SQLite.
func (s *Server) handleDeleteHarnessPreset(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || !validAssetIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid preset id %q", id))
		return
	}

	existing, err := s.store.GetAsset(r.Context(), domain.AssetKindHarnessPreset, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil || existing.Kind != domain.AssetKindHarnessPreset {
		writeError(w, http.StatusNotFound, fmt.Sprintf("harness preset %q not found", id))
		return
	}

	if s.workspaceDir != "" {
		if absWS, err := filepath.Abs(s.workspaceDir); err == nil {
			presetsDir := filepath.Join(absWS, "adapters", "harness-presets")
			candidates := []string{
				filepath.Join(presetsDir, existing.ID+".yaml"),
				filepath.Join(presetsDir, existing.ID+".yml"),
			}
			if existing.SourcePath != "" {
				sp := existing.SourcePath
				if !filepath.IsAbs(sp) {
					sp = filepath.Join(absWS, filepath.FromSlash(sp))
				}
				candidates = append(candidates, sp)
			}
			for _, c := range candidates {
				if isPathWithin(presetsDir, c) && c != presetsDir {
					_ = os.Remove(c)
				}
			}
		}
	}

	if _, err := s.store.DeleteAsset(r.Context(), domain.AssetKindHarnessPreset, id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}
