package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/shim"
)

type rawStreamCursor struct {
	path   string
	stream string
	offset int64
}

// sliceTraceIngester incrementally tails ephemeral per-slice raw JSONL files
// (<attemptDir>/raw/slice_<N>/{llm,net,tool}_trace.jsonl) from byte offset 0 and commits
// flat domain.TraceEvent lines into the attempt's single append-only events.jsonl via EventLogWriter.
type sliceTraceIngester struct {
	mu      sync.Mutex
	trialID string
	events  *shim.EventLogWriter
	onEvent func(domain.TraceEvent)
	files   []*rawStreamCursor
	slice   []domain.TraceEvent
}

func newSliceTraceIngester(rawLogsDir, trialID string, events *shim.EventLogWriter, onEvent func(domain.TraceEvent)) *sliceTraceIngester {
	return &sliceTraceIngester{
		trialID: trialID,
		events:  events,
		onEvent: onEvent,
		files: []*rawStreamCursor{
			{path: filepath.Join(rawLogsDir, "llm_trace.jsonl"), stream: domain.StreamLLM},
			{path: filepath.Join(rawLogsDir, "net_trace.jsonl"), stream: domain.StreamNet},
			{path: filepath.Join(rawLogsDir, "tool_trace.jsonl"), stream: domain.StreamTool},
		},
	}
}

// Start launches a background polling goroutine at the given interval and returns
// an idempotent stop function that waits for the goroutine to exit cleanly.
func (g *sliceTraceIngester) Start(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	pollCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				g.PollOnce()
			}
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			<-done
		})
	}
}

// PollOnce reads all newly appended complete (newline-terminated) JSONL lines from each stream.
func (g *sliceTraceIngester) PollOnce() {
	g.poll(false)
}

// FlushFinal reads any remaining lines (including a trailing line without '\n' after sidecars stop)
// and returns all events ingested during this slice.
func (g *sliceTraceIngester) FlushFinal() []domain.TraceEvent {
	g.poll(true)
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]domain.TraceEvent, len(g.slice))
	copy(out, g.slice)
	return out
}

func (g *sliceTraceIngester) poll(includePartial bool) {
	g.mu.Lock()
	var committed []domain.TraceEvent
	for _, fs := range g.files {
		committed = append(committed, g.pollFileLocked(fs, includePartial)...)
	}
	cb := g.onEvent
	events := g.events
	g.mu.Unlock()

	if len(committed) > 0 && events != nil {
		_ = events.Sync()
	}

	if cb != nil {
		for _, ev := range committed {
			cb(ev)
		}
	}
}

func (g *sliceTraceIngester) pollFileLocked(fs *rawStreamCursor, includePartial bool) []domain.TraceEvent {
	f, err := os.Open(fs.path)
	if err != nil {
		return nil
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() <= fs.offset {
		return nil
	}
	if _, err := f.Seek(fs.offset, io.SeekStart); err != nil {
		return nil
	}
	buf, err := io.ReadAll(f)
	if err != nil || len(buf) == 0 {
		return nil
	}

	var chunk []byte
	if includePartial {
		chunk = buf
		fs.offset += int64(len(buf))
	} else {
		lastNL := bytes.LastIndexByte(buf, '\n')
		if lastNL < 0 {
			// Sidecar is mid-line; wait until '\n' is flushed on a subsequent tick.
			return nil
		}
		chunk = buf[:lastNL]
		fs.offset += int64(lastNL + 1)
	}

	var committed []domain.TraceEvent
	for _, rawLine := range bytes.Split(chunk, []byte{'\n'}) {
		line := strings.TrimSpace(string(rawLine))
		if line == "" {
			continue
		}
		var ev domain.TraceEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.TrialID == "" {
			ev.TrialID = g.trialID
		}
		if ev.Stream == "" {
			ev.Stream = fs.stream
		}
		if g.events != nil {
			if out, err := g.events.Append(ev); err == nil {
				ev = out
			}
		}
		g.slice = append(g.slice, ev)
		committed = append(committed, ev)
	}
	return committed
}
