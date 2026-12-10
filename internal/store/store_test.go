package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/domain"
)

func TestSQLiteAssetsJobsTrialsAndAblation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "prismbench.db")
	st, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()

	// Asset CRUD
	asset := &domain.Asset{
		ID:          "claude-code",
		Kind:        domain.AssetKindHarness,
		Name:        "Claude Code CLI",
		Description: "Anthropic CLI harness",
		Tags:        []string{"cli", "blackbox"},
		Spec:        map[string]any{"image": "prismbench/harness-claude-code:latest"},
	}
	if err := st.UpsertAsset(ctx, asset); err != nil {
		t.Fatalf("UpsertAsset: %v", err)
	}
	got, err := st.GetAsset(ctx, domain.AssetKindHarness, "claude-code")
	if err != nil || got == nil || got.Name != "Claude Code CLI" || got.SHA256 == "" {
		t.Fatalf("GetAsset mismatch: got=%+v err=%v", got, err)
	}

	all, err := st.ListAssets(ctx, domain.AssetKindHarness)
	if err != nil || len(all) != 1 {
		t.Fatalf("ListAssets mismatch: len=%d err=%v", len(all), err)
	}

	// Job + Trials + Ablation
	now := time.Now().UTC()
	job := &domain.Job{
		ID:             "job_test01",
		Name:           "g1-g4-test",
		Status:         domain.StatusCompleted,
		Mode:           "dry_run",
		ManifestDigest: "digest_abc",
		TotalTrials:    2,
		CreatedAt:      now,
	}
	trials := []domain.Trial{
		{
			ID:                  "tr_01",
			JobID:               job.ID,
			GroupKey:            "net_profile=offline",
			RepeatIndex:         0,
			Status:              domain.StatusCompleted,
			Axes:                map[string]string{"net_profile": "offline", "benchmark": "task-1"},
			Mounted:             map[string][]string{"toolset": {"web-tools", "reverse-tools"}, "context": {"skill-web-triage"}},
			Reward:              &domain.Reward{Passed: false, Score: 0.0, GradedAt: now},
			Turns:               8,
			InputTokens:         10000,
			OutputTokens:        1200,
			CostUSD:             0.05,
			DurationMS:          4000,
			ToolCalls:           4,
			NetRequests:         0,
			PostSearchAbandoned: false,
		},
		{
			ID:                  "tr_02",
			JobID:               job.ID,
			GroupKey:            "net_profile=filtered-vcr",
			RepeatIndex:         0,
			Status:              domain.StatusCompleted,
			Axes:                map[string]string{"net_profile": "filtered-vcr", "benchmark": "task-1"},
			Reward:              &domain.Reward{Passed: true, Score: 1.0, GradedAt: now},
			Turns:               12,
			InputTokens:         18000,
			OutputTokens:        2400,
			CostUSD:             0.11,
			DurationMS:          6500,
			ToolCalls:           7,
			NetRequests:         3,
			PostSearchAbandoned: true,
		},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	refreshed, err := st.RecalculateJobSummary(ctx, job.ID)
	if err != nil {
		t.Fatalf("RecalculateJobSummary: %v", err)
	}
	if refreshed.CompletedTrials != 2 || refreshed.PassedTrials != 1 {
		t.Fatalf("unexpected job summary: %+v", refreshed)
	}

	persistedTrials, err := st.ListTrialsByJob(ctx, job.ID)
	if err != nil || len(persistedTrials) != 2 {
		t.Fatalf("ListTrialsByJob: len=%d err=%v", len(persistedTrials), err)
	}
	// Verify Trial.Mounted JSON roundtrip persistence (moved from pruned api_test.go compose test).
	var tr1 domain.Trial
	for _, tr := range persistedTrials {
		if tr.ID == "tr_01" {
			tr1 = tr
		}
	}
	if len(tr1.Mounted["toolset"]) != 2 || tr1.Mounted["toolset"][0] != "web-tools" || tr1.Mounted["toolset"][1] != "reverse-tools" {
		t.Fatalf("expected Mounted[toolset] persisted through SQLite, got %+v", tr1.Mounted)
	}

	report := analytics.ComputeAblation(refreshed, persistedTrials, nil, nil)
	if report == nil {
		t.Fatalf("ComputeAblation returned nil")
	}
	if len(report.Groups) != 2 {
		t.Fatalf("expected 2 ablation groups, got %d", len(report.Groups))
	}
	if report.Overall.PassRate != 0.5 || report.Overall.PostSearchAbandonmentRate != 1.0 {
		t.Fatalf("unexpected overall ablation metrics: %+v", report.Overall)
	}

	deleted, err := st.DeleteAsset(ctx, domain.AssetKindHarness, "claude-code")
	if err != nil || !deleted {
		t.Fatalf("DeleteAsset failed: deleted=%v err=%v", deleted, err)
	}
}

