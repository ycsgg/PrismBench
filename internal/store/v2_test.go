package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestV1ToV2MigrationPreservesAssetsGroupsAndAssistant(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name        string
		userVersion int
	}{
		{name: "v1_version_4", userVersion: 4},
		{name: "v1_version_2", userVersion: 2},
		{name: "legacy_unversioned_0", userVersion: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "legacy.db")
			rawDB, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatalf("open raw db: %v", err)
			}
			seed := `
CREATE TABLE assets (
	kind TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
	tags_json TEXT NOT NULL DEFAULT '[]', spec_json TEXT NOT NULL DEFAULT '{}', extra_json TEXT NOT NULL DEFAULT '{}',
	source_path TEXT NOT NULL DEFAULT '', sha256 TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL,
	PRIMARY KEY (kind, id)
);
CREATE TABLE benchmark_groups (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
	task_ids_json TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE assistant_sessions (
	id TEXT PRIMARY KEY, title TEXT NOT NULL, model_id TEXT NOT NULL DEFAULT '',
	context_job_ids_json TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE assistant_messages (
	id TEXT PRIMARY KEY, session_id TEXT NOT NULL, seq INTEGER NOT NULL, role TEXT NOT NULL,
	content TEXT NOT NULL DEFAULT '', reasoning TEXT NOT NULL DEFAULT '', tool_calls_json TEXT NOT NULL DEFAULT '[]',
	tool_call_id TEXT NOT NULL DEFAULT '', tool_name TEXT NOT NULL DEFAULT '', tool_ok INTEGER NOT NULL DEFAULT 1,
	meta_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL,
	FOREIGN KEY (session_id) REFERENCES assistant_sessions(id) ON DELETE CASCADE
);
CREATE TABLE jobs (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE trials (
	id TEXT PRIMARY KEY, job_id TEXT NOT NULL, status TEXT NOT NULL, generation INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE deliverables (id TEXT PRIMARY KEY, trial_id TEXT NOT NULL, job_id TEXT NOT NULL, name TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE observations (id TEXT PRIMARY KEY, trial_id TEXT NOT NULL, job_id TEXT NOT NULL, source TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE comparisons (id TEXT PRIMARY KEY, job_id TEXT NOT NULL, created_at TEXT NOT NULL);

INSERT INTO assets VALUES ('model', 'claude-sonnet', 'Claude Sonnet', 'desc', '["a"]', '{"provider":"anthropic"}', '{}', 'adapters/models/claude.yaml', 'sha1', '2026-12-01T00:00:00Z');
INSERT INTO benchmark_groups VALUES ('grp_1', 'Cyber Core', 'core tasks', '["task-a","task-b"]', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO assistant_sessions VALUES ('asst_1', 'Analysis 1', 'claude-sonnet', '["job_old"]', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO assistant_messages VALUES ('amsg_1', 'asst_1', 1, 'user', 'hello', '', '[]', '', '', 1, '{}', '2026-12-01T00:00:00Z');
INSERT INTO jobs VALUES ('job_old', 'Legacy Job', 'completed', '2026-12-01T00:00:00Z');
INSERT INTO trials VALUES ('tr_old', 'job_old', 'completed', 3);
INSERT INTO deliverables VALUES ('dlv_old', 'tr_old', 'job_old', 'out.txt', '2026-12-01T00:00:00Z');
INSERT INTO observations VALUES ('obs_old', 'tr_old', 'job_old', 'script', '2026-12-01T00:00:00Z');
INSERT INTO comparisons VALUES ('cmp_old', 'job_old', '2026-12-01T00:00:00Z');
`
			if _, err := rawDB.Exec(seed); err != nil {
				t.Fatalf("seed legacy db: %v", err)
			}
			if tc.userVersion > 0 {
				if _, err := rawDB.Exec("PRAGMA user_version = " + string(rune('0'+tc.userVersion)) + ";"); err != nil {
					t.Fatalf("set user_version: %v", err)
				}
			}
			_ = rawDB.Close()

			// OpenSQLite runs clean v2 breaking migration
			st, err := OpenSQLite(dbPath)
			if err != nil {
				t.Fatalf("OpenSQLite migrate: %v", err)
			}

			ver, err := st.SchemaVersion(ctx)
			if err != nil || ver != 5 {
				t.Fatalf("expected user_version=5, got %d (err=%v)", ver, err)
			}

			// Preserved tables remain 100% intact
			asset, err := st.GetAsset(ctx, "model", "claude-sonnet")
			if err != nil || asset == nil || asset.Name != "Claude Sonnet" {
				t.Fatalf("expected asset preserved, got %+v err=%v", asset, err)
			}
			grp, err := st.GetBenchmarkGroup(ctx, "grp_1")
			if err != nil || grp == nil || len(grp.TaskIDs) != 2 {
				t.Fatalf("expected benchmark_group preserved, got %+v err=%v", grp, err)
			}
			sess, err := st.GetAssistantSession(ctx, "asst_1")
			if err != nil || sess == nil || sess.Title != "Analysis 1" {
				t.Fatalf("expected assistant_session preserved, got %+v err=%v", sess, err)
			}
			msgs, err := st.ListAssistantMessages(ctx, "asst_1")
			if err != nil || len(msgs) != 1 || msgs[0].Content != "hello" {
				t.Fatalf("expected assistant_messages preserved, got %+v err=%v", msgs, err)
			}

			// Legacy execution rows were dropped and v2 tables exist cleanly
			jobs, err := st.ListJobs(ctx)
			if err != nil || len(jobs) != 0 {
				t.Fatalf("expected legacy jobs dropped, got %+v err=%v", jobs, err)
			}

			// Create a v2 job and reopen DB to confirm idempotent v5 boot preserves v2 data!
			if err := st.CreateJob(ctx, &domain.Job{ID: "job_v2", Name: "v2-job"}, []domain.Trial{{ID: "tr_v2"}}); err != nil {
				t.Fatalf("CreateJob v2: %v", err)
			}
			_ = st.Close()

			st2, err := OpenSQLite(dbPath)
			if err != nil {
				t.Fatalf("reopen v5 db: %v", err)
			}
			defer st2.Close()

			gotJob, err := st2.GetJob(ctx, "job_v2")
			if err != nil || gotJob == nil || gotJob.TotalTrials != 1 {
				t.Fatalf("expected v2 job preserved on v5 reopen, got %+v err=%v", gotJob, err)
			}
		})
	}
}

