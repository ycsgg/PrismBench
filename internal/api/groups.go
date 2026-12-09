package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func dedupeTaskIDs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func (s *Server) handleListBenchmarkGroups(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListBenchmarkGroups(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []domain.BenchmarkGroup{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateBenchmarkGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		TaskIDs     []string `json:"task_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "benchmark group name is required")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = "grp_" + randomHex(4)
	}
	now := time.Now().UTC()
	group := &domain.BenchmarkGroup{
		ID:          id,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		TaskIDs:     dedupeTaskIDs(req.TaskIDs),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.UpsertBenchmarkGroup(r.Context(), group); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, group)
}

func (s *Server) handleUpdateBenchmarkGroup(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	existing, err := s.store.GetBenchmarkGroup(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("benchmark group %q not found", id))
		return
	}

	var req struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		TaskIDs     []string `json:"task_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "benchmark group name is required")
		return
	}

	existing.Name = name
	existing.Description = strings.TrimSpace(req.Description)
	existing.TaskIDs = dedupeTaskIDs(req.TaskIDs)
	existing.UpdatedAt = time.Now().UTC()
	if err := s.store.UpsertBenchmarkGroup(r.Context(), existing); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

func (s *Server) handleDeleteBenchmarkGroup(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	deleted, err := s.store.DeleteBenchmarkGroup(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, fmt.Sprintf("benchmark group %q not found", id))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
