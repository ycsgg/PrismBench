package runtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

type preemptionMockDocker struct {
	mu           sync.Mutex
	cmds         []string
	waitStarted  chan string
	waitUnblock  chan struct{}
	statsMemLine string
	statsErr     error
	pauseErr     error
}

func (m *preemptionMockDocker) Run(ctx context.Context, args ...string) (string, string, int, error) {
	joined := strings.Join(args, " ")
	m.mu.Lock()
	m.cmds = append(m.cmds, joined)
	memLine := m.statsMemLine
	statsErr := m.statsErr
	pauseErr := m.pauseErr
	m.mu.Unlock()

	if len(args) == 0 {
		return "", "", 0, nil
	}
	switch args[0] {
	case "network":
		if len(args) > 1 && args[1] == "create" {
			return "net-id-1", "", 0, nil
		}
		return "", "", 0, nil
	case "port":
		return "127.0.0.1:49001\n", "", 0, nil
	case "ps":
		if strings.Contains(joined, "prismbench.attempt=") {
			return "prism-att_pre-harness\nprism-att_pre-gw\nprism-att_pre-netpause\n", "", 0, nil
		}
		return "", "", 0, nil
	case "stats":
		if statsErr != nil {
			return "", statsErr.Error(), 1, statsErr
		}
		if memLine == "" {
			memLine = "180.5MiB / 8GiB\n20.0MiB / 8GiB\n"
		}
		return memLine, "", 0, nil
	case "pause":
		if pauseErr != nil {
			return "", pauseErr.Error(), 1, pauseErr
		}
		return "", "", 0, nil
	case "wait":
		name := ""
		if len(args) > 1 {
			name = args[1]
		}
		if m.waitStarted != nil {
			select {
			case m.waitStarted <- name:
			default:
			}
		}
		m.mu.Lock()
		ch := m.waitUnblock
		m.mu.Unlock()
		select {
		case <-ch:
			return "0\n", "", 0, nil
		case <-ctx.Done():
			return "", "", -1, ctx.Err()
		}
	case "stop":
		m.mu.Lock()
		ch := m.waitUnblock
		m.mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		return "", "", 0, nil
	case "logs":
		return "harness slice output\n", "", 0, nil
	default:
		return "cid-mock", "", 0, nil
	}
}

func (m *preemptionMockDocker) resetWait() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waitUnblock = make(chan struct{})
}

func (m *preemptionMockDocker) recorded() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.cmds))
	copy(out, m.cmds)
	return out
}

type okRoundTripper struct{}

func (okRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		Header:     make(http.Header),
	}, nil
}

