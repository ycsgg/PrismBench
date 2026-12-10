package store

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/domain"
)

func TestComputeAblationPassAtKAndRepeatStdDev(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	job := &domain.Job{
		ID:          "job_rep3",
		Name:        "repeats-3-ablation",
		Status:      domain.StatusCompleted,
		Mode:        "docker",
		TotalTrials: 6,
		CreatedAt:   now,
		Manifest: &domain.ManifestLock{
			Repeats:   3,
			AxesOrder: []string{"model", "benchmark"},
		},
	}

	// 2 tasks × 3 repeats under same group_key:
	// task-a: rep 1 PASS, rep 2 FAIL, rep 3 FAIL -> Pass@3 = 1.0
	// task-b: rep 1 FAIL, rep 2 FAIL, rep 3 FAIL -> Pass@3 = 0.0
	// Group Pass@1 = 1/6 (0.1667), Group Pass@3 = 0.5, Repeat pass rates = [0.5, 0.0, 0.0] -> stddev > 0
	trials := []domain.Trial{
		{ID: "t1", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: true, Score: 1.0}, DurationMS: 1000, CostNative: 0.10, Currency: "USD"},
		{ID: "t2", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 2, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 2000, CostNative: 0.20, Currency: "USD"},
		{ID: "t3", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 3, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 3000, CostNative: 0.30, Currency: "USD"},
		{ID: "t4", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-b"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 1000, CostNative: 0.10, Currency: "USD"},
		{ID: "t5", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 2, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-b"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 2000, CostNative: 0.20, Currency: "USD"},
		{ID: "t6", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 3, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-b"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 3000, CostNative: 0.30, Currency: "USD"},
	}

	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	loadedTrials, err := st.ListTrialsByJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("ListTrialsByJob: %v", err)
	}
	report := analytics.ComputeAblation(job, loadedTrials, nil, nil)
	if report == nil {
		t.Fatalf("ComputeAblation returned nil")
	}
	if len(report.Groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(report.Groups))
	}
	g := report.Groups[0]
	if g.Repeats != 3 || g.UniqueTasks != 2 {
		t.Fatalf("expected repeats=3 unique_tasks=2, got repeats=%d unique_tasks=%d", g.Repeats, g.UniqueTasks)
	}
	if g.PassAtK == nil || math.Abs(*g.PassAtK-0.5) > 0.001 {
		t.Fatalf("expected group pass_at_k=0.5, got %v", g.PassAtK)
	}
	if g.PassRateStdDev == nil || *g.PassRateStdDev <= 0 {
		t.Fatalf("expected non-zero pass_rate_std_dev, got %v", g.PassRateStdDev)
	}
	if g.DurationStdDevMS <= 0 || g.CostStdDevNative <= 0 {
		t.Fatalf("expected non-zero duration/cost stddev, got dur=%v cost=%v", g.DurationStdDevMS, g.CostStdDevNative)
	}
	if report.Overall.PassAtK == nil || math.Abs(*report.Overall.PassAtK-0.5) > 0.001 {
		t.Fatalf("expected overall pass_at_k=0.5, got %v", report.Overall.PassAtK)
	}

	// Single-repeat job must keep PassAtK == nil
	singleJob := &domain.Job{ID: "job_rep1", Name: "single", Status: domain.StatusCompleted, Mode: "docker", TotalTrials: 1, CreatedAt: now, Manifest: &domain.ManifestLock{Repeats: 1}}
	singleTrials := []domain.Trial{{ID: "s1", JobID: singleJob.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: true, Score: 1}}}
	if err := st.CreateJob(ctx, singleJob, singleTrials); err != nil {
		t.Fatalf("CreateJob single: %v", err)
	}
	loadedSingle, err := st.ListTrialsByJob(ctx, singleJob.ID)
	if err != nil {
		t.Fatalf("ListTrialsByJob single: %v", err)
	}
	singleRep := analytics.ComputeAblation(singleJob, loadedSingle, nil, nil)
	if singleRep == nil {
		t.Fatalf("ComputeAblation single returned nil")
	}
	if singleRep.Groups[0].PassAtK != nil || singleRep.Overall.PassAtK != nil {
		t.Fatalf("expected PassAtK=nil for single repeat job, got group=%v overall=%v", singleRep.Groups[0].PassAtK, singleRep.Overall.PassAtK)
	}
}

