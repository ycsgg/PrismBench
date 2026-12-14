package reconciler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

type captureEvent struct {
	JobID     string
	EventType string
	Data      any
}

type captureBus struct {
	mu     sync.Mutex
	events []captureEvent
}

func (b *captureBus) Publish(jobID, eventType string, data any) {
	b.mu.Lock()
	b.events = append(b.events, captureEvent{JobID: jobID, EventType: eventType, Data: data})
	b.mu.Unlock()
}

func (b *captureBus) traceEvents() []domain.TraceEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []domain.TraceEvent
	for _, e := range b.events {
		if e.EventType == "trace.event" {
			if tv, ok := e.Data.(domain.TraceEvent); ok {
				out = append(out, tv)
			}
		}
	}
	return out
}

func openTestEnv(t *testing.T) (string, *store.Store, *store.ArtifactStore) {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "prismbench.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	art, err := store.NewArtifactStore(filepath.Join(dataDir, "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	return dataDir, st, art
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
}

// TestReconcilerRecoverInterruptedAndResumeFailed verifies that on startup after a prior
// prismd crash, RecoverInterrupted cleanly finalizes starting/running/grading/hot-frozen
// attempts as failed (termination_reason="interrupted"), invokes DockerReaper + executor Reap,
// leaves cold-paused & completed attempts untouched, and allows 1-click Resume Failed to continue cleanly.
func TestReconcilerRecoverInterruptedAndResumeFailed(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	jobID := "job_recover_int"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Crash Recovery",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  4,
		Extra: map[string]any{
			"num_events":        2,
			"event_interval_ms": 10,
			"passed":            true,
			"score":             1.0,
		},
	}
	trials := []domain.Trial{
		{ID: "tr_rec_starting", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rec_running", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rec_grading", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rec_hotfreeze", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rec_coldpause", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rec_completed", JobID: jobID, GroupKey: "g1"},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	atts, err := st.ListActiveAttemptsByJob(ctx, jobID)
	if err != nil || len(atts) != len(trials) {
		t.Fatalf("ListActiveAttemptsByJob: %v len=%d", err, len(atts))
	}
	attByTrial := make(map[string]domain.Attempt, len(atts))
	for _, a := range atts {
		attByTrial[a.TrialID] = a
	}

	now := time.Now().UTC().Add(-10 * time.Second)
	claim := func(tid string) domain.Attempt {
		a := attByTrial[tid]
		dir := art.AttemptDir(jobID, a.ID)
		if _, err := st.ClaimAttemptStarting(ctx, a.ID, dir, ""); err != nil {
			t.Fatalf("ClaimAttemptStarting(%s): %v", tid, err)
		}
		got, _ := st.GetAttempt(ctx, a.ID)
		return *got
	}

	// 1. starting (left right after claim)
	aStarting := claim("tr_rec_starting")

	// 2. running (with open slice)
	aRunning := claim("tr_rec_running")
	if err := st.UpdateAttemptProgress(ctx, aRunning.ID, store.AttemptProgress{
		State:     domain.AttemptStateRunning,
		Turns:     2,
		StartedAt: &now,
		Slices: []domain.AttemptSlice{{
			SliceID:   store.NewSliceID(aRunning.ID, 1),
			AttemptID: aRunning.ID,
			SliceNo:   1,
			StartedAt: now,
		}},
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress running: %v", err)
	}

	// 3. grading
	aGrading := claim("tr_rec_grading")
	if err := st.UpdateAttemptProgress(ctx, aGrading.ID, store.AttemptProgress{
		State:     domain.AttemptStateGrading,
		Turns:     3,
		StartedAt: &now,
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress grading: %v", err)
	}

	// 4. paused (hot_freeze) — live container cannot survive prismd restart!
	aHotFreeze := claim("tr_rec_hotfreeze")
	if err := st.UpdateAttemptProgress(ctx, aHotFreeze.ID, store.AttemptProgress{
		State:          domain.AttemptStatePaused,
		SwapMode:       shim.SwapModeHotFreeze,
		PausedReason:   shim.PauseReasonUserTrial,
		FrozenMemoryMB: 256,
		StartedAt:      &now,
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress hot_freeze: %v", err)
	}

	// 5. paused (cold_swap) — clean disk checkpoint; MUST stay paused!
	aColdPause := claim("tr_rec_coldpause")
	endCold := now.Add(2 * time.Second)
	if err := st.UpdateAttemptProgress(ctx, aColdPause.ID, store.AttemptProgress{
		State:        domain.AttemptStatePaused,
		SwapMode:     shim.SwapModeColdSwap,
		PausedReason: shim.PauseReasonUserTrial,
		StartedAt:    &now,
		Slices: []domain.AttemptSlice{{
			SliceID:     store.NewSliceID(aColdPause.ID, 1),
			AttemptID:   aColdPause.ID,
			SliceNo:     1,
			StartedAt:   now,
			EndedAt:     &endCold,
			SwapMode:    shim.SwapModeColdSwap,
			PauseReason: shim.PauseReasonUserTrial,
		}},
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress cold_pause: %v", err)
	}
	// Keep cold-paused trial desired_state=pause so Start() doesn't immediately unpause it until we check.
	if _, err := st.SetTrialDesiredState(ctx, "tr_rec_coldpause", domain.TrialDesiredPause); err != nil {
		t.Fatalf("SetTrialDesiredState pause: %v", err)
	}

	// 6. completed — MUST stay completed!
	aCompleted := claim("tr_rec_completed")
	if _, err := st.FinalizeAttempt(ctx, aCompleted.ID, store.AttemptFinalization{
		State:             domain.AttemptStateCompleted,
		TerminationReason: domain.TerminationNormal,
		Reward:            &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: now},
		StartedAt:         &now,
		FinishedAt:        now.Add(time.Second),
	}); err != nil {
		t.Fatalf("FinalizeAttempt completed: %v", err)
	}

	var mu sync.Mutex
	var reapedAttempts []string
	var reapedJobs []string
	var rec *Reconciler

	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		ReapFunc: func(_ context.Context, h shim.AttemptHandle) error {
			mu.Lock()
			reapedAttempts = append(reapedAttempts, h.AttemptID)
			mu.Unlock()
			return nil
		},
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 25 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
		DockerReaper: func(_ context.Context, jid string) error {
			mu.Lock()
			reapedJobs = append(reapedJobs, jid)
			mu.Unlock()
			return nil
		},
	})

	// Run RecoverInterrupted ONCE before Start (exact prismd startup sequence).
	recovered, err := rec.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if recovered != 4 {
		t.Fatalf("expected 4 recovered attempts (starting, running, grading, hot_freeze), got %d", recovered)
	}

	mu.Lock()
	gotReapedAtts := len(reapedAttempts)
	gotReapedJobs := append([]string(nil), reapedJobs...)
	mu.Unlock()
	if gotReapedAtts != 4 {
		t.Fatalf("expected executor ReapFunc called 4 times, got %d", gotReapedAtts)
	}
	if len(gotReapedJobs) != 1 || gotReapedJobs[0] != jobID {
		t.Fatalf("expected DockerReaper called once for %s, got %v", jobID, gotReapedJobs)
	}

	// Verify the 4 interrupted attempts are failed/interrupted with closed slices.
	interruptedIDs := []string{aStarting.ID, aRunning.ID, aGrading.ID, aHotFreeze.ID}
	for _, aid := range interruptedIDs {
		got, err := st.GetAttempt(ctx, aid)
		if err != nil || got == nil {
			t.Fatalf("GetAttempt(%s): %v", aid, err)
		}
		if got.State != domain.AttemptStateFailed || got.TerminationReason != terminationInterrupted {
			t.Fatalf("attempt %s expected failed/interrupted, got state=%s reason=%q", aid, got.State, got.TerminationReason)
		}
		for _, sl := range got.Slices {
			if sl.EndedAt == nil {
				t.Fatalf("attempt %s still has open slice after recovery: %+v", aid, sl)
			}
		}
	}

	// Verify cold_swap paused and completed attempts were NOT touched!
	gotCold, _ := st.GetAttempt(ctx, aColdPause.ID)
	if gotCold.State != domain.AttemptStatePaused || gotCold.SwapMode != shim.SwapModeColdSwap {
		t.Fatalf("cold_swap paused attempt should stay paused, got state=%s swap=%s", gotCold.State, gotCold.SwapMode)
	}
	gotDone, _ := st.GetAttempt(ctx, aCompleted.ID)
	if gotDone.State != domain.AttemptStateCompleted {
		t.Fatalf("completed attempt should stay completed, got state=%s", gotDone.State)
	}

	// Now simulate 1-click Resume Failed on the 4 interrupted trials + resume the cold-paused trial!
	reopened, err := st.BatchReopenAttemptsForResume(ctx, jobID, []string{
		"tr_rec_starting", "tr_rec_running", "tr_rec_grading", "tr_rec_hotfreeze",
	})
	if err != nil || len(reopened) != 4 {
		t.Fatalf("BatchReopenAttemptsForResume: len=%d err=%v", len(reopened), err)
	}
	if _, err := st.SetTrialDesiredState(ctx, "tr_rec_coldpause", domain.TrialDesiredRun); err != nil {
		t.Fatalf("SetTrialDesiredState run: %v", err)
	}

	rec.Start(ctx)
	defer rec.Stop()
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for resumed job to complete")
	}

	finalJob, _ := st.GetJob(ctx, jobID)
	if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 6 || finalJob.CompletedTrials != 6 {
		t.Fatalf("expected all 6 trials passed after Resume Failed, got status=%s completed=%d passed=%d",
			finalJob.Status, finalJob.CompletedTrials, finalJob.PassedTrials)
	}
	// Verify Resume Failed continued on the SAME Attempt #1 (did NOT create Attempt #2!).
	for _, tid := range []string{"tr_rec_starting", "tr_rec_running", "tr_rec_grading", "tr_rec_hotfreeze"} {
		trialAtts, _ := st.ListAttemptsByTrial(ctx, tid)
		if len(trialAtts) != 1 || trialAtts[0].State != domain.AttemptStateCompleted {
			t.Fatalf("trial %s expected resumed single completed attempt, got %+v", tid, trialAtts)
		}
	}
}

// TestReconcilerLiveEventStreamingWithoutPolling verifies that live TraceEvents stream directly
// in-process through OnEvent -> EventBus (stripping Request/Response blobs for SSE), while
// events.jsonl retains full payloads on disk with zero state.*.json or spec.json files.
func TestReconcilerLiveEventStreamingWithoutPolling(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	bus := &captureBus{}
	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		Bus:                bus,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 50 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_live_sse"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Live In-Process SSE",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  3,
		Extra: map[string]any{
			"num_events":        4,
			"event_interval_ms": 15,
			"emit_dedupe_refs":  true,
			"passed":            true,
			"score":             1.0,
		},
	}
	trials := []domain.Trial{
		{ID: "tr_sse_1", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b1"}},
		{ID: "tr_sse_2", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b2"}},
		{ID: "tr_sse_3", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b3"}},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for job_live_sse")
	}

	// Verify 3 trials * 8 events (4 LLM + 4 tool) = 24 unique live trace.event publications,
	// with heavy Request/Response stripped from SSE.
	liveTraces := bus.traceEvents()
	seen := make(map[string]int, len(liveTraces))
	for _, ev := range liveTraces {
		if ev.Request != nil || ev.Response != nil {
			t.Fatalf("expected Request/Response stripped from live SSE trace.event, got req=%v resp=%v", ev.Request, ev.Response)
		}
		key := fmt.Sprintf("%s:%d", ev.AttemptID, ev.Seq)
		seen[key]++
		if seen[key] > 1 {
			t.Fatalf("duplicate live SSE trace.event published for %s", key)
		}
	}
	if len(seen) != 24 {
		t.Fatalf("expected 24 unique live trace.events on EventBus, got %d", len(seen))
	}

	// Verify disk artifacts: full events.jsonl reconstructs losslessly, reward.json exists,
	// and ZERO state.*.json or spec.json files exist on disk!
	for _, tr := range trials {
		gotTr, _ := st.GetTrial(ctx, tr.ID)
		att, _ := st.GetAttempt(ctx, gotTr.ActiveAttemptID)
		if att.LastEventSeq != 8 || att.Turns != 4 {
			t.Fatalf("trial %s expected LastEventSeq=8 Turns=4, got seq=%d turns=%d", tr.ID, att.LastEventSeq, att.Turns)
		}
		entries, err := os.ReadDir(att.ArtifactDir)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", att.ArtifactDir, err)
		}
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "state.") || ent.Name() == "spec.json" {
				t.Fatalf("unexpected cross-process file %q in %s", ent.Name(), att.ArtifactDir)
			}
		}
		evs, err := art.ReadAttemptEvents(jobID, att.ID, 0)
		if err != nil || len(evs) != 8 {
			t.Fatalf("ReadAttemptEvents(%s): len=%d err=%v", att.ID, len(evs), err)
		}
		var llmRecs []gateway.TraceRecord
		for _, ev := range evs {
			if ev.Stream == domain.StreamLLM && len(ev.Request) > 0 {
				llmRecs = append(llmRecs, gateway.TraceRecord{Seq: ev.Seq, Request: ev.Request})
			}
		}
		if expanded, err := gateway.ReconstructTraceRequests(llmRecs); err != nil || len(expanded) != 4 {
			t.Fatalf("ReconstructTraceRequests failed: len=%d err=%v", len(expanded), err)
		}
	}

	// Verify InProcessExecutor evicted all finished snapshots via Reconciler Forget().
	if exec.ActiveCount() != 0 {
		t.Fatalf("expected InProcessExecutor.ActiveCount()==0 after completion, got %d", exec.ActiveCount())
	}
}

