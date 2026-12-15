package benchdock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/runtime/docker"
)

func TestParseRewardPriorityAndFallbacks(t *testing.T) {
	// 1. reward.json preferred
	d1 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d1, "reward.json"), []byte(`{"passed":true,"score":1.0,"breakdown":{"a":1.0}}`), 0o644)
	_ = os.WriteFile(filepath.Join(d1, "reward.txt"), []byte("0.0\n"), 0o644)
	rw1 := ParseReward(d1, 0, "all checks ok")
	if !rw1.Passed || rw1.Score != 1.0 || rw1.Extra["source"] != "reward.json" {
		t.Fatalf("expected reward.json to take priority, got %+v", rw1)
	}

	// 2. reward.txt float parsing (partial score < 1.0 => passed=false)
	d2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d2, "reward.txt"), []byte("0.5\n"), 0o644)
	rw2 := ParseReward(d2, 0, "partial")
	if rw2.Passed || rw2.Score != 0.5 || rw2.Extra["source"] != "reward.txt" {
		t.Fatalf("expected reward.txt 0.5 => passed=false, got %+v", rw2)
	}

	// 3. reward.txt 1.0 => passed=true
	d3 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d3, "reward.txt"), []byte("1\n"), 0o644)
	rw3 := ParseReward(d3, 0, "ok")
	if !rw3.Passed || rw3.Score != 1.0 {
		t.Fatalf("expected reward.txt 1 => passed=true, got %+v", rw3)
	}

	// 4. Exit code fallback when neither file exists
	d4 := t.TempDir()
	rw4 := ParseReward(d4, 1, "failed test")
	if rw4.Passed || rw4.Score != 0.0 || rw4.Extra["source"] != "exit_code" {
		t.Fatalf("expected exit_code fallback fail, got %+v", rw4)
	}
}

type fakeDockerExec struct {
	mu          sync.Mutex
	calls       [][]string
	imageCached bool
	onGraderRun func(verifierDir string)
}

func (f *fakeDockerExec) Run(_ context.Context, args ...string) (string, string, int, error) {
	f.mu.Lock()
	cp := make([]string, len(args))
	copy(cp, args)
	f.calls = append(f.calls, cp)
	cached := f.imageCached
	onGrade := f.onGraderRun
	f.mu.Unlock()

	if len(args) == 0 {
		return "", "", 0, nil
	}
	switch args[0] {
	case "image":
		if cached {
			return "{}", "", 0, nil
		}
		return "", "no such image", 1, os.ErrNotExist
	case "run":
		// Detect grader container and write reward.json into mounted /logs/verifier
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "isolated-grader") && onGrade != nil {
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-v" && strings.Contains(args[i+1], ":/logs/verifier:") {
					hostDir := strings.Split(args[i+1], ":/logs/verifier:")[0]
					onGrade(hostDir)
				}
			}
		}
		return "cid_fake\n", "", 0, nil
	case "wait":
		return "0\n", "", 0, nil
	case "logs":
		return "ok\n", "", 0, nil
	}
	return "", "", 0, nil
}

