package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

	// Job + Trials + Projected Summary + Ablation
	now := time.Now().UTC()
	job := &domain.Job{
		ID:             "job_test01",
		Name:           "g1-g4-test",
		Status:         domain.StatusCompleted,
		Mode:           "dry_run",
		ManifestDigest: "digest_abc",
		CreatedAt:      now,
	}
	trials := []domain.Trial{
		{
			ID:           "tr_01",
			JobID:        job.ID,
			GroupKey:     "net_profile=offline",
			RepeatIndex:  0,
			Status:       domain.StatusCompleted,
			Axes:         map[string]string{"net_profile": "offline", "benchmark": "task-1"},
			Mounted:      map[string][]string{"toolset": {"web-tools", "reverse-tools"}, "context": {"skill-web-triage"}},
			Reward:       &domain.Reward{Passed: false, Score: 0.0, GradedAt: now},
			Turns:        8,
			InputTokens:  10000,
			OutputTokens: 1200,
			CostUSD:      0.05,
			DurationMS:   4000,
			ToolCalls:    4,
			NetRequests:  0,
		},
		{
			ID:           "tr_02",
			JobID:        job.ID,
			GroupKey:     "net_profile=filtered-vcr",
			RepeatIndex:  0,
			Status:       domain.StatusCompleted,
			Axes:         map[string]string{"net_profile": "filtered-vcr", "benchmark": "task-1"},
			Reward:       &domain.Reward{Passed: true, Score: 1.0, GradedAt: now},
			Turns:        12,
			InputTokens:  18000,
			OutputTokens: 2400,
			CostUSD:      0.11,
			DurationMS:   6500,
			ToolCalls:    7,
			NetRequests:  3,
		},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	refreshed, err := st.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if refreshed.Status != domain.StatusCompleted || refreshed.CompletedTrials != 2 || refreshed.PassedTrials != 1 || refreshed.TotalTrials != 2 {
		t.Fatalf("unexpected projected job summary: %+v", refreshed)
	}

	persistedTrials, err := st.ListTrialsByJob(ctx, job.ID)
	if err != nil || len(persistedTrials) != 2 {
		t.Fatalf("ListTrialsByJob: len=%d err=%v", len(persistedTrials), err)
	}
	var tr1 domain.Trial
	for _, tr := range persistedTrials {
		if tr.ID == "tr_01" {
			tr1 = tr
		}
	}
	if len(tr1.Mounted["toolset"]) != 2 || tr1.Mounted["toolset"][0] != "web-tools" || tr1.Mounted["toolset"][1] != "reverse-tools" {
		t.Fatalf("expected Mounted[toolset] persisted through SQLite, got %+v", tr1.Mounted)
	}
	if tr1.ActiveAttemptID == "" || tr1.AttemptNo != 1 || tr1.DurationMS != 4000 {
		t.Fatalf("unexpected v2 trial projection: %+v", tr1)
	}

	report := analytics.ComputeAblation(refreshed, persistedTrials, nil, nil)
	if report == nil {
		t.Fatalf("ComputeAblation returned nil")
	}
	if len(report.Groups) != 2 {
		t.Fatalf("expected 2 ablation groups, got %d", len(report.Groups))
	}
	if report.Overall.PassRate != 0.5 {
		t.Fatalf("unexpected overall ablation metrics: %+v", report.Overall)
	}

	deleted, err := st.DeleteAsset(ctx, domain.AssetKindHarness, "claude-code")
	if err != nil || !deleted {
		t.Fatalf("DeleteAsset failed: deleted=%v err=%v", deleted, err)
	}
}

