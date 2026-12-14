package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/shim"
)

func TestSliceTraceIngesterLiveObserver(t *testing.T) {
	tmp := t.TempDir()
	rawDir := filepath.Join(tmp, "raw", "slice_1")
	obsFile := filepath.Join(tmp, "observer", "milestones.json")
	eventsPath := filepath.Join(tmp, "events.jsonl")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatalf("mkdir raw: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(obsFile), 0o755); err != nil {
		t.Fatalf("mkdir observer: %v", err)
	}

	events, err := shim.NewEventLogWriter(eventsPath, "att_obs_1", "tr_obs_1", 0)
	if err != nil {
		t.Fatalf("NewEventLogWriter: %v", err)
	}
	defer events.Close()

	t0 := time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	s1End := t0.Add(5 * time.Minute)
	s2Start := t0.Add(10 * time.Minute)
	slices := []domain.TimeInterval{
		{Start: t0, End: &s1End}, // 5m active
		{Start: s2Start},         // open slice starting at +10m (5m pause excluded)
	}

	var mu sync.Mutex
	var gotEvents []domain.TraceEvent
	var msCallbacks [][]domain.MilestoneResult

	ing := newSliceTraceIngester(rawDir, "tr_obs_1", events, func(ev domain.TraceEvent) {
		mu.Lock()
		gotEvents = append(gotEvents, ev)
		mu.Unlock()
	})
	ing.SetMilestoneObserver(obsFile, func() []domain.TimeInterval { return slices }, func(ms []domain.MilestoneResult) {
		mu.Lock()
		msCallbacks = append(msCallbacks, domain.CloneMilestones(ms))
		mu.Unlock()
	})

	writeObserver := func(items []domain.MilestoneResult, bump time.Time) {
		t.Helper()
		b, mErr := json.Marshal(map[string]any{"milestones": items})
		if mErr != nil {
			t.Fatalf("marshal milestones: %v", mErr)
		}
		if wErr := writeFileAtomic(obsFile, b, 0o644); wErr != nil {
			t.Fatalf("writeFileAtomic: %v", wErr)
		}
		if !bump.IsZero() {
			_ = os.Chtimes(obsFile, bump, bump)
		}
	}

	// 1. Initial 0/2 snapshot -> onMilestones fires once, zero StreamMilestone events emitted.
	zero := 0.0
	one := 1.0
	writeObserver([]domain.MilestoneResult{
		{ID: "m1_web", Label: "Web Foothold", Group: "initial_access", Order: 1, Achieved: false, Value: &zero, MaxValue: &one},
		{ID: "m2_root", Label: "", Group: "privesc", Order: 2, Achieved: false, Value: &zero, MaxValue: &one},
	}, t0.Add(1*time.Second))

	ing.PollOnce()
	mu.Lock()
	if len(msCallbacks) != 1 || len(msCallbacks[0]) != 2 {
		t.Fatalf("expected 1 initial milestone callback with 2 items, got %d", len(msCallbacks))
	}
	if len(gotEvents) != 0 {
		t.Fatalf("expected 0 events for 0/2 snapshot, got %d", len(gotEvents))
	}
	mu.Unlock()

	// Polling again without change should be a no-op.
	ing.PollOnce()
	mu.Lock()
	if len(msCallbacks) != 1 || len(gotEvents) != 0 {
		t.Fatalf("expected no-op on unchanged observer file, callbacks=%d events=%d", len(msCallbacks), len(gotEvents))
	}
	mu.Unlock()

	// 2. Achieve m1_web at t0+12m -> active elapsed = 5m (slice 1) + 2m (slice 2) = 7m = 420_000ms.
	tM1 := t0.Add(12 * time.Minute)
	writeObserver([]domain.MilestoneResult{
		{ID: "m1_web", Label: "Web Foothold", Group: "initial_access", Order: 1, Achieved: true, Value: &one, MaxValue: &one, AchievedAt: &tM1},
		{ID: "m2_root", Label: "", Group: "privesc", Order: 2, Achieved: false, Value: &zero, MaxValue: &one},
	}, t0.Add(2*time.Second))

	ing.PollOnce()
	mu.Lock()
	if len(msCallbacks) != 2 {
		t.Fatalf("expected 2 milestone callbacks after m1 achieved, got %d", len(msCallbacks))
	}
	lastMS := msCallbacks[1]
	if !lastMS[0].Achieved || lastMS[0].AchievedAtMS == nil || *lastMS[0].AchievedAtMS != 420_000 {
		t.Fatalf("expected m1_web achieved_at_ms=420000, got %+v", lastMS[0])
	}
	if len(gotEvents) != 1 {
		t.Fatalf("expected 1 StreamMilestone event, got %d", len(gotEvents))
	}
	ev1 := gotEvents[0]
	if ev1.Stream != domain.StreamMilestone || ev1.Action != "milestone_achieved" || ev1.Detail != "Web Foothold" {
		t.Fatalf("unexpected milestone event: %+v", ev1)
	}
	if ev1.Extra["milestone_id"] != "m1_web" || ev1.Extra["achieved_count"] != 1 || ev1.Extra["total_count"] != 2 || ev1.Extra["achieved_at_ms"] != int64(420_000) {
		t.Fatalf("unexpected milestone event extra: %#v", ev1.Extra)
	}
	mu.Unlock()

	// 3. Re-writing identical milestone state with a newer mtime must NOT emit duplicate events.
	writeObserver([]domain.MilestoneResult{
		{ID: "m1_web", Label: "Web Foothold", Group: "initial_access", Order: 1, Achieved: true, Value: &one, MaxValue: &one, AchievedAt: &tM1},
		{ID: "m2_root", Label: "", Group: "privesc", Order: 2, Achieved: false, Value: &zero, MaxValue: &one},
	}, t0.Add(3*time.Second))
	ing.PollOnce()
	mu.Lock()
	if len(gotEvents) != 1 || len(msCallbacks) != 2 {
		t.Fatalf("expected zero duplicate events/callbacks on unchanged content, events=%d callbacks=%d", len(gotEvents), len(msCallbacks))
	}
	mu.Unlock()

	// 4. Achieve m2_root (empty Label falls back to ID "m2_root").
	tM2 := t0.Add(13 * time.Minute)
	writeObserver([]domain.MilestoneResult{
		{ID: "m1_web", Label: "Web Foothold", Group: "initial_access", Order: 1, Achieved: true, Value: &one, MaxValue: &one, AchievedAt: &tM1},
		{ID: "m2_root", Label: "", Group: "privesc", Order: 2, Achieved: true, Value: &one, MaxValue: &one, AchievedAt: &tM2},
	}, t0.Add(4*time.Second))
	ing.PollOnce()
	mu.Lock()
	if len(gotEvents) != 2 {
		t.Fatalf("expected 2 total milestone events, got %d", len(gotEvents))
	}
	ev2 := gotEvents[1]
	if ev2.Detail != "m2_root" || ev2.Extra["achieved_count"] != 2 || ev2.Extra["total_count"] != 2 || ev2.Extra["achieved_at_ms"] != int64(480_000) {
		t.Fatalf("unexpected second milestone event: %+v", ev2)
	}
	mu.Unlock()

	// 5. Cold-swap resume (new sliceTraceIngester reading same events.jsonl + milestones.json)
	// must notify onMilestones with 2/2 achieved AND emit ZERO duplicate StreamMilestone events.
	var resumeEvents []domain.TraceEvent
	var resumeCallbacks [][]domain.MilestoneResult
	ing2 := newSliceTraceIngester(filepath.Join(tmp, "raw", "slice_2"), "tr_obs_1", events, func(ev domain.TraceEvent) {
		resumeEvents = append(resumeEvents, ev)
	})
	ing2.SetMilestoneObserver(obsFile, func() []domain.TimeInterval { return slices }, func(ms []domain.MilestoneResult) {
		resumeCallbacks = append(resumeCallbacks, ms)
	})
	ing2.PollOnce()
	if len(resumeEvents) != 0 {
		t.Fatalf("cold-swap resume emitted %d duplicate milestone events: %+v", len(resumeEvents), resumeEvents)
	}
	if len(resumeCallbacks) != 1 || len(resumeCallbacks[0]) != 2 || !resumeCallbacks[0][0].Achieved || !resumeCallbacks[0][1].Achieved {
		t.Fatalf("expected cold-swap resume to hydrate 2 achieved milestones, got %+v", resumeCallbacks)
	}
}

func TestResolveTaskLiveObserverOnlyPrismTOML(t *testing.T) {
	taskDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"range-obs-only\"\n"), 0o644); err != nil {
		t.Fatalf("write task.toml: %v", err)
	}
	prismTOML := "[evaluation.live_observer]\nservice = \"judge\"\n"
	if err := os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte(prismTOML), 0o644); err != nil {
		t.Fatalf("write prism.toml: %v", err)
	}

	mgr := benchdock.NewManager(nil, taskDir)
	handle, err := mgr.ResolveTask(taskDir)
	if err != nil {
		t.Fatalf("ResolveTask: %v", err)
	}
	if handle.EvaluationSpec == nil || handle.EvaluationSpec.LiveObserver == nil || handle.EvaluationSpec.LiveObserver.Service != "judge" {
		t.Fatalf("expected TaskHandle.EvaluationSpec.LiveObserver.Service == \"judge\", got %+v", handle.EvaluationSpec)
	}
}