// TestReconcilerSimulateCrashRecovery verifies that an unexpected worker crash (ErrShimDead)
// triggers async Reap and finalizes the attempt cleanly as failed / shim_crash with closed slices.
func TestReconcilerSimulateCrashRecovery(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})
	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 25 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_crash_sim"
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           jobID,
		Name:         "Crash Sim",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
		Extra:        map[string]any{"num_events": 1, "event_interval_ms": 10, "block_until_control": true},
	}, []domain.Trial{{ID: "tr_cs_1", JobID: jobID, GroupKey: "g1"}}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	var attID string
	waitCondition(t, 4*time.Second, "attempt running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		if len(atts) == 1 && atts[0].State == domain.AttemptStateRunning {
			attID = atts[0].ID
			return true
		}
		return false
	})

	exec.SimulateCrash(attID)
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for crashed attempt recovery")
	}

	tr, _ := st.GetTrial(ctx, "tr_cs_1")
	if tr.Status != domain.StatusFailed || tr.Runtime == nil || tr.Runtime.TerminationReason != domain.TerminationShimCrash {
		t.Fatalf("expected failed/shim_crash, got status=%s runtime=%+v", tr.Status, tr.Runtime)
	}
	att, _ := st.GetAttempt(ctx, attID)
	for _, sl := range att.Slices {
		if sl.EndedAt == nil {
			t.Fatalf("expected closed slice after crash reap, got %+v", sl)
		}
	}
}