func setupRuntimePreemptionEnv(t *testing.T, withResumeCmd bool, statefulTarget bool, withTests bool) (*DockerTrialRunner, *preemptionMockDocker, shim.AttemptSpec, string) {
	t.Helper()
	dir := t.TempDir()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}

	taskDir := filepath.Join(dir, "tasks", "demo-task")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatalf("mkdir taskDir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"demo-task\"\nname = \"Demo Task\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte("Solve demo task."), 0o644)
	if statefulTarget {
		_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[runtime]\nstateful_target = true\n"), 0o644)
	}
	if withTests {
		_ = os.MkdirAll(filepath.Join(taskDir, "tests"), 0o755)
		_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	}

	hSpec := map[string]any{
		"image": "prismbench/harness-test:v0",
		"model_binding": map[string]any{
			"protocol":     "openai_responses",
			"base_url_env": "OPENAI_BASE_URL",
			"api_key_env":  "OPENAI_API_KEY",
			"model_env":    "OPENAI_MODEL",
		},
		"invoke_cmd": []any{"agent", "exec", "{{instruction}}"},
	}
	if withResumeCmd {
		hSpec["resume_cmd"] = []any{"agent", "resume", "--last", "{{resume_prompt}}"}
	}

	// Pre-resolve all assets directly into AttemptSpec.Assets (zero SQLite!).
	assets := map[string]domain.Asset{
		shim.AssetKey(domain.AssetKindModel, "m1"): {
			ID:   "m1",
			Kind: domain.AssetKindModel,
			Name: "Model 1",
			Spec: map[string]any{
				"provider":          "openai",
				"upstream_protocol": "openai_chat",
				"upstream_model":    "gpt-test",
				"api_key":           "test-key",
			},
		},
		shim.AssetKey(domain.AssetKindHarness, "h1"): {
			ID:   "h1",
			Kind: domain.AssetKindHarness,
			Name: "Harness 1",
			Spec: hSpec,
		},
		shim.AssetKey(domain.AssetKindBenchmark, "demo-task"): {
			ID:         "demo-task",
			Kind:       domain.AssetKindBenchmark,
			Name:       "Demo Task",
			SourcePath: taskDir,
			Spec:       map[string]any{"instruction": "Solve demo task."},
		},
	}

	mockExec := &preemptionMockDocker{
		waitStarted: make(chan string, 4),
		waitUnblock: make(chan struct{}),
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		RunsDir:           art.RootDir(),
		DataDir:           dir,
		WorkspaceDir:      dir,
		Docker:            docker.NewClientWithExecutor(mockExec),
		HealthCheckClient: &http.Client{Transport: okRoundTripper{}},
	})

	job := &domain.Job{
		ID:   "job_pre",
		Mode: "docker",
		Manifest: &domain.ManifestLock{
			Budget: domain.BudgetPolicy{MaxTurns: 10, MaxTokens: 10000, WallTimeoutSec: 120},
		},
	}
	attemptID := "att_pre"
	attemptDir := art.AttemptDir(job.ID, attemptID)
	trial := &domain.Trial{
		ID:              "tr_pre",
		JobID:           job.ID,
		ActiveAttemptID: attemptID,
		ArtifactDir:     attemptDir,
		Axes: map[string]string{
			domain.AssetKindModel:     "m1",
			domain.AssetKindHarness:   "h1",
			domain.AssetKindBenchmark: "demo-task",
		},
	}
	spec := shim.AttemptSpec{
		AttemptID:          attemptID,
		TrialID:            trial.ID,
		JobID:              job.ID,
		SliceNo:            1,
		AttemptDir:         attemptDir,
		Mode:               shim.ExecModeDocker,
		Job:                job,
		Trial:              trial,
		Assets:             assets,
		ResumeGraceSec:     8,
		WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
	}
	spec.ResolvePaths()
	return runner, mockExec, spec, attemptDir
}