func TestProjectJobTruthTable(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	t2 := t0.Add(25 * time.Second)
	t3 := t0.Add(40 * time.Second)

	cases := []struct {
		name           string
		raw            domain.Job
		trials         []domain.Trial
		wantStatus     string
		wantFinishedAt *time.Time
		wantError      string
	}{
		{
			name:       "empty_active_is_completed",
			raw:        domain.Job{ID: "j1", DesiredState: domain.JobDesiredActive},
			trials:     nil,
			wantStatus: domain.StatusCompleted,
		},
		{
			name:       "empty_cancelled_is_cancelled",
			raw:        domain.Job{ID: "j2", DesiredState: domain.JobDesiredCancelled},
			trials:     nil,
			wantStatus: domain.StatusCancelled,
		},
		{
			name:       "all_pending_active",
			raw:        domain.Job{ID: "j3", DesiredState: domain.JobDesiredActive},
			trials:     []domain.Trial{{Status: domain.StatusPending}, {Status: domain.StatusPending}},
			wantStatus: domain.StatusPending,
		},
		{
			name:       "running_while_paused_draining",
			raw:        domain.Job{ID: "j4", DesiredState: domain.JobDesiredPaused},
			trials:     []domain.Trial{{Status: domain.StatusRunning, StartedAt: &t0}, {Status: domain.StatusPaused}},
			wantStatus: domain.StatusRunning,
		},
		{
			name:       "grading_while_cancelled_draining",
			raw:        domain.Job{ID: "j5", DesiredState: domain.JobDesiredCancelled},
			trials:     []domain.Trial{{Status: domain.StatusGrading, StartedAt: &t0}, {Status: domain.StatusCancelled, FinishedAt: &t1}},
			wantStatus: domain.StatusRunning,
		},
		{
			name:       "paused_job_with_paused_and_pending",
			raw:        domain.Job{ID: "j6", DesiredState: domain.JobDesiredPaused},
			trials:     []domain.Trial{{Status: domain.StatusPaused}, {Status: domain.StatusPending}},
			wantStatus: domain.StatusPaused,
		},
		{
			name:       "cancelled_job_with_pending_transient_running",
			raw:        domain.Job{ID: "j7", DesiredState: domain.JobDesiredCancelled},
			trials:     []domain.Trial{{Status: domain.StatusPending}, {Status: domain.StatusCancelled}},
			wantStatus: domain.StatusRunning,
		},
		{
			name:       "active_job_all_remaining_individually_paused",
			raw:        domain.Job{ID: "j8", DesiredState: domain.JobDesiredActive},
			trials:     []domain.Trial{{Status: domain.StatusCompleted, FinishedAt: &t1}, {Status: domain.StatusPaused}},
			wantStatus: domain.StatusPaused,
		},
		{
			name:       "active_job_some_done_some_pending_is_running",
			raw:        domain.Job{ID: "j9", DesiredState: domain.JobDesiredActive},
			trials:     []domain.Trial{{Status: domain.StatusCompleted, FinishedAt: &t1}, {Status: domain.StatusPending}},
			wantStatus: domain.StatusRunning,
		},
		{
			name:           "all_terminal_partial_failure_is_completed",
			raw:            domain.Job{ID: "j10", DesiredState: domain.JobDesiredActive},
			trials:         []domain.Trial{{Status: domain.StatusCompleted, StartedAt: &t0, FinishedAt: &t2}, {Status: domain.StatusFailed, StartedAt: &t1, FinishedAt: &t3}},
			wantStatus:     domain.StatusCompleted,
			wantFinishedAt: &t3,
		},
		{
			name:           "all_terminal_all_failed_is_failed",
			raw:            domain.Job{ID: "j11", DesiredState: domain.JobDesiredActive},
			trials:         []domain.Trial{{Status: domain.StatusFailed, StartedAt: &t0, FinishedAt: &t1}, {Status: domain.StatusFailed, StartedAt: &t1, FinishedAt: &t2}},
			wantStatus:     domain.StatusFailed,
			wantFinishedAt: &t2,
		},
		{
			name:           "all_terminal_desired_cancelled_is_cancelled",
			raw:            domain.Job{ID: "j12", DesiredState: domain.JobDesiredCancelled},
			trials:         []domain.Trial{{Status: domain.StatusCompleted, StartedAt: &t0, FinishedAt: &t1}, {Status: domain.StatusCancelled, FinishedAt: &t2}},
			wantStatus:     domain.StatusCancelled,
			wantFinishedAt: &t2,
		},
		{
			name:           "all_terminal_job_budget_abort_is_cancelled_with_error",
			raw:            domain.Job{ID: "j13", DesiredState: domain.JobDesiredCancelled, AbortReason: "job_budget_exceeded"},
			trials:         []domain.Trial{{Status: domain.StatusCompleted, StartedAt: &t0, FinishedAt: &t1}, {Status: domain.StatusCancelled, FinishedAt: &t2}},
			wantStatus:     domain.StatusCancelled,
			wantFinishedAt: &t2,
			wantError:      "job_budget_exceeded",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ProjectJob(tc.raw, tc.trials)
			if got.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", got.Status, tc.wantStatus)
			}
			if tc.wantFinishedAt == nil {
				if got.FinishedAt != nil {
					t.Fatalf("expected FinishedAt nil, got %v", got.FinishedAt)
				}
			} else {
				if got.FinishedAt == nil || !got.FinishedAt.Equal(*tc.wantFinishedAt) {
					t.Fatalf("FinishedAt = %v, want %v", got.FinishedAt, *tc.wantFinishedAt)
				}
			}
			if got.Error != tc.wantError {
				t.Fatalf("Error = %q, want %q", got.Error, tc.wantError)
			}
		})
	}

	// Verify reward_json single source of truth + currency/cost/token aggregation + manifest concurrency hydration.
	origManifest := &domain.ManifestLock{Concurrency: 2}
	raw := domain.Job{
		ID:           "j_agg",
		DesiredState: domain.JobDesiredActive,
		Concurrency:  7,
		Manifest:     origManifest,
	}
	trials := []domain.Trial{
		{Status: domain.StatusCompleted, Reward: &domain.Reward{Status: "pass", Passed: true}, InputTokens: 100, OutputTokens: 20, CostNative: 0.1, Currency: "USD", StartedAt: &t1, FinishedAt: &t2},
		{Status: domain.StatusCompleted, Reward: &domain.Reward{Status: "fail", Passed: false}, InputTokens: 200, OutputTokens: 40, CostNative: 0.2, Currency: "USD", StartedAt: &t0, FinishedAt: &t3},
		{Status: domain.StatusCompleted, Reward: &domain.Reward{Status: "timeout", Passed: false}, InputTokens: 50, OutputTokens: 10, CostUSD: 0.05},
		{Status: domain.StatusCompleted, Reward: &domain.Reward{Status: "evaluated", Score: 3.5}},
		{Status: domain.StatusCompleted, Reward: &domain.Reward{Status: "pending_evaluation"}},
		{Status: domain.StatusFailed},
	}
	proj := ProjectJob(raw, trials)
	if proj.TotalTrials != 6 || proj.CompletedTrials != 6 || proj.PassedTrials != 1 || proj.FailedTrials != 1 || proj.BinaryTrials != 3 || proj.EvaluatedTrials != 4 {
		t.Fatalf("counter mismatch: total=%d comp=%d pass=%d fail=%d bin=%d eval=%d",
			proj.TotalTrials, proj.CompletedTrials, proj.PassedTrials, proj.FailedTrials, proj.BinaryTrials, proj.EvaluatedTrials)
	}
	if proj.TotalInputTokens != 350 || proj.TotalOutputTokens != 70 || proj.TotalCostNative != 0.35 || proj.TotalCostUSD != 0.35 || proj.Currency != "USD" {
		t.Fatalf("cost/token mismatch: %+v", proj)
	}
	if proj.StartedAt == nil || !proj.StartedAt.Equal(t0) || proj.FinishedAt == nil || !proj.FinishedAt.Equal(t3) {
		t.Fatalf("timestamp mismatch: start=%v finish=%v", proj.StartedAt, proj.FinishedAt)
	}
	if proj.Manifest.Concurrency != 7 || origManifest.Concurrency != 2 {
		t.Fatalf("expected Manifest.Concurrency hydrated to 7 without mutating original (orig=%d proj=%d)", origManifest.Concurrency, proj.Manifest.Concurrency)
	}
}