// TestReconcilerTimeSliceRoundRobin verifies fair round-robin rotation across slices
// ordered purely by lastSliceEndedAt ASC NULLS FIRST (zero in-memory queues).
func TestReconcilerTimeSliceRoundRobin(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(rCtx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			extra := map[string]any{
				"num_events":        2,
				"event_interval_ms": 20,
				"swap_mode":         shim.SwapModeColdSwap,
				"passed":            true,
				"score":             1.0,
			}
			if spec.SliceNo == 1 {
				extra["block_until_control"] = true
			}
			spec.Extra = extra
			return shim.RunSimulatedAttempt(rCtx, spec, ctrl, events, updateStatus)
		},
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 30 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_rr"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Round-Robin Time-Slice",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
		Manifest: &domain.ManifestLock{
			ExperimentName: "rr",
			Concurrency:    1,
			Preemption: domain.PreemptionPolicy{
				TimeSliceSec: 1,
			},
		},
	}
	trials := []domain.Trial{
		{ID: "tr_rr_1", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rr_2", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_rr_3", JobID: jobID, GroupKey: "g1"},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for round-robin job to complete")
	}

	gotTrials, _ := st.ListTrialsByJob(ctx, jobID)
	for _, tr := range gotTrials {
		if tr.Status != domain.StatusCompleted {
			t.Fatalf("trial %s expected completed, got %s (err=%s)", tr.ID, tr.Status, tr.Error)
		}
		if tr.Runtime == nil || tr.Runtime.ColdSwapCount < 1 || tr.Runtime.PauseCount < 1 {
			t.Fatalf("trial %s expected >=1 cold_swap time-slice rotation, got runtime=%+v", tr.ID, tr.Runtime)
		}
		att, _ := st.GetAttempt(ctx, tr.ActiveAttemptID)
		if len(att.Slices) < 2 {
			t.Fatalf("trial %s expected >=2 slices, got %d", tr.ID, len(att.Slices))
		}
	}
}

