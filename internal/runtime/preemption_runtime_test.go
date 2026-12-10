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
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/store"
)

type preemptionMockDocker struct {
	mu           sync.Mutex
	cmds         []string
	waitStarted  chan string
	waitUnblock  chan struct{}
	statsMemLine string
}

func (m *preemptionMockDocker) Run(ctx context.Context, args ...string) (string, string, int, error) {
	joined := strings.Join(args, " ")
	m.mu.Lock()
	m.cmds = append(m.cmds, joined)
	memLine := m.statsMemLine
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
		if strings.Contains(joined, "prismbench.trial=") {
			return "prism-tr_pre-harness\nprism-tr_pre-gw\n", "", 0, nil
		}
		return "", "", 0, nil
	case "stats":
		if memLine == "" {
			memLine = "180.5MiB / 8GiB\n20.0MiB / 8GiB\n"
		}
		return memLine, "", 0, nil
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
		select {
		case <-m.waitUnblock:
			return "0\n", "", 0, nil
		case <-ctx.Done():
			return "", "", -1, ctx.Err()
		}
	case "stop":
		// Unblock wait when stop is called on harness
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

func setupRuntimePreemptionEnv(t *testing.T, withResumeCmd bool, statefulTarget bool) (*DockerTrialRunner, *preemptionMockDocker, *domain.Job, *domain.Trial, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}

	// Create minimal Harbor task dir with optional stateful_target = true
	taskDir := filepath.Join(dir, "tasks", "demo-task")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatalf("mkdir taskDir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"demo-task\"\nname = \"Demo Task\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte("Solve demo task."), 0o644)
	if statefulTarget {
		_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[runtime]\nstateful_target = true\n"), 0o644)
	}

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "m1",
		Kind: domain.AssetKindModel,
		Name: "Model 1",
		Spec: map[string]any{
			"provider":          "openai",
			"upstream_protocol": "openai_chat",
			"upstream_model":    "gpt-test",
			"api_key":           "test-key",
		},
	})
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
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "h1",
		Kind: domain.AssetKindHarness,
		Name: "Harness 1",
		Spec: hSpec,
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:         "demo-task",
		Kind:       domain.AssetKindBenchmark,
		Name:       "Demo Task",
		SourcePath: taskDir,
		Spec:       map[string]any{"instruction": "Solve demo task."},
	})

	mockExec := &preemptionMockDocker{
		waitStarted: make(chan string, 4),
		waitUnblock: make(chan struct{}),
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		Store:             st,
		Artifacts:         art,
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
	trial := &domain.Trial{
		ID:          "tr_pre",
		JobID:       job.ID,
		ArtifactDir: art.TrialDir(job.ID, "tr_pre"),
		Axes: map[string]string{
			domain.AssetKindModel:     "m1",
			domain.AssetKindHarness:   "h1",
			domain.AssetKindBenchmark: "demo-task",
		},
	}
	return runner, mockExec, job, trial, art.TrialDir(job.ID, "tr_pre")
}

