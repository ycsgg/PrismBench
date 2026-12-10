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
)

type tailStreamState struct {
	path   string
	stream string
	offset int64
	seq    int
}

// liveTraceTailer incrementally tails llm_trace.jsonl, net_trace.jsonl, and tool_trace.jsonl
// while a Docker trial container is executing, emitting newly flushed JSONL events in real time
// without duplicating lines on final flush.
type liveTraceTailer struct {
	mu      sync.Mutex
	trialID string
	emit    func(domain.TraceEvent)
	files   []*tailStreamState
	all     []domain.TraceEvent
}

func newLiveTraceTailer(logsDir, trialID string, emit func(domain.TraceEvent)) *liveTraceTailer {
	return newLiveTraceTailerWithOptions(logsDir, trialID, emit, false)
}

func newLiveTraceTailerWithOptions(logsDir, trialID string, emit func(domain.TraceEvent), skipExisting bool) *liveTraceTailer {
	files := []*tailStreamState{
		{path: filepath.Join(logsDir, "llm_trace.jsonl"), stream: domain.StreamLLM},
		{path: filepath.Join(logsDir, "net_trace.jsonl"), stream: domain.StreamNet},
		{path: filepath.Join(logsDir, "tool_trace.jsonl"), stream: domain.StreamTool},
	}
	if skipExisting {
		for _, fs := range files {
			if data, err := os.ReadFile(fs.path); err == nil && len(data) > 0 {
				fs.offset = int64(len(data))
				fs.seq = bytes.Count(data, []byte{'\n'})
			}
		}
	}
	return &liveTraceTailer{
		trialID: trialID,
		emit:    emit,
		files:   files,
	}
}

// readAllTraceEventsFromLogs parses every completed JSONL event across all three streams
// in logsDir (covering all cold-swap slices of a trial) without re-emitting live events.
func readAllTraceEventsFromLogs(logsDir, trialID string) []domain.TraceEvent {
	t := newLiveTraceTailerWithOptions(logsDir, trialID, nil, false)
	return t.FlushFinal()
}

// Start launches a background polling goroutine at the given interval and returns a stop
// callback that cleanly halts the goroutine and waits for it to exit.
func (t *liveTraceTailer) Start(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = 400 * time.Millisecond
	}
	tailCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-tailCtx.Done():
				return
			case <-ticker.C:
				t.PollOnce()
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
func (t *liveTraceTailer) PollOnce() {
	t.poll(false)
}

// FlushFinal reads any remaining lines (including a trailing line without '\n' after sidecars exit)
// and returns the full slice of emitted events collected across the trial.
func (t *liveTraceTailer) FlushFinal() []domain.TraceEvent {
	t.poll(true)
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]domain.TraceEvent, len(t.all))
	copy(out, t.all)
	return out
}

func (t *liveTraceTailer) poll(includePartial bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	for _, fs := range t.files {
		t.pollFileLocked(fs, includePartial)
	}
}

func (t *liveTraceTailer) pollFileLocked(fs *tailStreamState, includePartial bool) {
	f, err := os.Open(fs.path)
	if err != nil {
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() <= fs.offset {
		return
	}
	if _, err := f.Seek(fs.offset, io.SeekStart); err != nil {
		return
	}
	buf, err := io.ReadAll(f)
	if err != nil || len(buf) == 0 {
		return
	}

	var chunk []byte
	if includePartial {
		chunk = buf
		fs.offset += int64(len(buf))
	} else {
		lastNL := bytes.LastIndexByte(buf, '\n')
		if lastNL < 0 {
			// Sidecar is mid-line; wait until '\n' is flushed on a later tick.
			return
		}
		chunk = buf[:lastNL]
		fs.offset += int64(lastNL + 1)
	}

	for _, rawLine := range bytes.Split(chunk, []byte{'\n'}) {
		line := strings.TrimSpace(string(rawLine))
		if line == "" {
			continue
		}
		var ev domain.TraceEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.Seq <= fs.seq {
			fs.seq++
			ev.Seq = fs.seq
		} else {
			fs.seq = ev.Seq
		}
		if ev.TrialID == "" {
			ev.TrialID = t.trialID
		}
		if ev.Stream == "" {
			ev.Stream = fs.stream
		}
		if ev.TS.IsZero() {
			ev.TS = time.Now().UTC()
		}
		if t.emit != nil {
			t.emit(ev)
		}
		t.all = append(t.all, ev)
	}
}