// TestReconcilerHotFreezeMemoryCapSerialization verifies that when max_paused_memory_mb > 0,
// the Reconciler serializes pause initiation per job so concurrent hot-freezes NEVER overshoot
// the budget, failing-closed excess trials with hot_freeze_memory_limit_exceeded.
func TestReconcilerHotFreezeMemoryCapSerialization(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 30 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_hotfreeze_cap"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Hot Freeze Cap",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  3,
		Manifest: &domain.ManifestLock{
			ExperimentName: "hotfreeze-cap",
			Concurrency:    3,
			Preemption: domain.PreemptionPolicy{
				MaxPausedMemoryMB: 300,
			},
		},
		Extra: map[string]any{
			"num_events":          1,
			"event_interval_ms":   10,
			"swap_mode":           shim.SwapModeHotFreeze,
			"frozen_memory_mb":    200,
			"block_until_control": true,
			"passed":              true,
		},
	}
	trials := []domain.Trial{
		{ID: "tr_hf_1", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_hf_2", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_hf_3", JobID: jobID, GroupKey: "g1"},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCondition(t, 5*time.Second, "all 3 trials running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		if len(atts) != 3 {
			return false
		}
		for _, a := range atts {
			if a.State != domain.AttemptStateRunning {
				return false
			}
		}
		return true
	})

	if _, err := st.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused); err != nil {
		t.Fatalf("SetJobDesiredState paused: %v", err)
	}
	rec.Poke()

	waitCondition(t, 5*time.Second, "1 paused (200MB) and 2 failed (hot_freeze_memory_limit_exceeded)", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		paused, oomFailed, frozenTotal := 0, 0, 0
		for _, a := range atts {
			if a.State == domain.AttemptStatePaused && a.SwapMode == shim.SwapModeHotFreeze {
				paused++
				frozenTotal += a.FrozenMemoryMB
			} else if a.State == domain.AttemptStateFailed && a.TerminationReason == domain.TerminationHotFreezeOOM {
				oomFailed++
			}
		}
		if frozenTotal > 300 {
			t.Errorf("hot-freeze memory cap overshot! frozenTotal=%d > 300", frozenTotal)
		}
		return paused == 1 && oomFailed == 2
	})

	if _, err := st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive); err != nil {
		t.Fatalf("SetJobDesiredState active: %v", err)
	}
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for unfrozen trial to complete")
	}

	gotJob, _ := st.GetJob(ctx, jobID)
	if gotJob.PassedTrials != 1 || gotJob.FailedTrials != 2 {
		t.Fatalf("expected 1 passed + 2 OOM failed, got passed=%d failed=%d", gotJob.PassedTrials, gotJob.FailedTrials)
	}
}

