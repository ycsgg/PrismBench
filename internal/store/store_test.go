package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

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

	report, err := st.ComputeAblation(ctx, job.ID, nil)
	if err != nil {
		t.Fatalf("ComputeAblation: %v", err)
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