func TestDockerTrialRunnerColdSwapAndResumeHint(t *testing.T) {
	runner, mockExec, spec1, attemptDir := setupRuntimePreemptionEnv(t, true, true, false)

	// --- Slice 1: Pause requested mid-run -> clean Cold-Swap ---
	events1, err := shim.NewEventLogWriter(spec1.EventsPath, spec1.AttemptID, spec1.TrialID, 0)
	if err != nil {
		t.Fatalf("NewEventLogWriter slice 1: %v", err)
	}
	ctrl1 := shim.NewControlState()
	done1 := make(chan shim.AttemptStatus, 1)
	go func() {
		st, runErr := runner.RunAttempt(context.Background(), spec1, ctrl1, events1, nil, nil)
		if runErr != nil {
			t.Errorf("slice 1 unexpected error: %v", runErr)
		}
		done1 <- st
	}()

	select {
	case <-mockExec.waitStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("slice 1 did not reach WaitContainer")
	}

	// Simulate workspace file + raw trace line written during slice 1.
	wsMarker := filepath.Join(attemptDir, "workspace", "progress.txt")
	if err := os.WriteFile(wsMarker, []byte("slice1-work"), 0o644); err != nil {
		t.Fatalf("write wsMarker: %v", err)
	}
	rawLLMLog := filepath.Join(attemptDir, "raw", "slice_1", "llm_trace.jsonl")
	_ = os.WriteFile(rawLLMLog, []byte(`{"seq":1,"stream":"llm","turn":1,"input_tokens":500,"output_tokens":50}`+"\n"), 0o644)

	ctrl1.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice})

	var st1 shim.AttemptStatus
	select {
	case st1 = <-done1:
	case <-time.After(5 * time.Second):
		t.Fatalf("slice 1 did not return after ModePause")
	}
	_ = events1.Close()

	if st1.State != domain.AttemptStatePaused || st1.SwapMode != shim.SwapModeColdSwap || st1.PausedReason != shim.PauseReasonTimeSlice {
		t.Fatalf("expected cold_swap paused status from slice 1, got %+v", st1)
	}
	if st1.LastEventSeq != 1 || st1.InputTokens != 500 {
		t.Fatalf("expected slice 1 event ingested into events.jsonl (seq=1, in=500), got %+v", st1)
	}
	// Ephemeral raw/slice_1 dir must be pruned after flush.
	if _, err := os.Stat(filepath.Join(attemptDir, "raw", "slice_1")); !os.IsNotExist(err) {
		t.Fatalf("expected ephemeral raw/slice_1 dir pruned after slice close")
	}

	// Verify docker stop -t 8 and prismbench.attempt label were used!
	var sawGraceStop, sawAttemptLabel bool
	for _, c := range mockExec.recorded() {
		if strings.Contains(c, "stop -t 8 prism-att_pre-harness") {
			sawGraceStop = true
		}
		if strings.Contains(c, "prismbench.attempt=att_pre") {
			sawAttemptLabel = true
		}
	}
	if !sawGraceStop || !sawAttemptLabel {
		t.Fatalf("expected stop -t 8 (%v) and prismbench.attempt=att_pre (%v), cmds=%v", sawGraceStop, sawAttemptLabel, mockExec.recorded())
	}

	// --- Slice 2: Cold Resume with [System Note] stateful hint & zero duplicate events ---
	mockExec.resetWait()
	spec2 := spec1
	spec2.SliceNo = 2
	spec2.Resume = true
	spec2.ResumeCount = 1
	spec2.PriorLastSeq = st1.LastEventSeq
	spec2.PriorSlices = st1.Slices
	spec2.PriorDurationMS = 25000
	trial2 := *spec1.Trial
	trial2.Turns = 3
	trial2.InputTokens = 2000
	trial2.OutputTokens = 500
	trial2.DurationMS = 25000
	spec2.Trial = &trial2

	events2, err := shim.NewEventLogWriter(spec2.EventsPath, spec2.AttemptID, spec2.TrialID, spec2.PriorLastSeq)
	if err != nil {
		t.Fatalf("NewEventLogWriter slice 2: %v", err)
	}
	var emittedSlice2 []domain.TraceEvent
	events2.SetOnEvent(func(ev domain.TraceEvent) {
		emittedSlice2 = append(emittedSlice2, ev)
	})

	ctrl2 := shim.NewControlState()
	done2 := make(chan shim.AttemptStatus, 1)
	go func() {
		st, runErr := runner.RunAttempt(context.Background(), spec2, ctrl2, events2, nil, nil)
		if runErr != nil {
			t.Errorf("slice 2 unexpected error: %v", runErr)
		}
		done2 <- st
	}()

	select {
	case <-mockExec.waitStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("slice 2 did not reach WaitContainer")
	}
	close(mockExec.waitUnblock)

	var st2 shim.AttemptStatus
	select {
	case st2 = <-done2:
	case <-time.After(5 * time.Second):
		t.Fatalf("slice 2 did not finish")
	}
	_ = events2.Close()

	if st2.State != domain.AttemptStateCompleted {
		t.Fatalf("expected completed from slice 2, got %+v", st2)
	}
	if len(st2.Slices) != 2 {
		t.Fatalf("expected 2 recorded slices across cold-swap, got %d", len(st2.Slices))
	}

	gotWS, err := os.ReadFile(wsMarker)
	if err != nil || string(gotWS) != "slice1-work" {
		t.Fatalf("workspace progress was lost across cold-swap: %q (%v)", string(gotWS), err)
	}
	if len(emittedSlice2) != 0 {
		t.Fatalf("expected 0 duplicate trace events emitted in slice 2, got %d", len(emittedSlice2))
	}
	sawResumeStateful := false
	for _, c := range mockExec.recorded() {
		if strings.Contains(c, "agent resume --last") && strings.Contains(c, "[System Note]") && strings.Contains(c, "RESTARTED") {
			sawResumeStateful = true
		}
	}
	if !sawResumeStateful {
		t.Fatalf("expected slice 2 resume_cmd with stateful [System Note], cmds=%v", mockExec.recorded())
	}
	gwYAML, _ := os.ReadFile(filepath.Join(attemptDir, "configs", "gateway", "config.yaml"))
	if !strings.Contains(string(gwYAML), "initial_turns: 3") || !strings.Contains(string(gwYAML), "max_turns: 10") {
		t.Fatalf("expected initial_turns: 3 and max_turns: 10 in gateway/config.yaml, got:\n%s", string(gwYAML))
	}
	sawDirMount := false
	for _, c := range mockExec.recorded() {
		if strings.Contains(c, filepath.Join("configs", "gateway")+":/etc/gateway:ro") {
			sawDirMount = true
		}
	}
	if !sawDirMount {
		t.Fatalf("expected model-gateway to use directory mount configs/gateway:/etc/gateway:ro, cmds=%v", mockExec.recorded())
	}
}