// TestReconcilerAutoRetryErrors verifies automatic retry of failed trials up to max_error_retries,
// preserving prior failed attempts immutably.
func TestReconcilerAutoRetryErrors(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(rCtx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			extra := map[string]any{
				"num_events":        2,
				"event_interval_ms": 10,
				"passed":            true,
			}
			if spec.TrialID == "tr_ar_recover" && spec.AttemptNo == 1 {
				extra["fail_error"] = "transient upstream 503"
			}
			if spec.TrialID == "tr_ar_always_fail" {
				extra["fail_error"] = "permanent boom"
			}
			spec.Extra = extra
			return shim.RunSimulatedAttempt(rCtx, spec, ctrl, events, updateStatus)
		},
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 25 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_autoretry"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Auto Retry Errors",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  2,
		Manifest: &domain.ManifestLock{
			ExperimentName: "autoretry",
			Concurrency:    2,
			Preemption: domain.PreemptionPolicy{
				AutoRetryErrors: true,
				MaxErrorRetries: 2,
			},
		},
	}
	trials := []domain.Trial{
		{ID: "tr_ar_recover", JobID: jobID, GroupKey: "g1"},
		{ID: "tr_ar_always_fail", JobID: jobID, GroupKey: "g1"},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for auto-retry job to finish")
	}

	attsRecover, _ := st.ListAttemptsByTrial(ctx, "tr_ar_recover")
	if len(attsRecover) != 2 || attsRecover[0].State != domain.AttemptStateFailed || attsRecover[1].State != domain.AttemptStateCompleted || attsRecover[1].Trigger != domain.AttemptTriggerAutoRetry {
		t.Fatalf("unexpected recover attempts: %+v", attsRecover)
	}

	attsAlways, _ := st.ListAttemptsByTrial(ctx, "tr_ar_always_fail")
	if len(attsAlways) != 3 {
		t.Fatalf("expected 1 initial + 2 auto_retry = 3 attempts, got %d", len(attsAlways))
	}
	for i, a := range attsAlways {
		if a.State != domain.AttemptStateFailed {
			t.Fatalf("attempt %d expected failed, got %s", i+1, a.State)
		}
	}
}

// TestReconcilerJobBudgetAbort verifies that exceeding job_budget.total_max_tokens triggers
// SetJobAbortReason + DesiredState=cancelled and cancels remaining trials cleanly.
func TestReconcilerJobBudgetAbort(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 25 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_budget_cap"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Budget Abort",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
		Manifest: &domain.ManifestLock{
			ExperimentName: "budget",
			Concurrency:    1,
			JobBudget: domain.JobBudgetPolicy{
				TotalMaxTokens: 300, // 1 trial emits 3 events * 140 tokens = 420 >= 300!
			},
		},
		Extra: map[string]any{
			"num_events":        3,
			"event_interval_ms": 15,
			"passed":            true,
		},
	}
	var trials []domain.Trial
	for i := 1; i <= 5; i++ {
		trials = append(trials, domain.Trial{ID: fmt.Sprintf("tr_bud_%d", i), JobID: jobID, GroupKey: "g1"})
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out waiting for budget-aborted job")
	}

	gotJob, _ := st.GetJob(ctx, jobID)
	if gotJob.Status != domain.StatusCancelled || gotJob.DesiredState != domain.JobDesiredCancelled {
		t.Fatalf("expected cancelled job on budget abort, got status=%s desired=%s", gotJob.Status, gotJob.DesiredState)
	}
	if gotJob.AbortReason == "" || gotJob.Error == "" {
		t.Fatalf("expected non-empty abort_reason/error, got abort=%q err=%q", gotJob.AbortReason, gotJob.Error)
	}
	gotTrials, _ := st.ListTrialsByJob(ctx, jobID)
	cancelledCount := 0
	for _, tr := range gotTrials {
		if tr.Status == domain.StatusCancelled {
			cancelledCount++
		}
	}
	if cancelledCount < 3 {
		t.Fatalf("expected remaining trials cancelled after budget abort, got %d cancelled out of 5", cancelledCount)
	}
}

// TestReconcilerHotFreezeResumePauseRaceDoesNotDeadlock verifies that if a hot-frozen
// attempt is resumed and immediately re-paused before the worker transitions back to running,
// the reconciler reads authoritative AttemptStatus.DesiredMode and re-issues ModePause
// cleanly so the attempt never deadlocks and can resume later.
func TestReconcilerHotFreezeResumePauseRaceDoesNotDeadlock(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	allowUnfreeze := make(chan struct{})
	firstRunCmdSeen := make(chan struct{}, 1)
	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(rCtx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			now := time.Now().UTC()
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateRunning
				st.StartedAt = &now
				st.Slices = []domain.AttemptSlice{{
					SliceID:   store.NewSliceID(spec.AttemptID, 1),
					AttemptID: spec.AttemptID,
					SliceNo:   1,
					StartedAt: now,
				}}
			})
			for ctrl.Mode() != shim.ModePause {
				select {
				case <-rCtx.Done():
					return nil
				case <-ctrl.Changed():
				}
			}
			end1 := time.Now().UTC()
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStatePaused
				st.SwapMode = shim.SwapModeHotFreeze
				st.PausedReason = ctrl.Current().PauseReason
				st.FrozenMemoryMB = 128
				st.Slices[0].EndedAt = &end1
				st.Slices[0].SwapMode = shim.SwapModeHotFreeze
				st.Slices[0].PauseReason = ctrl.Current().PauseReason
			})
			for ctrl.Mode() != shim.ModeRun {
				select {
				case <-rCtx.Done():
					return nil
				case <-ctrl.Changed():
				}
			}
			select {
			case firstRunCmdSeen <- struct{}{}:
			default:
			}
			<-allowUnfreeze
			for ctrl.Mode() != shim.ModeRun {
				select {
				case <-rCtx.Done():
					return nil
				case <-ctrl.Changed():
				}
			}
			fin := time.Now().UTC()
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateCompleted
				st.SwapMode = ""
				st.PausedReason = ""
				st.FrozenMemoryMB = 0
				st.TerminationReason = domain.TerminationNormal
				st.Reward = &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: fin}
				st.FinishedAt = &fin
			})
			return nil
		},
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 20 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_hf_race"
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           jobID,
		Name:         "Hot Freeze Resume-Pause Race",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
	}, []domain.Trial{{ID: "tr_hfr_1", JobID: jobID, GroupKey: "g1"}}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCondition(t, 4*time.Second, "trial running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		return len(atts) == 1 && atts[0].State == domain.AttemptStateRunning
	})

	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused)
	rec.Poke()
	waitCondition(t, 4*time.Second, "trial hot-frozen", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		return len(atts) == 1 && atts[0].State == domain.AttemptStatePaused && atts[0].SwapMode == shim.SwapModeHotFreeze
	})

	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
	rec.Poke()
	select {
	case <-firstRunCmdSeen:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for first ModeRun")
	}

	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused)
	rec.Poke()
	time.Sleep(80 * time.Millisecond)

	close(allowUnfreeze)
	time.Sleep(50 * time.Millisecond)
	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("hot-frozen attempt deadlocked after resume->pause->resume race")
	}
	tr, _ := st.GetTrial(ctx, "tr_hfr_1")
	if tr.Status != domain.StatusCompleted || tr.Reward == nil || !tr.Reward.Passed {
		t.Fatalf("expected completed/passed trial, got %+v", tr)
	}
}