func TestRunOracleIsolatesSolveFromTestsAndGrades(t *testing.T) {
	taskDir := filepath.Join(t.TempDir(), "demo-task")
	for _, sub := range []string{"environment", "tests", "solution"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"demo-task\"\n[verifier]\ntimeout_sec = 60\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM python:3.12-slim\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\necho ok > /workspace/out.txt\n"), 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\necho 1.0 > /logs/verifier/reward.txt\n"), 0o755)

	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0,"status":"pass"}`), 0o644)
		},
	}

	mgr := NewManager(docker.NewClientWithExecutor(fx), "")
	res, err := mgr.RunOracle(context.Background(), taskDir)
	if err != nil {
		t.Fatalf("RunOracle: %v", err)
	}
	if !res.Passed || res.Score != 1.0 || res.SolveExitCode != 0 {
		t.Fatalf("unexpected oracle result: %+v", res)
	}
	if !strings.HasPrefix(res.ImageTag, "prismbench/task-demo-task:") {
		t.Fatalf("unexpected image tag: %q", res.ImageTag)
	}

	// Verify isolation invariant: solve container NEVER mounts /tests, and grader container NEVER mounts /solution!
	sawBuild := false
	sawSeed := false
	sawSolve := false
	sawGrader := false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if call[0] == "build" {
			sawBuild = true
		}
		if call[0] == "run" && strings.Contains(joined, "workspace-seeder") {
			sawSeed = true
		}
		if call[0] == "run" && strings.Contains(joined, "oracle-solve") {
			sawSolve = true
			if strings.Contains(joined, ":/tests") {
				t.Fatalf("ISOLATION VIOLATION: solve container mounted /tests: %s", joined)
			}
		}
		if call[0] == "run" && strings.Contains(joined, "isolated-grader") {
			sawGrader = true
			if strings.Contains(joined, ":/solution") {
				t.Fatalf("ISOLATION VIOLATION: grader container mounted /solution: %s", joined)
			}
			if !strings.Contains(joined, ":/tests:ro") || !strings.Contains(joined, ":/logs/verifier:rw") {
				t.Fatalf("grader missing expected mounts: %s", joined)
			}
		}
	}
	if !sawBuild || !sawSeed || !sawSolve || !sawGrader {
		t.Fatalf("missing lifecycle stages: build=%v seed=%v solve=%v grader=%v", sawBuild, sawSeed, sawSolve, sawGrader)
	}
}

func TestModeBRunOracleCommitGradeAndCleanup(t *testing.T) {
	taskDir := filepath.Join(t.TempDir(), "py-service")
	for _, sub := range []string{"environment", "tests", "solution"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"py-service\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[benchpod]\nmode = \"inject_harness\"\nworkdir = \"/app/service\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM python:3.12-slim\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\necho fixed > /app/service/ok\n"), 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\necho 1.0 > /logs/verifier/reward.txt\n"), 0o755)

	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0}`), 0o644)
		},
	}

	mgr := NewManager(docker.NewClientWithExecutor(fx), "")
	handle, err := mgr.ResolveTask(taskDir)
	if err != nil {
		t.Fatalf("ResolveTask: %v", err)
	}
	if handle.BenchPodMode != BenchPodModeInjectHarness || handle.BenchPodWorkDir != "/app/service" {
		t.Fatalf("unexpected benchpod mode/workdir: %q / %q", handle.BenchPodMode, handle.BenchPodWorkDir)
	}

	res, err := mgr.RunOracle(context.Background(), taskDir)
	if err != nil {
		t.Fatalf("RunOracle Mode B: %v", err)
	}
	if !res.Passed || res.Score != 1.0 {
		t.Fatalf("expected passed Mode B oracle, got %+v", res)
	}

	// Verify commit -> rm solve container -> grader from committed snapshot -> rmi snapshot
	commitIdx, graderIdx, rmiIdx := -1, -1, -1
	for i, call := range fx.calls {
		joined := strings.Join(call, " ")
		if call[0] == "commit" && strings.Contains(joined, "prismbench/trial-state-") {
			commitIdx = i
		}
		if call[0] == "run" && strings.Contains(joined, "isolated-grader") && strings.Contains(joined, "prismbench/trial-state-") {
			graderIdx = i
		}
		if call[0] == "rmi" && strings.Contains(joined, "prismbench/trial-state-") {
			rmiIdx = i
		}
	}
	if commitIdx < 0 || graderIdx < 0 || rmiIdx < 0 || !(commitIdx < graderIdx && graderIdx < rmiIdx) {
		t.Fatalf("expected commit < grader(on snapshot) < rmi, got commit=%d grader=%d rmi=%d", commitIdx, graderIdx, rmiIdx)
	}
}