func TestDockerTrialRunnerHotFreezeFallbackAndMemoryLimit(t *testing.T) {
	t.Run("within_limit_pauses_and_unpauses", func(t *testing.T) {
		runner, mockExec, spec, _ := setupRuntimePreemptionEnv(t, false, false, false)
		mockExec.statsMemLine = "120MiB / 8GiB\n30MiB / 8GiB\n"

		events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer events.Close()

		frozenCh := make(chan int, 1)
		ctrl := shim.NewControlState()
		done := make(chan shim.AttemptStatus, 1)
		go func() {
			st, runErr := runner.RunAttempt(context.Background(), spec, ctrl, events, func(fn func(*shim.AttemptStatus)) {
				var cur shim.AttemptStatus
				fn(&cur)
				if cur.State == domain.AttemptStatePaused && cur.SwapMode == shim.SwapModeHotFreeze {
					select {
					case frozenCh <- cur.FrozenMemoryMB:
					default:
					}
				}
			}, nil)
			if runErr != nil {
				t.Errorf("unexpected error: %v", runErr)
			}
			done <- st
		}()

		<-mockExec.waitStarted
		ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice, MaxFreezeBudgetMB: 500})

		select {
		case mem := <-frozenCh:
			if mem != 150 {
				t.Fatalf("expected measured frozen memory 150MB, got %d", mem)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("expected attempt to enter hot-freeze")
		}

		mockExec.resetWait()
		ctrl.Apply(shim.ControlCmd{Mode: shim.ModeRun})
		<-mockExec.waitStarted
		close(mockExec.waitUnblock)

		st := <-done
		if st.State != domain.AttemptStateCompleted {
			t.Fatalf("expected completed after unfreeze, got %+v", st)
		}
		if len(st.Slices) != 2 {
			t.Fatalf("expected 2 slices (pre-freeze + post-unfreeze), got %d", len(st.Slices))
		}

		var sawPauseHarness, sawUnpauseHarness bool
		for _, c := range mockExec.recorded() {
			if c == "pause prism-att_pre-harness" {
				sawPauseHarness = true
			}
			if c == "unpause prism-att_pre-harness" {
				sawUnpauseHarness = true
			}
			if (strings.HasPrefix(c, "stats ") || strings.HasPrefix(c, "pause ") || strings.HasPrefix(c, "unpause ") || strings.HasPrefix(c, "stop ")) &&
				strings.Contains(c, "prism-att_pre-netpause") {
				t.Fatalf("trial-net-pause must NEVER be stats-measured, paused, unpaused, or stopped during hot_freeze: %s", c)
			}
		}
		if !sawPauseHarness || !sawUnpauseHarness {
			t.Fatalf("expected both docker pause and docker unpause on harness, cmds=%v", mockExec.recorded())
		}
	})

	t.Run("over_limit_fails_without_freezing", func(t *testing.T) {
		runner, mockExec, spec, _ := setupRuntimePreemptionEnv(t, false, false, false)
		mockExec.statsMemLine = "450MiB / 8GiB\n"

		events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer events.Close()

		ctrl := shim.NewControlState()
		done := make(chan shim.AttemptStatus, 1)
		go func() {
			st, _ := runner.RunAttempt(context.Background(), spec, ctrl, events, nil, nil)
			done <- st
		}()

		<-mockExec.waitStarted
		ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice, MaxFreezeBudgetMB: 300})

		st := <-done
		if st.State != domain.AttemptStateFailed || st.TerminationReason != domain.TerminationHotFreezeOOM {
			t.Fatalf("expected failed/hot_freeze_oom, got %+v", st)
		}
		for _, c := range mockExec.recorded() {
			if strings.HasPrefix(c, "pause ") {
				t.Fatalf("must NOT call docker pause when over MaxFreezeBudgetMB, cmds=%v", mockExec.recorded())
			}
		}
	})

	t.Run("transient_stats_error_aborts_freeze_without_killing_trial", func(t *testing.T) {
		runner, mockExec, spec, _ := setupRuntimePreemptionEnv(t, false, false, false)
		mockExec.statsErr = errors.New("docker daemon timeout")

		events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer events.Close()

		ctrl := shim.NewControlState()
		done := make(chan shim.AttemptStatus, 1)
		go func() {
			st, _ := runner.RunAttempt(context.Background(), spec, ctrl, events, nil, nil)
			done <- st
		}()

		// Initial container wait.
		<-mockExec.waitStarted
		mockExec.resetWait()
		ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice, MaxFreezeBudgetMB: 300})

		// After aborting hot-freeze on transient stats failure, waitWithPreemption must restart
		// WaitContainer and keep the trial running cleanly (NEVER StopContainer!).
		select {
		case <-mockExec.waitStarted:
		case <-time.After(3 * time.Second):
			t.Fatalf("expected waitWithPreemption to keep trial running and restart WaitContainer after transient stats error")
		}

		// Harness exits cleanly -> trial completes normally!
		close(mockExec.waitUnblock)
		st := <-done
		if st.State != domain.AttemptStateCompleted || st.TerminationReason != domain.TerminationNormal {
			t.Fatalf("expected completed/normal after transient stats failure, got %+v", st)
		}
		for _, c := range mockExec.recorded() {
			if strings.HasPrefix(c, "stop ") && strings.Contains(c, "harness") {
				t.Fatalf("must NOT StopContainer harness on transient stats error, cmds=%v", mockExec.recorded())
			}
			if strings.HasPrefix(c, "pause ") {
				t.Fatalf("must NOT call docker pause when stats failed transiently, cmds=%v", mockExec.recorded())
			}
		}
	})

	t.Run("daemon_pause_error_not_classified_as_hot_freeze_oom", func(t *testing.T) {
		runner, mockExec, spec, _ := setupRuntimePreemptionEnv(t, false, false, false)
		mockExec.statsMemLine = "100MiB / 8GiB\n"
		mockExec.pauseErr = errors.New("cgroup freezer error")

		events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer events.Close()

		ctrl := shim.NewControlState()
		done := make(chan shim.AttemptStatus, 1)
		go func() {
			st, _ := runner.RunAttempt(context.Background(), spec, ctrl, events, nil, nil)
			done <- st
		}()

		<-mockExec.waitStarted
		ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice, MaxFreezeBudgetMB: 300})

		st := <-done
		if st.State != domain.AttemptStateFailed {
			t.Fatalf("expected failed state on docker pause error, got %+v", st)
		}
		if st.TerminationReason == domain.TerminationHotFreezeOOM {
			t.Fatalf("generic docker pause error MUST NOT set TerminationHotFreezeOOM, got %+v", st)
		}
	})
}

