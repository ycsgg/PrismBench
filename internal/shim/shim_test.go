package shim_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/shim"
)

var (
	buildShimOnce sync.Once
	builtShimBin  string
	builtShimErr  error
)

func compileRealPrismShim(t *testing.T) string {
	t.Helper()
	buildShimOnce.Do(func() {
		tmpDir, err := os.MkdirTemp("", "prism-shim-test-bin-*")
		if err != nil {
			builtShimErr = err
			return
		}
		binPath := filepath.Join(tmpDir, "prism-shim")
		cmd := exec.Command("go", "build", "-o", binPath, "../../cmd/prism-shim")
		out, err := cmd.CombinedOutput()
		if err != nil {
			builtShimErr = errors.New(string(out) + ": " + err.Error())
			return
		}
		builtShimBin = binPath
	})
	if builtShimErr != nil {
		t.Fatalf("build real cmd/prism-shim binary: %v", builtShimErr)
	}
	return builtShimBin
}

func TestSocketPathLengthAndIsolation(t *testing.T) {
	deepDir := filepath.Join(t.TempDir(), "very", "deeply", "nested", "workspace", "directory", "structure", "for", "macos", "uds", "limit", "check")
	p1 := shim.SocketPath(deepDir, "att_1234abcd")
	if len(p1) >= 50 {
		t.Fatalf("SocketPath length = %d (%q), must be strictly < 50 bytes", len(p1), p1)
	}
	if !strings.HasPrefix(p1, "/tmp/ps-") || !strings.HasSuffix(p1, ".sock") {
		t.Fatalf("unexpected SocketPath format: %q", p1)
	}

	// Long attempt IDs must still stay strictly < 50 bytes.
	pLong := shim.SocketPath(deepDir, "att_extremely_long_attempt_identifier_from_custom_importer_1234567890")
	if len(pLong) >= 50 {
		t.Fatalf("long AttemptID SocketPath length = %d (%q), must be strictly < 50 bytes", len(pLong), pLong)
	}

	// Distinct dataDirs yield distinct socket dirs so parallel tests never collide.
	p2 := shim.SocketPath(t.TempDir(), "att_1234abcd")
	if filepath.Dir(p1) == filepath.Dir(p2) {
		t.Fatalf("expected distinct socket dirs for distinct dataDirs: %q vs %q", p1, p2)
	}
}

func TestResolveShimBinaryPrecedence(t *testing.T) {
	bin := compileRealPrismShim(t)

	got, err := shim.ResolveShimBinary(bin)
	if err != nil || got != bin {
		t.Fatalf("explicit ResolveShimBinary = (%q, %v), want %q", got, err, bin)
	}

	t.Setenv("PRISM_SHIM_BIN", bin)
	gotEnv, err := shim.ResolveShimBinary("")
	if err != nil || gotEnv != bin {
		t.Fatalf("env ResolveShimBinary = (%q, %v), want %q", gotEnv, err, bin)
	}

	_, errMissing := shim.ResolveShimBinary(filepath.Join(t.TempDir(), "does-not-exist"))
	if !errors.Is(errMissing, shim.ErrShimBinaryNotFound) {
		t.Fatalf("expected ErrShimBinaryNotFound, got %v", errMissing)
	}
}

