package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestUniversalEvalObservationMaterializationAndArenaNonClobber(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()
	ctx := context.Background()

	// Register a benchmark with gated optimization EvaluationSpec + human evaluator
	baseline := 1.0
	bench := &domain.Asset{
		ID:   "opt-bench",
		Kind: domain.AssetKindBenchmark,
		Name: "Opt Bench",
		Spec: map[string]any{
			"evaluation": &domain.EvaluationSpec{
				PrimaryMetric: "speedup",
				Metrics: map[string]domain.EvalMetricSpec{
					"correct": {Kind: "bool", IsGate: true},
					"speedup": {Kind: "number", Unit: "x", Direction: "higher", Baseline: &baseline},
				},
				Evaluators: []domain.EvaluatorSpec{
					{ID: "human-review", Type: "human", Trigger: "manual"},
				},
			},
		},
	}
	if err := srv.store.UpsertAsset(ctx, bench); err != nil {
		t.Fatalf("UpsertAsset: %v", err)
	}

	now := time.Now().UTC()
	job := &domain.Job{
		ID:          "job_ueval",
		Name:        "universal-eval-api-test",
		Status:      domain.StatusCompleted,
		Mode:        "docker",
		TotalTrials: 2,
		CreatedAt:   now,
	}
	trA := domain.Trial{
		ID:       "tr_a",
		JobID:    job.ID,
		GroupKey: "model=m1",
		Status:   domain.StatusCompleted,
		Axes:     map[string]string{"model": "m1", "benchmark": "opt-bench"},
		Reward:   &domain.Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}},
	}
	trB := domain.Trial{
		ID:       "tr_b",
		JobID:    job.ID,
		GroupKey: "model=m2",
		Status:   domain.StatusCompleted,
		Axes:     map[string]string{"model": "m2", "benchmark": "opt-bench"},
		Reward:   &domain.Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}},
	}
	if err := srv.store.CreateJob(ctx, job, []domain.Trial{trA, trB}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	// 1. POST observation with bare JSON primitives -> recomputeTrialReward materializes Status="evaluated"
	obsBody := `{"source":"script","evaluator_id":"harbor_script","input_scope":"environment","metrics":{"correct":true,"speedup":2.41,"error_class":"none"}}`
	rec := doReq(h, http.MethodPost, "/api/v1/trials/tr_a/observations", strings.NewReader(obsBody), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create observation failed: %d %s", rec.Code, rec.Body.String())
	}

	gotA, err := srv.store.GetTrial(ctx, "tr_a")
	if err != nil || gotA == nil || gotA.Reward == nil {
		t.Fatalf("GetTrial tr_a: %+v err=%v", gotA, err)
	}
	if gotA.Reward.Status != "evaluated" || gotA.Reward.Passed || gotA.Reward.Score != 2.41 || gotA.Reward.PrimaryMetric != "speedup" {
		t.Fatalf("expected tr_a materialized as evaluated (score=2.41), got %+v", gotA.Reward)
	}

	// 2. Submit Arena comparison (B wins over A):
	//    - tr_b (pending_evaluation) MUST transition to Status="evaluated" (Passed=false, NOT "pass"!)
	//    - tr_a MUST keep its materialized speedup=2.41 and Status="evaluated" (NEVER overwritten with "fail"/score=0!)
	cmpBody, _ := json.Marshal(map[string]any{
		"mode":       "pairwise",
		"judge_kind": "human",
		"blind":      true,
		"trial_a_id": "tr_a",
		"trial_b_id": "tr_b",
		"winner":     "b",
	})
	cmpRec := doReq(h, http.MethodPost, "/api/v1/jobs/job_ueval/comparisons", bytes.NewReader(cmpBody), "application/json")
	if cmpRec.Code != http.StatusCreated {
		t.Fatalf("create comparison failed: %d %s", cmpRec.Code, cmpRec.Body.String())
	}

	gotA2, _ := srv.store.GetTrial(ctx, "tr_a")
	gotB2, _ := srv.store.GetTrial(ctx, "tr_b")
	if gotA2.Reward.Status != "evaluated" || gotA2.Reward.Score != 2.41 || gotA2.Reward.Passed {
		t.Fatalf("Arena comparison must NOT clobber tr_a reward: got %+v", gotA2.Reward)
	}
	if gotB2.Reward.Status != "evaluated" || gotB2.Reward.Passed {
		t.Fatalf("Arena comparison must transition pending tr_b to evaluated (not pass/fail): got %+v", gotB2.Reward)
	}

	// 3. Job summary counters reflect 2 evaluated trials and 0 binary trials
	gotJob, _ := srv.store.GetJob(ctx, job.ID)
	if gotJob.EvaluatedTrials != 2 || gotJob.BinaryTrials != 0 || gotJob.PassedTrials != 0 {
		t.Fatalf("unexpected job counters: evaluated=%d binary=%d passed=%d", gotJob.EvaluatedTrials, gotJob.BinaryTrials, gotJob.PassedTrials)
	}

	// 4. trialNeedsHumanEval recognizes [evaluation.evaluators] type="human" even on an already-passed trial
	passedTrial := domain.Trial{ID: "tr_x", Reward: &domain.Reward{Passed: true, Status: "pass"}}
	if !trialNeedsHumanEval(passedTrial, nil, domain.BenchmarkEvaluationSpec(bench)) {
		t.Fatalf("expected trialNeedsHumanEval=true when evalSpec declares human evaluator")
	}
}