func TestProjectTrialSliceDurationAndRuntime(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	s1End := t0.Add(5 * time.Second)        // slice 1: 5000ms
	s2Start := t0.Add(65 * time.Second)     // 60s pause gap excluded!
	s2End := s2Start.Add(3 * time.Second)   // slice 2: 3000ms
	s3Start := s2End.Add(120 * time.Second) // 120s pause gap excluded!
	now := s3Start.Add(4 * time.Second)     // open slice 3: 4000ms when running

	slices := []domain.AttemptSlice{
		{SliceID: "slc_a_1", AttemptID: "att_a", SliceNo: 1, StartedAt: t0, EndedAt: &s1End, PauseReason: "time_slice", SwapMode: "cold_swap"},
		{SliceID: "slc_a_2", AttemptID: "att_a", SliceNo: 2, StartedAt: s2Start, EndedAt: &s2End, PauseReason: "user_pause_trial", SwapMode: "hot_freeze"},
		{SliceID: "slc_a_3", AttemptID: "att_a", SliceNo: 3, StartedAt: s3Start, EndedAt: nil},
	}

	raw := domain.Trial{ID: "tr_1", JobID: "job_1", DesiredState: domain.TrialDesiredRun}
	att := &domain.Attempt{
		ID:              "att_a",
		TrialID:         "tr_1",
		JobID:           "job_1",
		AttemptNo:       2,
		State:           domain.AttemptStateRunning,
		CheckpointImage: "ckpt:s1",
		Turns:           5,
	}

	// While running: closed (5000 + 3000) + open live (4000) = 12000ms.
	projRunning := ProjectTrial(raw, att, slices, 1, now)
	if projRunning.Status != domain.StatusRunning || projRunning.DurationMS != 12000 {
		t.Fatalf("running projection mismatch: status=%s dur=%d", projRunning.Status, projRunning.DurationMS)
	}
	if projRunning.Runtime == nil || projRunning.Runtime.PauseCount != 2 || projRunning.Runtime.ColdSwapCount != 1 ||
		projRunning.Runtime.AutoRetryCount != 1 || projRunning.Runtime.ModeBCheckpointImage != "ckpt:s1" ||
		projRunning.Runtime.SliceStartedAt != s3Start.Format(time.RFC3339Nano) || len(projRunning.Runtime.ActiveSlices) != 3 {
		t.Fatalf("runtime projection mismatch: %+v", projRunning.Runtime)
	}

	// While starting: external status maps starting -> running, open slice NOT counted as live running time (exact closed 8000ms).
	attStarting := *att
	attStarting.State = domain.AttemptStateStarting
	projStarting := ProjectTrial(raw, &attStarting, slices, 1, now)
	if projStarting.Status != domain.StatusRunning || projStarting.DurationMS != 8000 {
		t.Fatalf("starting projection mismatch: status=%s dur=%d (want running, 8000)", projStarting.Status, projStarting.DurationMS)
	}

	// While paused: open slice NOT counted (exact closed 8000ms).
	attPaused := *att
	attPaused.State = domain.AttemptStatePaused
	projPaused := ProjectTrial(raw, &attPaused, slices, 1, now)
	if projPaused.Status != domain.StatusPaused || projPaused.DurationMS != 8000 {
		t.Fatalf("paused projection mismatch: status=%s dur=%d (want paused, 8000)", projPaused.Status, projPaused.DurationMS)
	}
}