func TestDockerTrialRunnerColdSwapAndResumeHint(t *testing.T) {
	runner, mockExec, job, trial, trialDir := setupRuntimePreemptionEnv(t, true, true)

	// --- Slice 1: Pause requested mid-run -> clean Cold-Swap ---
	ctrl1 := execution.NewTrialControl(0, 8, nil, nil, nil, nil)
	done1 := make(chan error, 1)
	go func() {
		_, err := runner.RunTrial(context.Background(), job, trial, ctrl1, nil)
		done1 <- err
	}()

	select {
	case <-mockExec.waitStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("slice 1 did not reach WaitContainer")
	}

	// Simulate workspace file + trace line written during slice 1
	wsMarker := filepath.Join(trialDir, "workspace", "progress.txt")
	if err := os.WriteFile(wsMarker, []byte("slice1-work"), 0o644); err != nil {
		t.Fatalf("write wsMarker: %v", err)
	}
	llmLog := filepath.Join(trialDir, "logs", "llm_trace.jsonl")
	_ = os.WriteFile(llmLog, []byte(`{"seq":1,"stream":"llm","turn":1,"input_tokens":500,"output_tokens":50}`+"\n"), 0o644)

	ctrl1.RequestPause(execution.PauseReasonTimeSlice)

	select {
	case err := <-done1:
		if !errors.Is(err, execution.ErrTrialPreempted) {
			t.Fatalf("expected ErrTrialPreempted from slice 1, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("slice 1 did not return after RequestPause")
	}

	// Verify docker stop -t 8 was sent to harness!
	sawGraceStop := false
	for _, c := range mockExec.recorded() {
		if strings.Contains(c, "stop -t 8 prism-tr_pre-harness") {
			sawGraceStop = true
		}
	}
	if !sawGraceStop {
		t.Fatalf("expected graceful stop -t 8 on harness, cmds=%v", mockExec.recorded())
	}

	// --- Slice 2: Cold Resume with [System Note] stateful hint & zero duplicate trace emission ---
	mockExec.resetWait()
	trial.Turns = 3
	trial.InputTokens = 2000
	trial.OutputTokens = 500
	trial.DurationMS = 25000

	var emittedSlice2 []domain.TraceEvent
	ctrl2 := execution.NewTrialControl(1, 8, nil, nil, nil, nil)
	done2 := make(chan error, 1)
	go func() {
		_, err := runner.RunTrial(context.Background(), job, trial, ctrl2, func(ev domain.TraceEvent) {
			emittedSlice2 = append(emittedSlice2, ev)
		})
		done2 <- err
	}()

	select {
	case <-mockExec.waitStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("slice 2 did not reach WaitContainer")
	}
	// Let slice 2 finish normally
	close(mockExec.waitUnblock)

	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("slice 2 RunTrial failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("slice 2 did not finish")
	}

	// 1. Existing workspace progress must still be intact!
	gotWS, err := os.ReadFile(wsMarker)
	if err != nil || string(gotWS) != "slice1-work" {
		t.Fatalf("workspace progress was lost/overwritten across cold-swap: %q (%v)", string(gotWS), err)
	}
	// 2. Existing slice 1 trace line must NOT be re-emitted in slice 2!
	if len(emittedSlice2) != 0 {
		t.Fatalf("expected 0 duplicate trace events emitted in slice 2, got %d", len(emittedSlice2))
	}
	// 3. Slice 2 docker run must invoke `agent resume --last [System Note] ... stateful ... RESTARTED`!
	sawResumeStateful := false
	for _, c := range mockExec.recorded() {
		if strings.Contains(c, "agent resume --last") && strings.Contains(c, "[System Note]") && strings.Contains(c, "RESTARTED") {
			sawResumeStateful = true
		}
	}
	if !sawResumeStateful {
		t.Fatalf("expected slice 2 resume_cmd with stateful [System Note], cmds=%v", mockExec.recorded())
	}
	// 4. Gateway budget YAML for slice 2 must seed initial_turns: 3 (preserving max_turns: 10 for exact total cap)
	// and be mounted via its dedicated directory (`/etc/gateway:ro`) to avoid single-file bind-mount size caching!
	gwYAML, _ := os.ReadFile(filepath.Join(trialDir, "configs", "gateway", "config.yaml"))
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
		runner, mockExec, job, trial, _ := setupRuntimePreemptionEnv(t, false, false)
		mockExec.statsMemLine = "120MiB / 8GiB\n30MiB / 8GiB\n"

		tracker := execution.NewFrozenMemoryTracker(500)
		frozenCh := make(chan int, 1)
		ctrl := execution.NewTrialControl(0, 5, tracker.TryReserve, tracker.Release, func(_ string, memMB int) {
			frozenCh <- memMB
		}, nil)

		done := make(chan error, 1)
		go func() {
			_, err := runner.RunTrial(context.Background(), job, trial, ctrl, nil)
			done <- err
		}()

		<-mockExec.waitStarted
		ctrl.RequestPause(execution.PauseReasonTimeSlice)

		select {
		case mem := <-frozenCh:
			if mem != 150 {
				t.Fatalf("expected measured frozen memory 150MB, got %d", mem)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("expected trial to enter hot-freeze")
		}

		// Reset wait channel for post-unpause wait & unpause!
		mockExec.resetWait()
		ctrl.RequestUnpause()
		<-mockExec.waitStarted
		close(mockExec.waitUnblock)

		if err := <-done; err != nil {
			t.Fatalf("expected hot-frozen trial to complete cleanly after unpause, got %v", err)
		}
		if tracker.UsedMB() != 0 {
			t.Fatalf("expected frozen memory tracker released back to 0, got %d", tracker.UsedMB())
		}

		var sawPause, sawUnpause bool
		for _, c := range mockExec.recorded() {
			if strings.HasPrefix(c, "pause ") {
				sawPause = true
			}
			if strings.HasPrefix(c, "unpause ") {
				sawUnpause = true
			}
		}
		if !sawPause || !sawUnpause {
			t.Fatalf("expected both docker pause and docker unpause, cmds=%v", mockExec.recorded())
		}
	})

	t.Run("over_limit_fails_without_freezing", func(t *testing.T) {
		runner, mockExec, job, trial, _ := setupRuntimePreemptionEnv(t, false, false)
		mockExec.statsMemLine = "450MiB / 8GiB\n"

		tracker := execution.NewFrozenMemoryTracker(300) // 450 > 300 -> must abort & fail!
		ctrl := execution.NewTrialControl(0, 5, tracker.TryReserve, tracker.Release, nil, nil)

		done := make(chan error, 1)
		go func() {
			_, err := runner.RunTrial(context.Background(), job, trial, ctrl, nil)
			done <- err
		}()

		<-mockExec.waitStarted
		ctrl.RequestPause(execution.PauseReasonTimeSlice)

		err := <-done
		if !errors.Is(err, execution.ErrHotFreezeMemoryExceeded) {
			t.Fatalf("expected ErrHotFreezeMemoryExceeded, got %v", err)
		}
		for _, c := range mockExec.recorded() {
			if strings.HasPrefix(c, "pause ") {
				t.Fatalf("must NOT call docker pause when over max_paused_memory_mb, cmds=%v", mockExec.recorded())
			}
		}
	})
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
		OutputTokens: 1000, // billable = 2000 + 1000 = 3000 -> rem = 7000
		CostNative:   0.5,
		DurationMS:   120000,
	}
	adjustRemainingGatewayBudget(&b, tr)
	if b.MaxTurns != 20 || b.InitialTurns != 6 || b.InitialInputTokens != 5000 || b.InitialCachedTokens != 3000 || b.WallTimeoutSec != 480 {
		t.Fatalf("unexpected adjusted budget: %+v", b)
	}
}