func TestShimExecutor_RealBinaryRunPauseResumeAndDedupeReconstruction(t *testing.T) {
	shimBin := compileRealPrismShim(t)
	dataDir := t.TempDir()
	attemptDir := filepath.Join(dataDir, "runs", "job_real", "attempts", "att_real01")

	exec := shim.NewShimExecutor(shim.ShimExecutorConfig{
		DataDir:           dataDir,
		ShimBin:           shimBin,
		DisableDockerReap: true,
		StartupGrace:      shim.DefaultStartupGrace,
	})

	ctx := context.Background()

	// --- Slice 1: launch real prism-shim, emit 2 events with dedupe refs, pause (cold_swap) ---
	spec1 := shim.AttemptSpec{
		AttemptID:  "att_real01",
		TrialID:    "tr_real01",
		JobID:      "job_real",
		SliceNo:    1,
		AttemptDir: attemptDir,
		Mode:       shim.ExecModeTestShim,
		Extra: map[string]any{
			"num_events":          2,
			"event_interval_ms":   15,
			"block_until_control": true,
			"swap_mode":           shim.SwapModeColdSwap,
			"emit_dedupe_refs":    true,
		},
	}

	h1, err := exec.Start(ctx, spec1)
	if err != nil {
		t.Fatalf("Start slice 1: %v", err)
	}
	if len(h1.SockPath) >= 50 {
		t.Fatalf("handle SockPath too long (%dB): %q", len(h1.SockPath), h1.SockPath)
	}
	if h1.PID <= 0 {
		t.Fatalf("expected positive child PID, got %d", h1.PID)
	}

	// Wait until shim is running and has emitted its 2 LLM + 2 tool events (4 total).
	waitForStatus(t, exec, h1, shim.DefaultStartupGrace, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStateRunning && st.LastEventSeq >= 4
	})

	// Push non-blocking POST /control {mode: pause}.
	tStart := time.Now()
	if err := exec.Control(ctx, h1, shim.ControlCmd{
		Mode:        shim.ModePause,
		PauseReason: shim.PauseReasonTimeSlice,
	}); err != nil {
		t.Fatalf("Control pause: %v", err)
	}
	if elapsed := time.Since(tStart); elapsed > 200*time.Millisecond {
		t.Fatalf("POST /control should be fast & non-blocking, took %v", elapsed)
	}

	// Wait for slice 1 to cleanly exit in cold_swap paused state (read from state.1.json after exit!).
	st1 := waitForStatus(t, exec, h1, 5*time.Second, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeColdSwap
	})
	if st1.PausedReason != shim.PauseReasonTimeSlice || st1.SliceNo != 1 || len(st1.Slices) != 1 || st1.DesiredMode != shim.ModePause {
		t.Fatalf("unexpected slice 1 paused status: %+v", st1)
	}
	if _, err := os.Stat(shim.SliceStatePath(attemptDir, 1)); err != nil {
		t.Fatalf("expected per-slice state.1.json on disk: %v", err)
	}
	// Verify clean exit removed UDS socket.
	waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(h1.SockPath)
		return os.IsNotExist(err)
	}, "slice 1 UDS socket cleanup")

	// --- Slice Fencing Check: querying with SliceNo=2 MUST NOT read SliceNo=1 state.1.json! ---
	staleHandle := h1
	staleHandle.SliceNo = 2
	staleHandle.PID = 0
	staleHandle.StartingSince = time.Now().Add(-30 * time.Second) // outside boot grace
	if _, err := exec.Status(ctx, staleHandle); !errors.Is(err, shim.ErrShimDead) {
		t.Fatalf("expected ErrShimDead when state.2.json does not exist yet (only state.1.json exists), got %v", err)
	}

	// --- Boot Grace Window Check: PID==0 && within StartupGrace MUST return state=starting! ---
	bootHandle := h1
	bootHandle.SliceNo = 2
	bootHandle.PID = 0
	bootHandle.StartingSince = time.Now()
	bootSt, err := exec.Status(ctx, bootHandle)
	if err != nil || bootSt.State != domain.AttemptStateStarting {
		t.Fatalf("expected state=starting inside boot grace window, got (%+v, %v)", bootSt, err)
	}

	// --- Slice 2: cold resume real prism-shim -> emit 2 more dedupe-ref LLM events -> complete ---
	spec2 := spec1
	spec2.SliceNo = 2
	spec2.Resume = true
	spec2.ResumeCount = 1
	spec2.PriorLastSeq = st1.LastEventSeq
	spec2.PriorSlices = st1.Slices
	spec2.Extra = map[string]any{
		"num_events":        2,
		"event_interval_ms": 15,
		"grade_ms":          20,
		"emit_dedupe_refs":  true,
		"passed":            true,
		"score":             1.0,
	}

	h2, err := exec.Start(ctx, spec2)
	if err != nil {
		t.Fatalf("Start slice 2: %v", err)
	}
	st2 := waitForStatus(t, exec, h2, 5*time.Second, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStateCompleted
	})
	// Wait for slice 2 prism-shim to cleanly close UDS & exit before TempDir cleanup.
	waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(h2.SockPath)
		return os.IsNotExist(err)
	}, "slice 2 UDS socket cleanup")
	if st2.SliceNo != 2 || st2.LastEventSeq != 8 || st2.Turns != 4 || len(st2.Slices) != 2 || st2.DesiredMode != shim.ModeRun {
		t.Fatalf("unexpected slice 2 completed status: %+v", st2)
	}
	if _, err := os.Stat(shim.SliceStatePath(attemptDir, 2)); err != nil {
		t.Fatalf("expected per-slice state.2.json on disk: %v", err)
	}
	if st2.Reward == nil || !st2.Reward.Passed || st2.Reward.Score != 1.0 {
		t.Fatalf("unexpected reward: %+v", st2.Reward)
	}

	// Verify monotonic events.jsonl + full cross-slice gateway.ReconstructTraceRequests!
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
		if ev.AttemptID != "att_real01" {
			t.Fatalf("events[%d].AttemptID = %q", i, ev.AttemptID)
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
		t.Fatalf("ReconstructTraceRequests across real prism-shim slices failed: %v", err)
	}
	if len(reconstructed) != 4 {
		t.Fatalf("expected 4 reconstructed LLM turns, got %d", len(reconstructed))
	}
	msgsLast, _ := reconstructed[3].Request["messages"].([]any)
	if len(msgsLast) != 2 {
		t.Fatalf("expected 2 messages on slice 2 turn 2 after reconstruction, got %v", msgsLast)
	}
}