func TestAttemptLifecycleSlicesAndPostHocGrading(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	t0 := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	job := &domain.Job{
		ID:          "job_life",
		Name:        "lifecycle",
		Mode:        "docker",
		Concurrency: 2,
		CreatedAt:   t0,
		Manifest:    &domain.ManifestLock{Concurrency: 2},
	}
	trials := []domain.Trial{{ID: "tr_life", GroupKey: "g1", Axes: map[string]string{"benchmark": "b1"}}}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	att1ID := trials[0].ActiveAttemptID
	if att1ID == "" {
		t.Fatalf("expected CreateJob to assign ActiveAttemptID")
	}

	// Desired state & concurrency mutations
	updatedJob, err := st.SetJobConcurrency(ctx, job.ID, 4)
	if err != nil || updatedJob.Concurrency != 4 || updatedJob.Manifest.Concurrency != 4 {
		t.Fatalf("SetJobConcurrency: got=%+v err=%v", updatedJob, err)
	}
	updatedJob, err = st.SetJobDesiredState(ctx, job.ID, domain.JobDesiredPaused)
	if err != nil || updatedJob.DesiredState != domain.JobDesiredPaused || updatedJob.Status != domain.StatusPaused {
		t.Fatalf("SetJobDesiredState(paused): got=%+v err=%v", updatedJob, err)
	}
	_, _ = st.SetJobDesiredState(ctx, job.ID, domain.JobDesiredActive)

	updatedTrial, err := st.SetTrialDesiredState(ctx, "tr_life", domain.TrialDesiredPause)
	if err != nil || updatedTrial.DesiredState != domain.TrialDesiredPause {
		t.Fatalf("SetTrialDesiredState: got=%+v err=%v", updatedTrial, err)
	}
	_, _ = st.SetTrialDesiredState(ctx, "tr_life", domain.TrialDesiredRun)

	// Claim starting #1 (slice_no 0 -> 1, starting_since set)
	claimed1, err := st.ClaimAttemptStarting(ctx, att1ID, "/tmp/runs/job_life/attempts/"+att1ID, "/tmp/ps-1234/"+att1ID+".sock")
	if err != nil {
		t.Fatalf("ClaimAttemptStarting #1: %v", err)
	}
	if claimed1.State != domain.AttemptStateStarting || claimed1.SliceNo != 1 || claimed1.StartingSince == nil || claimed1.ShimPID != 0 {
		t.Fatalf("unexpected claimed1: %+v", claimed1)
	}
	// Claiming again while already starting must fail with ErrInvalidTransition
	if _, err := st.ClaimAttemptStarting(ctx, att1ID, "", ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition on double claim, got %v", err)
	}

	if err := st.SetAttemptShimPID(ctx, att1ID, 4242); err != nil {
		t.Fatalf("SetAttemptShimPID: %v", err)
	}

	// Open slice 1, report progress, then cold-swap pause
	if _, err := st.OpenAttemptSlice(ctx, att1ID, 1, t0.Add(1*time.Second)); err != nil {
		t.Fatalf("OpenAttemptSlice(1): %v", err)
	}
	startT := t0.Add(1 * time.Second)
	if err := st.UpdateAttemptProgress(ctx, att1ID, AttemptProgress{
		State:        domain.AttemptStateRunning,
		Turns:        2,
		InputTokens:  1000,
		OutputTokens: 200,
		CostNative:   0.02,
		Currency:     "USD",
		CostUSD:      0.02,
		LastEventSeq: 5,
		StartedAt:    &startT,
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress running: %v", err)
	}

	activeList, err := st.ListActiveAttempts(ctx)
	if err != nil || len(activeList) != 1 || activeList[0].ID != att1ID || activeList[0].ShimPID != 4242 {
		t.Fatalf("ListActiveAttempts mismatch: %+v err=%v", activeList, err)
	}

	if err := st.CloseAttemptSlice(ctx, att1ID, 1, t0.Add(6*time.Second), "time_slice", "cold_swap"); err != nil {
		t.Fatalf("CloseAttemptSlice(1): %v", err)
	}
	if err := st.UpdateAttemptProgress(ctx, att1ID, AttemptProgress{
		State:           domain.AttemptStatePaused,
		SwapMode:        "cold_swap",
		PausedReason:    "time_slice",
		CheckpointImage: "ckpt:slice1",
		Turns:           2,
		InputTokens:     1000,
		OutputTokens:    200,
		CostNative:      0.02,
		Currency:        "USD",
		CostUSD:         0.02,
		LastEventSeq:    5,
	}); err != nil {
		t.Fatalf("UpdateAttemptProgress paused: %v", err)
	}

	// Resume from cold-swap: ClaimAttemptStarting increments slice_no 1 -> 2!
	claimed2, err := st.ClaimAttemptStarting(ctx, att1ID, "", "/tmp/ps-1234/"+att1ID+".sock")
	if err != nil || claimed2.SliceNo != 2 || claimed2.CheckpointImage != "ckpt:slice1" {
		t.Fatalf("ClaimAttemptStarting #2: got=%+v err=%v", claimed2, err)
	}
	if _, err := st.OpenAttemptSlice(ctx, att1ID, 2, t0.Add(20*time.Second)); err != nil {
		t.Fatalf("OpenAttemptSlice(2): %v", err)
	}

	// FinalizeAttempt closes open slice 2 at FinishedAt (20s -> 24s = 4000ms; total = 5000 + 4000 = 9000ms)
	fin, err := st.FinalizeAttempt(ctx, att1ID, AttemptFinalization{
		State:             domain.AttemptStateCompleted,
		Turns:             5,
		InputTokens:       2500,
		OutputTokens:      500,
		CostNative:        0.05,
		Currency:          "USD",
		CostUSD:           0.05,
		LastEventSeq:      12,
		Reward:            &domain.Reward{Passed: false, Score: 0.0, Status: "pending_evaluation"},
		TerminationReason: domain.TerminationNormal,
		FinishedAt:        t0.Add(24 * time.Second),
		Deliverables:      []domain.Deliverable{{Name: "report.md", Kind: "markdown", Path: "deliverables/report.md"}},
		Observations:      []domain.Observation{{Source: "script", Rationale: "script done"}},
	})
	if err != nil {
		t.Fatalf("FinalizeAttempt: %v", err)
	}
	if fin.DurationMS != 9000 || len(fin.Slices) != 2 || fin.Slices[1].EndedAt == nil {
		t.Fatalf("unexpected finalized attempt: dur=%d slices=%+v", fin.DurationMS, fin.Slices)
	}

	// Double finalize rejected cleanly
	if _, err := st.FinalizeAttempt(ctx, att1ID, AttemptFinalization{State: domain.AttemptStateCompleted}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition on double finalize, got %v", err)
	}

	// Post-hoc grading updates reward_json via SetAttemptReward and reflects immediately in projections
	if err := st.SetAttemptReward(ctx, att1ID, &domain.Reward{Passed: true, Score: 1.0, Status: "pass"}); err != nil {
		t.Fatalf("SetAttemptReward: %v", err)
	}
	projTrial, _ := st.GetTrial(ctx, "tr_life")
	projJob, _ := st.GetJob(ctx, job.ID)
	if projTrial.Reward == nil || !projTrial.Reward.Passed || projTrial.DurationMS != 9000 || projTrial.Runtime.ColdSwapCount != 1 {
		t.Fatalf("unexpected projected trial after post-hoc reward: %+v", projTrial)
	}
	if projJob.Status != domain.StatusCompleted || projJob.PassedTrials != 1 || projJob.BinaryTrials != 1 {
		t.Fatalf("unexpected projected job after post-hoc reward: %+v", projJob)
	}

	// Abort reason sets cancelled + error
	abortedJob, err := st.SetJobAbortReason(ctx, job.ID, "job_budget_exceeded")
	if err != nil || abortedJob.Status != domain.StatusCancelled || abortedJob.Error != "job_budget_exceeded" {
		t.Fatalf("SetJobAbortReason: got=%+v err=%v", abortedJob, err)
	}

	byJob, err := st.ListAttemptsByJob(ctx, job.ID)
	if err != nil || len(byJob) != 1 {
		t.Fatalf("ListAttemptsByJob: len=%d err=%v", len(byJob), err)
	}
	slices, err := st.ListSlicesByAttempt(ctx, att1ID)
	if err != nil || len(slices) != 2 {
		t.Fatalf("ListSlicesByAttempt: len=%d err=%v", len(slices), err)
	}
}

func TestActiveAttemptFilteringDeliverablesAndObservations(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "active_filter.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	trials := []domain.Trial{{ID: "tr_f1", Status: domain.StatusCompleted}}
	if err := st.CreateJob(ctx, &domain.Job{ID: "job_f1", Name: "filter", CreatedAt: now}, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	att1ID := trials[0].ActiveAttemptID

	// Add deliverable & observation on Attempt #1 (auto-bound when AttemptID is empty).
	d1 := &domain.Deliverable{ID: "dlv_1", TrialID: "tr_f1", JobID: "job_f1", Name: "attempt1.html", Kind: "web_preview", Path: "a1.html"}
	if err := st.CreateDeliverable(ctx, d1); err != nil {
		t.Fatalf("CreateDeliverable d1: %v", err)
	}
	if d1.AttemptID != att1ID {
		t.Fatalf("expected d1 auto-bound to %s, got %s", att1ID, d1.AttemptID)
	}
	o1 := &domain.Observation{ID: "obs_1", TrialID: "tr_f1", JobID: "job_f1", Source: "human", Rationale: "attempt 1 verdict"}
	if err := st.CreateObservation(ctx, o1); err != nil {
		t.Fatalf("CreateObservation o1: %v", err)
	}
	if o1.AttemptID != att1ID {
		t.Fatalf("expected o1 auto-bound to %s, got %s", att1ID, o1.AttemptID)
	}

	// Retry trial -> creates Attempt #2 and switches trials.active_attempt_id
	att2, err := st.CreateRetryAttempt(ctx, "tr_f1", domain.AttemptTriggerManualRetry)
	if err != nil {
		t.Fatalf("CreateRetryAttempt: %v", err)
	}

	// Default queries (active attempt = Attempt #2) must NOT leak Attempt #1 deliverables/observations!
	dlvsActive, err := st.ListDeliverablesByTrial(ctx, "tr_f1", "")
	if err != nil || len(dlvsActive) != 0 {
		t.Fatalf("expected 0 active deliverables on Attempt #2, got %+v err=%v", dlvsActive, err)
	}
	dlvsJob, err := st.ListDeliverablesByJob(ctx, "job_f1")
	if err != nil || len(dlvsJob) != 0 {
		t.Fatalf("expected 0 job deliverables on Attempt #2, got %+v err=%v", dlvsJob, err)
	}
	obsActive, err := st.ListObservationsByTrial(ctx, "tr_f1", "")
	if err != nil || len(obsActive) != 0 {
		t.Fatalf("expected 0 active observations on Attempt #2, got %+v err=%v", obsActive, err)
	}
	obsJob, err := st.ListObservationsByJob(ctx, "job_f1")
	if err != nil || len(obsJob) != 0 {
		t.Fatalf("expected 0 job observations on Attempt #2, got %+v err=%v", obsJob, err)
	}

	// Historical queries by explicit att1ID MUST still return Attempt #1's data intact!
	dlvsHist, err := st.ListDeliverablesByTrial(ctx, "tr_f1", att1ID)
	if err != nil || len(dlvsHist) != 1 || dlvsHist[0].ID != "dlv_1" {
		t.Fatalf("expected Attempt #1 deliverable intact, got %+v err=%v", dlvsHist, err)
	}
	obsHist, err := st.ListObservationsByTrial(ctx, "tr_f1", att1ID)
	if err != nil || len(obsHist) != 1 || obsHist[0].ID != "obs_1" {
		t.Fatalf("expected Attempt #1 observation intact, got %+v err=%v", obsHist, err)
	}

	// Add deliverable & observation on Attempt #2 -> default & job queries return ONLY Attempt #2's records!
	d2 := &domain.Deliverable{ID: "dlv_2", TrialID: "tr_f1", AttemptID: att2.ID, JobID: "job_f1", Name: "attempt2.html", Kind: "web_preview", Path: "a2.html"}
	o2 := &domain.Observation{ID: "obs_2", TrialID: "tr_f1", AttemptID: att2.ID, JobID: "job_f1", Source: "llm", Rationale: "attempt 2 verdict"}
	if err := st.CreateDeliverable(ctx, d2); err != nil {
		t.Fatalf("CreateDeliverable d2: %v", err)
	}
	if err := st.CreateObservation(ctx, o2); err != nil {
		t.Fatalf("CreateObservation o2: %v", err)
	}

	dlvsJob2, _ := st.ListDeliverablesByJob(ctx, "job_f1")
	obsJob2, _ := st.ListObservationsByJob(ctx, "job_f1")
	if len(dlvsJob2) != 1 || dlvsJob2[0].ID != "dlv_2" || len(obsJob2) != 1 || obsJob2[0].ID != "obs_2" {
		t.Fatalf("expected job queries scoped to Attempt #2 only, got dlv=%+v obs=%+v", dlvsJob2, obsJob2)
	}
}

func TestConcurrentCreateRetryAttemptAtomicity(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "retry_race.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	job := &domain.Job{
		ID:           "job_race",
		Name:         "retry-race",
		DesiredState: domain.JobDesiredCancelled,
		AbortReason:  "job_budget_exceeded",
		CreatedAt:    now,
	}
	trials := []domain.Trial{
		{ID: "tr_race", Status: domain.StatusFailed, DurationMS: 3500},
		{ID: "tr_sibling", Status: domain.StatusCompleted},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	att1ID := trials[0].ActiveAttemptID

	// Attach Attempt #1 deliverables, observations, and comparisons
	if err := st.CreateDeliverable(ctx, &domain.Deliverable{ID: "dlv_r1", TrialID: "tr_race", AttemptID: att1ID, JobID: job.ID, Name: "log.txt", Path: "log.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateObservation(ctx, &domain.Observation{ID: "obs_r1", TrialID: "tr_race", AttemptID: att1ID, JobID: job.ID, Source: "script", Rationale: "fail"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateComparison(ctx, &domain.Comparison{ID: "cmp_stale", JobID: job.ID, Mode: "pairwise", TrialAID: "tr_race", TrialBID: "tr_sibling", Winner: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateComparison(ctx, &domain.Comparison{ID: "cmp_keep", JobID: job.ID, Mode: "pairwise", TrialAID: "tr_sibling", TrialBID: "tr_other", Winner: "a"}); err != nil {
		t.Fatal(err)
	}

	const workers = 10
	startCh := make(chan struct{})
	var (
		wg          sync.WaitGroup
		succeeded   atomic.Int32
		activeErrs  atomic.Int32
		otherErrs   atomic.Int32
		winnerAttID atomic.Value
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			att, err := st.CreateRetryAttempt(ctx, "tr_race", domain.AttemptTriggerManualRetry)
			switch {
			case err == nil:
				succeeded.Add(1)
				winnerAttID.Store(att.ID)
				if att.AttemptNo != 2 || att.State != domain.AttemptStatePending {
					otherErrs.Add(1)
				}
			case errors.Is(err, ErrTrialActive):
				activeErrs.Add(1)
			default:
				t.Errorf("unexpected retry error: %v", err)
				otherErrs.Add(1)
			}
		}()
	}
	close(startCh)
	wg.Wait()

	if succeeded.Load() != 1 || activeErrs.Load() != workers-1 || otherErrs.Load() != 0 {
		t.Fatalf("expected 1 success + 9 ErrTrialActive + 0 other, got ok=%d active=%d other=%d",
			succeeded.Load(), activeErrs.Load(), otherErrs.Load())
	}

	attempts, err := st.ListAttemptsByTrial(ctx, "tr_race")
	if err != nil || len(attempts) != 2 {
		t.Fatalf("expected exactly 2 attempts, got len=%d err=%v", len(attempts), err)
	}
	if attempts[0].ID != att1ID || attempts[0].AttemptNo != 1 || attempts[0].State != domain.AttemptStateFailed || attempts[0].DurationMS != 3500 {
		t.Fatalf("Attempt #1 was mutated: %+v", attempts[0])
	}
	if attempts[1].ID != winnerAttID.Load().(string) || attempts[1].AttemptNo != 2 || attempts[1].State != domain.AttemptStatePending {
		t.Fatalf("Attempt #2 mismatch: %+v", attempts[1])
	}

	// Attempt #1 deliverables and observations remain 100% intact
	dlvs1, _ := st.ListDeliverablesByTrial(ctx, "tr_race", att1ID)
	obs1, _ := st.ListObservationsByTrial(ctx, "tr_race", att1ID)
	if len(dlvs1) != 1 || len(obs1) != 1 {
		t.Fatalf("Attempt #1 deliverables/observations damaged: dlvs=%d obs=%d", len(dlvs1), len(obs1))
	}

	// Stale comparison cleared; unrelated comparison preserved; cancelled parent job reactivated!
	cmps, _ := st.ListComparisonsByJob(ctx, job.ID)
	if len(cmps) != 1 || cmps[0].ID != "cmp_keep" {
		t.Fatalf("expected only cmp_keep remaining, got %+v", cmps)
	}
	reloadedJob, _ := st.GetJob(ctx, job.ID)
	if reloadedJob.DesiredState != domain.JobDesiredActive || reloadedJob.AbortReason != "" {
		t.Fatalf("expected cancelled job reactivated on retry, got desired=%s abort=%q", reloadedJob.DesiredState, reloadedJob.AbortReason)
	}
}

func TestBatchCreateRetryAttemptsEnforcesJobOwnership(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "batch_ownership.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	if err := st.CreateJob(ctx, &domain.Job{ID: "job_a", Name: "job-a", CreatedAt: now}, []domain.Trial{
		{ID: "tr_a1", Status: domain.StatusFailed},
		{ID: "tr_a2", Status: domain.StatusRunning},
	}); err != nil {
		t.Fatalf("CreateJob A: %v", err)
	}
	if err := st.CreateJob(ctx, &domain.Job{
		ID:           "job_b",
		Name:         "job-b",
		DesiredState: domain.JobDesiredCancelled,
		AbortReason:  "user_cancel",
		CreatedAt:    now,
	}, []domain.Trial{
		{ID: "tr_b1", Status: domain.StatusFailed},
	}); err != nil {
		t.Fatalf("CreateJob B: %v", err)
	}

	// Pass explicit trialIDs containing a terminal trial from job_a, an active trial from job_a,
	// and a terminal trial from job_b: ONLY tr_a1 may be retried; tr_b1 & job_b MUST stay untouched!
	created, err := st.BatchCreateRetryAttempts(ctx, "job_a", domain.AttemptTriggerManualRetry, []string{"tr_a1", "tr_a2", "tr_b1"})
	if err != nil {
		t.Fatalf("BatchCreateRetryAttempts: %v", err)
	}
	if len(created) != 1 || created[0].TrialID != "tr_a1" || created[0].JobID != "job_a" || created[0].AttemptNo != 2 {
		t.Fatalf("expected only tr_a1 retried, got %+v", created)
	}

	bAttempts, err := st.ListAttemptsByTrial(ctx, "tr_b1")
	if err != nil || len(bAttempts) != 1 || bAttempts[0].State != domain.AttemptStateFailed {
		t.Fatalf("expected tr_b1 untouched with 1 failed attempt, got %+v err=%v", bAttempts, err)
	}
	jobB, err := st.GetJob(ctx, "job_b")
	if err != nil || jobB.DesiredState != domain.JobDesiredCancelled || jobB.AbortReason != "user_cancel" {
		t.Fatalf("expected job_b NOT reactivated across jobs, got %+v err=%v", jobB, err)
	}
}