func TestArtifactStorePerAttemptLayoutEventsAndATIF(t *testing.T) {
	art, err := NewArtifactStore(filepath.Join(t.TempDir(), "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}

	jobID := "job_1"
	attID := "att_deadbeef"
	if got := art.EventsPath(jobID, attID); !strings.HasSuffix(filepath.ToSlash(got), "/job_1/attempts/att_deadbeef/events.jsonl") {
		t.Fatalf("unexpected EventsPath: %s", got)
	}
	if got := art.SliceStatePath(jobID, attID, 2); !strings.HasSuffix(filepath.ToSlash(got), "/job_1/attempts/att_deadbeef/state.2.json") {
		t.Fatalf("unexpected SliceStatePath: %s", got)
	}
	if got := art.SpecPath(jobID, attID); !strings.HasSuffix(filepath.ToSlash(got), "/job_1/attempts/att_deadbeef/spec.json") {
		t.Fatalf("unexpected SpecPath: %s", got)
	}
	if got := art.WorkspaceDir(jobID, attID); !strings.HasSuffix(filepath.ToSlash(got), "/job_1/attempts/att_deadbeef/workspace") {
		t.Fatalf("unexpected WorkspaceDir: %s", got)
	}
	if got := art.DeliverablesDir(jobID, attID); !strings.HasSuffix(filepath.ToSlash(got), "/job_1/attempts/att_deadbeef/deliverables") {
		t.Fatalf("unexpected DeliverablesDir: %s", got)
	}

	// Non-existent events.jsonl returns empty slice, nil error.
	empty, err := art.ReadAttemptEvents(jobID, attID, 0)
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty events before file exists, got len=%d err=%v", len(empty), err)
	}

	if err := os.MkdirAll(art.AttemptDir(jobID, attID), 0o755); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exitZero := 0
	// Include a >250KB payload to verify lossless reading well past bufio.Scanner's 64KB default.
	hugeText := strings.Repeat("A", 260*1024)
	events := []domain.TraceEvent{
		{Seq: 1, TS: t0, TrialID: "tr_1", AttemptID: attID, Stream: domain.StreamLLM, Turn: 1, DurationMS: 1200, InputTokens: 2000, OutputTokens: 300, CostUSD: 0.01, StopReason: "tool_use", Response: map[string]any{"text": hugeText}},
		{Seq: 2, TS: t0.Add(1 * time.Second), TrialID: "tr_1", AttemptID: attID, Stream: domain.StreamTool, Pod: "cyber-basic", Cmd: "curl", Args: []string{"-s", "https://nvd.nist.gov"}, ExitCode: &exitZero, DurationMS: 320},
		{Seq: 3, TS: t0.Add(2 * time.Second), TrialID: "tr_1", AttemptID: attID, Stream: domain.StreamNet, Mode: "filtered_egress", Method: "GET", URL: "https://nvd.nist.gov/vuln/detail/CVE-2024-0001", Domain: "nvd.nist.gov", Action: "allow", StatusCode: 200, DurationMS: 150},
	}

	f, err := os.Create(art.EventsPath(jobID, attID))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		b, _ := json.Marshal(ev)
		_, _ = f.Write(append(b, '\n'))
	}
	// Write a partial trailing line without '\n' to simulate mid-write flush by prism-shim.
	_, _ = f.Write([]byte(`{"seq":4,"trial_id":"tr_1"`))
	_ = f.Close()

	allEvents, err := art.ReadAttemptEvents(jobID, attID, 0)
	if err != nil {
		t.Fatalf("ReadAttemptEvents(0): %v", err)
	}
	if len(allEvents) != 3 {
		t.Fatalf("expected 3 complete events, got %d", len(allEvents))
	}
	if len(allEvents[0].Response["text"].(string)) != len(hugeText) {
		t.Fatalf("expected >250KB payload preserved losslessly")
	}

	afterOne, err := art.ReadAttemptEvents(jobID, attID, 1)
	if err != nil {
		t.Fatalf("ReadAttemptEvents(1): %v", err)
	}
	if len(afterOne) != 2 || afterOne[0].Seq != 2 || afterOne[1].Seq != 3 {
		t.Fatalf("expected seqs [2, 3] after seq=1, got %+v", afterOne)
	}

	// Incremental offset reading must stop cleanly before the incomplete trailing line.
	inc1, off1, err := ReadAttemptEventsFromOffset(art.EventsPath(jobID, attID), 0)
	if err != nil || len(inc1) != 3 {
		t.Fatalf("ReadAttemptEventsFromOffset #1: len=%d err=%v", len(inc1), err)
	}
	// Now finish writing line 4 with newline.
	f2, err := os.OpenFile(art.EventsPath(jobID, attID), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f2.Write([]byte(`,"attempt_id":"att_deadbeef","stream":"llm","turn":2}` + "\n"))
	_ = f2.Close()

	inc2, off2, err := ReadAttemptEventsFromOffset(art.EventsPath(jobID, attID), off1)
	if err != nil || len(inc2) != 1 || inc2[0].Seq != 4 || off2 <= off1 {
		t.Fatalf("ReadAttemptEventsFromOffset #2: len=%d off=%d->%d err=%v", len(inc2), off1, off2, err)
	}

	// Per-attempt reward roundtrip
	if err := art.WriteReward(jobID, attID, &domain.Reward{Passed: true, Score: 1.0, Status: "pass"}); err != nil {
		t.Fatalf("WriteReward: %v", err)
	}
	rw, err := art.ReadReward(jobID, attID)
	if err != nil || !rw.Passed || rw.Score != 1.0 {
		t.Fatalf("ReadReward mismatch: %+v err=%v", rw, err)
	}

	atif := ExportATIF(&domain.Trial{
		ID:              "tr_1",
		JobID:           jobID,
		ActiveAttemptID: attID,
		Axes:            map[string]string{"model": "claude-sonnet-4-5", "harness": "claude-code"},
		Reward:          rw,
	}, allEvents)
	if atif.SchemaVersion != "ATIF-v1.2" || len(atif.Steps) != 3 || atif.Metadata["attempt_id"] != attID {
		t.Fatalf("unexpected ATIF output: %+v", atif)
	}

	if err := art.RemoveAttemptDir(jobID, attID); err != nil {
		t.Fatalf("RemoveAttemptDir: %v", err)
	}
	if _, err := os.Stat(art.AttemptDir(jobID, attID)); !os.IsNotExist(err) {
		t.Fatalf("expected attempt dir removed, stat err=%v", err)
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