func TestShimExecutor_RealBinaryCancelDuringGradingAndHotFreeze(t *testing.T) {
	shimBin := compileRealPrismShim(t)
	dataDir := t.TempDir()
	exec := shim.NewShimExecutor(shim.ShimExecutorConfig{
		DataDir:           dataDir,
		ShimBin:           shimBin,
		DisableDockerReap: true,
	})
	ctx := context.Background()

	t.Run("cancel_during_grading", func(t *testing.T) {
		attemptDir := filepath.Join(dataDir, "runs", "job_cg", "attempts", "att_cg01")
		h, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_cg01",
			TrialID:    "tr_cg01",
			JobID:      "job_cg",
			SliceNo:    1,
			AttemptDir: attemptDir,
			Mode:       shim.ExecModeTestShim,
			Extra: map[string]any{
				"num_events":        1,
				"event_interval_ms": 5,
				"grade_ms":          5000, // stay in grading until cancelled!
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForStatus(t, exec, h, 3*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateGrading
		})
		if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeCancel}); err != nil {
			t.Fatalf("Control cancel during grading: %v", err)
		}
		st := waitForStatus(t, exec, h, 3*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCancelled
		})
		if st.TerminationReason != domain.TerminationCancelled {
			t.Fatalf("expected TerminationCancelled, got %+v", st)
		}
		waitUntil(t, 2*time.Second, func() bool {
			_, err := os.Stat(h.SockPath)
			return os.IsNotExist(err)
		}, "cancel_during_grading UDS cleanup")
	})

	t.Run("hot_freeze_and_unfreeze", func(t *testing.T) {
		attemptDir := filepath.Join(dataDir, "runs", "job_hf", "attempts", "att_hf01")
		h, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_hf01",
			TrialID:    "tr_hf01",
			JobID:      "job_hf",
			SliceNo:    1,
			AttemptDir: attemptDir,
			Mode:       shim.ExecModeTestShim,
			Extra: map[string]any{
				"num_events":          1,
				"event_interval_ms":   5,
				"block_until_control": true,
				"swap_mode":           shim.SwapModeHotFreeze,
				"frozen_memory_mb":    210,
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForStatus(t, exec, h, 3*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning && st.LastEventSeq >= 1
		})
		if err := exec.Control(ctx, h, shim.ControlCmd{
			Mode:              shim.ModePause,
			PauseReason:       shim.PauseReasonUserTrial,
			MaxFreezeBudgetMB: 512,
		}); err != nil {
			t.Fatalf("Control pause hot-freeze: %v", err)
		}
		stPaused := waitForStatus(t, exec, h, 3*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeHotFreeze
		})
		if stPaused.FrozenMemoryMB != 210 || stPaused.DesiredMode != shim.ModePause {
			t.Fatalf("expected FrozenMemoryMB=210 and DesiredMode=pause, got %+v", stPaused)
		}

		// Unfreeze -> completes cleanly on the SAME shim PID & SliceNo!
		if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeRun}); err != nil {
			t.Fatalf("Control run unfreeze: %v", err)
		}
		stDone := waitForStatus(t, exec, h, 3*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCompleted
		})
		if stDone.PID != h.PID || len(stDone.Slices) != 2 || stDone.DesiredMode != shim.ModeRun {
			t.Fatalf("expected same PID, 2 slices, and DesiredMode=run after hot-unfreeze, got %+v", stDone)
		}
		waitUntil(t, 2*time.Second, func() bool {
			_, err := os.Stat(h.SockPath)
			return os.IsNotExist(err)
		}, "hot_freeze UDS cleanup")
	})
}

