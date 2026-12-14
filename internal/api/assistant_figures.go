package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	AssistantFigureMimePNG    = "image/png"
	AssistantFigureMimePlotly = "application/vnd.plotly.v1+json"
)

// AssistantFigure represents a persisted publication-grade static figure (PNG)
// or interactive Plotly specification (JSON) generated inside the analytics
// Python sandbox via prism.save_figure(...) or prism.save_plotly(...).
type AssistantFigure struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Subtitle  string `json:"subtitle,omitempty"`
	URL       string `json:"url"`
	MimeType  string `json:"mime_type"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

var validAssistantFigureID = regexp.MustCompile(`^(fig|plt)_[a-f0-9]{6,32}$`)

func assistantFigureURL(id string) string {
	return "/api/v1/assistant/figures/" + id
}

func assistantFigureFileSpec(id string) (filename, contentType string, ok bool) {
	if !validAssistantFigureID.MatchString(id) {
		return "", "", false
	}
	if strings.HasPrefix(id, "plt_") {
		return id + ".json", AssistantFigureMimePlotly, true
	}
	return id + ".png", AssistantFigureMimePNG, true
}

func (s *Server) handleGetAssistantFigure(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	filename, contentType, ok := assistantFigureFileSpec(id)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid figure id")
		return
	}
	if s.analyticsSandbox == nil {
		writeError(w, http.StatusNotFound, "figure storage unavailable")
		return
	}
	figPath := filepath.Join(s.analyticsSandbox.FiguresDir(), filename)
	data, err := os.ReadFile(figPath)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, fmt.Sprintf("figure %q not found", id))
			return
		}
		writeError(w, http.StatusInternalServerError, "read figure: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
