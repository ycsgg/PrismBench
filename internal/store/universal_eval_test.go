package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestUniversalEvalImportProjectAndRetryComparisons(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "universal_v2.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver != 5 {
		t.Fatalf("expected schema version 5, got %d (err=%v)", ver, err)
	}

	// 1. Test ImportJobBundle preserves evaluator_id, input_scope, milestones_json and binds attempt_id
	now := time.Now().UTC()
	val := 50.0
	ms := int64(12345)
	bundle := &ImportedJobBundle{
		Job: &domain.Job{
			ID:        "job_imp",
			Name:      "imported-universal",
			Status:    domain.StatusCompleted,
			Mode:      "docker",
			CreatedAt: now,
		},
		Trials: []domain.Trial{
			{ID: "tr_pass", JobID: "job_imp", GroupKey: "g1", Status: domain.StatusCompleted, Axes: map[string]string{"benchmark": "b1"}, Reward: &domain.Reward{Passed: true, Score: 1.0, Status: "pass"}},
			{ID: "tr_fail", JobID: "job_imp", GroupKey: "g1", Status: domain.StatusCompleted, Axes: map[string]string{"benchmark": "b1"}, Reward: &domain.Reward{Passed: false, Score: 0.0, Status: "fail"}},
			{ID: "tr_eval", JobID: "job_imp", GroupKey: "g2", Status: domain.StatusCompleted, Axes: map[string]string{"benchmark": "b1"}, Reward: &domain.Reward{Passed: false, Score: 2.5, Status: "evaluated"}},
			{ID: "tr_pend", JobID: "job_imp", GroupKey: "g3", Status: domain.StatusCompleted, Axes: map[string]string{"benchmark": "b1"}, Reward: &domain.Reward{Passed: false, Score: 0.0, Status: "pending_evaluation"}},
			{ID: "tr_err", JobID: "job_imp", GroupKey: "g4", Status: domain.StatusFailed, Axes: map[string]string{"benchmark": "b1"}},
		},
		Observations: []domain.Observation{
			{
				ID:          "obs_imp_1",
				TrialID:     "tr_eval",
				JobID:       "job_imp",
				Source:      "script",
				JudgeID:     "harbor-test-sh",
				EvaluatorID: "harbor_script",
				InputScope:  "environment",
				Metrics: map[string]domain.MetricValue{
					"correct": domain.BoolMetric(true),
					"speedup": domain.NumberMetric(2.5),
				},
				Milestones: []domain.MilestoneResult{
					{ID: "stage1", Label: "Stage 1", Group: "net", Order: 1, Achieved: true, Value: &val, AchievedAtMS: &ms},
				},
				Rationale: "ok",
				CreatedAt: now,
			},
		},
		Comparisons: []domain.Comparison{
			{ID: "cmp_pair", JobID: "job_imp", TaskID: "b1", Mode: "pairwise", JudgeKind: "human", TrialAID: "tr_eval", TrialBID: "tr_pend", Winner: "a", CreatedAt: now},
			{ID: "cmp_rank", JobID: "job_imp", TaskID: "b1", Mode: "ranking", JudgeKind: "human", Ranking: []string{"tr_eval", "tr_pass", "tr_pend"}, CreatedAt: now},
			{ID: "cmp_other", JobID: "job_imp", TaskID: "b1", Mode: "pairwise", JudgeKind: "human", TrialAID: "tr_pass", TrialBID: "tr_fail", Winner: "a", CreatedAt: now},
		},
	}
	if err := st.ImportJobBundle(ctx, bundle); err != nil {
		t.Fatalf("ImportJobBundle: %v", err)
	}

	gotObs, err := st.ListObservationsByTrial(ctx, "tr_eval", "")
	if err != nil || len(gotObs) != 1 {
		t.Fatalf("ListObservationsByTrial imported: %+v err=%v", gotObs, err)
	}
	if gotObs[0].EvaluatorID != "harbor_script" || gotObs[0].InputScope != "environment" || len(gotObs[0].Milestones) != 1 || gotObs[0].Milestones[0].ID != "stage1" || *gotObs[0].Milestones[0].AchievedAtMS != 12345 {
		t.Fatalf("imported observation lost columns: %+v", gotObs[0])
	}
	att1ID := gotObs[0].AttemptID
	if att1ID == "" {
		t.Fatalf("expected imported observation auto-bound to attempt_id")
	}

	// 2. Projected Job distinguishes BinaryTrials (2: pass+fail), PassedTrials (1), EvaluatedTrials (3: pass+fail+evaluated), FailedTrials (1)
	projJob, err := st.GetJob(ctx, "job_imp")
	if err != nil || projJob == nil {
		t.Fatalf("GetJob: %v", err)
	}
	if projJob.TotalTrials != 5 || projJob.CompletedTrials != 5 || projJob.PassedTrials != 1 || projJob.FailedTrials != 1 || projJob.BinaryTrials != 2 || projJob.EvaluatedTrials != 3 {
		t.Fatalf("unexpected projected job counters: total=%d completed=%d passed=%d failed=%d binary=%d evaluated=%d",
			projJob.TotalTrials, projJob.CompletedTrials, projJob.PassedTrials, projJob.FailedTrials, projJob.BinaryTrials, projJob.EvaluatedTrials)
	}

	// 3. CountComparisonsForTrial counts both pairwise and ranking matches
	cnt, err := st.CountComparisonsForTrial(ctx, "job_imp", "tr_eval")
	if err != nil || cnt != 2 {
		t.Fatalf("CountComparisonsForTrial(tr_eval) = %d (err=%v), want 2", cnt, err)
	}

	// 4. CreateRetryAttempt clears stale pairwise AND ranking comparisons for tr_eval without deleting cmp_other,
	// while keeping Attempt #1's observation completely intact!
	if _, err := st.CreateRetryAttempt(ctx, "tr_eval", domain.AttemptTriggerManualRetry); err != nil {
		t.Fatalf("CreateRetryAttempt: %v", err)
	}
	remainingCmps, err := st.ListComparisonsByJob(ctx, "job_imp")
	if err != nil {
		t.Fatalf("ListComparisonsByJob: %v", err)
	}
	if len(remainingCmps) != 1 || remainingCmps[0].ID != "cmp_other" {
		t.Fatalf("expected only unrelated cmp_other to remain after retry, got %+v", remainingCmps)
	}

	// Default observation query now filters to Attempt #2 (empty), while Attempt #1 observation is still queryable by att1ID!
	activeObs, err := st.ListObservationsByTrial(ctx, "tr_eval", "")
	if err != nil || len(activeObs) != 0 {
		t.Fatalf("expected 0 observations on new Attempt #2, got %+v err=%v", activeObs, err)
	}
	histObs, err := st.ListObservationsByTrial(ctx, "tr_eval", att1ID)
	if err != nil || len(histObs) != 1 || histObs[0].ID != "obs_imp_1" {
		t.Fatalf("expected Attempt #1 observation preserved intact, got %+v err=%v", histObs, err)
	}
}