type mockReapDockerExec struct {
	mu    sync.Mutex
	calls [][]string
}

func (m *mockReapDockerExec) Run(_ context.Context, args ...string) (string, string, int, error) {
	m.mu.Lock()
	cp := append([]string(nil), args...)
	m.calls = append(m.calls, cp)
	m.mu.Unlock()
	if len(args) > 0 && args[0] == "ps" {
		return "cid_orphan_1\n", "", 0, nil
	}
	if len(args) >= 2 && args[0] == "network" && args[1] == "ls" {
		return "net_orphan_1\n", "", 0, nil
	}
	return "", "", 0, nil
}

func TestShimExecutor_SIGKILLMidRunReturnsErrShimDeadAndReaps(t *testing.T) {
	shimBin := compileRealPrismShim(t)
	dataDir := t.TempDir()
	attemptDir := filepath.Join(dataDir, "runs", "job_kill", "attempts", "att_kill01")

	mockDocker := &mockReapDockerExec{}
	exec := shim.NewShimExecutor(shim.ShimExecutorConfig{
		DataDir:      dataDir,
		ShimBin:      shimBin,
		Docker:       docker.NewClientWithExecutor(mockDocker),
		StartupGrace: 5 * time.Second,
	})
	ctx := context.Background()

	h, err := exec.Start(ctx, shim.AttemptSpec{
		AttemptID:  "att_kill01",
		TrialID:    "tr_kill01",
		JobID:      "job_kill",
		SliceNo:    1,
		AttemptDir: attemptDir,
		Mode:       shim.ExecModeTestShim,
		Extra: map[string]any{
			"num_events":          1,
			"event_interval_ms":   5,
			"block_until_control": true,
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForStatus(t, exec, h, 3*time.Second, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStateRunning
	})

	// Simulate abrupt host/OOM SIGKILL of prism-shim mid-run!
	if err := syscall.Kill(h.PID, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL shim pid %d: %v", h.PID, err)
	}

	// Status() must detect ESRCH immediately (even within StartupGrace!) and return ErrShimDead.
	waitUntil(t, 3*time.Second, func() bool {
		_, stErr := exec.Status(ctx, h)
		return errors.Is(stErr, shim.ErrShimDead)
	}, "Status() returning ErrShimDead after SIGKILL")

	// Reap() must clean up leftover UDS socket AND reap Docker containers/networks by prismbench.attempt label!
	if err := exec.Reap(ctx, h); err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if _, err := os.Stat(h.SockPath); !os.IsNotExist(err) {
		t.Fatalf("expected Reap() to remove leftover UDS socket %q", h.SockPath)
	}

	mockDocker.mu.Lock()
	defer mockDocker.mu.Unlock()
	sawAttemptFilter := false
	for _, c := range mockDocker.calls {
		if strings.Contains(strings.Join(c, " "), "label=prismbench.attempt=att_kill01") {
			sawAttemptFilter = true
		}
	}
	if !sawAttemptFilter {
		t.Fatalf("expected Reap() to filter Docker resources by prismbench.attempt=att_kill01, calls=%v", mockDocker.calls)
	}
}

func TestShimExecutor_ControlStartupGraceVsDeadPID(t *testing.T) {
	dataDir := t.TempDir()
	attemptDir := filepath.Join(dataDir, "runs", "job_grace", "attempts", "att_grace01")
	if err := os.MkdirAll(attemptDir, 0o755); err != nil {
		t.Fatal(err)
	}

	shimExec := shim.NewShimExecutor(shim.ShimExecutorConfig{
		DataDir:           dataDir,
		DisableDockerReap: true,
		StartupGrace:      5 * time.Second,
		ControlTimeout:    200 * time.Millisecond,
	})
	ctx := context.Background()
	unboundSock := shim.SocketPath(dataDir, "att_grace01")

	// 1. Alive PID within startup grace -> ErrShimStarting (never ErrShimDead).
	aliveHandle := shim.AttemptHandle{
		AttemptID:     "att_grace01",
		TrialID:       "tr_grace01",
		JobID:         "job_grace",
		SliceNo:       1,
		PID:           os.Getpid(),
		SockPath:      unboundSock,
		AttemptDir:    attemptDir,
		StartingSince: time.Now().UTC(),
	}
	if err := shimExec.Control(ctx, aliveHandle, shim.ControlCmd{Mode: shim.ModePause}); !errors.Is(err, shim.ErrShimStarting) {
		t.Fatalf("Control during startup grace (alive PID) = %v, want ErrShimStarting", err)
	}

	// 2. PID==0 pre-SetPID within startup grace -> ErrShimStarting.
	prePIDHandle := aliveHandle
	prePIDHandle.PID = 0
	if err := shimExec.Control(ctx, prePIDHandle, shim.ControlCmd{Mode: shim.ModeCancel}); !errors.Is(err, shim.ErrShimStarting) {
		t.Fatalf("Control during startup grace (PID==0) = %v, want ErrShimStarting", err)
	}

	// 3. Alive PID outside startup grace -> ErrShimDead.
	expiredHandle := aliveHandle
	expiredHandle.StartingSince = time.Now().UTC().Add(-10 * time.Second)
	if err := shimExec.Control(ctx, expiredHandle, shim.ControlCmd{Mode: shim.ModePause}); !errors.Is(err, shim.ErrShimDead) {
		t.Fatalf("Control after startup grace expired = %v, want ErrShimDead", err)
	}

	// 4. Dead PID (ESRCH) even inside startup grace -> ErrShimDead immediately.
	shortCmd := exec.Command("true")
	if err := shortCmd.Run(); err != nil {
		t.Fatalf("spawn short-lived process for dead PID: %v", err)
	}
	deadHandle := aliveHandle
	deadHandle.PID = shortCmd.Process.Pid
	if err := shimExec.Control(ctx, deadHandle, shim.ControlCmd{Mode: shim.ModePause}); !errors.Is(err, shim.ErrShimDead) {
		t.Fatalf("Control on dead PID inside startup grace = %v, want ErrShimDead", err)
	}

	// 5. Alive PID outside startup grace whose UDS socket exists but stalls past timeout
	// MUST return transient ErrShimUnreachable (NEVER ErrShimDead — prevents false mass-kills under swap/CPU spikes).
	slowSock := shim.SocketPath(dataDir, "att_slow01")
	if err := os.MkdirAll(filepath.Dir(slowSock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", slowSock)
	if err != nil {
		t.Fatalf("listen slow uds: %v", err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(slowSock)
	}()
	unblock := make(chan struct{})
	defer close(unblock)
	slowSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-unblock
			w.WriteHeader(http.StatusOK)
		}),
	}
	go func() { _ = slowSrv.Serve(ln) }()
	defer slowSrv.Close()

	slowExec := shim.NewShimExecutor(shim.ShimExecutorConfig{
		DataDir:           dataDir,
		DisableDockerReap: true,
		StartupGrace:      100 * time.Millisecond,
		StatusTimeout:     80 * time.Millisecond,
		ControlTimeout:    80 * time.Millisecond,
	})
	slowHandle := shim.AttemptHandle{
		AttemptID:     "att_slow01",
		TrialID:       "tr_slow01",
		JobID:         "job_grace",
		SliceNo:       1,
		PID:           os.Getpid(),
		SockPath:      slowSock,
		AttemptDir:    attemptDir,
		StartingSince: time.Now().UTC().Add(-10 * time.Second),
	}
	if _, err := slowExec.Status(ctx, slowHandle); !errors.Is(err, shim.ErrShimUnreachable) || errors.Is(err, shim.ErrShimDead) {
		t.Fatalf("Status on live stalled shim = %v, want ErrShimUnreachable (NOT ErrShimDead)", err)
	}
	if err := slowExec.Control(ctx, slowHandle, shim.ControlCmd{Mode: shim.ModePause}); !errors.Is(err, shim.ErrShimUnreachable) || errors.Is(err, shim.ErrShimDead) {
		t.Fatalf("Control on live stalled shim = %v, want ErrShimUnreachable (NOT ErrShimDead)", err)
	}
}

func TestInProcessExecutor_FullLifecycleAndCrashRecovery(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	var notifyMu sync.Mutex
	notified := 0
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		OnNotify: func(_ string) {
			notifyMu.Lock()
			notified++
			notifyMu.Unlock()
		},
	})

	t.Run("run_pause_cold_swap_and_resume", func(t *testing.T) {
		attemptDir := filepath.Join(dataDir, "att_ip_cold")
		spec1 := shim.AttemptSpec{
			AttemptID:  "att_ip_cold",
			TrialID:    "tr_ip_1",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: attemptDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":          2,
				"event_interval_ms":   5,
				"block_until_control": true,
				"swap_mode":           shim.SwapModeColdSwap,
			},
		}
		h1, err := exec.Start(ctx, spec1)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForStatus(t, exec, h1, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning && st.LastEventSeq >= 2
		})
		if err := exec.Control(ctx, h1, shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonUserJob}); err != nil {
			t.Fatalf("Control pause: %v", err)
		}
		st1 := waitForStatus(t, exec, h1, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeColdSwap
		})

		spec2 := spec1
		spec2.SliceNo = 2
		spec2.Resume = true
		spec2.PriorLastSeq = st1.LastEventSeq
		spec2.PriorSlices = st1.Slices
		spec2.Extra = map[string]any{"num_events": 2, "event_interval_ms": 5}
		h2, err := exec.Start(ctx, spec2)
		if err != nil {
			t.Fatalf("Start slice 2: %v", err)
		}
		st2 := waitForStatus(t, exec, h2, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCompleted
		})
		if st2.LastEventSeq != 4 || st2.Turns != 4 || len(st2.Slices) != 2 {
			t.Fatalf("unexpected slice 2 status: %+v", st2)
		}
	})

	t.Run("hot_freeze_oom_and_unfreeze", func(t *testing.T) {
		attemptDir := filepath.Join(dataDir, "att_ip_oom")
		h, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_ip_oom",
			TrialID:    "tr_ip_oom",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: attemptDir,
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
			t.Fatalf("Start: %v", err)
		}
		waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning
		})
		if err := exec.Control(ctx, h, shim.ControlCmd{
			Mode:              shim.ModePause,
			PauseReason:       shim.PauseReasonTimeSlice,
			MaxFreezeBudgetMB: 256, // 400 > 256 -> OOM fail!
		}); err != nil {
			t.Fatalf("Control pause: %v", err)
		}
		st := waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateFailed
		})
		if st.TerminationReason != domain.TerminationHotFreezeOOM {
			t.Fatalf("expected TerminationHotFreezeOOM, got %+v", st)
		}
	})

	t.Run("cancel_and_simulate_crash", func(t *testing.T) {
		attemptDir := filepath.Join(dataDir, "att_ip_cancel")
		h, err := exec.Start(ctx, shim.AttemptSpec{
			AttemptID:  "att_ip_cancel",
			TrialID:    "tr_ip_cancel",
			JobID:      "job_ip",
			SliceNo:    1,
			AttemptDir: attemptDir,
			Mode:       shim.ExecModeDryRun,
			Extra: map[string]any{
				"num_events":          1,
				"event_interval_ms":   5,
				"block_until_control": true,
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateRunning
		})
		_ = exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeCancel})
		st := waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
			return st.State == domain.AttemptStateCancelled
		})
		if st.TerminationReason != domain.TerminationCancelled {
			t.Fatalf("expected TerminationCancelled, got %+v", st)
		}

		// Crash simulation -> ErrShimDead + Reap.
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
		// Control on an already-evicted cleanly-exited attempt must not misclassify as ErrShimDead.
		waitUntil(t, 2*time.Second, func() bool {
			return exec.ActiveCount() == 0
		}, "eviction before idempotent Control check")
		if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeCancel}); err != nil {
			t.Fatalf("expected idempotent Control on cleanly terminated slice to return nil, got %v", err)
		}
	})

	// Verify finished/cold-paused/reaped runs are evicted from memory (no unbounded map growth).
	waitUntil(t, 2*time.Second, func() bool {
		return exec.ActiveCount() == 0
	}, "InProcessExecutor runs map eviction")

	notifyMu.Lock()
	if notified == 0 {
		t.Fatalf("expected OnNotify callbacks fired")
	}
	notifyMu.Unlock()
}

