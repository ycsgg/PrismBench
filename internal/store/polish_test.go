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
		ID:        "job_rep3",
		Name:      "repeats-3-ablation",
		Status:    domain.StatusCompleted,
		Mode:      "docker",
		CreatedAt: now,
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
	loadedJob, err := st.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	loadedTrials, err := st.ListTrialsByJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("ListTrialsByJob: %v", err)
	}
	report := analytics.ComputeAblation(loadedJob, loadedTrials, nil, nil)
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
	singleJob := &domain.Job{ID: "job_rep1", Name: "single", Status: domain.StatusCompleted, Mode: "docker", CreatedAt: now, Manifest: &domain.ManifestLock{Repeats: 1}}
	singleTrials := []domain.Trial{{ID: "s1", JobID: singleJob.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: true, Score: 1}}}
	if err := st.CreateJob(ctx, singleJob, singleTrials); err != nil {
		t.Fatalf("CreateJob single: %v", err)
	}
	loadedSingleJob, _ := st.GetJob(ctx, singleJob.ID)
	loadedSingle, err := st.ListTrialsByJob(ctx, singleJob.ID)
	if err != nil {
		t.Fatalf("ListTrialsByJob single: %v", err)
	}
	singleRep := analytics.ComputeAblation(loadedSingleJob, loadedSingle, nil, nil)
	if singleRep == nil {
		t.Fatalf("ComputeAblation single returned nil")
	}
	if singleRep.Groups[0].PassAtK != nil || singleRep.Overall.PassAtK != nil {
		t.Fatalf("expected PassAtK=nil for single repeat job, got group=%v overall=%v", singleRep.Groups[0].PassAtK, singleRep.Overall.PassAtK)
	}
}

func TestListJobsNeedingReconcile(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "reconcile.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()

	// 1. Terminal completed job -> excluded.
	_ = st.CreateJob(ctx, &domain.Job{ID: "job_done", Name: "done", CreatedAt: now}, []domain.Trial{
		{ID: "t_done", Status: domain.StatusCompleted, Reward: &domain.Reward{Passed: true, Score: 1}},
	})

	// 2. Active job with pending trial -> included.
	_ = st.CreateJob(ctx, &domain.Job{ID: "job_active", Name: "active", CreatedAt: now.Add(time.Second)}, []domain.Trial{
		{ID: "t_pend", Status: domain.StatusPending},
	})

	// 3. Failed job WITHOUT auto_retry_errors -> excluded.
	_ = st.CreateJob(ctx, &domain.Job{ID: "job_failed_no_retry", Name: "failed", CreatedAt: now.Add(2 * time.Second)}, []domain.Trial{
		{ID: "t_fail1", Status: domain.StatusFailed},
	})

	// 4. Failed job WITH auto_retry_errors (max=1) and 0 auto retries -> included until exhausted.
	_ = st.CreateJob(ctx, &domain.Job{
		ID:        "job_auto_retry",
		Name:      "auto-retry",
		CreatedAt: now.Add(3 * time.Second),
		Manifest:  &domain.ManifestLock{Preemption: domain.PreemptionPolicy{AutoRetryErrors: true, MaxErrorRetries: 1}},
	}, []domain.Trial{
		{ID: "t_fail2", Status: domain.StatusFailed},
	})

	needing, err := st.ListJobsNeedingReconcile(ctx)
	if err != nil {
		t.Fatalf("ListJobsNeedingReconcile: %v", err)
	}
	gotIDs := map[string]bool{}
	for _, j := range needing {
		gotIDs[j.ID] = true
	}
	if !gotIDs["job_active"] || !gotIDs["job_auto_retry"] || gotIDs["job_done"] || gotIDs["job_failed_no_retry"] {
		t.Fatalf("unexpected jobs needing reconcile: %+v", gotIDs)
	}

	// After 1 auto-retry fails, job_auto_retry is exhausted and excluded!
	att2, err := st.CreateRetryAttempt(ctx, "t_fail2", domain.AttemptTriggerAutoRetry)
	if err != nil {
		t.Fatalf("CreateRetryAttempt auto: %v", err)
	}
	if _, err := st.FinalizeAttempt(ctx, att2.ID, AttemptFinalization{State: domain.AttemptStateFailed, FinishedAt: now.Add(5 * time.Second)}); err != nil {
		t.Fatalf("FinalizeAttempt att2: %v", err)
	}

	needing2, err := st.ListJobsNeedingReconcile(ctx)
	if err != nil {
		t.Fatalf("ListJobsNeedingReconcile #2: %v", err)
	}
	if len(needing2) != 1 || needing2[0].ID != "job_active" {
		t.Fatalf("expected only job_active after auto_retry exhausted, got %+v", needing2)
	}
}
