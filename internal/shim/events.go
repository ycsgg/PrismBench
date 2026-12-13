package shim

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// EventLogWriter is the single append-only writer for <attemptDir>/events.jsonl.
// It assigns strictly monotonic int64 Seq numbers, stamps monotonic UTC commit timestamps,
// remaps per-slice LLM dedupe seq references (system_ref_seq, tools_ref_seq,
// messages_prefix_ref.seq) to unified events.jsonl seqs, and maintains a cumulative
// telemetry.Accumulator across all slices of an Attempt.
type EventLogWriter struct {
	mu              sync.Mutex
	path            string
	attemptID       string
	trialID         string
	file            *os.File
	seq             int64
	lastTS          time.Time
	acc             *telemetry.Accumulator
	rawToUnifiedSeq map[int64]int64
	onEvent         func(domain.TraceEvent)
}

// NewEventLogWriter opens (or creates) eventsPath in append mode, seeding Seq and
// cumulative telemetry from any existing lines written by prior cold-swap slices.
func NewEventLogWriter(eventsPath, attemptID, trialID string, priorLastSeq int64) (*EventLogWriter, error) {
	if strings.TrimSpace(eventsPath) == "" {
		return nil, fmt.Errorf("events path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(eventsPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir events dir: %w", err)
	}

	w := &EventLogWriter{
		path:            eventsPath,
		attemptID:       attemptID,
		trialID:         trialID,
		seq:             priorLastSeq,
		acc:             telemetry.NewAccumulator(),
		rawToUnifiedSeq: make(map[int64]int64),
	}

	// Seed existing events (if resuming a cold-swapped attempt) so seq & telemetry stay exact.
	if err := w.seedExisting(); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(eventsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open events.jsonl %q: %w", eventsPath, err)
	}
	w.file = f
	return w, nil
}

func (w *EventLogWriter) seedExisting() error {
	f, err := os.Open(w.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("seed existing events.jsonl %q: %w", w.path, err)
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var ev domain.TraceEvent
			if json.Unmarshal([]byte(trimmed), &ev) == nil {
				if ev.Seq > w.seq {
					w.seq = ev.Seq
				}
				if !ev.TS.IsZero() && ev.TS.After(w.lastTS) {
					w.lastTS = ev.TS
				}
				w.acc.Add(ev)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("read existing events.jsonl %q: %w", w.path, readErr)
		}
	}
	return nil
}

// SetOnEvent registers an optional observer called after each committed event.
func (w *EventLogWriter) SetOnEvent(fn func(domain.TraceEvent)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.onEvent = fn
	w.mu.Unlock()
}

// ResetSliceSeqMap clears the per-slice raw-to-unified LLM seq remap table.
// Call at the start of each fresh sidecar slice whose raw llm_trace.jsonl restarts at seq=1.
func (w *EventLogWriter) ResetSliceSeqMap() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.rawToUnifiedSeq = make(map[int64]int64)
	w.mu.Unlock()
}

// Append normalizes ev, remaps LLM dedupe references, assigns the next monotonic Seq and
// commit TS, appends one JSONL line to events.jsonl, and updates metrics.
// Call Sync() after a batch (or Close() on exit) to fsync to durable storage.
func (w *EventLogWriter) Append(ev domain.TraceEvent) (domain.TraceEvent, error) {
	if w == nil {
		return ev, nil
	}

	w.mu.Lock()
	rawSeq := ev.Seq
	w.seq++
	unifiedSeq := w.seq

	ev.Seq = unifiedSeq
	if w.attemptID != "" {
		ev.AttemptID = w.attemptID
	}
	if ev.TrialID == "" && w.trialID != "" {
		ev.TrialID = w.trialID
	}

	// Stamp strictly non-decreasing UTC commit time for SSE Last-Event-ID replay ordering.
	now := time.Now().UTC()
	if !w.lastTS.IsZero() && !now.After(w.lastTS) {
		now = w.lastTS.Add(time.Nanosecond)
	}
	w.lastTS = now
	ev.TS = now

	if ev.Stream == domain.StreamLLM {
		if len(ev.Request) > 0 {
			ev.Request = remapLLMRequestRefs(ev.Request, w.rawToUnifiedSeq)
		}
		if rawSeq > 0 {
			w.rawToUnifiedSeq[rawSeq] = unifiedSeq
		}
	}

	line, err := json.Marshal(ev)
	if err != nil {
		w.mu.Unlock()
		return ev, fmt.Errorf("marshal trace event: %w", err)
	}
	line = append(line, '\n')
	if w.file != nil {
		if _, err := w.file.Write(line); err != nil {
			w.mu.Unlock()
			return ev, fmt.Errorf("write events.jsonl: %w", err)
		}
	}

	w.acc.Add(ev)
	cb := w.onEvent
	w.mu.Unlock()

	if cb != nil {
		cb(ev)
	}
	return ev, nil
}