func TestSliceStatePathAndAuthoritativeDesiredMode(t *testing.T) {
	dir := t.TempDir()
	if got := shim.SliceStatePath(dir, 0); got != filepath.Join(dir, "state.1.json") {
		t.Fatalf("SliceStatePath(0) = %q, want state.1.json", got)
	}
	if got := shim.SliceStatePath(dir, 2); got != filepath.Join(dir, "state.2.json") {
		t.Fatalf("SliceStatePath(2) = %q, want state.2.json", got)
	}

	spec := shim.AttemptSpec{AttemptID: "att_dm", SliceNo: 3, AttemptDir: dir}
	spec.ResolvePaths()
	if spec.StatePath != filepath.Join(dir, "state.3.json") {
		t.Fatalf("ResolvePaths StatePath = %q, want state.3.json", spec.StatePath)
	}

	// Verify Server reflects authoritative DesiredMode on NewServer, Control, Status, and UpdateStatus.
	sockPath := shim.SocketPath(dir, "att_dm")
	spec.SockPath = sockPath
	srv, err := shim.NewServer(spec, os.Getpid())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close(true) }()

	if st := srv.Status(); st.DesiredMode != shim.ModeRun {
		t.Fatalf("initial Server.Status().DesiredMode = %q, want run", st.DesiredMode)
	}
	srv.Control().Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonUserTrial})
	if st := srv.Status(); st.DesiredMode != shim.ModePause {
		t.Fatalf("Server.Status().DesiredMode after pause = %q, want pause", st.DesiredMode)
	}
	if err := srv.UpdateStatus(func(st *shim.AttemptStatus) {
		st.State = domain.AttemptStatePaused
		st.SwapMode = shim.SwapModeHotFreeze
	}); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	persisted, err := shim.ReadStateFile(spec.StatePath)
	if err != nil {
		t.Fatalf("ReadStateFile(%q): %v", spec.StatePath, err)
	}
	if persisted.DesiredMode != shim.ModePause || persisted.SliceNo != 3 {
		t.Fatalf("persisted state.3.json = %+v, want SliceNo=3 DesiredMode=pause", persisted)
	}

	// Verify InProcessExecutor reflects authoritative DesiredMode immediately on Control/Status.
	ctx := context.Background()
	ipDir := filepath.Join(dir, "att_ip_dm")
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
		AttemptDir: ipDir,
		Mode:       shim.ExecModeDryRun,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	stRun := waitForStatus(t, exec, h, 2*time.Second, func(st shim.AttemptStatus) bool {
		return st.State == domain.AttemptStateRunning
	})
	if stRun.DesiredMode != shim.ModeRun {
		t.Fatalf("initial InProcess DesiredMode = %q, want run", stRun.DesiredMode)
	}
	if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonUserJob}); err != nil {
		t.Fatalf("Control pause: %v", err)
	}
	stAfterPause, err := exec.Status(ctx, h)
	if err != nil || stAfterPause.DesiredMode != shim.ModePause {
		t.Fatalf("Status after Control(pause) = (%+v, %v), want DesiredMode=pause", stAfterPause, err)
	}
	if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeRun}); err != nil {
		t.Fatalf("Control run: %v", err)
	}
	stAfterRun, err := exec.Status(ctx, h)
	if err != nil || stAfterRun.DesiredMode != shim.ModeRun {
		t.Fatalf("Status after Control(run) = (%+v, %v), want DesiredMode=run", stAfterRun, err)
	}
	if err := exec.Control(ctx, h, shim.ControlCmd{Mode: shim.ModeCancel}); err != nil {
		t.Fatalf("Control cancel: %v", err)
	}
	stAfterCancel, err := exec.Status(ctx, h)
	if err != nil || stAfterCancel.DesiredMode != shim.ModeCancel {
		t.Fatalf("Status after Control(cancel) = (%+v, %v), want DesiredMode=cancel", stAfterCancel, err)
	}
	close(gate)
	waitUntil(t, 2*time.Second, func() bool {
		return exec.ActiveCount() == 0
	}, "att_ip_dm cleanup")
}

