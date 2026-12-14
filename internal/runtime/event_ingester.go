package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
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
// It also optionally watches a live milestone observer JSON file (<attemptDir>/observer/milestones.json).
type sliceTraceIngester struct {
	mu      sync.Mutex
	trialID string
	events  *shim.EventLogWriter
	onEvent func(domain.TraceEvent)
	files   []*rawStreamCursor
	slice   []domain.TraceEvent

	observerFile       string
	activeSlicesFn     func() []domain.TimeInterval
	onMilestones       func([]domain.MilestoneResult)
	observerSeen       bool
	observerModTime    time.Time
	observerSize       int64
	achievedMilestones map[string]bool
	lastMilestonesSig  string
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
		achievedMilestones: make(map[string]bool),
	}
}

// SetMilestoneObserver configures real-time polling of a sidecar-written milestones.json file.
// Any previously emitted StreamMilestone events in events.jsonl are seeded so cold-swap resumes
// never emit duplicate milestone_achieved trace events.
func (g *sliceTraceIngester) SetMilestoneObserver(
	observerFile string,
	activeSlicesFn func() []domain.TimeInterval,
	onMilestones func([]domain.MilestoneResult),
) {
	if g == nil {
		return
	}
	priorAchieved := make(map[string]bool)
	if g.events != nil && g.events.LastSeq() > 0 {
		if existing, err := g.events.ReadAllEvents(); err == nil {
			for _, ev := range existing {
				if ev.Stream == domain.StreamMilestone && ev.Extra != nil {
					if id, ok := ev.Extra["milestone_id"].(string); ok && strings.TrimSpace(id) != "" {
						priorAchieved[strings.TrimSpace(id)] = true
					}
				}
			}
		}
	}

	g.mu.Lock()
	g.observerFile = strings.TrimSpace(observerFile)
	g.activeSlicesFn = activeSlicesFn
	g.onMilestones = onMilestones
	g.observerSeen = false
	g.observerModTime = time.Time{}
	g.observerSize = 0
	g.lastMilestonesSig = ""
	if g.achievedMilestones == nil {
		g.achievedMilestones = make(map[string]bool)
	}
	for id := range priorAchieved {
		g.achievedMilestones[id] = true
	}
	g.mu.Unlock()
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
	obsFile := g.observerFile
	slicesFn := g.activeSlicesFn
	msCb := g.onMilestones
	obsSeen := g.observerSeen
	obsMod := g.observerModTime
	obsSize := g.observerSize
	cb := g.onEvent
	events := g.events
	g.mu.Unlock()

	var updatedMilestones []domain.MilestoneResult
	if obsFile != "" {
		if info, err := os.Stat(obsFile); err == nil && !info.IsDir() {
			if !obsSeen || !info.ModTime().Equal(obsMod) || info.Size() != obsSize {
				if raw, readErr := os.ReadFile(obsFile); readErr == nil {
					if milestones, ok := parseObserverMilestones(raw); ok {
						if slicesFn != nil {
							domain.ProjectMilestoneTimestamps(milestones, slicesFn())
						}
						msEvents, notifyMS := g.applyObserverMilestones(milestones, info.ModTime(), info.Size())
						committed = append(committed, msEvents...)
						updatedMilestones = notifyMS
					}
				}
			}
		}
	}

	if len(committed) > 0 && events != nil {
		_ = events.Sync()
	}

	if msCb != nil && updatedMilestones != nil {
		msCb(updatedMilestones)
	}

	if cb != nil {
		for _, ev := range committed {
			cb(ev)
		}
	}
}

func parseObserverMilestones(raw []byte) ([]domain.MilestoneResult, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	if trimmed[0] == '[' {
		var list []domain.MilestoneResult
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, false
		}
		return list, true
	}
	var wrapper struct {
		Milestones []domain.MilestoneResult `json:"milestones"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err != nil {
		return nil, false
	}
	return wrapper.Milestones, true
}

func (g *sliceTraceIngester) applyObserverMilestones(
	milestones []domain.MilestoneResult,
	modTime time.Time,
	size int64,
) ([]domain.TraceEvent, []domain.MilestoneResult) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.observerSeen = true
	g.observerModTime = modTime
	g.observerSize = size

	if g.achievedMilestones == nil {
		g.achievedMilestones = make(map[string]bool)
	}

	achievedCount := 0
	for _, ms := range milestones {
		if ms.Achieved {
			achievedCount++
		}
	}

	var committed []domain.TraceEvent
	for _, ms := range milestones {
		id := strings.TrimSpace(ms.ID)
		if id == "" || !ms.Achieved || g.achievedMilestones[id] {
			continue
		}
		g.achievedMilestones[id] = true

		detail := strings.TrimSpace(ms.Label)
		if detail == "" {
			detail = id
		}
		var achievedAtMS any
		if ms.AchievedAtMS != nil {
			achievedAtMS = *ms.AchievedAtMS
		}
		ev := domain.TraceEvent{
			TrialID: g.trialID,
			Stream:  domain.StreamMilestone,
			Action:  "milestone_achieved",
			Detail:  detail,
			Extra: map[string]any{
				"milestone_id":   id,
				"label":          ms.Label,
				"group":          ms.Group,
				"achieved":       true,
				"achieved_at_ms": achievedAtMS,
				"achieved_count": achievedCount,
				"total_count":    len(milestones),
			},
		}
		if g.events != nil {
			if out, err := g.events.Append(ev); err == nil {
				ev = out
			}
		}
		g.slice = append(g.slice, ev)
		committed = append(committed, ev)
	}

	sig := milestoneSnapshotSig(milestones)
	var notify []domain.MilestoneResult
	if sig != g.lastMilestonesSig && (len(milestones) > 0 || g.lastMilestonesSig != "") {
		g.lastMilestonesSig = sig
		notify = domain.CloneMilestones(milestones)
	}
	return committed, notify
}

func milestoneSnapshotSig(milestones []domain.MilestoneResult) string {
	if len(milestones) == 0 {
		return ""
	}
	var b strings.Builder
	for i, m := range milestones {
		if i > 0 {
			b.WriteByte('|')
		}
		b.WriteString(m.ID)
		b.WriteByte(':')
		if m.Achieved {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		if m.AchievedAtMS != nil {
			b.WriteByte('@')
			b.WriteString(strconv.FormatInt(*m.AchievedAtMS, 10))
		}
		if m.Value != nil {
			b.WriteByte('=')
			b.WriteString(strconv.FormatFloat(*m.Value, 'f', 4, 64))
		}
	}
	return b.String()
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