func TestGradeEnsuresTaskImageWhenImageTagEmpty(t *testing.T) {
	taskDir := filepath.Join(t.TempDir(), "py-adopted")
	for _, sub := range []string{"environment", "tests"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"py-adopted\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM python:3.12-slim\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\npython3 -c 'print(1)'\n"), 0o755)

	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0}`), 0o644)
		},
	}
	mgr := NewManager(docker.NewClientWithExecutor(fx), "")
	handle, err := mgr.ResolveTask(taskDir)
	if err != nil {
		t.Fatalf("ResolveTask: %v", err)
	}
	// Simulate an adopted trial handle where ResolveTask was called without EnsureImage.
	if handle.ImageTag != "" {
		t.Fatalf("expected empty ImageTag immediately after ResolveTask, got %q", handle.ImageTag)
	}

	wsDir := filepath.Join(t.TempDir(), "ws")
	verDir := filepath.Join(t.TempDir(), "ver")
	_ = os.MkdirAll(wsDir, 0o755)

	rw, err := mgr.Grade(context.Background(), handle, GradeOptions{
		TrialID:      "tr_adopted_01",
		WorkspaceDir: wsDir,
		VerifierDir:  verDir,
	})
	if err != nil {
		t.Fatalf("Grade: %v", err)
	}
	if !rw.Passed || rw.Score != 1.0 {
		t.Fatalf("expected passed reward, got %+v", rw)
	}
	if !strings.HasPrefix(handle.ImageTag, "prismbench/task-py-adopted:") {
		t.Fatalf("expected handle.ImageTag to resolve to task image, got %q", handle.ImageTag)
	}
	usedTaskImage := false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "isolated-grader") {
			if strings.Contains(joined, DefaultFallbackImage) {
				t.Fatalf("grader fell back to %s instead of task image: %s", DefaultFallbackImage, joined)
			}
			if strings.Contains(joined, handle.ImageTag) {
				usedTaskImage = true
			}
		}
	}
	if !usedTaskImage {
		t.Fatalf("expected grader container to run using %q, calls=%v", handle.ImageTag, fx.calls)
	}
}

func TestGraderAllowPtracePassesExtraArgsOnlyWhenOptedIn(t *testing.T) {
	taskDir := filepath.Join(t.TempDir(), "ptrace-bench")
	for _, sub := range []string{"environment", "tests"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"ptrace-bench\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[grader]\nallow_ptrace = true\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM debian:bookworm-slim\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\necho 1 > /logs/verifier/reward.txt\n"), 0o755)

	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0}`), 0o644)
		},
	}
	mgr := NewManager(docker.NewClientWithExecutor(fx), "")
	handle, err := mgr.ResolveTask(taskDir)
	if err != nil {
		t.Fatalf("ResolveTask: %v", err)
	}
	if !handle.GraderAllowPtrace {
		t.Fatal("expected GraderAllowPtrace=true from prism.toml")
	}

	wsDir := filepath.Join(t.TempDir(), "ws")
	verDir := filepath.Join(t.TempDir(), "ver")
	_ = os.MkdirAll(wsDir, 0o755)
	if _, err := mgr.Grade(context.Background(), handle, GradeOptions{
		TrialID:      "tr_ptrace_01",
		WorkspaceDir: wsDir,
		VerifierDir:  verDir,
	}); err != nil {
		t.Fatalf("Grade: %v", err)
	}
	foundPtrace := false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "isolated-grader") &&
			strings.Contains(joined, "--cap-add=SYS_PTRACE") &&
			strings.Contains(joined, "seccomp=unconfined") {
			foundPtrace = true
		}
	}
	if !foundPtrace {
		t.Fatalf("expected grader container to include --cap-add=SYS_PTRACE and seccomp=unconfined, calls=%v", fx.calls)
	}
}

func TestBuildFileLockSerializesAndHonorsContextCancel(t *testing.T) {
	tag := "prismbench/task-flock-test:" + t.Name()
	unlock1, err := acquireBuildFileLock(context.Background(), tag)
	if err != nil {
		t.Fatalf("acquireBuildFileLock #1: %v", err)
	}

	// Second caller with short timeout must block and fail with DeadlineExceeded while #1 holds flock.
	ctxShort, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if unlock2, err := acquireBuildFileLock(ctxShort, tag); err == nil {
		unlock2()
		unlock1()
		t.Fatalf("expected second flock caller to block while lock is held")
	}

	// Third caller succeeds immediately after #1 releases flock.
	acquired := make(chan func(), 1)
	go func() {
		u, err := acquireBuildFileLock(context.Background(), tag)
		if err != nil {
			t.Errorf("acquireBuildFileLock #3: %v", err)
			return
		}
		acquired <- u
	}()
	time.Sleep(40 * time.Millisecond)
	unlock1()

	select {
	case unlock3 := <-acquired:
		unlock3()
	case <-time.After(2 * time.Second):
		t.Fatalf("expected third flock caller to acquire lock after release")
	}
}

func TestEnsureServiceImageUsesCrossProcessFlock(t *testing.T) {
	tag := "prismbench/compose-flock-test:" + strings.ToLower(t.Name())
	unlock, err := acquireBuildFileLock(context.Background(), tag)
	if err != nil {
		t.Fatalf("acquireBuildFileLock: %v", err)
	}

	var imageReady sync.Mutex
	ready := false
	builds := 0
	fx := &fakeDockerExec{}
	// Custom executor that flips imageCached once flock is released.
	customExec := dockerExecFunc(func(_ context.Context, args ...string) (string, string, int, error) {
		imageReady.Lock()
		defer imageReady.Unlock()
		if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
			if ready {
				return "{}", "", 0, nil
			}
			return "", "No such image", 1, os.ErrNotExist
		}
		if len(args) >= 1 && args[0] == "build" {
			builds++
			return "", "", 0, nil
		}
		return "", "", 0, nil
	})
	_ = fx
	mgr := NewManager(docker.NewClientWithExecutor(customExec), t.TempDir())

	done := make(chan error, 1)
	go func() {
		done <- mgr.ensureServiceImage(context.Background(), ComposeBuildSpec{
			Service:    "svc",
			Tag:        tag,
			ContextDir: t.TempDir(),
		})
	}()

	// While we hold the OS flock, ensureServiceImage must remain blocked and not build.
	time.Sleep(80 * time.Millisecond)
	imageReady.Lock()
	if builds != 0 {
		imageReady.Unlock()
		unlock()
		t.Fatalf("expected 0 builds while flock held, got %d", builds)
	}
	// Mark image as built by the other process before releasing the flock.
	ready = true
	imageReady.Unlock()
	unlock()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ensureServiceImage: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("ensureServiceImage did not finish after flock release")
	}
	imageReady.Lock()
	defer imageReady.Unlock()
	if builds != 0 {
		t.Fatalf("expected 0 duplicate docker builds after ImageExists re-check under flock, got %d", builds)
	}
}

