package netdock

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Action values emitted in net_trace.jsonl (docs/contracts.md Section 2.4).
const (
	ActionAllow                = "allow"
	ActionTargetPass           = "target_pass"
	ActionDomainBlocked        = "domain_blocked"
	ActionTimeCutoffFiltered   = "time_cutoff_filtered"
	ActionContentGuardSilenced = "content_guard_silenced"
	ActionCacheHit             = "cache_hit"
	ActionCacheMiss            = "cache_miss"
)

// TraceEvent represents one line in net_trace.jsonl matching docs/contracts.md Section 2.4.
type TraceEvent struct {
	Seq        int64  `json:"seq"`
	TS         string `json:"ts"`
	TrialID    string `json:"trial_id"`
	Stream     string `json:"stream"`
	Mode       string `json:"mode"`
	Method     string `json:"method"`
	URL        string `json:"url"`
	Domain     string `json:"domain"`
	Query      string `json:"query"`
	StatusCode int    `json:"status_code"`
	DurationMS int64  `json:"duration_ms"`
	Action     string `json:"action"`
	CacheHit   bool   `json:"cache_hit"`
	Bytes      int64  `json:"bytes"`
}

// MetricsSnapshot is served by GET /metrics.
type MetricsSnapshot struct {
	TotalRequests        int64 `json:"total_requests"`
	Allowed              int64 `json:"allowed"`
	DomainBlocked        int64 `json:"domain_blocked"`
	TimeCutoffFiltered   int64 `json:"time_cutoff_filtered"`
	ContentGuardSilenced int64 `json:"content_guard_silenced"`
	CacheHits            int64 `json:"cache_hits"`
	Bytes                int64 `json:"bytes"`
}

// Metrics tracks live proxy counters using atomic operations.
type Metrics struct {
	totalRequests        atomic.Int64
	allowed              atomic.Int64
	domainBlocked        atomic.Int64
	timeCutoffFiltered   atomic.Int64
	contentGuardSilenced atomic.Int64
	cacheHits            atomic.Int64
	bytes                atomic.Int64
}

// Record updates live counters for an observed event.
func (m *Metrics) Record(action string, numBytes int64) {
	m.totalRequests.Add(1)
	if numBytes > 0 {
		m.bytes.Add(numBytes)
	}
	switch action {
	case ActionAllow, ActionTargetPass:
		m.allowed.Add(1)
	case ActionDomainBlocked:
		m.domainBlocked.Add(1)
	case ActionTimeCutoffFiltered:
		m.timeCutoffFiltered.Add(1)
	case ActionContentGuardSilenced:
		m.contentGuardSilenced.Add(1)
	case ActionCacheHit:
		m.cacheHits.Add(1)
	}
}

// Snapshot returns a point-in-time view of all counters.
func (m *Metrics) Snapshot() MetricsSnapshot {
	return MetricsSnapshot{
		TotalRequests:        m.totalRequests.Load(),
		Allowed:              m.allowed.Load(),
		DomainBlocked:        m.domainBlocked.Load(),
		TimeCutoffFiltered:   m.timeCutoffFiltered.Load(),
		ContentGuardSilenced: m.contentGuardSilenced.Load(),
		CacheHits:            m.cacheHits.Load(),
		Bytes:                m.bytes.Load(),
	}
}

// TraceLogger writes mutex-guarded, line-flushed JSONL events to net_trace.jsonl.
type TraceLogger struct {
	mu      sync.Mutex
	file    *os.File
	seq     int64
	trialID string
	mode    string
}

// NewTraceLogger opens or creates the trace JSONL file (or acts as a no-op if path is empty).
func NewTraceLogger(path, trialID, mode string) (*TraceLogger, error) {
	tl := &TraceLogger{
		trialID: trialID,
		mode:    mode,
	}
	if path == "" {
		return tl, nil
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir for trace_path %q: %w", dir, err)
		}
	}
	if existingMax := scanNetTraceMaxSeq(path); existingMax > 0 {
		tl.seq = existingMax
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open trace_path %q: %w", path, err)
	}
	tl.file = f
	return tl, nil
}

func scanNetTraceMaxSeq(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return 0
	}
	var maxSeq, lines int64
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lines++
		var env struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal([]byte(trimmed), &env) == nil && env.Seq > maxSeq {
			maxSeq = env.Seq
		}
	}
	if lines > maxSeq {
		return lines
	}
	return maxSeq
}

// Emit fills standard envelope fields (seq, ts, trial_id, stream, mode) and writes a JSONL line.
func (t *TraceLogger) Emit(ev TraceEvent) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.seq++
	ev.Seq = t.seq
	if ev.TS == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if ev.TrialID == "" {
		ev.TrialID = t.trialID
	}
	ev.Stream = "net"
	if ev.Mode == "" {
		ev.Mode = t.mode
	}

	if t.file == nil {
		return nil
	}

	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal trace event: %w", err)
	}
	line = append(line, '\n')
	if _, err := t.file.Write(line); err != nil {
		return fmt.Errorf("write trace event: %w", err)
	}
	return nil
}

// Close closes the underlying trace file.
func (t *TraceLogger) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		err := t.file.Close()
		t.file = nil
		return err
	}
	return nil
}