// LastSeq returns the highest committed event Seq.
func (w *EventLogWriter) LastSeq() int64 {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seq
}

// Summary returns the cumulative three-stream telemetry summary across all slices.
func (w *EventLogWriter) Summary() telemetry.Summary {
	if w == nil {
		return telemetry.Summary{ToolCallsSource: "none"}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.acc.Summary()
}

// ReadAllEvents reads every committed TraceEvent from the backing events.jsonl file.
func (w *EventLogWriter) ReadAllEvents() ([]domain.TraceEvent, error) {
	if w == nil || w.path == "" {
		return nil, nil
	}
	return ReadEventsFile(w.path)
}

// Sync flushes the underlying events.jsonl file handle to durable storage.
func (w *EventLogWriter) Sync() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	return w.file.Sync()
}

// Close flushes and closes the underlying events.jsonl file handle.
func (w *EventLogWriter) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	_ = w.file.Sync()
	err := w.file.Close()
	w.file = nil
	return err
}

// ReadEventsFile reads all complete TraceEvent lines from a flat events.jsonl file
// using an unbounded line reader safe for >250KB LLM payloads.
func ReadEventsFile(path string) ([]domain.TraceEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var events []domain.TraceEvent
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var ev domain.TraceEvent
			if json.Unmarshal([]byte(trimmed), &ev) == nil {
				events = append(events, ev)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return events, readErr
		}
	}
	return events, nil
}

// remapLLMRequestRefs rewrites per-slice raw seq references inside ev.Request
// (system_ref_seq, tools_ref_seq, messages_prefix_ref.seq) to unified events.jsonl seqs
// so gateway.ReconstructTraceRequests works losslessly across interleaved streams & slices.
func remapLLMRequestRefs(req map[string]any, seqMap map[int64]int64) map[string]any {
	if len(req) == 0 || len(seqMap) == 0 {
		return req
	}
	out := make(map[string]any, len(req))
	for k, v := range req {
		out[k] = v
	}
	if rawRef, ok := asInt64Value(out["system_ref_seq"]); ok {
		if mapped, exists := seqMap[rawRef]; exists {
			out["system_ref_seq"] = mapped
		}
	}
	if rawRef, ok := asInt64Value(out["tools_ref_seq"]); ok {
		if mapped, exists := seqMap[rawRef]; exists {
			out["tools_ref_seq"] = mapped
		}
	}
	if rawPrefix, ok := out["messages_prefix_ref"].(map[string]any); ok && rawPrefix != nil {
		prefixCopy := make(map[string]any, len(rawPrefix))
		for k, v := range rawPrefix {
			prefixCopy[k] = v
		}
		if rawRef, ok := asInt64Value(prefixCopy["seq"]); ok {
			if mapped, exists := seqMap[rawRef]; exists {
				prefixCopy["seq"] = mapped
			}
		}
		out["messages_prefix_ref"] = prefixCopy
	}
	return out
}

func asInt64Value(v any) (int64, bool) {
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