func TestBuildTrialsCSVUniversalMetricsAndNullablePassed(t *testing.T) {
	trials := []domain.Trial{
		{
			ID:     "tr_pass",
			JobID:  "job_1",
			Status: domain.StatusCompleted,
			Axes:   map[string]string{"model": "m1"},
			Reward: &domain.Reward{
				Passed: true,
				Score:  1.0,
				Status: "pass",
				Metrics: map[string]domain.MetricValue{
					"correct": domain.BoolMetric(true),
					"speedup": domain.NumberMetric(2.5),
				},
			},
		},
		{
			ID:     "tr_eval",
			JobID:  "job_1",
			Status: domain.StatusCompleted,
			Axes:   map[string]string{"model": "m2"},
			Reward: &domain.Reward{
				Passed: false,
				Score:  3.1,
				Status: "evaluated",
				Metrics: map[string]domain.MetricValue{
					"correct":     domain.BoolMetric(true),
					"speedup":     domain.NumberMetric(3.1),
					"error_class": domain.CategoryMetric("none"),
				},
			},
		},
		{
			ID:     "tr_pending",
			JobID:  "job_1",
			Status: domain.StatusCompleted,
			Axes:   map[string]string{"model": "m3"},
			Reward: &domain.Reward{
				Passed: false,
				Score:  0,
				Status: "pending_evaluation",
			},
		},
	}

	rawCSV, err := buildTrialsCSV(trials)
	if err != nil {
		t.Fatalf("buildTrialsCSV: %v", err)
	}
	rows, err := csv.NewReader(bytes.NewReader(rawCSV)).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("expected 4 rows, got %d", len(rows))
	}
	idx := map[string]int{}
	for i, h := range rows[0] {
		idx[h] = i
	}
	for _, col := range []string{"passed", "reward_status", "metric.correct", "metric.error_class", "metric.speedup"} {
		if _, ok := idx[col]; !ok {
			t.Fatalf("missing expected CSV column %q in headers %v", col, rows[0])
		}
	}
	if rows[1][idx["passed"]] != "true" || rows[1][idx["metric.speedup"]] != "2.5" {
		t.Fatalf("unexpected row 1 (pass): %v", rows[1])
	}
	if rows[2][idx["passed"]] != "" || rows[2][idx["reward_status"]] != "evaluated" || rows[2][idx["metric.speedup"]] != "3.1" || rows[2][idx["metric.error_class"]] != "none" {
		t.Fatalf("unexpected row 2 (evaluated): %v", rows[2])
	}
	if rows[3][idx["passed"]] != "" || rows[3][idx["reward_status"]] != "pending_evaluation" {
		t.Fatalf("unexpected row 3 (pending_evaluation): %v", rows[3])
	}
}
