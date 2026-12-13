package shim_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/shim"
)

func TestInProcessExecutor_LifecycleEventsAndDedupeReconstruction(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	var notifyMu sync.Mutex
	notified := 0
	var evMu sync.Mutex
	var liveEvents []domain.TraceEvent
	var reapMu sync.Mutex
	var reapedIDs []string

	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		ReapFunc: func(_ context.Context, h shim.AttemptHandle) error {
			reapMu.Lock()
			reapedIDs = append(reapedIDs, h.AttemptID)
			reapMu.Unlock()
			return nil
		},
		OnEvent: func(ev domain.TraceEvent) {
			evMu.Lock()
			liveEvents = append(liveEvents, ev)
			evMu.Unlock()
		},
		OnNotify: func(string) {
			notifyMu.Lock()
			notified++
			notifyMu.Unlock()
		},
	})

	t.Run("cold_swap_pause_resume_and_dedupe_reconstruction", func(t *testing.T) {
		attemptDir := filepath.Join(dataDir, "att_ip_cold")
		spec1 := shim.AttemptSpec{
			AttemptID:  "att_ip_cold",
			TrialID:    "tr_ip_cold",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: attemptDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":          2,
				"event_interval_ms":   5,
				"block_until_control": true,
				"swap_mode":           shim.SwapModeColdSwap,
				"emit_dedupe_refs":    true,
			},
		}
		h1, err := exec.Start(ctx, spec1)
		if err != nil {
			t.Fatalf("Start slice 1: %v", err)
		}
		waitForStatus(t, exec, h1, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning && st.LastEventSeq >= 4
		})

		// Verify live OnEvent delivered all 4 events in-process with zero disk polling.
		evMu.Lock()
		gotLive1 := len(liveEvents)
		evMu.Unlock()
		if gotLive1 < 4 {
			t.Fatalf("expected >=4 live OnEvent callbacks for slice 1, got %d", gotLive1)
		}

		if err := exec.Control(ctx, h1, shim.ControlCmd{
			Mode:        shim.ModePause,
			PauseReason: shim.PauseReasonUserJob,
		}); err != nil {
			t.Fatalf("Control pause: %v", err)
		}
		st1 := waitForStatus(t, exec, h1, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeColdSwap
		})
		if st1.PausedReason != shim.PauseReasonUserJob || st1.SliceNo != 1 || len(st1.Slices) != 1 || st1.DesiredMode != shim.ModePause {
			t.Fatalf("unexpected slice 1 paused status: %+v", st1)
		}

		// Verify zero state.<slice>.json or spec.json files written to disk!
		entries, err := os.ReadDir(attemptDir)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", attemptDir, err)
		}
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "state.") || ent.Name() == "spec.json" {
				t.Fatalf("unexpected cross-process file %q in attemptDir", ent.Name())
			}
		}

		// Slice fencing: querying SliceNo=2 while SliceNo=1 is cached MUST return ErrShimDead.
		staleHandle := h1
		staleHandle.SliceNo = 2
		if _, err := exec.Status(ctx, staleHandle); !errors.Is(err, shim.ErrShimDead) {
			t.Fatalf("expected ErrShimDead for mismatched slice number, got %v", err)
		}

		// Idempotent Control on already-exited cold-paused slice returns nil.
		if err := exec.Control(ctx, h1, shim.ControlCmd{Mode: shim.ModePause}); err != nil {
			t.Fatalf("expected nil Control on finished slice, got %v", err)
		}

		// Forget evicts finished slice from memory.
		exec.Forget(h1)
		if exec.ActiveCount() != 0 {
			t.Fatalf("expected ActiveCount=0 after Forget, got %d", exec.ActiveCount())
		}

		// Slice 2 cold resume -> completes cleanly.
		spec2 := spec1
		spec2.SliceNo = 2
		spec2.Resume = true
		spec2.ResumeCount = 1
		spec2.PriorLastSeq = st1.LastEventSeq
		spec2.PriorSlices = st1.Slices
		spec2.Extra = map[string]any{
			"num_events":        2,
			"event_interval_ms": 5,
			"grade_ms":          10,
			"emit_dedupe_refs":  true,
			"passed":            true,
			"score":             1.0,
		}
		h2, err := exec.Start(ctx, spec2)
		if err != nil {
			t.Fatalf("Start slice 2: %v", err)
		}
		st2 := waitForStatus(t, exec, h2, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCompleted
		})
		if st2.SliceNo != 2 || st2.LastEventSeq != 8 || st2.Turns != 4 || len(st2.Slices) != 2 || st2.DesiredMode != shim.ModeRun {
			t.Fatalf("unexpected slice 2 completed status: %+v", st2)
		}
		if st2.Reward == nil || !st2.Reward.Passed || st2.Reward.Score != 1.0 {
			t.Fatalf("unexpected reward: %+v", st2.Reward)
		}
		exec.Forget(h2)
		if exec.ActiveCount() != 0 {
			t.Fatalf("expected ActiveCount=0 after slice 2 Forget, got %d", exec.ActiveCount())
		}

		// Verify monotonic events.jsonl and full cross-slice gateway dedupe reconstruction.
		events, err := shim.ReadEventsFile(filepath.Join(attemptDir, "events.jsonl"))
		if err != nil {
			t.Fatalf("ReadEventsFile: %v", err)
		}
		if len(events) != 8 {
			t.Fatalf("expected 8 flat events in events.jsonl, got %d", len(events))
		}
		var llmRecords []gateway.TraceRecord
		for i, ev := range events {
			if ev.Seq != int64(i+1) {
				t.Fatalf("events[%d].Seq = %d, want %d", i, ev.Seq, i+1)
			}
			if i > 0 && ev.TS.Before(events[i-1].TS) {
				t.Fatalf("non-monotonic commit TS at seq %d", ev.Seq)
			}
			if ev.Stream == domain.StreamLLM {
				raw, _ := json.Marshal(ev)
				var rec gateway.TraceRecord
				_ = json.Unmarshal(raw, &rec)
				llmRecords = append(llmRecords, rec)
			}
		}
		reconstructed, err := gateway.ReconstructTraceRequests(llmRecords)
		if err != nil {
			t.Fatalf("ReconstructTraceRequests failed: %v", err)
		}
		if len(reconstructed) != 4 {
			t.Fatalf("expected 4 reconstructed LLM turns, got %d", len(reconstructed))
		}
		msgsLast, _ := reconstructed[3].Request["messages"].([]any)
		if len(msgsLast) != 2 {
			t.Fatalf("expected 2 messages on slice 2 turn 2 after reconstruction, got %v", msgsLast)
		}
	})

	t.Run("hot_freeze_unfreeze_and_oom", func(t *testing.T) {
		// 1. Hot-freeze within budget -> unfreeze -> complete.
		hfDir := filepath.Join(dataDir, "att_ip_hf")
		hHF, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_ip_hf",
			TrialID:    "tr_ip_hf",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: hfDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":          1,
				"event_interval_ms":   5,
				"block_until_control": true,
				"swap_mode":           shim.SwapModeHotFreeze,
				"frozen_memory_mb":    128,
			},
		})
		if err != nil {
			t.Fatalf("Start hot_freeze: %v", err)
		}
		waitForStatus(t, exec, hHF, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning
		})
		if err := exec.Control(ctx, hHF, shim.ControlCmd{
			Mode:              shim.ModePause,
			PauseReason:       shim.PauseReasonUserTrial,
			MaxFreezeBudgetMB: 256,
		}); err != nil {
			t.Fatalf("Control hot_freeze: %v", err)
		}
		stPaused := waitForStatus(t, exec, hHF, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeHotFreeze
		})
		if stPaused.FrozenMemoryMB != 128 {
			t.Fatalf("expected FrozenMemoryMB=128, got %d", stPaused.FrozenMemoryMB)
		}
		if err := exec.Control(ctx, hHF, shim.ControlCmd{Mode: shim.ModeRun}); err != nil {
			t.Fatalf("Control unfreeze: %v", err)
		}
		stDone := waitForStatus(t, exec, hHF, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCompleted
		})
		if len(stDone.Slices) != 2 {
			t.Fatalf("expected 2 slices after hot-freeze unfreeze, got %d", len(stDone.Slices))
		}
		exec.Forget(hHF)

		// 2. Hot-freeze exceeding MaxFreezeBudgetMB -> fail-closed OOM.
		oomDir := filepath.Join(dataDir, "att_ip_oom")
		hOOM, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_ip_oom",
			TrialID:    "tr_ip_oom",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: oomDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":          1,
				"event_interval_ms":   5,
				"block_until_control": true,
				"swap_mode":           shim.SwapModeHotFreeze,
				"frozen_memory_mb":    400,
			},
		})
		if err != nil {
			t.Fatalf("Start oom: %v", err)
		}
		waitForStatus(t, exec, hOOM, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning
		})
		if err := exec.Control(ctx, hOOM, shim.ControlCmd{
			Mode:              shim.ModePause,
			PauseReason:       shim.PauseReasonTimeSlice,
			MaxFreezeBudgetMB: 256,
		}); err != nil {
			t.Fatalf("Control pause oom: %v", err)
		}
		stOOM := waitForStatus(t, exec, hOOM, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateFailed
		})
		if stOOM.TerminationReason != domain.TerminationHotFreezeOOM {
			t.Fatalf("expected TerminationHotFreezeOOM, got %+v", stOOM)
		}
		exec.Forget(hOOM)
	})

	t.Run("cancel_during_grading_and_simulate_crash_reap", func(t *testing.T) {
		// Cancel during grading phase.
		gradeDir := filepath.Join(dataDir, "att_ip_grade")
		hg, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_ip_grade",
			TrialID:    "tr_ip_grade",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: gradeDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":        1,
				"event_interval_ms": 5,
				"grade_ms":          5000,
			},
		})
		if err != nil {
			t.Fatalf("Start grading: %v", err)
		}
		waitForStatus(t, exec, hg, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateGrading
		})
		if err := exec.Control(ctx, hg, shim.ControlCmd{Mode: shim.ModeCancel}); err != nil {
			t.Fatalf("Control cancel during grading: %v", err)
		}
		stg := waitForStatus(t, exec, hg, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCancelled
		})
		if stg.TerminationReason != domain.TerminationCancelled {
			t.Fatalf("expected TerminationCancelled, got %+v", stg)
		}
		exec.Forget(hg)

		// Crash simulation -> ErrShimDead + Reap invokes ReapFunc.
		crashDir := filepath.Join(dataDir, "att_ip_crash")
		hc, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_ip_crash",
			TrialID:    "tr_ip_crash",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: crashDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":          1,
				"event_interval_ms":   5,
				"block_until_control": true,
			},
		})
		if err != nil {
			t.Fatalf("Start crash: %v", err)
		}
		waitForStatus(t, exec, hc, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning
		})
		exec.SimulateCrash(hc.AttemptID)
		if _, err := exec.Status(ctx, hc); !errors.Is(err, shim.ErrShimDead) {
			t.Fatalf("expected ErrShimDead after SimulateCrash, got %v", err)
		}
		if err := exec.Control(ctx, hc, shim.ControlCmd{Mode: shim.ModePause}); !errors.Is(err, shim.ErrShimDead) {
			t.Fatalf("expected Control on crashed attempt to return ErrShimDead, got %v", err)
		}
		if err := exec.Reap(ctx, hc); err != nil {
			t.Fatalf("Reap: %v", err)
		}
		reapMu.Lock()
		gotReaped := append([]string(nil), reapedIDs...)
		reapMu.Unlock()
		if len(gotReaped) != 1 || gotReaped[0] != "att_ip_crash" {
			t.Fatalf("expected ReapFunc invoked for att_ip_crash, got %v", gotReaped)
		}
	})

	if exec.ActiveCount() != 0 {
		t.Fatalf("expected ActiveCount=0 at end of test, got %d", exec.ActiveCount())
	}
	notifyMu.Lock()
	if notified == 0 {
		t.Fatalf("expected OnNotify callbacks fired")
	}
	notifyMu.Unlock()
}

