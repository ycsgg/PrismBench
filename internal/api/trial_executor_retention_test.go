package api

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/runtime"
)

type retentionStubRunner struct {
	runFn func(ctx context.Context, job *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl) (*execution.TrialRunResult, error)
}

func (r *retentionStubRunner) RunTrial(
	ctx context.Context,
	job *domain.Job,
	trial *domain.Trial,
	ctrl *execution.TrialControl,
	_ func(domain.TraceEvent),
) (*execution.TrialRunResult, error) {
	return r.runFn(ctx, job, trial, ctrl)
}

func seedFakeTrialWorkspace(t *testing.T, trialDir string) {
	t.Helper()
	files := map[string]string{
		filepath.Join(trialDir, "workspace", "exploit.py"):                  "print('ok')\n",
		filepath.Join(trialDir, "workspace", "node_modules", "pkg", "a.js"): "module.exports = 1;\n",
		filepath.Join(trialDir, "harness-state", "session.jsonl"):           `{"turn":1}` + "\n",
		filepath.Join(trialDir, "deliverables", "report.md"):                "# Report\n",
	}
	for p, content := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
}

func TestRunSingleTrialRetentionSkipsPausedAndPrunesTerminal(t *testing.T) {
	runner := &retentionStubRunner{}
	_, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_ret_1", 1, domain.PreemptionPolicy{}, []string{"tr_ret_1"})
	trial := &trials[0]
	trialDir := sched.artifacts.TrialDir(job.ID, trial.ID)

	// 1. Cold-swap preemption (StatusPaused): MUST NOT prune workspace/ or harness-state/!
	runner.runFn = func(_ context.Context, _ *domain.Job, tr *domain.Trial, _ *execution.TrialControl) (*execution.TrialRunResult, error) {
		seedFakeTrialWorkspace(t, tr.ArtifactDir)
		return &execution.TrialRunResult{DurationMS: 50}, execution.ErrTrialPreempted
	}
	var liveMu sync.Mutex
	var frozenDur time.Duration
	ctrl := execution.NewTrialControl(0, 5, nil, nil, nil, nil)
	ctrl.RequestPause(execution.PauseReasonTimeSlice)

	preempted := sched.runSingleTrial(context.Background(), job, trial, &liveMu, &frozenDur, ctrl, runner, nil)
	if !preempted {
		t.Fatalf("expected preempted=true on ErrTrialPreempted")
	}
	if trial.Status != domain.StatusPaused {
		t.Fatalf("expected StatusPaused, got %q", trial.Status)
	}
	for _, mustKeep := range []string{
		filepath.Join(trialDir, "workspace", "node_modules", "pkg", "a.js"),
		filepath.Join(trialDir, "harness-state", "session.jsonl"),
		filepath.Join(trialDir, "workspace", "exploit.py"),
	} {
		if _, err := os.Lstat(mustKeep); err != nil {
			t.Fatalf("cold-swapped trial MUST preserve %s, got err: %v", mustKeep, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(trialDir, "workspace", runtime.PrunedManifestFilename)); !os.IsNotExist(err) {
		t.Fatalf("cold-swapped trial MUST NOT write .pruned_manifest.json")
	}

	// 2. Terminal completion (default policy = compact): MUST prune node_modules & harness-state, keep exploit.py, deliverables, reward.json!
	runner.runFn = func(_ context.Context, _ *domain.Job, _ *domain.Trial, _ *execution.TrialControl) (*execution.TrialRunResult, error) {
		return &execution.TrialRunResult{
			DurationMS: 100,
			Reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
		}, nil
	}
	ctrl2 := execution.NewTrialControl(1, 5, nil, nil, nil, nil)
	preempted = sched.runSingleTrial(context.Background(), job, trial, &liveMu, &frozenDur, ctrl2, runner, nil)
	if preempted {
		t.Fatalf("expected preempted=false on terminal completion")
	}
	if trial.Status != domain.StatusCompleted {
		t.Fatalf("expected StatusCompleted, got %q", trial.Status)
	}
	for _, mustDelete := range []string{
		filepath.Join(trialDir, "workspace", "node_modules"),
		filepath.Join(trialDir, "harness-state"),
	} {
		if _, err := os.Lstat(mustDelete); !os.IsNotExist(err) {
			t.Fatalf("terminal compact trial should have pruned %s, err=%v", mustDelete, err)
		}
	}
	for _, mustKeep := range []string{
		filepath.Join(trialDir, "workspace", "exploit.py"),
		filepath.Join(trialDir, "workspace", runtime.PrunedManifestFilename),
		filepath.Join(trialDir, "deliverables", "report.md"),
		filepath.Join(trialDir, "reward.json"),
	} {
		if _, err := os.Lstat(mustKeep); err != nil {
			t.Fatalf("terminal compact trial should preserve %s, err=%v", mustKeep, err)
		}
	}
}

func TestRunSingleTrialRetentionKeepAll(t *testing.T) {
	runner := &retentionStubRunner{}
	_, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_ret_keep", 1, domain.PreemptionPolicy{}, []string{"tr_ret_keep"})
	job.Manifest.WorkspaceRetention = domain.WorkspaceRetentionKeepAll
	trial := &trials[0]
	trialDir := sched.artifacts.TrialDir(job.ID, trial.ID)

	runner.runFn = func(_ context.Context, _ *domain.Job, tr *domain.Trial, _ *execution.TrialControl) (*execution.TrialRunResult, error) {
		seedFakeTrialWorkspace(t, tr.ArtifactDir)
		return &execution.TrialRunResult{
			DurationMS: 100,
			Reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
		}, nil
	}

	var liveMu sync.Mutex
	var frozenDur time.Duration
	preempted := sched.runSingleTrial(context.Background(), job, trial, &liveMu, &frozenDur, nil, runner, nil)
	if preempted {
		t.Fatalf("expected preempted=false")
	}
	for _, mustKeep := range []string{
		filepath.Join(trialDir, "workspace", "node_modules", "pkg", "a.js"),
		filepath.Join(trialDir, "harness-state", "session.jsonl"),
		filepath.Join(trialDir, "workspace", "exploit.py"),
	} {
		if _, err := os.Lstat(mustKeep); err != nil {
			t.Fatalf("keep_all policy should preserve %s, err=%v", mustKeep, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(trialDir, "workspace", runtime.PrunedManifestFilename)); !os.IsNotExist(err) {
		t.Fatalf("keep_all policy should not create .pruned_manifest.json")
	}
}
