package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ToolCallTrace summarizes one tool invocation emitted by the model.
type ToolCallTrace struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Arguments        string `json:"arguments,omitempty"`
	ArgumentsPreview string `json:"arguments_preview"`
}

// TraceRecord matches the PrismBench llm_trace.jsonl schema in docs/contracts.md Section 2.4.
type TraceRecord struct {
	Seq              int64           `json:"seq"`
	TS               string          `json:"ts"`
	TrialID          string          `json:"trial_id"`
	Stream           string          `json:"stream"`
	Turn             int             `json:"turn"`
	RequestID        string          `json:"request_id"`
	ClientProtocol   Protocol        `json:"client_protocol"`
	UpstreamProtocol Protocol        `json:"upstream_protocol"`
	Model            string          `json:"model"`
	UpstreamModel    string          `json:"upstream_model"`
	IsAuxiliary      bool            `json:"is_auxiliary"`
	PromptMutations  []string        `json:"prompt_mutations"`
	StrippedTools    []string        `json:"stripped_tools"`
	QueuedMs         int64           `json:"queued_ms,omitempty"`
	TTFTMs             int64           `json:"ttft_ms"`
	DurationMs         int64           `json:"duration_ms"`
	TPS                float64         `json:"tps,omitempty"`
	InputTokens        int             `json:"input_tokens"`
	OutputTokens       int             `json:"output_tokens"`
	CachedTokens       int             `json:"cached_tokens"`
	CacheWriteTokens   int             `json:"cache_write_tokens,omitempty"`
	CacheWrite1hTokens int             `json:"cache_write_1h_tokens,omitempty"`
	ReasoningTokens    int             `json:"reasoning_tokens,omitempty"`
	CostNative         float64         `json:"cost_native"`
	Currency         string          `json:"currency,omitempty"`
	CostUSD          float64         `json:"cost_usd,omitempty"`
	StopReason       string          `json:"stop_reason"`
	StatusCode       int             `json:"status_code"`
	BudgetTripped    string          `json:"budget_tripped"`
	RequestPreview   map[string]any  `json:"request_preview"`
	ResponsePreview  map[string]any  `json:"response_preview"`
	Request          map[string]any  `json:"request,omitempty"`
	Response         map[string]any  `json:"response,omitempty"`
	ToolCalls        []ToolCallTrace `json:"tool_calls"`
	Error            string          `json:"error"`
}

// TraceWriter appends JSONL telemetry records safely under concurrency, flushing each line.
type TraceWriter struct {
	mu        sync.Mutex
	tracePath string
	traceDir  string
	files     map[string]*os.File
	seqs      map[string]int64
}

// NewTraceWriter creates a TraceWriter targeting tracePath (supports {trial_id} template)
// or traceDir (<traceDir>/<trial_id>/llm_trace.jsonl). If both are empty, writes are a no-op.
func NewTraceWriter(tracePath, traceDir string) *TraceWriter {
	return &TraceWriter{
		tracePath: tracePath,
		traceDir:  traceDir,
		files:     make(map[string]*os.File),
		seqs:      make(map[string]int64),
	}
}

// Write normalizes defaults, assigns a monotonic per-trial seq, and appends one JSONL line.
func (w *TraceWriter) Write(rec TraceRecord) error {
	if w == nil || (w.tracePath == "" && w.traceDir == "") {
		return nil
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	trialID := rec.TrialID
	if trialID == "" {
		trialID = "default"
		rec.TrialID = trialID
	}
	w.seqs[trialID]++
	rec.Seq = w.seqs[trialID]
	if rec.TS == "" {
		rec.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rec.Stream = "llm"
	if rec.PromptMutations == nil {
		rec.PromptMutations = []string{}
	}
	if rec.StrippedTools == nil {
		rec.StrippedTools = []string{}
	}
	if rec.ToolCalls == nil {
		rec.ToolCalls = []ToolCallTrace{}
	}
	if rec.RequestPreview == nil {
		rec.RequestPreview = map[string]any{}
	}
	if rec.ResponsePreview == nil {
		rec.ResponsePreview = map[string]any{}
	}

	path := w.resolvePath(trialID)
	f, err := w.openLocked(path)
	if err != nil {
		return err
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal trace record: %w", err)
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("write trace record to %q: %w", path, err)
	}
	// Sync/flush per turn for crash resilience.
	_ = f.Sync()
	return nil
}

func (w *TraceWriter) resolvePath(trialID string) string {
	safeTrial := sanitizePathSegment(trialID)
	if w.tracePath != "" {
		if strings.Contains(w.tracePath, "{trial_id}") {
			return strings.ReplaceAll(w.tracePath, "{trial_id}", safeTrial)
		}
		return w.tracePath
	}
	return filepath.Join(w.traceDir, safeTrial, "llm_trace.jsonl")
}

func sanitizePathSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "." || out == ".." {
		return "default"
	}
	return out
}

func (w *TraceWriter) openLocked(path string) (*os.File, error) {
	if f, ok := w.files[path]; ok {
		return f, nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create trace dir %q: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open trace file %q: %w", path, err)
	}
	w.files[path] = f
	return f, nil
}

// Close closes all open trace file handles.
func (w *TraceWriter) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var firstErr error
	for p, f := range w.files {
		if err := f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		delete(w.files, p)
	}
	return firstErr
}