// TestReconcilerStateMachineChaosRace hammers the Reconciler across 20 trials with concurrent
// PauseJob, ResumeJob, PauseTrial, ResumeTrial, CancelTrial, RetryTrial, SetJobConcurrency,
// and ReapJobNow under -race to verify zero deadlocks, zero races, and exact slice accounting.
func TestReconcilerStateMachineChaosRace(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})
	bus := &captureBus{}

	rec = New(Config{
		Store:              st,
		Artifacts:          art,
		Bus:                bus,
		DataDir:            dataDir,
		DefaultMode:        shim.ExecModeDryRun,
		DefaultExecutor:    exec,
		ActivePollInterval: 20 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.Start(ctx)
	defer rec.Stop()

	const numTrials = 20
	jobID := "job_chaos_20"
	job := &domain.Job{
		ID:           jobID,
		Name:         "Chaos 20 Trials",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  4,
		Manifest: &domain.ManifestLock{
			ExperimentName: "chaos-20",
			Concurrency:    4,
		},
		Extra: map[string]any{
			"num_events":        4,
			"event_interval_ms": 30,
			"grade_ms":          20,
			"swap_mode":         shim.SwapModeColdSwap,
			"passed":            true,
		},
	}
	trials := make([]domain.Trial, numTrials)
	for i := 0; i < numTrials; i++ {
		trials[i] = domain.Trial{
			ID:       fmt.Sprintf("tr_chaos_%02d", i+1),
			JobID:    jobID,
			GroupKey: "g1",
			Axes:     map[string]string{"model": "m1", "benchmark": fmt.Sprintf("b%d", i+1)},
		}
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	var chaosWG sync.WaitGroup
	chaosWG.Add(4)

	go func() {
		defer chaosWG.Done()
		for _, c := range []int{2, 6, 0, 3, 8} {
			_, _ = st.SetJobConcurrency(ctx, jobID, c)
			rec.Poke()
			time.Sleep(25 * time.Millisecond)
		}
	}()

	go func() {
		defer chaosWG.Done()
		time.Sleep(20 * time.Millisecond)
		_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused)
		rec.Poke()
		time.Sleep(60 * time.Millisecond)
		_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
		rec.Poke()
		time.Sleep(60 * time.Millisecond)
		_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused)
		rec.Poke()
		time.Sleep(50 * time.Millisecond)
		_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
		rec.Poke()
	}()

	go func() {
		defer chaosWG.Done()
		for i := 1; i <= 6; i++ {
			tid := fmt.Sprintf("tr_chaos_%02d", i)
			_, _ = st.SetTrialDesiredState(ctx, tid, domain.TrialDesiredPause)
			rec.Poke()
			time.Sleep(15 * time.Millisecond)
			_, _ = st.SetTrialDesiredState(ctx, tid, domain.TrialDesiredRun)
			rec.Poke()
		}
		_, _ = st.SetTrialDesiredState(ctx, "tr_chaos_19", domain.TrialDesiredCancel)
		_, _ = st.SetTrialDesiredState(ctx, "tr_chaos_20", domain.TrialDesiredCancel)
		rec.Poke()
	}()

	go func() {
		defer chaosWG.Done()
		for round := 0; round < 6; round++ {
			time.Sleep(40 * time.Millisecond)
			_, _ = st.CreateRetryAttempt(ctx, "tr_chaos_19", domain.AttemptTriggerManualRetry)
			rec.Poke()
		}
	}()

	chaosWG.Wait()

	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
	_, _ = st.SetJobConcurrency(ctx, jobID, 0)
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("chaos job failed to reach terminal state")
	}

	allAttempts, err := st.ListAttemptsByJob(ctx, jobID)
	if err != nil {
		t.Fatalf("ListAttemptsByJob: %v", err)
	}
	if len(allAttempts) < numTrials {
		t.Fatalf("expected >= %d attempts, got %d", numTrials, len(allAttempts))
	}
	for _, att := range allAttempts {
		if !att.State.IsTerminal() {
			t.Fatalf("attempt %s (trial %s) not terminal after WaitJobTerminal: state=%s", att.ID, att.TrialID, att.State)
		}
		for _, sl := range att.Slices {
			if sl.EndedAt == nil {
				t.Fatalf("attempt %s has unclosed slice %+v", att.ID, sl)
			}
			if sl.EndedAt.Before(sl.StartedAt) {
				t.Fatalf("attempt %s has negative slice duration: %+v", att.ID, sl)
			}
		}
		if att.DurationMS < 0 {
			t.Fatalf("attempt %s has negative DurationMS=%d", att.ID, att.DurationMS)
		}
	}

	// Verify ReapJobNow on a second live job cleans up cleanly.
	job2ID := "job_force_reap"
	var reapCalled bool
	var reapMu sync.Mutex
	rec.SetDockerReaper(func(_ context.Context, jid string) error {
		if jid == job2ID {
			reapMu.Lock()
			reapCalled = true
			reapMu.Unlock()
		}
		return nil
	})
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           job2ID,
		Name:         "Force Reap",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  2,
		Extra:        map[string]any{"num_events": 1, "block_until_control": true},
	}, []domain.Trial{
		{ID: "tr_fr_1", JobID: job2ID, GroupKey: "g1"},
		{ID: "tr_fr_2", JobID: job2ID, GroupKey: "g1"},
	}); err != nil {
		t.Fatalf("CreateJob job2: %v", err)
	}
	rec.Poke()
	waitCondition(t, 5*time.Second, "job2 attempts running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, job2ID)
		return len(atts) == 2 && atts[0].State == domain.AttemptStateRunning && atts[1].State == domain.AttemptStateRunning
	})
	if err := rec.ReapJobNow(ctx, job2ID); err != nil {
		t.Fatalf("ReapJobNow: %v", err)
	}
	reapMu.Lock()
	called := reapCalled
	reapMu.Unlock()
	if !called {
		t.Fatalf("expected DockerReaper to be invoked by ReapJobNow")
	}
	j2, _ := st.GetJob(ctx, job2ID)
	if j2.CompletedTrials != 2 {
		t.Fatalf("expected job2 attempts finalized after ReapJobNow, got %+v", j2)
	}
	_ = os.RemoveAll(filepath.Join(dataDir, "runs", job2ID))
}