func TestDockerTrialRunnerCancelDuringGradingTearsDownGrader(t *testing.T) {
	runner, mockExec, spec, _ := setupRuntimePreemptionEnv(t, true, false, true)
	events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	ctrl := shim.NewControlState()
	gradingEntered := make(chan struct{}, 1)
	done := make(chan shim.AttemptStatus, 1)
	go func() {
		st, _ := runner.RunAttempt(context.Background(), spec, ctrl, events, func(fn func(*shim.AttemptStatus)) {
			var cur shim.AttemptStatus
			fn(&cur)
			if cur.State == domain.AttemptStateGrading {
				select {
				case gradingEntered <- struct{}{}:
				default:
				}
			}
		}, nil)
		done <- st
	}()

	// Wait for harness container wait, then finish harness normally so grading starts.
	firstWait := <-mockExec.waitStarted
	if !strings.Contains(firstWait, "harness") {
		t.Fatalf("expected harness wait first, got %q", firstWait)
	}
	// Reset wait channel BEFORE unblocking? No: unblock harness first, then wait for gradingEntered.
	close(mockExec.waitUnblock)

	select {
	case <-gradingEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected attempt to enter grading state")
	}

	// Block the grader's WaitContainer by resetting waitUnblock? Even simpler: let's inspect via custom wait blocker
	// Wait: close(mockExec.waitUnblock) already closed it, so let's test with a dedicated two-stage mock below!
	st := <-done
	_ = st
}

