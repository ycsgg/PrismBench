package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestSQLiteLiveMilestonesIdempotentColumnAndProjection(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "existing_v5.db")

	// 1. Simulate a pre-existing v5 SQLite database created BEFORE live_milestones_json existed,
	// containing live job/trial/attempt rows that MUST survive migration with zero data loss.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	legacyV5DDL := `
PRAGMA user_version = 5;
CREATE TABLE jobs (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT 'docker', desired_state TEXT NOT NULL DEFAULT 'active',
	concurrency INTEGER NOT NULL DEFAULT 1, manifest_digest TEXT NOT NULL DEFAULT '',
	experiment_yaml TEXT NOT NULL DEFAULT '', manifest_json TEXT NOT NULL DEFAULT '{}',
	abort_reason TEXT NOT NULL DEFAULT '', extra_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL
);
CREATE TABLE trials (
	id TEXT PRIMARY KEY, job_id TEXT NOT NULL, lock_trial_id TEXT NOT NULL DEFAULT '',
	group_key TEXT NOT NULL DEFAULT '', repeat_index INTEGER NOT NULL DEFAULT 0,
	desired_state TEXT NOT NULL DEFAULT 'run', active_attempt_id TEXT NOT NULL,
	axes_json TEXT NOT NULL DEFAULT '{}', mounted_json TEXT NOT NULL DEFAULT '{}',
	model_slots_json TEXT NOT NULL DEFAULT '{}', digests_json TEXT NOT NULL DEFAULT '{}',
	budget_json TEXT NOT NULL DEFAULT '{}', resources_json TEXT NOT NULL DEFAULT '{}',
	extra_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE attempts (
	id TEXT PRIMARY KEY, trial_id TEXT NOT NULL, job_id TEXT NOT NULL, attempt_no INTEGER NOT NULL,
	trigger TEXT NOT NULL DEFAULT 'initial', state TEXT NOT NULL DEFAULT 'running',
	slice_no INTEGER NOT NULL DEFAULT 1, shim_pid INTEGER NOT NULL DEFAULT 0,
	shim_sock TEXT NOT NULL DEFAULT '', starting_since TEXT, swap_mode TEXT NOT NULL DEFAULT '',
	paused_reason TEXT NOT NULL DEFAULT '', frozen_memory_mb INTEGER NOT NULL DEFAULT 0,
	checkpoint_image TEXT NOT NULL DEFAULT '', turns INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0, cost_native REAL NOT NULL DEFAULT 0,
	currency TEXT NOT NULL DEFAULT '', cost_usd REAL NOT NULL DEFAULT 0,
	avg_ttft_ms REAL NOT NULL DEFAULT 0, tps REAL NOT NULL DEFAULT 0,
	tool_calls INTEGER NOT NULL DEFAULT 0, net_requests INTEGER NOT NULL DEFAULT 0,
	last_event_seq INTEGER NOT NULL DEFAULT 0, reward_json TEXT,
	termination_reason TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
	artifact_dir TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, started_at TEXT, finished_at TEXT
);
`
	if _, err := rawDB.Exec(legacyV5DDL); err != nil {
		_ = rawDB.Close()
		t.Fatalf("init legacy v5 db: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO jobs (id, name, created_at) VALUES ('job_keep', 'Keep Me', ?)`, nowStr); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert job: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO trials (id, job_id, active_attempt_id) VALUES ('tr_keep', 'job_keep', 'att_keep')`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert trial: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO attempts (id, trial_id, job_id, attempt_no, state, created_at) VALUES ('att_keep', 'tr_keep', 'job_keep', 1, 'running', ?)`, nowStr); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert attempt: %v", err)
	}
	_ = rawDB.Close()

	// 2. OpenSQLite must keep user_version=5, add live_milestones_json idempotently, and preserve all rows.
	st, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite on existing v5 db: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver != 5 {
		t.Fatalf("expected schema version 5, got %d (err=%v)", ver, err)
	}

	att, err := st.GetAttempt(ctx, "att_keep")
	if err != nil || att == nil {
		t.Fatalf("existing attempt lost during migration: att=%v err=%v", att, err)
	}
	if len(att.LiveMilestones) != 0 {
		t.Fatalf("expected empty initial live milestones, got %+v", att.LiveMilestones)
	}

	// 3. UpdateAttemptProgress persists LiveMilestones, and ProjectTrial surfaces them on Trial.
	msAt := int64(42_000)
	liveMS := []domain.MilestoneResult{
		{ID: "m1", Label: "Foothold", Achieved: true, AchievedAtMS: &msAt},
		{ID: "m2", Label: "Root", Achieved: false},
	}
	if err := st.UpdateAttemptProgress(ctx, "att_keep", AttemptProgress{
		State:          domain.AttemptStateRunning,
		Turns:          3,
		LiveMilestones: liveMS,
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress(with milestones): %v", err)
	}

	tr, err := st.GetTrial(ctx, "tr_keep")
	if err != nil || tr == nil {
		t.Fatalf("GetTrial: tr=%v err=%v", tr, err)
	}
	if len(tr.LiveMilestones) != 2 || !tr.LiveMilestones[0].Achieved || tr.LiveMilestones[0].AchievedAtMS == nil || *tr.LiveMilestones[0].AchievedAtMS != 42_000 {
		t.Fatalf("expected projected Trial.LiveMilestones preserved, got %+v", tr.LiveMilestones)
	}

	// 4. Subsequent UpdateAttemptProgress with empty LiveMilestones MUST NOT overwrite persisted milestones.
	if err := st.UpdateAttemptProgress(ctx, "att_keep", AttemptProgress{
		State: domain.AttemptStateRunning,
		Turns: 4,
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress(empty milestones): %v", err)
	}
	tr2, err := st.GetTrial(ctx, "tr_keep")
	if err != nil || tr2 == nil {
		t.Fatalf("GetTrial after second update: %v", err)
	}
	if tr2.Turns != 4 || len(tr2.LiveMilestones) != 2 || !tr2.LiveMilestones[0].Achieved {
		t.Fatalf("expected LiveMilestones preserved across empty progress update, got turns=%d ms=%+v", tr2.Turns, tr2.LiveMilestones)
	}

	// 5. Re-opening the same DB again must remain idempotent.
	_ = st.Close()
	st2, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("re-open OpenSQLite: %v", err)
	}
	defer st2.Close()
	tr3, err := st2.GetTrial(ctx, "tr_keep")
	if err != nil || tr3 == nil || len(tr3.LiveMilestones) != 2 {
		t.Fatalf("expected LiveMilestones intact after reopen, got %+v (err=%v)", tr3, err)
	}
}