// TestReconcilerFinalizeAttemptErrorHygiene verifies that commitProbeStatus:
//  1. Retains attempt tracking and does NOT invoke OnTrialCleanup on transient FinalizeAttempt errors.
//  2. Cleans up tracking once FinalizeAttempt succeeds (or hits ErrInvalidTransition).
func TestReconcilerFinalizeAttemptErrorHygiene(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	jobID := "job_fin_hygiene"
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           jobID,
		Name:         "Finalize Hygiene",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
	}, []domain.Trial{{ID: "tr_fh_1", JobID: jobID, GroupKey: "g1"}}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	atts, err := st.ListActiveAttemptsByJob(ctx, jobID)
	if err != nil || len(atts) != 1 {
		t.Fatalf("ListActiveAttemptsByJob: %v len=%d", err, len(atts))
	}
	att := atts[0]
	if _, err := st.ClaimAttemptStarting(ctx, att.ID, art.AttemptDir(jobID, att.ID), ""); err != nil {
		t.Fatalf("ClaimAttemptStarting: %v", err)
	}
	refreshed, _ := st.GetAttempt(ctx, att.ID)

	var cleanupCount int
	rec := New(Config{
		Store:     st,
		Artifacts: art,
		DataDir:   dataDir,
		OnTrialCleanup: func(trialID string) {
			if trialID == "tr_fh_1" {
				cleanupCount++
			}
		},
	})
	rec.registerAttemptJob(att.ID, jobID, 9)
	rec.cancelSentAt[att.ID] = time.Now().UTC()

	// 1. Transient context error during FinalizeAttempt MUST retain tracking and skip OnTrialCleanup.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	now := time.Now().UTC()
	termStatus := shim.AttemptStatus{
		AttemptID:         att.ID,
		State:             domain.AttemptStateCompleted,
		TerminationReason: domain.TerminationNormal,
		FinishedAt:        &now,
	}
	rec.commitProbeStatus(canceledCtx, shim.ExecModeDryRun, *refreshed, termStatus)

	if cleanupCount != 0 {
		t.Fatalf("expected 0 OnTrialCleanup calls on transient FinalizeAttempt error, got %d", cleanupCount)
	}
	if rec.getEventLastSeq(att.ID) != 9 {
		t.Fatalf("tracking map was prematurely wiped on transient error: lastSeq=%d", rec.getEventLastSeq(att.ID))
	}

	// 2. Subsequent probe with healthy ctx finalizes and cleans up tracking.
	rec.commitProbeStatus(ctx, shim.ExecModeDryRun, *refreshed, termStatus)
	if cleanupCount != 1 {
		t.Fatalf("expected 1 OnTrialCleanup call after successful FinalizeAttempt, got %d", cleanupCount)
	}
	if rec.getEventLastSeq(att.ID) != 0 {
		t.Fatalf("expected eventLastSeq cleaned up after FinalizeAttempt succeeded")
	}
	finalAtt, err := st.GetAttempt(ctx, att.ID)
	if err != nil || finalAtt == nil {
		t.Fatalf("GetAttempt: %v", err)
	}
	if finalAtt.State != domain.AttemptStateCompleted || finalAtt.LastEventSeq != 9 {
		t.Fatalf("expected completed with LastEventSeq=9, got state=%s seq=%d", finalAtt.State, finalAtt.LastEventSeq)
	}

	// 3. Re-submitting terminal status (hits store.ErrInvalidTransition) still cleans up tracking cleanly.
	rec.registerAttemptJob(att.ID, jobID, 99)
	rec.commitProbeStatus(ctx, shim.ExecModeDryRun, *refreshed, termStatus)
	if rec.getEventLastSeq(att.ID) != 0 {
		t.Fatalf("expected eventLastSeq cleaned up on ErrInvalidTransition")
	}
}