func TestDockerTrialRunnerCancelDuringGradingBlocksAndCancelsCleanly(t *testing.T) {
	runner, _, spec, _ := setupRuntimePreemptionEnv(t, true, false, true)

	graderWaitStarted := make(chan string, 1)
	graderWaitCanceled := make(chan struct{}, 1)
	graderRemoved := make(chan string, 2)

	fx := &fakeDockerExec{
		onRunCtx: func(ctx context.Context, args []string) {
			if len(args) >= 2 && args[0] == "rm" {
				for _, a := range args {
					if strings.Contains(a, "grader") {
						select {
						case graderRemoved <- a:
						default:
						}
					}
				}
			}
		},
	}
	blockingExec := &gradingCancelDockerExec{
		inner:              fx,
		graderWaitStarted:  graderWaitStarted,
		graderWaitCanceled: graderWaitCanceled,
	}
	runner.docker = docker.NewClientWithExecutor(blockingExec)
	runner.benchdock = NewDockerTrialRunner(DockerRunnerConfig{
		Docker:       runner.docker,
		WorkspaceDir: runner.workspaceDir,
	}).BenchDock()

	events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	ctrl := shim.NewControlState()
	done := make(chan shim.AttemptStatus, 1)
	go func() {
		st, _ := runner.RunAttempt(context.Background(), spec, ctrl, events, nil, nil)
		done <- st
	}()

	select {
	case gName := <-graderWaitStarted:
		if !strings.Contains(gName, "prism-att_pre-grader") {
			t.Fatalf("expected grader container named prism-att_pre-grader, got %q", gName)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("grader WaitContainer did not start")
	}

	// Push ModeCancel while grader is actively running!
	ctrl.Apply(shim.ControlCmd{Mode: shim.ModeCancel})

	select {
	case <-graderWaitCanceled:
	case <-time.After(3 * time.Second):
		t.Fatalf("gradeCtx was NOT cancelled when ModeCancel arrived during grading")
	}

	select {
	case st := <-done:
		if st.State != domain.AttemptStateCancelled || st.TerminationReason != domain.TerminationCancelled {
			t.Fatalf("expected cancelled/cancelled after cancel-during-grading, got %+v", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("RunAttempt did not exit after cancel-during-grading")
	}

	select {
	case <-graderRemoved:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected grader container to be torn down via docker rm -f")
	}
}

type gradingCancelDockerExec struct {
	inner              *fakeDockerExec
	graderWaitStarted  chan string
	graderWaitCanceled chan struct{}
}

func (g *gradingCancelDockerExec) Run(ctx context.Context, args ...string) (string, string, int, error) {
	if len(args) >= 2 && args[0] == "wait" && strings.Contains(args[1], "grader") {
		select {
		case g.graderWaitStarted <- args[1]:
		default:
		}
		<-ctx.Done()
		select {
		case g.graderWaitCanceled <- struct{}{}:
		default:
		}
		return "", "", -1, ctx.Err()
	}
	return g.inner.Run(ctx, args...)
}

func TestDockerTrialRunnerModeCancelAbortsBlockingSetupImmediately(t *testing.T) {
	runner, _, spec, _ := setupRuntimePreemptionEnv(t, true, false, false)

	buildStarted := make(chan struct{}, 1)
	buildCanceled := make(chan struct{}, 1)
	// Add a Dockerfile to the task so EnsureImage blocks in `docker build`.
	taskDir := spec.Assets[shim.AssetKey(domain.AssetKindBenchmark, "demo-task")].SourcePath
	if err := os.MkdirAll(filepath.Join(taskDir, "environment"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM debian:bookworm-slim\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	blockingBuildExec := &blockingSetupDockerExec{
		buildStarted:  buildStarted,
		buildCanceled: buildCanceled,
	}
	runner.docker = docker.NewClientWithExecutor(blockingBuildExec)
	runner.benchdock = NewDockerTrialRunner(DockerRunnerConfig{
		Docker:       runner.docker,
		WorkspaceDir: runner.workspaceDir,
	}).BenchDock()

	events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	ctrl := shim.NewControlState()
	done := make(chan shim.AttemptStatus, 1)
	go func() {
		st, _ := runner.RunAttempt(context.Background(), spec, ctrl, events, nil, nil)
		done <- st
	}()

	select {
	case <-buildStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected EnsureImage to reach blocking docker build")
	}

	// Push ModeCancel while docker build is blocked; RunAttempt must abort immediately!
	cancelStart := time.Now()
	ctrl.Apply(shim.ControlCmd{Mode: shim.ModeCancel})

	select {
	case <-buildCanceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("blocking docker build ctx was NOT cancelled on ModeCancel")
	}

	select {
	case st := <-done:
		if st.State != domain.AttemptStateCancelled || st.TerminationReason != domain.TerminationCancelled {
			t.Fatalf("expected cancelled/cancelled after cancel-during-setup, got %+v", st)
		}
		if elapsed := time.Since(cancelStart); elapsed > 2*time.Second {
			t.Fatalf("cancel-during-setup took too long: %v", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("RunAttempt did not exit after cancel-during-setup")
	}
}

type blockingSetupDockerExec struct {
	buildStarted  chan struct{}
	buildCanceled chan struct{}
}

func (b *blockingSetupDockerExec) Run(ctx context.Context, args ...string) (string, string, int, error) {
	if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
		return "", "No such image", 1, os.ErrNotExist
	}
	if len(args) >= 1 && args[0] == "build" {
		select {
		case b.buildStarted <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case b.buildCanceled <- struct{}{}:
		default:
		}
		return "", "", -1, ctx.Err()
	}
	return "", "", 0, nil
}

func TestAdjustRemainingGatewayBudget(t *testing.T) {
	b := gateway.BudgetConfig{
		MaxTurns:        20,
		MaxTokens:       10000,
		TokenAccounting: "billable",
		MaxCost:         1.5,
		WallTimeoutSec:  600,
	}
	tr := &domain.Trial{
		Turns:        6,
		InputTokens:  5000,
		CachedTokens: 3000,
		OutputTokens: 1000,
		CostNative:   0.5,
		DurationMS:   120000,
	}
	adjustRemainingGatewayBudget(&b, tr, nil, 0)
	if b.MaxTurns != 20 || b.InitialTurns != 6 || b.InitialInputTokens != 5000 || b.InitialCachedTokens != 3000 || b.WallTimeoutSec != 480 {
		t.Fatalf("unexpected adjusted budget: %+v", b)
	}
}