func TestInProcessExecutor_AuthoritativeDesiredModeAndSliceSafeForget(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	gate := make(chan struct{})

	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(_ context.Context, _ shim.AttemptSpec, _ shim.ControlWatcher, _ *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateRunning
			})
			<-gate
			return nil
		},
	})

	h, err := exec.Start(ctx, shim.AttemptSpec{
		AttemptID:  "att_ip_dm",
		TrialID:    "tr_ip_dm",
		JobID:      "job_ip_dm",
		SliceNo:    1,
		AttemptDir: filepath.Join(dir, "att_ip_dm"),
		Mode:       shim.ExecModeDryRun,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	stRun := waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStateRunning
	})
	if stRun.DesiredMode != shim.ModeRun {
		t.Fatalf("initial DesiredMode = %q, want run", stRun.DesiredMode)
	}
	if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonUserJob}); err != nil {
		t.Fatalf("Control pause: %v", err)
	}
	if st, err := exec.Status(ctx, h); err != nil || st.DesiredMode != shim.ModePause {
		t.Fatalf("Status after pause = (%+v, %v), want DesiredMode=pause", st, err)
	}
	if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeRun}); err != nil {
		t.Fatalf("Control run: %v", err)
	}
	if st, err := exec.Status(ctx, h); err != nil || st.DesiredMode != shim.ModeRun {
		t.Fatalf("Status after run = (%+v, %v), want DesiredMode=run", st, err)
	}
	if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeCancel}); err != nil {
		t.Fatalf("Control cancel: %v", err)
	}
	if st, err := exec.Status(ctx, h); err != nil || st.DesiredMode != shim.ModeCancel {
		t.Fatalf("Status after cancel = (%+v, %v), want DesiredMode=cancel", st, err)
	}

	// Slice-fenced Forget with wrong SliceNo must NOT evict Slice 1.
	wrongSlice := h
	wrongSlice.SliceNo = 2
	exec.Forget(wrongSlice)
	if exec.ActiveCount() != 1 {
		t.Fatalf("Forget with mismatched SliceNo evicted active slice")
	}

	close(gate)
	waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStateCancelled
	})
	exec.Forget(h)
	if exec.ActiveCount() != 0 {
		t.Fatalf("expected ActiveCount=0 after Forget, got %d", exec.ActiveCount())
	}
}

func waitForStatus(t *testing.T, exec shim.AttemptExecutor, handle shim.AttemptHandle, timeout time.Duration, pred func(shim.AttemptStatus) bool) shim.AttemptStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last shim.AttemptStatus
	var lastErr error
	for time.Now().Before(deadline) {
		st, err := exec.Status(context.Background(), handle)
		last, lastErr = st, err
		if err == nil && pred(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for status predicate on %s (slice %d); last=(%+v, err=%v)", handle.AttemptID, handle.SliceNo, last, lastErr)
	return shim.AttemptStatus{}
}