func TestInProcessExecutor_PerSliceStateFilesPreventClobber(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name             string
		persistInRunFunc bool
	}{
		{name: "already_finalized_in_updateStatus", persistInRunFunc: true},
		{name: "finalized_only_on_goroutine_exit", persistInRunFunc: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attemptDir := filepath.Join(t.TempDir(), "att_clobber")
			slice1Paused := make(chan struct{})
			releaseSlice1 := make(chan struct{})

			exec1 := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
				RunFunc: func(_ context.Context, _ shim.AttemptSpec, _ shim.ControlWatcher, _ *shim.EventLogWriter, updateStatus func(fn func(*shim.AttemptStatus))) error {
					if tc.persistInRunFunc {
						updateStatus(func(st *shim.AttemptStatus) {
							st.State = domain.AttemptStatePaused
							st.SwapMode = shim.SwapModeColdSwap
							st.PausedReason = shim.PauseReasonTimeSlice
						})
					} else {
						updateStatus(func(st *shim.AttemptStatus) {
							st.State = domain.AttemptStateRunning
						})
					}
					close(slice1Paused)
					// Stay blocked inside RunFunc until Slice 2 on exec2 has completed and evicted itself!
					<-releaseSlice1
					return nil
				},
			})

			spec1 := shim.AttemptSpec{
				AttemptID:  "att_clobber",
				TrialID:    "tr_clobber",
				JobID:      "job_clobber",
				SliceNo:    1,
				AttemptDir: attemptDir,
				Mode:       shim.ExecModeDryRun,
			}
			if _, err := exec1.Start(ctx, spec1); err != nil {
				t.Fatalf("Start slice 1: %v", err)
			}
			<-slice1Paused

			// Simulate cross-restart second InProcessExecutor resuming Slice 2 and completing before Slice 1 exits.
			exec2 := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{})
			spec2 := spec1
			spec2.SliceNo = 2
			spec2.Resume = true
			spec2.Extra = map[string]any{"num_events": 1, "event_interval_ms": 1}
			h2, err := exec2.Start(ctx, spec2)
			if err != nil {
				t.Fatalf("Start slice 2: %v", err)
			}
			waitForStatus(t, exec2, h2, 2*time.Second, func(st shim.AttemptStatus) bool {
				return st.State == domain.AttemptStateCompleted
			})
			waitUntil(t, 2*time.Second, func() bool {
				return exec2.ActiveCount() == 0
			}, "exec2 runs map eviction")

			// Now let Slice 1 finish and write state.1.json independently.
			close(releaseSlice1)
			waitUntil(t, 2*time.Second, func() bool {
				return exec1.ActiveCount() == 0
			}, "exec1 runs map eviction")

			// Per-slice immutable state.1.json and state.2.json coexist with zero clobbering.
			gotSlice1, err := shim.ReadStateFile(shim.SliceStatePath(attemptDir, 1))
			if err != nil || gotSlice1.SliceNo != 1 {
				t.Fatalf("ReadStateFile(state.1.json) = (%+v, %v), want SliceNo=1", gotSlice1, err)
			}
			gotSlice2, err := shim.ReadStateFile(shim.SliceStatePath(attemptDir, 2))
			if err != nil || gotSlice2.SliceNo != 2 || gotSlice2.State != domain.AttemptStateCompleted {
				t.Fatalf("state.2.json was clobbered or missing: (%+v, %v)", gotSlice2, err)
			}
			gotStatus, err := exec2.Status(ctx, h2)
			if err != nil || gotStatus.SliceNo != 2 || gotStatus.State != domain.AttemptStateCompleted {
				t.Fatalf("exec2.Status(h2) after stale slice 1 exit = (%+v, %v), want SliceNo=2 Completed", gotStatus, err)
			}
		})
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
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for status predicate on %s (slice %d); last=(%+v, err=%v)", handle.AttemptID, handle.SliceNo, last, lastErr)
	return shim.AttemptStatus{}
}

func waitUntil(t *testing.T, timeout time.Duration, pred func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
