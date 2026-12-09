package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"gopkg.in/yaml.v3"
)

var validModelIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

type modelUpsertRequest struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	Description        string         `json:"description"`
	Tags               []string       `json:"tags"`
	Spec               map[string]any `json:"spec"`
	Extra              map[string]any `json:"extra,omitempty"`
	KeepExistingAPIKey bool           `json:"keep_existing_api_key,omitempty"`
}

type modelYAMLFile struct {
	ID          string         `yaml:"id"`
	Kind        string         `yaml:"kind"`
	Name        string         `yaml:"name"`
	Description string         `yaml:"description,omitempty"`
	Tags        []string       `yaml:"tags,omitempty"`
	Spec        map[string]any `yaml:"spec,omitempty"`
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAssets(r.Context(), domain.AssetKindModel)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []domain.Asset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateModel(w http.ResponseWriter, r *http.Request) {
	var req modelUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	id := strings.ToLower(strings.TrimSpace(req.ID))
	if !validModelIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid model id (must match ^[a-z0-9][a-z0-9._-]*$)")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = id
	}
	spec := req.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	tags := cleanTags(req.Tags)

	asset := &domain.Asset{
		ID:          id,
		Kind:        domain.AssetKindModel,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Tags:        tags,
		Spec:        spec,
		Extra:       req.Extra,
		UpdatedAt:   time.Now().UTC(),
	}

	if yamlPath, err := s.writeModelYAML(asset); err != nil {
		writeError(w, http.StatusInternalServerError, "write model yaml: "+err.Error())
		return
	} else if yamlPath != "" {
		asset.SourcePath = yamlPath
	}

	if err := s.store.UpsertAsset(r.Context(), asset); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, asset)
}

func (s *Server) handleUpdateModel(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if !validModelIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid model id")
		return
	}

	existing, err := s.store.GetAsset(r.Context(), domain.AssetKindModel, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", id))
		return
	}

	var req modelUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = existing.Name
	}
	spec := req.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	if req.KeepExistingAPIKey {
		incomingKey, _ := spec["api_key"].(string)
		if strings.TrimSpace(incomingKey) == "" && existing.Spec != nil {
			if prevKey, ok := existing.Spec["api_key"].(string); ok && strings.TrimSpace(prevKey) != "" {
				spec["api_key"] = prevKey
			}
		}
	}

	asset := &domain.Asset{
		ID:          id,
		Kind:        domain.AssetKindModel,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Tags:        cleanTags(req.Tags),
		Spec:        spec,
		Extra:       req.Extra,
		SourcePath:  existing.SourcePath,
		UpdatedAt:   time.Now().UTC(),
	}

	if yamlPath, err := s.writeModelYAML(asset); err != nil {
		writeError(w, http.StatusInternalServerError, "write model yaml: "+err.Error())
		return
	} else if yamlPath != "" {
		asset.SourcePath = yamlPath
	}

	if err := s.store.UpsertAsset(r.Context(), asset); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if !validModelIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid model id")
		return
	}

	existing, err := s.store.GetAsset(r.Context(), domain.AssetKindModel, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", id))
		return
	}

	deleted, err := s.store.DeleteAsset(r.Context(), domain.AssetKindModel, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", id))
		return
	}

	if s.workspaceDir != "" {
		yamlPath := filepath.Join(s.workspaceDir, "adapters", "models", id+".yaml")
		_ = os.Remove(yamlPath)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	var req gateway.DiscoverModelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.BaseURL) == "" {
		writeError(w, http.StatusBadRequest, "base_url is required")
		return
	}
	res := gateway.DiscoverModels(r.Context(), s.probeClient, req)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleProbeModels(w http.ResponseWriter, r *http.Request) {
	var req gateway.ProbeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.BaseURL) == "" || strings.TrimSpace(req.UpstreamModel) == "" {
		writeError(w, http.StatusBadRequest, "base_url and upstream_model are required")
		return
	}
	res := gateway.ProbeProtocols(r.Context(), s.probeClient, req)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) writeModelYAML(asset *domain.Asset) (string, error) {
	if strings.TrimSpace(s.workspaceDir) == "" {
		return "", nil
	}
	modelsDir := filepath.Join(s.workspaceDir, "adapters", "models")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		return "", err
	}
	doc := modelYAMLFile{
		ID:          asset.ID,
		Kind:        domain.AssetKindModel,
		Name:        asset.Name,
		Description: asset.Description,
		Tags:        asset.Tags,
		Spec:        asset.Spec,
	}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return "", err
	}
	target := filepath.Join(modelsDir, asset.ID+".yaml")
	if err := os.WriteFile(target, raw, 0o644); err != nil {
		return "", err
	}
	return target, nil
}

func cleanTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := map[string]bool{}
	for _, t := range tags {
		s := strings.TrimSpace(t)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