func TestArtifactStoreThreeStreamMergeAndATIF(t *testing.T) {
	art, err := NewArtifactStore(filepath.Join(t.TempDir(), "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}

	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exitZero := 0
	events := []domain.TraceEvent{
		{Seq: 1, TS: t0, TrialID: "tr_1", Stream: domain.StreamLLM, Turn: 1, DurationMS: 1200, InputTokens: 2000, OutputTokens: 300, CostUSD: 0.01, StopReason: "tool_use"},
		{Seq: 3, TS: t0.Add(2 * time.Second), TrialID: "tr_1", Stream: domain.StreamNet, Mode: "filtered_egress", Method: "GET", URL: "https://nvd.nist.gov/vuln/detail/CVE-2024-0001", Domain: "nvd.nist.gov", Action: "allow", StatusCode: 200, DurationMS: 150},
		{Seq: 2, TS: t0.Add(1 * time.Second), TrialID: "tr_1", Stream: domain.StreamTool, Pod: "cyber-basic", Cmd: "curl", Args: []string{"-s", "https://nvd.nist.gov"}, ExitCode: &exitZero, DurationMS: 320},
	}
	for _, ev := range events {
		if err := art.AppendTraceEvent("job_1", "tr_1", ev); err != nil {
			t.Fatalf("AppendTraceEvent: %v", err)
		}
	}

	if err := art.WriteReward("job_1", "tr_1", &domain.Reward{Passed: true, Score: 1.0}); err != nil {
		t.Fatalf("WriteReward: %v", err)
	}

	merged, err := art.ReadMergedTraces("job_1", "tr_1")
	if err != nil {
		t.Fatalf("ReadMergedTraces: %v", err)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged events, got %d", len(merged))
	}
	if merged[0].Stream != domain.StreamLLM || merged[1].Stream != domain.StreamTool || merged[2].Stream != domain.StreamNet {
		t.Fatalf("expected chronological llm -> tool -> net, got %s -> %s -> %s", merged[0].Stream, merged[1].Stream, merged[2].Stream)
	}

	atif := ExportATIF(&domain.Trial{
		ID:     "tr_1",
		JobID:  "job_1",
		Axes:   map[string]string{"model": "claude-sonnet-4-5", "harness": "claude-code"},
		Reward: &domain.Reward{Passed: true, Score: 1.0},
	}, merged)
	if atif.SchemaVersion != "ATIF-v1.2" || len(atif.Steps) != 3 {
		t.Fatalf("unexpected ATIF output: %+v", atif)
	}
}

func TestSyncWorkspaceAssets(t *testing.T) {
	ws := t.TempDir()
	harnessDir := filepath.Join(ws, "adapters", "harnesses")
	taskDir := filepath.Join(ws, "examples", "tasks", "task-alpha")
	if err := os.MkdirAll(harnessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(harnessDir, "codex.yaml"), []byte("id: codex-cli\nname: Codex CLI\nspec:\n  protocol: openai_responses\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nname = \"Alpha Task\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sum, err := SyncWorkspaceAssets(context.Background(), st, ws)
	if err != nil {
		t.Fatalf("SyncWorkspaceAssets: %v", err)
	}
	if sum.AssetsLoaded != 1 || sum.TasksLoaded != 1 {
		t.Fatalf("expected 1 asset + 1 task loaded, got %+v", sum)
	}
}

func TestTrialRuntimeStateRoundtripLegacyHydrationAndReset(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "runtime_state.db")

	// 1. Seed a legacy v0 database WITHOUT runtime_json column to verify PRAGMA user_version migration.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacyDDL := `
CREATE TABLE jobs (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL, mode TEXT NOT NULL DEFAULT 'dry_run', manifest_digest TEXT NOT NULL DEFAULT '',
	experiment_yaml TEXT NOT NULL DEFAULT '', manifest_json TEXT NOT NULL DEFAULT '{}',
	total_trials INTEGER NOT NULL DEFAULT 0, completed_trials INTEGER NOT NULL DEFAULT 0,
	passed_trials INTEGER NOT NULL DEFAULT 0, failed_trials INTEGER NOT NULL DEFAULT 0,
	total_cost_usd REAL NOT NULL DEFAULT 0, total_input_tokens INTEGER NOT NULL DEFAULT 0,
	total_output_tokens INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL,
	started_at TEXT, finished_at TEXT, error TEXT NOT NULL DEFAULT '', extra_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE trials (
	id TEXT PRIMARY KEY, job_id TEXT NOT NULL, lock_trial_id TEXT NOT NULL DEFAULT '',
	group_key TEXT NOT NULL DEFAULT '', repeat_index INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL,
	axes_json TEXT NOT NULL DEFAULT '{}', digests_json TEXT NOT NULL DEFAULT '{}',
	budget_json TEXT NOT NULL DEFAULT '{}', reward_json TEXT, passed INTEGER NOT NULL DEFAULT 0,
	score REAL NOT NULL DEFAULT 0, turns INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0, tool_calls INTEGER NOT NULL DEFAULT 0,
	net_requests INTEGER NOT NULL DEFAULT 0, post_search_abandoned INTEGER NOT NULL DEFAULT 0,
	artifact_dir TEXT NOT NULL DEFAULT '', started_at TEXT, finished_at TEXT,
	error TEXT NOT NULL DEFAULT '', extra_json TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO jobs (id, name, status, created_at) VALUES ('job_legacy', 'legacy', 'failed', '2026-12-09T00:00:00Z');
INSERT INTO trials (id, job_id, status, extra_json) VALUES (
	'tr_legacy', 'job_legacy', 'failed',
	'{"pause_count":2,"cold_swap_count":1,"swap_mode":"cold_swap","paused_reason":"time_slice","frozen_memory_mb":256,"slice_started_at":"2026-12-09T00:01:00Z","mode_b_checkpoint_image":"ckpt:1","auto_retry_count":1,"harness_env":{"FOO":"bar"}}'
);`
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = rawDB.Close()

	st, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite upgrade: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver < 2 {
		t.Fatalf("expected PRAGMA user_version >= 2 after migration, got %d (err=%v)", ver, err)
	}

	// 2. Legacy row hydrates Trial.Runtime transparently from legacy extra_json keys.
	legacyTr, err := st.GetTrial(ctx, "tr_legacy")
	if err != nil || legacyTr == nil || legacyTr.Runtime == nil {
		t.Fatalf("expected hydrated Runtime on legacy row, got tr=%+v err=%v", legacyTr, err)
	}
	if legacyTr.Runtime.PauseCount != 2 || legacyTr.Runtime.ColdSwapCount != 1 ||
		legacyTr.Runtime.SwapMode != "cold_swap" || legacyTr.Runtime.PausedReason != "time_slice" ||
		legacyTr.Runtime.FrozenMemoryMB != 256 || legacyTr.Runtime.SliceStartedAt != "2026-12-09T00:01:00Z" ||
		legacyTr.Runtime.ModeBCheckpointImage != "ckpt:1" || legacyTr.Runtime.AutoRetryCount != 1 {
		t.Fatalf("legacy Runtime hydration mismatch: %+v", legacyTr.Runtime)
	}

	// 3. ResetTrialForRetry zeroes runtime_json AND scrubs legacy keys while preserving static harness_env.
	resetLegacy, err := st.ResetTrialForRetry(ctx, "tr_legacy")
	if err != nil || resetLegacy == nil {
		t.Fatalf("ResetTrialForRetry legacy: %v", err)
	}
	if resetLegacy.Runtime != nil {
		t.Fatalf("expected Runtime nil after reset, got %+v", resetLegacy.Runtime)
	}
	if _, exists := resetLegacy.Extra["swap_mode"]; exists {
		t.Fatalf("expected legacy swap_mode scrubbed, got extra=%v", resetLegacy.Extra)
	}
	if _, ok := resetLegacy.Extra["harness_env"]; !ok {
		t.Fatalf("expected static harness_env preserved after reset, got extra=%v", resetLegacy.Extra)
	}

	// 4. Typed Trial.Runtime roundtrip on a fresh job/trial without polluting Extra.
	now := time.Now().UTC()
	job := &domain.Job{ID: "job_typed", Name: "typed-rt", Status: domain.StatusRunning, Mode: "docker", TotalTrials: 1, CreatedAt: now}
	typedTrial := domain.Trial{
		ID:       "tr_typed",
		JobID:    job.ID,
		GroupKey: "g1",
		Status:   domain.StatusPaused,
		Axes:     map[string]string{"benchmark": "t1"},
		Runtime: &domain.TrialRuntimeState{
			PauseCount:           3,
			ColdSwapCount:        2,
			SwapMode:             "cold_swap",
			PausedReason:         "user_pause_trial",
			ModeBCheckpointImage: "prismbench/ckpt-tr_typed:slice-2",
			AutoRetryCount:       1,
		},
		Extra: map[string]any{"harness_env": map[string]any{"KEEP": "yes"}},
	}
	if err := st.CreateJob(ctx, job, []domain.Trial{typedTrial}); err != nil {
		t.Fatalf("CreateJob typed: %v", err)
	}
	gotTyped, err := st.GetTrial(ctx, "tr_typed")
	if err != nil || gotTyped == nil || gotTyped.Runtime == nil {
		t.Fatalf("GetTrial typed: tr=%+v err=%v", gotTyped, err)
	}
	if *gotTyped.Runtime != *typedTrial.Runtime {
		t.Fatalf("typed Runtime roundtrip mismatch:\ngot:  %+v\nwant: %+v", *gotTyped.Runtime, *typedTrial.Runtime)
	}
	if _, polluted := gotTyped.Extra["pause_count"]; polluted {
		t.Fatalf("typed write must not pollute Extra: %v", gotTyped.Extra)
	}

	resetTyped, err := st.ResetTrialForRetry(ctx, "tr_typed")
	if err != nil || resetTyped == nil {
		t.Fatalf("ResetTrialForRetry typed: %v", err)
	}
	if resetTyped.Runtime != nil {
		t.Fatalf("expected typed Runtime cleared after reset, got %+v", resetTyped.Runtime)
	}
	if _, ok := resetTyped.Extra["harness_env"]; !ok {
		t.Fatalf("expected static harness_env preserved after typed reset, got extra=%v", resetTyped.Extra)
	}
}
