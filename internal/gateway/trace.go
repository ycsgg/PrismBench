package gateway

import (
	"crypto/sha256"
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

// TraceRecord matches the PrismBench llm_trace.jsonl schema in docs/contracts.md.
type TraceRecord struct {
	Seq                int64           `json:"seq"`
	TS                 string          `json:"ts"`
	TrialID            string          `json:"trial_id"`
	Stream             string          `json:"stream"`
	Turn               int             `json:"turn"`
	RequestID          string          `json:"request_id"`
	ClientProtocol     Protocol        `json:"client_protocol"`
	UpstreamProtocol   Protocol        `json:"upstream_protocol"`
	Model              string          `json:"model"`
	UpstreamModel      string          `json:"upstream_model"`
	IsAuxiliary        bool            `json:"is_auxiliary"`
	PromptMutations    []string        `json:"prompt_mutations"`
	StrippedTools      []string        `json:"stripped_tools"`
	QueuedMs           int64           `json:"queued_ms,omitempty"`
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
	Currency           string          `json:"currency,omitempty"`
	CostUSD            float64         `json:"cost_usd,omitempty"`
	StopReason         string          `json:"stop_reason"`
	StatusCode         int             `json:"status_code"`
	BudgetTripped      string          `json:"budget_tripped"`
	RequestPreview     map[string]any  `json:"request_preview"`
	ResponsePreview    map[string]any  `json:"response_preview"`
	Request            map[string]any  `json:"request,omitempty"`
	Response           map[string]any  `json:"response,omitempty"`
	ToolCalls          []ToolCallTrace `json:"tool_calls"`
	Error              string          `json:"error"`
}

// traceChainSnapshot tracks the message hash sequence at a conversation tip for O(N) prefix dedupe.
type traceChainSnapshot struct {
	seq       int64
	msgHashes [][32]byte
}

// trialDedupeState tracks per-trial content-hash references so repeated system prompts,
// tool schemas, and message prefixes are stored once and referenced by seq.
type trialDedupeState struct {
	systemSeqs map[[32]byte]int64
	toolsSeqs  map[[32]byte]int64
	chains     []traceChainSnapshot
}

func newTrialDedupeState() *trialDedupeState {
	return &trialDedupeState{
		systemSeqs: make(map[[32]byte]int64),
		toolsSeqs:  make(map[[32]byte]int64),
	}
}

// TraceWriter appends JSONL telemetry records safely under concurrency, flushing each line.
// It performs per-trial O(N) lossless deduplication of request.system, request.tools, and
// request.messages prefixes across linear turns, interleaved subagent branches, and compactions.
type TraceWriter struct {
	mu        sync.Mutex
	tracePath string
	traceDir  string
	files     map[string]*os.File
	seqs      map[string]int64
	dedupe    map[string]*trialDedupeState
}

// NewTraceWriter creates a TraceWriter targeting tracePath (supports {trial_id} template)
// or traceDir (<traceDir>/<trial_id>/llm_trace.jsonl). If both are empty, writes are a no-op.
func NewTraceWriter(tracePath, traceDir string) *TraceWriter {
	return &TraceWriter{
		tracePath: tracePath,
		traceDir:  traceDir,
		files:     make(map[string]*os.File),
		seqs:      make(map[string]int64),
		dedupe:    make(map[string]*trialDedupeState),
	}
}

// Write normalizes defaults, assigns a monotonic per-trial seq, deduplicates request payload
// losslessly against earlier turns in the same trial, and appends one JSONL line.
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
	path := w.resolvePath(trialID)
	f, err := w.openLocked(path, trialID)
	if err != nil {
		return err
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

	if len(rec.Request) > 0 {
		st := w.dedupe[trialID]
		if st == nil {
			st = newTrialDedupeState()
			w.dedupe[trialID] = st
		}
		rec.Request = deduplicateRequestLocked(st, rec.Seq, rec.Request)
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

// deduplicateRequestLocked produces a shallow copy of req with repeated system prompt,
// tools schema, and common message prefix replaced by seq references.
func deduplicateRequestLocked(st *trialDedupeState, seq int64, req map[string]any) map[string]any {
	out := make(map[string]any, len(req)+2)
	for k, v := range req {
		out[k] = v
	}

	// 1. System prompt dedupe: unchanged system -> system_ref_seq
	if sys, ok := out["system"].(string); ok && sys != "" {
		h := sha256.Sum256([]byte(sys))
		if firstSeq, seen := st.systemSeqs[h]; seen {
			delete(out, "system")
			out["system_ref_seq"] = firstSeq
		} else {
			st.systemSeqs[h] = seq
		}
	}

	// 2. Tools schema dedupe: unchanged tools[] -> tools_ref_seq
	if rawTools, ok := out["tools"]; ok && rawTools != nil {
		if toolsBytes, err := json.Marshal(rawTools); err == nil && len(toolsBytes) > 2 { // not "[]" or "null"
			h := sha256.Sum256(toolsBytes)
			if firstSeq, seen := st.toolsSeqs[h]; seen {
				delete(out, "tools")
				out["tools_ref_seq"] = firstSeq
			} else {
				st.toolsSeqs[h] = seq
			}
		}
	}

	// 3. Messages prefix dedupe across all active conversation chains (main, subagents, post-compaction).
	if rawMsgs, ok := out["messages"]; ok && rawMsgs != nil {
		msgs, ok := normalizeMessageSlice(rawMsgs)
		if ok && len(msgs) > 0 {
			curHashes := make([][32]byte, len(msgs))
			for i, m := range msgs {
				b, err := json.Marshal(m)
				if err != nil {
					return out
				}
				curHashes[i] = sha256.Sum256(b)
			}

			bestIdx := -1
			bestCount := 0
			// Scan newest to oldest so equal-length matches prefer the latest turn.
			for idx := len(st.chains) - 1; idx >= 0; idx-- {
				prev := st.chains[idx].msgHashes
				limit := len(prev)
				if len(curHashes) < limit {
					limit = len(curHashes)
				}
				if limit <= bestCount {
					continue
				}
				k := 0
				for k < limit && prev[k] == curHashes[k] {
					k++
				}
				if k > bestCount {
					bestCount = k
					bestIdx = idx
					if bestCount == len(curHashes) {
						break
					}
				}
			}

			if bestCount > 0 && bestIdx >= 0 {
				prevSeq := st.chains[bestIdx].seq
				prevLen := len(st.chains[bestIdx].msgHashes)
				delete(out, "messages")
				out["messages_prefix_ref"] = map[string]any{
					"seq":   prevSeq,
					"count": bestCount,
				}
				delta := make([]any, len(msgs)-bestCount)
				copy(delta, msgs[bestCount:])
				out["messages_delta"] = delta

				// If current turn extends or matches the matched branch tip completely,
				// advance that tip in-place; otherwise record a new branch (fork/compaction).
				if bestCount == prevLen {
					st.chains[bestIdx] = traceChainSnapshot{seq: seq, msgHashes: curHashes}
				} else {
					st.chains = append(st.chains, traceChainSnapshot{seq: seq, msgHashes: curHashes})
				}
			} else {
				// First turn of a new conversation chain (or full compaction with 0 shared prefix).
				st.chains = append(st.chains, traceChainSnapshot{seq: seq, msgHashes: curHashes})
			}
		}
	}

	return out
}

func normalizeMessageSlice(raw any) ([]any, bool) {
	switch s := raw.(type) {
	case []any:
		return s, true
	case []map[string]any:
		out := make([]any, len(s))
		for i, m := range s {
			out[i] = m
		}
		return out, true
	default:
		return nil, false
	}
}

// ReconstructTraceRequests resolves `system_ref_seq`, `tools_ref_seq`, and
// `messages_prefix_ref` + `messages_delta` across an ordered slice of TraceRecords
// (for a single trial) to restore 100% full, untruncated per-turn `Request` objects.
func ReconstructTraceRequests(records []TraceRecord) ([]TraceRecord, error) {
	out := make([]TraceRecord, len(records))
	systemsBySeq := make(map[int64]string, len(records))
	toolsBySeq := make(map[int64]any, len(records))
	msgsBySeq := make(map[int64][]any, len(records))

	for i, rec := range records {
		cp := rec
		if len(rec.Request) > 0 {
			reqCopy := make(map[string]any, len(rec.Request))
			for k, v := range rec.Request {
				reqCopy[k] = v
			}

			// Restore system
			if refSeq, ok := asInt64(reqCopy["system_ref_seq"]); ok {
				sys, exists := systemsBySeq[refSeq]
				if !exists {
					return nil, fmt.Errorf("seq %d: unresolved system_ref_seq %d", rec.Seq, refSeq)
				}
				reqCopy["system"] = sys
				delete(reqCopy, "system_ref_seq")
			}
			if sys, ok := reqCopy["system"].(string); ok && sys != "" {
				systemsBySeq[rec.Seq] = sys
			}

			// Restore tools
			if refSeq, ok := asInt64(reqCopy["tools_ref_seq"]); ok {
				tools, exists := toolsBySeq[refSeq]
				if !exists {
					return nil, fmt.Errorf("seq %d: unresolved tools_ref_seq %d", rec.Seq, refSeq)
				}
				reqCopy["tools"] = tools
				delete(reqCopy, "tools_ref_seq")
			}
			if tools, ok := reqCopy["tools"]; ok && tools != nil {
				toolsBySeq[rec.Seq] = tools
			}

			// Restore messages
			if rawRef, hasRef := reqCopy["messages_prefix_ref"]; hasRef && rawRef != nil {
				refMap, ok := rawRef.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("seq %d: invalid messages_prefix_ref type %T", rec.Seq, rawRef)
				}
				refSeq, okSeq := asInt64(refMap["seq"])
				refCount, okCount := asInt64(refMap["count"])
				if !okSeq || !okCount || refCount < 0 {
					return nil, fmt.Errorf("seq %d: invalid messages_prefix_ref %v", rec.Seq, refMap)
				}
				prevMsgs, exists := msgsBySeq[refSeq]
				if !exists {
					return nil, fmt.Errorf("seq %d: unresolved messages_prefix_ref seq %d", rec.Seq, refSeq)
				}
				if int(refCount) > len(prevMsgs) {
					return nil, fmt.Errorf("seq %d: messages_prefix_ref count %d exceeds seq %d len %d", rec.Seq, refCount, refSeq, len(prevMsgs))
				}
				var delta []any
				if rawDelta, hasDelta := reqCopy["messages_delta"]; hasDelta && rawDelta != nil {
					d, ok := normalizeMessageSlice(rawDelta)
					if !ok {
						return nil, fmt.Errorf("seq %d: invalid messages_delta type %T", rec.Seq, rawDelta)
					}
					delta = d
				}
				fullMsgs := make([]any, 0, int(refCount)+len(delta))
				fullMsgs = append(fullMsgs, prevMsgs[:refCount]...)
				fullMsgs = append(fullMsgs, delta...)
				reqCopy["messages"] = fullMsgs
				delete(reqCopy, "messages_prefix_ref")
				delete(reqCopy, "messages_delta")
				msgsBySeq[rec.Seq] = fullMsgs
			} else if rawMsgs, hasMsgs := reqCopy["messages"]; hasMsgs && rawMsgs != nil {
				if msgs, ok := normalizeMessageSlice(rawMsgs); ok {
					msgsBySeq[rec.Seq] = msgs
				}
			}

			cp.Request = reqCopy
		}
		out[i] = cp
	}
	return out, nil
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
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

func (w *TraceWriter) openLocked(path, trialID string) (*os.File, error) {
	if f, ok := w.files[path]; ok {
		return f, nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create trace dir %q: %w", dir, err)
		}
	}
	// Seed seq from any existing JSONL lines (e.g. appended across cold-swap resume slices)
	// so seq numbers stay strictly monotonic and dedupe *_ref_seq never collide across slices.
	if existingMax := scanMaxSeqFromJSONL(path); existingMax > w.seqs[trialID] {
		w.seqs[trialID] = existingMax
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open trace file %q: %w", path, err)
	}
	w.files[path] = f
	return f, nil
}

func scanMaxSeqFromJSONL(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return 0
	}
	var maxSeq int64
	var lineCount int64
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lineCount++
		var env struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal([]byte(trimmed), &env) == nil && env.Seq > maxSeq {
			maxSeq = env.Seq
		}
	}
	if lineCount > maxSeq {
		return lineCount
	}
	return maxSeq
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
