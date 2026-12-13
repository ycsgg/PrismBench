package reconciler

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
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

func buildRealShimBinary(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "prism-shim")
	cmd := exec.Command("go", "build", "-o", binPath, "../../cmd/prism-shim")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build cmd/prism-shim failed: %v\n%s", err, string(out))
	}
	return binPath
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

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err != syscall.ESRCH
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
}

// TestReconcilerRealShimRestartSurvival builds the real `cmd/prism-shim` binary and verifies:
//   - Subtest A: Abruptly stopping Reconciler #1 mid-run (NO DetachForReload!) leaves real
//     prism-shim PIDs alive; starting Reconciler #2 against the same SQLite DB seamlessly
//     continues them with zero duplicate executions and lossless event replay.
//   - Subtest B: prism-shim finishes completely WHILE prismd is down; Reconciler #2 adopts
//     its terminal state.<slice_no>.json + reward losslessly on startup.
//   - Subtest C: SIGKILL on a live prism-shim mid-run triggers ErrShimDead -> async Reap ->
//     failed / shim_crash with closed slice.
func TestReconcilerRealShimRestartSurvival(t *testing.T) {
	shimBin := buildRealShimBinary(t)

	t.Run("mid_run_restart_continues_seamlessly", func(t *testing.T) {
		ctx := context.Background()
		dataDir, st, art := openTestEnv(t)

		shimExec := shim.NewShimExecutor(shim.ShimExecutorConfig{
			DataDir:           dataDir,
			ShimBin:           shimBin,
			DisableDockerReap: true,
		})

		bus1 := &captureBus{}
		rec1 := New(Config{
			Store:              st,
			Artifacts:          art,
			Bus:                bus1,
			DataDir:            dataDir,
			DefaultMode:        shim.ExecModeTestShim,
			DefaultExecutor:    shimExec,
			ActivePollInterval: 50 * time.Millisecond,
			IdlePollInterval:   200 * time.Millisecond,
		})
		rec1.RegisterExecutor(shim.ExecModeTestShim, shimExec)
		rec1.Start(ctx)

		jobID := "job_survive_mid"
		job := &domain.Job{
			ID:           jobID,
			Name:         "Real Shim Mid-Run Survival",
			Mode:         shim.ExecModeTestShim,
			DesiredState: domain.JobDesiredActive,
			Concurrency:  3,
			Manifest: &domain.ManifestLock{
				ExperimentName: "survive-mid",
				Concurrency:    3,
			},
			Extra: map[string]any{
				"num_events":        6,
				"event_interval_ms": 220,
				"grade_ms":          100,
				"passed":            true,
				"score":             1.0,
				"emit_dedupe_refs":  true,
			},
		}
		trials := []domain.Trial{
			{ID: "tr_sm_1", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b1"}},
			{ID: "tr_sm_2", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b2"}},
			{ID: "tr_sm_3", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b3"}},
		}
		if err := st.CreateJob(ctx, job, trials); err != nil {
			t.Fatalf("CreateJob: %v", err)
		}
		rec1.Poke()

		// Wait until all 3 real prism-shim processes are running with real PIDs and at least 1 event committed.
		var pids map[string]int
		var attemptIDs map[string]string
		waitCondition(t, 10*time.Second, "all 3 real prism-shim processes running", func() bool {
			atts, err := st.ListActiveAttemptsByJob(ctx, jobID)
			if err != nil || len(atts) != 3 {
				return false
			}
			pids = make(map[string]int, 3)
			attemptIDs = make(map[string]string, 3)
			for _, a := range atts {
				if a.State != domain.AttemptStateRunning || a.ShimPID <= 0 || a.LastEventSeq < 1 {
					return false
				}
				pids[a.TrialID] = a.ShimPID
				attemptIDs[a.TrialID] = a.ID
			}
			return true
		})

		// Abruptly stop Reconciler #1 (NO DetachForReload!).
		rec1.Stop()

		// Verify all 3 real prism-shim processes survived prismd stopping!
		for tid, pid := range pids {
			if !isPIDAlive(pid) {
				t.Fatalf("prism-shim for %s (pid=%d) died when Reconciler #1 stopped", tid, pid)
			}
		}

		// Start brand-new Reconciler #2 against the SAME SQLite DB & ArtifactStore.
		bus2 := &captureBus{}
		rec2 := New(Config{
			Store:              st,
			Artifacts:          art,
			Bus:                bus2,
			DataDir:            dataDir,
			DefaultMode:        shim.ExecModeTestShim,
			DefaultExecutor:    shimExec,
			ActivePollInterval: 50 * time.Millisecond,
			IdlePollInterval:   200 * time.Millisecond,
		})
		rec2.RegisterExecutor(shim.ExecModeTestShim, shimExec)
		rec2.Start(ctx)
		defer rec2.Stop()

		waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if !rec2.WaitJobTerminal(waitCtx, jobID) {
			t.Fatalf("Reconciler #2 timed out waiting for job %s to finish", jobID)
		}

		finalJob, err := st.GetJob(ctx, jobID)
		if err != nil || finalJob == nil {
			t.Fatalf("GetJob: %v", err)
		}
		if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 3 || finalJob.CompletedTrials != 3 {
			t.Fatalf("unexpected final job: status=%s completed=%d passed=%d", finalJob.Status, finalJob.CompletedTrials, finalJob.PassedTrials)
		}

		// Verify zero duplicate runs & lossless events.jsonl + gateway dedupe reconstruction.
		for _, tr := range trials {
			atts, err := st.ListAttemptsByTrial(ctx, tr.ID)
			if err != nil || len(atts) != 1 {
				t.Fatalf("trial %s expected exactly 1 attempt (zero duplicate runs), got %d (err=%v)", tr.ID, len(atts), err)
			}
			att := atts[0]
			if att.ID != attemptIDs[tr.ID] || att.SliceNo != 1 || att.State != domain.AttemptStateCompleted {
				t.Fatalf("unexpected attempt %+v", att)
			}
			if att.Reward == nil || !att.Reward.Passed || att.Reward.Score != 1.0 {
				t.Fatalf("missing reward on trial %s: %+v", tr.ID, att.Reward)
			}
			// Verify reward.json persisted on disk.
			if rw, err := art.ReadReward(jobID, att.ID); err != nil || rw == nil || !rw.Passed {
				t.Fatalf("ReadReward(%s): rw=%+v err=%v", att.ID, rw, err)
			}
			// Verify 12 events (6 LLM + 6 tool) with strictly monotonic seq 1..12.
			evs, err := art.ReadAttemptEvents(jobID, att.ID, 0)
			if err != nil {
				t.Fatalf("ReadAttemptEvents(%s): %v", att.ID, err)
			}
			if len(evs) != 12 {
				t.Fatalf("trial %s expected 12 events in events.jsonl, got %d", tr.ID, len(evs))
			}
			var llmRecs []gateway.TraceRecord
			for i, ev := range evs {
				if ev.Seq != int64(i+1) {
					t.Fatalf("trial %s non-monotonic seq at idx %d: got %d", tr.ID, i, ev.Seq)
				}
				if ev.Stream == domain.StreamLLM && len(ev.Request) > 0 {
					llmRecs = append(llmRecs, gateway.TraceRecord{Seq: ev.Seq, Request: ev.Request})
				}
			}
			if expanded, err := gateway.ReconstructTraceRequests(llmRecs); err != nil || len(expanded) != 6 {
				t.Fatalf("ReconstructTraceRequests failed: len=%d err=%v", len(expanded), err)
			}
		}

		// Verify combined trace.event publications across Reconciler #1 and #2 cover all 36 events without duplicates.
		seen := make(map[string]int)
		for _, ev := range append(bus1.traceEvents(), bus2.traceEvents()...) {
			key := fmt.Sprintf("%s:%d", ev.AttemptID, ev.Seq)
			seen[key]++
		}
		if len(seen) != 36 {
			t.Fatalf("expected 36 unique trace events across Reconciler #1 + #2, got %d", len(seen))
		}
	})

	t.Run("shim_finishes_while_prismd_down", func(t *testing.T) {
		ctx := context.Background()
		dataDir, st, art := openTestEnv(t)

		shimExec := shim.NewShimExecutor(shim.ShimExecutorConfig{
			DataDir:           dataDir,
			ShimBin:           shimBin,
			DisableDockerReap: true,
		})

		rec1 := New(Config{
			Store:              st,
			Artifacts:          art,
			DataDir:            dataDir,
			DefaultMode:        shim.ExecModeTestShim,
			DefaultExecutor:    shimExec,
			ActivePollInterval: 40 * time.Millisecond,
			IdlePollInterval:   200 * time.Millisecond,
		})
		rec1.RegisterExecutor(shim.ExecModeTestShim, shimExec)
		rec1.Start(ctx)

		jobID := "job_finish_offline"
		job := &domain.Job{
			ID:           jobID,
			Name:         "Finish While Down",
			Mode:         shim.ExecModeTestShim,
			DesiredState: domain.JobDesiredActive,
			Concurrency:  2,
			Extra: map[string]any{
				"num_events":        4,
				"event_interval_ms": 100,
				"passed":            true,
				"score":             0.95,
			},
		}
		trials := []domain.Trial{
			{ID: "tr_fo_1", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b1"}},
			{ID: "tr_fo_2", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1", "benchmark": "b2"}},
		}
		if err := st.CreateJob(ctx, job, trials); err != nil {
			t.Fatalf("CreateJob: %v", err)
		}
		rec1.Poke()

		var pids []int
		var attDirs []string
		waitCondition(t, 8*time.Second, "both shims started with PID", func() bool {
			atts, err := st.ListActiveAttemptsByJob(ctx, jobID)
			if err != nil || len(atts) != 2 {
				return false
			}
			pids = nil
			attDirs = nil
			for _, a := range atts {
				if a.ShimPID <= 0 || a.ArtifactDir == "" {
					return false
				}
				pids = append(pids, a.ShimPID)
				attDirs = append(attDirs, a.ArtifactDir)
			}
			return true
		})

		// Shut down Reconciler #1 completely!
		rec1.Stop()

		// Wait until BOTH real prism-shim processes finish on their own while prismd is DOWN.
		waitCondition(t, 10*time.Second, "shims write terminal state.1.json while prismd is down", func() bool {
			for i, dir := range attDirs {
				if isPIDAlive(pids[i]) {
					return false
				}
				stFile, err := shim.ReadStateFile(shim.SliceStatePath(dir, 1))
				if err != nil || stFile.State != domain.AttemptStateCompleted {
					return false
				}
			}
			return true
		})

		// Now bring up Reconciler #2 and verify it adopts both terminal state.1.json files cleanly.
		bus2 := &captureBus{}
		rec2 := New(Config{
			Store:              st,
			Artifacts:          art,
			Bus:                bus2,
			DataDir:            dataDir,
			DefaultMode:        shim.ExecModeTestShim,
			DefaultExecutor:    shimExec,
			ActivePollInterval: 40 * time.Millisecond,
			IdlePollInterval:   200 * time.Millisecond,
		})
		rec2.RegisterExecutor(shim.ExecModeTestShim, shimExec)
		rec2.Start(ctx)
		defer rec2.Stop()

		waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if !rec2.WaitJobTerminal(waitCtx, jobID) {
			t.Fatalf("Reconciler #2 timed out adopting offline-completed job")
		}

		finalJob, err := st.GetJob(ctx, jobID)
		if err != nil || finalJob == nil {
			t.Fatalf("GetJob: %v", err)
		}
		if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 2 {
			t.Fatalf("unexpected adopted job: status=%s passed=%d", finalJob.Status, finalJob.PassedTrials)
		}
		finalTrials, _ := st.ListTrialsByJob(ctx, jobID)
		for _, tr := range finalTrials {
			if tr.AttemptNo != 1 || tr.Turns != 4 || tr.Reward == nil || tr.Reward.Score != 0.95 {
				t.Fatalf("unexpected adopted trial %s: attempt_no=%d turns=%d reward=%+v", tr.ID, tr.AttemptNo, tr.Turns, tr.Reward)
			}
		}
	})

	t.Run("sigkill_shim_reaped_as_shim_crash", func(t *testing.T) {
		ctx := context.Background()
		dataDir, st, art := openTestEnv(t)

		shimExec := shim.NewShimExecutor(shim.ShimExecutorConfig{
			DataDir:           dataDir,
			ShimBin:           shimBin,
			DisableDockerReap: true,
		})

		rec := New(Config{
			Store:              st,
			Artifacts:          art,
			DataDir:            dataDir,
			DefaultMode:        shim.ExecModeTestShim,
			DefaultExecutor:    shimExec,
			ActivePollInterval: 40 * time.Millisecond,
			IdlePollInterval:   200 * time.Millisecond,
		})
		rec.RegisterExecutor(shim.ExecModeTestShim, shimExec)
		rec.Start(ctx)
		defer rec.Stop()

		jobID := "job_sigkill"
		job := &domain.Job{
			ID:           jobID,
			Name:         "SIGKILL Crash Recovery",
			Mode:         shim.ExecModeTestShim,
			DesiredState: domain.JobDesiredActive,
			Concurrency:  1,
			Extra: map[string]any{
				"num_events":          1,
				"event_interval_ms":   20,
				"block_until_control": true,
			},
		}
		trials := []domain.Trial{
			{ID: "tr_kill_1", JobID: jobID, GroupKey: "g1", Axes: map[string]string{"model": "m1"}},
		}
		if err := st.CreateJob(ctx, job, trials); err != nil {
			t.Fatalf("CreateJob: %v", err)
		}
		rec.Poke()

		var pid int
		waitCondition(t, 8*time.Second, "shim running with PID", func() bool {
			atts, err := st.ListActiveAttemptsByJob(ctx, jobID)
			if err != nil || len(atts) != 1 {
				return false
			}
			if atts[0].State == domain.AttemptStateRunning && atts[0].ShimPID > 0 {
				pid = atts[0].ShimPID
				return true
			}
			return false
		})

		// Hard SIGKILL the detached prism-shim process.
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatalf("SIGKILL pid %d: %v", pid, err)
		}

		waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if !rec.WaitJobTerminal(waitCtx, jobID) {
			t.Fatalf("timed out waiting for crashed shim recovery")
		}

		tr, err := st.GetTrial(ctx, "tr_kill_1")
		if err != nil || tr == nil {
			t.Fatalf("GetTrial: %v", err)
		}
		if tr.Status != domain.StatusFailed {
			t.Fatalf("expected failed status after SIGKILL, got %s", tr.Status)
		}
		if tr.Runtime == nil || tr.Runtime.TerminationReason != domain.TerminationShimCrash {
			t.Fatalf("expected termination_reason=%s, got %+v", domain.TerminationShimCrash, tr.Runtime)
		}
		att, _ := st.GetAttempt(ctx, tr.ActiveAttemptID)
		for _, sl := range att.Slices {
			if sl.EndedAt == nil {
				t.Fatalf("expected all slices closed after shim_crash reap, got open slice %+v", sl)
			}
		}
	})
}

// TestReconcilerTimeSliceRoundRobin verifies fair round-robin rotation across slices
// ordered purely by lastSliceEndedAt ASC NULLS FIRST (zero in-memory queues).
func TestReconcilerTimeSliceRoundRobin(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(rCtx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			// Run 2 slices per attempt: slice 1 waits for time_slice pause; slice 2 completes cleanly.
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

	// Wait for all 3 trials to be running simultaneously.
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

	// Pause the job: cap is 300MB, each trial needs 200MB -> exactly 1 pauses (200MB), 2 fail-closed OOM!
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

	// Resume job -> the 1 hot-frozen trial unfreezes in place and completes!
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
			// tr_ar_recover fails attempt 1, succeeds attempt 2.
			// tr_ar_always_fail always fails -> stops after max_error_retries=2 (3 total attempts).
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

// TestReconcilerPreResolvesSpecAssets verifies AttemptSpec.Assets contains all referenced
// axes, mounted assets, and model strategy slots so prism-shim never touches SQLite.
func TestReconcilerPreResolvesSpecAssets(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	seedAssets := []domain.Asset{
		{Kind: domain.AssetKindModel, ID: "primary-m", Name: "Primary"},
		{Kind: domain.AssetKindModel, ID: "fast-m", Name: "Fast"},
		{Kind: domain.AssetKindModel, ID: "reviewer-m", Name: "NetDock Reviewer"},
		{Kind: domain.AssetKindModel, ID: "strat-m", Name: "Strategy", Spec: map[string]any{"slots": map[string]any{"primary": "primary-m", "fast": "fast-m"}}},
		{Kind: domain.AssetKindHarness, ID: "h1", Name: "H1"},
		{Kind: domain.AssetKindPrompt, ID: "p1", Name: "P1"},
		{Kind: domain.AssetKindContext, ID: "s1", Name: "Skill 1"},
		{Kind: domain.AssetKindToolset, ID: "t1", Name: "Tool 1"},
		{Kind: domain.AssetKindMCP, ID: "mcp1", Name: "MCP 1"},
		{Kind: domain.AssetKindNetProfile, ID: "filtered-review", Name: "Filtered Review", Spec: map[string]any{
			"mode":         "filtered_egress",
			"reviewer_llm": map[string]any{"model_asset_id": "reviewer-m"},
		}},
		{Kind: domain.AssetKindBenchmark, ID: "bench1", Name: "Bench 1"},
	}
	for i := range seedAssets {
		if err := st.UpsertAsset(ctx, &seedAssets[i]); err != nil {
			t.Fatalf("UpsertAsset %s: %v", seedAssets[i].ID, err)
		}
	}

	var capturedSpec shim.AttemptSpec
	var specMu sync.Mutex
	var rec *Reconciler
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(rCtx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			specMu.Lock()
			capturedSpec = spec
			specMu.Unlock()
			spec.Extra = map[string]any{"num_events": 1, "event_interval_ms": 5}
			return shim.RunSimulatedAttempt(rCtx, spec, ctrl, events, updateStatus)
		},
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})

	rec = New(Config{
		Store:           st,
		Artifacts:       art,
		DataDir:         dataDir,
		DefaultMode:     shim.ExecModeDryRun,
		DefaultExecutor: exec,
	})
	rec.Start(ctx)
	defer rec.Stop()

	jobID := "job_assets"
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           jobID,
		Name:         "Assets Resolution",
		Mode:         shim.ExecModeDryRun,
		DesiredState: domain.JobDesiredActive,
		Concurrency:  1,
	}, []domain.Trial{{
		ID:       "tr_a1",
		JobID:    jobID,
		GroupKey: "g1",
		Axes: map[string]string{
			domain.AssetKindModel:      "strat-m",
			domain.AssetKindHarness:    "h1",
			domain.AssetKindNetProfile: "filtered-review",
			domain.AssetKindBenchmark:  "bench1",
		},
		Mounted: map[string][]string{
			"prompt":      {"p1"},
			"skills":      {"s1"},
			"tools":       {"t1"},
			"mcp_servers": {"mcp1"},
		},
	}}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("timed out")
	}

	specMu.Lock()
	sp := capturedSpec
	specMu.Unlock()

	expected := [][2]string{
		{domain.AssetKindModel, "strat-m"},
		{domain.AssetKindModel, "primary-m"},
		{domain.AssetKindModel, "fast-m"},
		{domain.AssetKindModel, "reviewer-m"},
		{domain.AssetKindHarness, "h1"},
		{domain.AssetKindPrompt, "p1"},
		{domain.AssetKindContext, "s1"},
		{domain.AssetKindToolset, "t1"},
		{domain.AssetKindMCP, "mcp1"},
		{domain.AssetKindNetProfile, "filtered-review"},
		{domain.AssetKindBenchmark, "bench1"},
	}
	for _, pair := range expected {
		if sp.LookupAsset(pair[0], pair[1]) == nil {
			t.Fatalf("expected pre-resolved asset %s/%s in AttemptSpec.Assets, missing", pair[0], pair[1])
		}
	}
}

// TestReconcilerHotFreezeResumePauseRaceDoesNotDeadlock verifies that if a hot-frozen
// attempt is resumed and immediately re-paused before the shim transitions back to running,
// the reconciler reads authoritative AttemptStatus.DesiredMode and re-issues ModePause
// cleanly so the attempt never deadlocks and can resume later.
func TestReconcilerHotFreezeResumePauseRaceDoesNotDeadlock(t *testing.T) {
	ctx := context.Background()
	dataDir, st, art := openTestEnv(t)

	// Gate unfreeze so the shim stays Paused/hot_freeze while resume->pause happens!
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
			// Wait for initial pause -> hot-freeze.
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
			// Wait for first ModeRun (resume), signal test, then block on allowUnfreeze so pause beats unfreeze.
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
			// After allowUnfreeze, wait until desired mode is ModeRun again, then complete cleanly!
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

	// 1. Pause -> enters hot_freeze.
	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredPaused)
	rec.Poke()
	waitCondition(t, 4*time.Second, "trial hot-frozen", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		return len(atts) == 1 && atts[0].State == domain.AttemptStatePaused && atts[0].SwapMode == shim.SwapModeHotFreeze
	})

	// 2. Resume -> reconciler pushes ModeRun (shim reports DesiredMode=run); wait until ModeRun arrives, then IMMEDIATELY re-pause!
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

	// 3. Unblock shim while still paused, then resume again -> must NOT deadlock!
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

	// Concurrent chaos goroutines mutating desired state, concurrency, trial pause/resume/cancel/retry.
	var chaosWG sync.WaitGroup
	chaosWG.Add(4)

	// Worker 1: dynamic concurrency scaling up/down/unlimited.
	go func() {
		defer chaosWG.Done()
		for _, c := range []int{2, 6, 0, 3, 8} {
			_, _ = st.SetJobConcurrency(ctx, jobID, c)
			rec.Poke()
			time.Sleep(25 * time.Millisecond)
		}
	}()

	// Worker 2: job pause/resume cycles.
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

	// Worker 3: per-trial pause/resume & selective cancel.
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

	// Worker 4: retry cancelled/completed trials mid-flight.
	go func() {
		defer chaosWG.Done()
		for round := 0; round < 6; round++ {
			time.Sleep(40 * time.Millisecond)
			_, _ = st.CreateRetryAttempt(ctx, "tr_chaos_19", domain.AttemptTriggerManualRetry)
			rec.Poke()
		}
	}()

	chaosWG.Wait()

	// Ensure job is active and unlimited concurrency for fast drain.
	_, _ = st.SetJobDesiredState(ctx, jobID, domain.JobDesiredActive)
	_, _ = st.SetJobConcurrency(ctx, jobID, 0)
	rec.Poke()

	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("chaos job failed to reach terminal state")
	}

	// Verify exact slice accounting: every attempt across all 20 trials is terminal with 0 open slices.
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

	// Also verify ReapJobNow on a second live job cleans up cleanly.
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