func TestRecoverInterruptedRuns(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	doneJob := &domain.Job{ID: "job_done", Name: "already-done", Status: domain.StatusCompleted, Mode: "docker", TotalTrials: 1, CompletedTrials: 1, PassedTrials: 1, CreatedAt: now}
	doneTrials := []domain.Trial{{ID: "td1", JobID: doneJob.ID, Status: domain.StatusCompleted, Reward: &domain.Reward{Passed: true, Score: 1}}}
	if err := st.CreateJob(ctx, doneJob, doneTrials); err != nil {
		t.Fatalf("CreateJob done: %v", err)
	}

	stuckJob := &domain.Job{ID: "job_stuck", Name: "crashed-mid-run", Status: domain.StatusRunning, Mode: "docker", TotalTrials: 4, CreatedAt: now}
	stuckTrials := []domain.Trial{
		{ID: "ts1", JobID: stuckJob.ID, Status: domain.StatusCompleted, Reward: &domain.Reward{Passed: true, Score: 1}},
		{ID: "ts2", JobID: stuckJob.ID, Status: domain.StatusRunning},
		{ID: "ts3", JobID: stuckJob.ID, Status: domain.StatusGrading},
		{ID: "ts4", JobID: stuckJob.ID, Status: domain.StatusPending},
	}
	if err := st.CreateJob(ctx, stuckJob, stuckTrials); err != nil {
		t.Fatalf("CreateJob stuck: %v", err)
	}

	rec, err := st.RecoverInterruptedRuns(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedRuns: %v", err)
	}
	if len(rec.RecoveredJobs) != 1 || rec.RecoveredJobs[0] != "job_stuck" {
		t.Fatalf("expected recovered_jobs=[job_stuck], got %+v", rec.RecoveredJobs)
	}
	if rec.RecoveredTrials != 3 {
		t.Fatalf("expected 3 recovered zombie trials, got %d", rec.RecoveredTrials)
	}

	// Done job must remain untouched
	gotDone, _ := st.GetJob(ctx, doneJob.ID)
	if gotDone.Status != domain.StatusCompleted {
		t.Fatalf("expected job_done unchanged, got %s", gotDone.Status)
	}

	// Stuck job must be marked failed with 1 passed and 3 failed trials
	gotStuck, _ := st.GetJob(ctx, stuckJob.ID)
	if gotStuck.Status != domain.StatusFailed || gotStuck.PassedTrials != 1 || gotStuck.FailedTrials != 3 {
		t.Fatalf("unexpected recovered job state: %+v", gotStuck)
	}
	gotTrials, _ := st.ListTrialsByJob(ctx, stuckJob.ID)
	for _, tr := range gotTrials {
		if tr.ID == "ts1" {
			if tr.Status != domain.StatusCompleted {
				t.Fatalf("expected ts1 to remain completed, got %s", tr.Status)
			}
		} else {
			if tr.Status != domain.StatusFailed || tr.Error == "" || tr.FinishedAt == nil {
				t.Fatalf("expected zombie trial %s failed with error+finished_at, got %+v", tr.ID, tr)
			}
		}
	}

	// Running recovery a second time is a no-op
	rec2, err := st.RecoverInterruptedRuns(ctx)
	if err != nil {
		t.Fatalf("second RecoverInterruptedRuns: %v", err)
	}
	if len(rec2.RecoveredJobs) != 0 || rec2.RecoveredTrials != 0 {
		t.Fatalf("expected idempotent 0 recovery on second call, got %+v", rec2)
	}
}

func TestRecoverInterruptedRunsPreservesColdPausedJobs(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "durable_pause.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()

	// 1. Cleanly paused job with cold-swapped paused trial + pending trial + completed trial -> MUST survive restart!
	coldJob := &domain.Job{ID: "job_cold_paused", Name: "cold-paused", Status: domain.StatusPaused, Mode: "docker", TotalTrials: 3, CreatedAt: now}
	coldTrials := []domain.Trial{
		{ID: "tc1", JobID: coldJob.ID, Status: domain.StatusCompleted, Reward: &domain.Reward{Passed: true, Score: 1}},
		{
			ID: "tc2", JobID: coldJob.ID, Status: domain.StatusPaused,
			Runtime: &domain.TrialRuntimeState{PauseCount: 2, ColdSwapCount: 2, SwapMode: "cold_swap"},
		},
		{ID: "tc3", JobID: coldJob.ID, Status: domain.StatusPending},
	}
	if err := st.CreateJob(ctx, coldJob, coldTrials); err != nil {
		t.Fatalf("CreateJob cold: %v", err)
	}

	// 2. Paused job with a hot-frozen trial -> container cannot survive restart -> MUST be recovered as failed!
	hotJob := &domain.Job{ID: "job_hot_paused", Name: "hot-paused", Status: domain.StatusPaused, Mode: "docker", TotalTrials: 1, CreatedAt: now}
	hotTrials := []domain.Trial{
		{
			ID: "th1", JobID: hotJob.ID, Status: domain.StatusPaused,
			Runtime: &domain.TrialRuntimeState{PauseCount: 1, SwapMode: "hot_freeze", FrozenMemoryMB: 512},
		},
	}
	if err := st.CreateJob(ctx, hotJob, hotTrials); err != nil {
		t.Fatalf("CreateJob hot: %v", err)
	}

	rec, err := st.RecoverInterruptedRuns(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedRuns: %v", err)
	}
	if len(rec.RecoveredJobs) != 1 || rec.RecoveredJobs[0] != hotJob.ID || rec.RecoveredTrials != 1 {
		t.Fatalf("expected only hot-frozen job recovered, got %+v", rec)
	}

	gotCold, _ := st.GetJob(ctx, coldJob.ID)
	if gotCold.Status != domain.StatusPaused {
		t.Fatalf("expected cold-paused job preserved as paused, got %s", gotCold.Status)
	}
	gotTC2, _ := st.GetTrial(ctx, "tc2")
	gotTC3, _ := st.GetTrial(ctx, "tc3")
	if gotTC2.Status != domain.StatusPaused || gotTC2.Runtime == nil || gotTC2.Runtime.ColdSwapCount != 2 {
		t.Fatalf("expected tc2 preserved as paused with ColdSwapCount=2, got %+v", gotTC2)
	}
	if gotTC3.Status != domain.StatusPending {
		t.Fatalf("expected tc3 preserved as pending, got %s", gotTC3.Status)
	}

	gotHot, _ := st.GetJob(ctx, hotJob.ID)
	gotTH1, _ := st.GetTrial(ctx, "th1")
	if gotHot.Status != domain.StatusFailed || gotTH1.Status != domain.StatusFailed {
		t.Fatalf("expected hot-frozen job/trial recovered as failed, got job=%s trial=%s", gotHot.Status, gotTH1.Status)
	}
}