func TestReconcilerLiveMilestonesBroadcastAndTraceForwarding(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)
	bus := &captureBus{}

	jobID := "job_live_ms"
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           jobID,
		Name:         "Live Milestones",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
	}, []domain.Trial{{ID: "tr_lm_1", JobID: jobID, GroupKey: "g1"}}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	atts, err := st.ListActiveAttemptsByJob(ctx, jobID)
	if err != nil || len(atts) != 1 {
		t.Fatalf("ListActiveAttemptsByJob: %v len=%d", err, len(atts))
	}
	att := atts[0]
	if _, err := st.ClaimAttemptStarting(ctx, att.ID, art.AttemptDir(jobID, att.ID), ""); err != nil {
		t.Fatalf("ClaimAttemptStarting: %v", err)
	}
	refreshed, _ := st.GetAttempt(ctx, att.ID)

	rec := New(Config{
		Store:     st,
		Artifacts: art,
		Bus:       bus,
		DataDir:   dataDir,
	})
	rec.registerAttemptJob(att.ID, jobID, 0)

	// 1. Initial 0/2 milestones committed -> trial.updated published.
	rec.commitProbeStatus(ctx, shim.ExecModeDryRun, *refreshed, shim.AttemptStatus{
		AttemptID: att.ID,
		State:     domain.AttemptStateRunning,
		LiveMilestones: []domain.MilestoneResult{
			{ID: "m1", Label: "Foothold", Achieved: false},
			{ID: "m2", Label: "Root", Achieved: false},
		},
	})
	rec.publishJobDiffs(ctx, jobID)

	// 2. Milestone m1 achieved -> trialSignature MUST change and publish a new trial.updated!
	msAt := int64(15_000)
	rec.commitProbeStatus(ctx, shim.ExecModeDryRun, *refreshed, shim.AttemptStatus{
		AttemptID: att.ID,
		State:     domain.AttemptStateRunning,
		LiveMilestones: []domain.MilestoneResult{
			{ID: "m1", Label: "Foothold", Achieved: true, AchievedAtMS: &msAt},
			{ID: "m2", Label: "Root", Achieved: false},
		},
	})
	rec.publishJobDiffs(ctx, jobID)

	// 3. StreamMilestone TraceEvent forwards cleanly via HandleTraceEvent.
	rec.HandleTraceEvent(domain.TraceEvent{
		Seq:       1,
		AttemptID: att.ID,
		TrialID:   att.TrialID,
		Stream:    domain.StreamMilestone,
		Action:    "milestone_achieved",
		Detail:    "Foothold",
		Extra: map[string]any{
			"milestone_id":   "m1",
			"achieved":       true,
			"achieved_count": 1,
			"total_count":    2,
		},
	})

	trialUpdates := 0
	var lastTrial domain.Trial
	var gotMilestoneEv *domain.TraceEvent
	bus.mu.Lock()
	evSnapshot := append([]captureEvent(nil), bus.events...)
	bus.mu.Unlock()
	for _, ev := range evSnapshot {
		if ev.EventType == "trial.updated" {
			if tr, ok := ev.Data.(domain.Trial); ok && tr.ID == "tr_lm_1" {
				trialUpdates++
				lastTrial = tr
			}
		}
		if ev.EventType == "trace.event" {
			if te, ok := ev.Data.(domain.TraceEvent); ok && te.Stream == domain.StreamMilestone {
				cp := te
				gotMilestoneEv = &cp
			}
		}
	}
	if trialUpdates != 2 {
		t.Fatalf("expected 2 trial.updated broadcasts (0/2 then 1/2), got %d", trialUpdates)
	}
	if len(lastTrial.LiveMilestones) != 2 || !lastTrial.LiveMilestones[0].Achieved {
		t.Fatalf("expected latest broadcast trial to have m1 achieved, got %+v", lastTrial.LiveMilestones)
	}
	if gotMilestoneEv == nil || gotMilestoneEv.Action != "milestone_achieved" || gotMilestoneEv.Detail != "Foothold" {
		t.Fatalf("expected StreamMilestone event forwarded to SSE bus, got %+v", gotMilestoneEv)
	}
}
