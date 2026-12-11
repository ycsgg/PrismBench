package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestUniversalEvalMigrationImportRecalcAndResetComparisons(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "v2_upgrade.db")

	// 1. Seed a legacy v2 SQLite database without the 5 new columns (observations + jobs)
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	v2DDL := `
CREATE TABLE jobs (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL, mode TEXT NOT NULL DEFAULT 'dry_run', manifest_digest TEXT NOT NULL DEFAULT '',
	experiment_yaml TEXT NOT NULL DEFAULT '', manifest_json TEXT NOT NULL DEFAULT '{}',
	total_trials INTEGER NOT NULL DEFAULT 0, completed_trials INTEGER NOT NULL DEFAULT 0,
	passed_trials INTEGER NOT NULL DEFAULT 0, failed_trials INTEGER NOT NULL DEFAULT 0,
	total_cost_native REAL NOT NULL DEFAULT 0, currency TEXT NOT NULL DEFAULT '',
	total_cost_usd REAL NOT NULL DEFAULT 0, total_input_tokens INTEGER NOT NULL DEFAULT 0,
	total_output_tokens INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL,
	started_at TEXT, finished_at TEXT, error TEXT NOT NULL DEFAULT '', extra_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE trials (
	id TEXT PRIMARY KEY, job_id TEXT NOT NULL, lock_trial_id TEXT NOT NULL DEFAULT '',
	group_key TEXT NOT NULL DEFAULT '', repeat_index INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL,
	axes_json TEXT NOT NULL DEFAULT '{}', mounted_json TEXT NOT NULL DEFAULT '{}',
	model_slots_json TEXT NOT NULL DEFAULT '{}', digests_json TEXT NOT NULL DEFAULT '{}',
	budget_json TEXT NOT NULL DEFAULT '{}', reward_json TEXT, passed INTEGER NOT NULL DEFAULT 0,
	score REAL NOT NULL DEFAULT 0, turns INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0, cost_native REAL NOT NULL DEFAULT 0,
	currency TEXT NOT NULL DEFAULT '', cost_usd REAL NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0, avg_ttft_ms REAL NOT NULL DEFAULT 0,
	tps REAL NOT NULL DEFAULT 0, tool_calls INTEGER NOT NULL DEFAULT 0,
	net_requests INTEGER NOT NULL DEFAULT 0, post_search_abandoned INTEGER NOT NULL DEFAULT 0,
	artifact_dir TEXT NOT NULL DEFAULT '', started_at TEXT, finished_at TEXT,
	error TEXT NOT NULL DEFAULT '', runtime_json TEXT NOT NULL DEFAULT '{}', extra_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE observations (
	id TEXT PRIMARY KEY, trial_id TEXT NOT NULL, job_id TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'script', judge_id TEXT NOT NULL DEFAULT '',
	passed INTEGER, score REAL, metrics_json TEXT NOT NULL DEFAULT '{}',
	rationale TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL
);
INSERT INTO jobs (id, name, status, created_at) VALUES ('job_v2', 'v2-job', 'completed', '2026-12-10T00:00:00Z');
INSERT INTO trials (id, job_id, status) VALUES ('tr_v2', 'job_v2', 'completed');
INSERT INTO observations (id, trial_id, job_id, source, judge_id, passed, score, metrics_json, rationale, created_at)
VALUES ('obs_legacy', 'tr_v2', 'job_v2', 'llm', 'gpt-5', 1, 0.9, '{"accuracy": 0.9}', 'legacy obs', '2026-12-10T00:01:00Z');
PRAGMA user_version = 2;
`
	if _, err := rawDB.Exec(v2DDL); err != nil {
		t.Fatalf("seed v2 db: %v", err)
	}
	_ = rawDB.Close()

	// 2. OpenSQLite runs idempotent v3 migration
	st, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite upgrade to v3: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver < 3 {
		t.Fatalf("expected schema version >= 3, got %d (err=%v)", ver, err)
	}

	// Verify legacy observation with float64 metrics_json reads cleanly as typed MetricValue!
	legacyObs, err := st.ListObservationsByTrial(ctx, "tr_v2")
	if err != nil || len(legacyObs) != 1 {
		t.Fatalf("ListObservationsByTrial legacy: %+v err=%v", legacyObs, err)
	}
	if legacyObs[0].Metrics["accuracy"].Number == nil || *legacyObs[0].Metrics["accuracy"].Number != 0.9 {
		t.Fatalf("expected legacy float metric decoded, got %+v", legacyObs[0].Metrics)
	}

	// 3. Test ImportJobBundle (insertObservationTx) preserves evaluator_id, input_scope, milestones_json
	now := time.Now().UTC()
	val := 50.0
	ms := int64(12345)
	bundle := &ImportedJobBundle{
		Job: &domain.Job{
			ID:              "job_imp",
			Name:            "imported-universal",
			Status:          domain.StatusCompleted,
			Mode:            "docker",
			TotalTrials:     4,
			CompletedTrials: 4,
			PassedTrials:    1,
			FailedTrials:    1,
			EvaluatedTrials: 3,
			BinaryTrials:    2,
			CreatedAt:       now,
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

	gotObs, err := st.ListObservationsByTrial(ctx, "tr_eval")
	if err != nil || len(gotObs) != 1 {
		t.Fatalf("ListObservationsByTrial imported: %+v err=%v", gotObs, err)
	}
	if gotObs[0].EvaluatorID != "harbor_script" || gotObs[0].InputScope != "environment" || len(gotObs[0].Milestones) != 1 || gotObs[0].Milestones[0].ID != "stage1" || *gotObs[0].Milestones[0].AchievedAtMS != 12345 {
		t.Fatalf("imported observation lost new columns: %+v", gotObs[0])
	}

	// 4. RecalculateJobSummary distinguishes BinaryTrials (2: pass+fail), PassedTrials (1), EvaluatedTrials (3: pass+fail+evaluated), FailedTrials (1)
	recalc, err := st.RecalculateJobSummary(ctx, "job_imp")
	if err != nil || recalc == nil {
		t.Fatalf("RecalculateJobSummary: %v", err)
	}
	if recalc.TotalTrials != 5 || recalc.CompletedTrials != 5 || recalc.PassedTrials != 1 || recalc.FailedTrials != 1 || recalc.BinaryTrials != 2 || recalc.EvaluatedTrials != 3 {
		t.Fatalf("unexpected job counters: total=%d completed=%d passed=%d failed=%d binary=%d evaluated=%d",
			recalc.TotalTrials, recalc.CompletedTrials, recalc.PassedTrials, recalc.FailedTrials, recalc.BinaryTrials, recalc.EvaluatedTrials)
	}

	// 5. CountComparisonsForTrial counts both pairwise and ranking matches
	cnt, err := st.CountComparisonsForTrial(ctx, "job_imp", "tr_eval")
	if err != nil || cnt != 2 {
		t.Fatalf("CountComparisonsForTrial(tr_eval) = %d (err=%v), want 2", cnt, err)
	}

	// 6. ResetTrialForRetry clears stale pairwise AND ranking comparisons for tr_eval without deleting cmp_other!
	if _, err := st.ResetTrialForRetry(ctx, "tr_eval"); err != nil {
		t.Fatalf("ResetTrialForRetry: %v", err)
	}
	remainingCmps, err := st.ListComparisonsByJob(ctx, "job_imp")
	if err != nil {
		t.Fatalf("ListComparisonsByJob: %v", err)
	}
	if len(remainingCmps) != 1 || remainingCmps[0].ID != "cmp_other" {
		t.Fatalf("expected only unrelated cmp_other to remain after ResetTrialForRetry, got %+v", remainingCmps)
	}
}