type dockerExecFunc func(ctx context.Context, args ...string) (string, string, int, error)

func (f dockerExecFunc) Run(ctx context.Context, args ...string) (string, string, int, error) {
	return f(ctx, args...)
}

func TestRunOracleUsesDiskBackedWorkspaceTempDir(t *testing.T) {
	wsDir := t.TempDir()
	taskDir := filepath.Join(wsDir, "demo-oracle-disk")
	for _, sub := range []string{"environment", "tests", "solution"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"demo-oracle-disk\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)

	wantPrefix := filepath.Join(wsDir, "data", ".oracle-tmp", "prism-oracle-")
	var sawDiskBackedMount bool
	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			if strings.HasPrefix(verifierDir, wantPrefix) {
				sawDiskBackedMount = true
			}
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0}`), 0o644)
		},
	}

	mgr := NewManager(docker.NewClientWithExecutor(fx), wsDir)
	res, err := mgr.RunOracle(context.Background(), taskDir)
	if err != nil || !res.Passed {
		t.Fatalf("RunOracle: res=%+v err=%v", res, err)
	}
	if !sawDiskBackedMount {
		t.Fatalf("expected oracle temp dir under %q, not /tmp", wantPrefix)
	}
	entries, err := os.ReadDir(filepath.Join(wsDir, "data", ".oracle-tmp"))
	if err != nil {
		t.Fatalf("ReadDir .oracle-tmp: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 leaked oracle temp dirs, found %d", len(entries))
	}
}

func TestRunOracleRuntimeSecretsIsolationAndGraderInjection(t *testing.T) {
	wsDir := t.TempDir()
	taskDir := filepath.Join(wsDir, "demo-secrets-oracle")
	for _, sub := range []string{"environment", "tests", "solution"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"demo-secrets-oracle\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte(`
[runtime.secrets]
format = "flag{demo_{{hex:12}}}"
keys = ["FLAG_1", "FLAG_2"]

[runtime.secrets.overrides]
FLAG_2 = "flag{root_{{hex:12}}}"
`), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)

	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0}`), 0o644)
		},
	}

	mgr := NewManager(docker.NewClientWithExecutor(fx), wsDir)
	res, err := mgr.RunOracle(context.Background(), taskDir)
	if err != nil || !res.Passed {
		t.Fatalf("RunOracle: res=%+v err=%v", res, err)
	}

	var sawSolve, sawGrader bool
	for _, call := range fx.calls {
		if len(call) == 0 || call[0] != "run" {
			continue
		}
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "oracle-solve") {
			sawSolve = true
			for _, forbidden := range []string{"FLAG_1=", "FLAG_2=", "PRISM_SECRETS_FILE", "secrets.json"} {
				if strings.Contains(joined, forbidden) {
					t.Fatalf("ISOLATION VIOLATION: oracle-solve received %q: %s", forbidden, joined)
				}
			}
		}
		if strings.Contains(joined, "isolated-grader") {
			sawGrader = true
			for _, required := range []string{
				"FLAG_1=flag{demo_",
				"FLAG_2=flag{root_",
				"FLAG_1_SHA256=",
				"FLAG_2_SHA256=",
				"PRISM_SECRETS_FILE=/run/prism-secrets/secrets.json",
				":/run/prism-secrets/secrets.json:ro",
			} {
				if !strings.Contains(joined, required) {
					t.Fatalf("isolated-grader missing %q: %s", required, joined)
				}
			}
		}
	}
	if !sawSolve || !sawGrader {
		t.Fatalf("expected both solve and grader runs, sawSolve=%v sawGrader=%v", sawSolve, sawGrader)
	}
}

func TestResolveTaskBenchpodNeedsRootfsEnablesModeB(t *testing.T) {
	taskDir := filepath.Join(t.TempDir(), "kali-range")
	if err := os.MkdirAll(filepath.Join(taskDir, "environment"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"kali-range\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[benchpod]\nneeds_rootfs = true\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM debian:bookworm-slim\n"), 0o644)

	mgr := NewManager(docker.NewClientWithExecutor(&fakeDockerExec{}), "")
	handle, err := mgr.ResolveTask(taskDir)
	if err != nil {
		t.Fatalf("ResolveTask: %v", err)
	}
	if handle.BenchPodMode != BenchPodModeInjectHarness {
		t.Fatalf("expected [benchpod] needs_rootfs = true to enable %q, got %q", BenchPodModeInjectHarness, handle.BenchPodMode)
	}
}
