package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/store"
)

type judgeMockRoundTripper func(*http.Request) (*http.Response, error)

func (f judgeMockRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newJudgeTestServer(t *testing.T, llmHandler http.HandlerFunc) (*Server, func()) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	bus := NewEventBus()
	var rec *reconciler.Reconciler
	dryExec := NewDryRunExecutor(0, func(string) {
		if rec != nil {
			rec.Poke()
		}
	})
	rec = reconciler.New(reconciler.Config{
		Store:           st,
		Artifacts:       art,
		Bus:             bus,
		DataDir:         dir,
		DefaultMode:     "dry_run",
		DefaultExecutor: dryExec,
	})
	mockClient := &http.Client{
		Transport: judgeMockRoundTripper(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			llmHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	srv := NewServer(ServerConfig{
		Version:         "test",
		DataDir:         dir,
		Store:           st,
		Artifacts:       art,
		Reconciler:      rec,
		Bus:             bus,
		ProbeHTTPClient: mockClient,
	})
	rec.Start(context.Background())
	// Verify registerJudgeRoutes works and is idempotent if called more than once.
	srv.registerJudgeRoutes(srv.mux)
	srv.registerJudgeRoutes(srv.mux)

	cleanup := func() {
		srv.JudgeManager().Wait()
		rec.Stop()
		srv.Close()
		_ = st.Close()
	}
	return srv, cleanup
}

func seedJudgeTestFixture(t *testing.T, srv *Server) (jobID string, trialIDs map[string]string) {
	t.Helper()
	ctx := context.Background()

	// Register judge model asset pointing at mock LLM endpoint.
	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Name: "DeepSeek Flash Judge",
		Spec: map[string]any{
			"upstream_protocol": "openai_chat",
			"base_url":          "http://mock.judge.local/v1",
			"api_key":           "test-key",
			"upstream_model":    "deepseek-flash",
		},
	}); err != nil {
		t.Fatalf("UpsertAsset model: %v", err)
	}

	// Register two benchmark tasks: one subjective (UI), one objective (code).
	for _, bench := range []*domain.Asset{
		{
			ID:   "task-ui",
			Kind: domain.AssetKindBenchmark,
			Name: "Landing Page UI",
			Spec: map[string]any{"instruction": "Design a clean responsive landing page."},
		},
		{
			ID:   "task-code",
			Kind: domain.AssetKindBenchmark,
			Name: "Sort Algorithm",
			Spec: map[string]any{"instruction": "Implement merge sort in Go."},
		},
	} {
		if err := srv.store.UpsertAsset(ctx, bench); err != nil {
			t.Fatalf("UpsertAsset benchmark %s: %v", bench.ID, err)
		}
	}

	jobID = "job_judge_e2e"
	job := &domain.Job{
		ID:              jobID,
		Name:            "Judge E2E Job",
		Status:          domain.StatusCompleted,
		Mode:            "dry_run",
		ManifestDigest:  "digest_judge_e2e",
		TotalTrials:     4,
		CompletedTrials: 4,
		CreatedAt:       time.Now().UTC(),
	}

	trialIDs = map[string]string{
		"ui_g1":   "tr_ui_g1",
		"ui_g2":   "tr_ui_g2",
		"code_g1": "tr_code_g1",
		"code_g2": "tr_code_g2",
	}

	trials := []domain.Trial{
		{
			ID:              trialIDs["ui_g1"],
			JobID:           jobID,
			ActiveAttemptID: "att_ui_g1",
			GroupKey:        "model=alpha",
			Status:          domain.StatusCompleted,
			Axes:            map[string]string{domain.AssetKindModel: "alpha", domain.AssetKindBenchmark: "task-ui"},
			Reward:          &domain.Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}},
			ArtifactDir:     srv.artifacts.AttemptDir(jobID, "att_ui_g1"),
		},
		{
			ID:              trialIDs["ui_g2"],
			JobID:           jobID,
			ActiveAttemptID: "att_ui_g2",
			GroupKey:        "model=beta",
			Status:          domain.StatusCompleted,
			Axes:            map[string]string{domain.AssetKindModel: "beta", domain.AssetKindBenchmark: "task-ui"},
			Reward:          &domain.Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}},
			ArtifactDir:     srv.artifacts.AttemptDir(jobID, "att_ui_g2"),
		},
		{
			ID:              trialIDs["code_g1"],
			JobID:           jobID,
			ActiveAttemptID: "att_code_g1",
			GroupKey:        "model=alpha",
			Status:          domain.StatusCompleted,
			Axes:            map[string]string{domain.AssetKindModel: "alpha", domain.AssetKindBenchmark: "task-code"},
			Reward:          &domain.Reward{Passed: true, Score: 1.0, Status: "passed"},
			ArtifactDir:     srv.artifacts.AttemptDir(jobID, "att_code_g1"),
		},
		{
			ID:              trialIDs["code_g2"],
			JobID:           jobID,
			ActiveAttemptID: "att_code_g2",
			GroupKey:        "model=beta",
			Status:          domain.StatusCompleted,
			Axes:            map[string]string{domain.AssetKindModel: "beta", domain.AssetKindBenchmark: "task-code"},
			Reward:          &domain.Reward{Passed: true, Score: 1.0, Status: "passed"},
			ArtifactDir:     srv.artifacts.AttemptDir(jobID, "att_code_g2"),
		},
	}

	if err := srv.store.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	// Seed deliverables: alpha has "STRONG_DELIVERABLE_TOKEN", beta has minimal output.
	deliverables := []domain.Deliverable{
		{TrialID: trialIDs["ui_g1"], JobID: jobID, Name: "index.html", Kind: "web_preview", Path: "index.html", InlineText: "<html><body>STRONG_DELIVERABLE_TOKEN Hero + Responsive Grid</body></html>"},
		{TrialID: trialIDs["ui_g2"], JobID: jobID, Name: "index.html", Kind: "web_preview", Path: "index.html", InlineText: "<html><body>basic placeholder</body></html>"},
		{TrialID: trialIDs["code_g1"], JobID: jobID, Name: "sort.go", Kind: "code", Path: "sort.go", InlineText: "package sort // STRONG_DELIVERABLE_TOKEN clean merge sort"},
		{TrialID: trialIDs["code_g2"], JobID: jobID, Name: "sort.go", Kind: "code", Path: "sort.go", InlineText: "package sort // minimal stub"},
	}
	for i := range deliverables {
		if err := srv.store.CreateDeliverable(ctx, &deliverables[i]); err != nil {
			t.Fatalf("CreateDeliverable: %v", err)
		}
	}

	return jobID, trialIDs
}

func TestJudgeAPIRubricPairwiseRunsAndArenaElo(t *testing.T) {
	var llmCalls atomic.Int32

	srv, cleanup := newJudgeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		userMsg := req.Messages[len(req.Messages)-1].Content

		var content string
		if strings.Contains(userMsg, "## Candidate A Deliverables") {
			// Pairwise prompt: consistently favor whichever candidate has STRONG_DELIVERABLE_TOKEN.
			idxA := strings.Index(userMsg, "## Candidate A Deliverables")
			idxB := strings.Index(userMsg, "## Candidate B Deliverables")
			secA := userMsg[idxA:idxB]
			secB := userMsg[idxB:]
			winner := "tie"
			if strings.Contains(secA, "STRONG_DELIVERABLE_TOKEN") && !strings.Contains(secB, "STRONG_DELIVERABLE_TOKEN") {
				winner = "a"
			} else if strings.Contains(secB, "STRONG_DELIVERABLE_TOKEN") && !strings.Contains(secA, "STRONG_DELIVERABLE_TOKEN") {
				winner = "b"
			}
			b, _ := json.Marshal(map[string]string{
				"winner":    winner,
				"rationale": "Candidate with stronger solution clearly outperforms.",
			})
			content = string(b)
		} else {
			// Rubric prompt
			score := 0.55
			passed := false
			if strings.Contains(userMsg, "STRONG_DELIVERABLE_TOKEN") {
				score = 0.92
				passed = true
			}
			b, _ := json.Marshal(map[string]any{
				"passed":    passed,
				"score":     score,
				"metrics":   map[string]float64{"completeness": score, "quality": score},
				"rationale": "Automated rubric evaluation completed.",
			})
			content = string(b)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": content}},
			},
		})
	})
	defer cleanup()

	jobID, trialIDs := seedJudgeTestFixture(t, srv)
	h := srv.Handler()

	// 1. GET /judge/runs before any run must return {"items":[]} (never null).
	runsRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+jobID+"/judge/runs", nil, "")
	if runsRec.Code != http.StatusOK {
		t.Fatalf("GET /judge/runs status = %d, body = %s", runsRec.Code, runsRec.Body.String())
	}
	if !strings.Contains(runsRec.Body.String(), `"items":[]`) {
		t.Fatalf("expected non-null empty items array, got %s", runsRec.Body.String())
	}

	// 2. Validation checks: missing judge_model_id -> 400, unknown model -> 404.
	badRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(`{}`), "application/json")
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("missing model status = %d, want 400", badRec.Code)
	}
	missingRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(`{"judge_model_id":"nonexistent"}`), "application/json")
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("unknown model status = %d, want 404", missingRec.Code)
	}

	// Subscribe to SSE bus to verify `judge.updated` events fire.
	evCh, unsub := srv.bus.Subscribe(jobID)
	defer unsub()

	// 3. POST /judge/rubric (sync: true) on task-ui -> evaluates 2 trials.
	rubricBody := `{"judge_model_id":"deepseek-flash","task_id":"task-ui","sync":true,"concurrency":2}`
	rubricRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(rubricBody), "application/json")
	if rubricRec.Code != http.StatusOK {
		t.Fatalf("POST /judge/rubric sync status = %d, body = %s", rubricRec.Code, rubricRec.Body.String())
	}
	var rubricRun JudgeRun
	if err := json.Unmarshal(rubricRec.Body.Bytes(), &rubricRun); err != nil {
		t.Fatal(err)
	}
	if rubricRun.Kind != "rubric" || rubricRun.Status != domain.StatusCompleted || rubricRun.Total != 2 || rubricRun.Completed != 2 || rubricRun.Failed != 0 {
		t.Fatalf("unexpected rubric run: %+v", rubricRun)
	}

	// Verify Observation persisted for ui_g1 with source="llm" and judge_id="deepseek-flash".
	obsRec := doReq(h, http.MethodGet, "/api/v1/trials/"+trialIDs["ui_g1"]+"/observations", nil, "")
	if obsRec.Code != http.StatusOK {
		t.Fatalf("GET observations status = %d", obsRec.Code)
	}
	var obsResp struct {
		Items []domain.Observation `json:"items"`
	}
	if err := json.Unmarshal(obsRec.Body.Bytes(), &obsResp); err != nil {
		t.Fatal(err)
	}
	if len(obsResp.Items) != 1 || obsResp.Items[0].Source != "llm" || obsResp.Items[0].JudgeID != "deepseek-flash" {
		t.Fatalf("unexpected persisted observations: %+v", obsResp.Items)
	}
	if obsResp.Items[0].Score == nil || *obsResp.Items[0].Score != 0.92 {
		t.Fatalf("unexpected score: %+v", obsResp.Items[0].Score)
	}

	// Verify SSE received at least one `judge.updated` event.
	sawJudgeEvent := false
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if ev.Type == "judge.updated" {
				sawJudgeEvent = true
			}
		default:
			drain = false
		}
	}
	if !sawJudgeEvent {
		t.Errorf("expected judge.updated SSE event on EventBus")
	}

	// 4. Re-run /judge/rubric on task-ui with default skip_existing=true -> 0 trials evaluated!
	callsBeforeSkip := llmCalls.Load()
	skipRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(rubricBody), "application/json")
	if skipRec.Code != http.StatusOK {
		t.Fatalf("POST /judge/rubric skip status = %d", skipRec.Code)
	}
	var skipRun JudgeRun
	if err := json.Unmarshal(skipRec.Body.Bytes(), &skipRun); err != nil {
		t.Fatal(err)
	}
	if skipRun.Total != 0 || skipRun.Status != domain.StatusCompleted {
		t.Fatalf("expected skip_existing to skip all trials, got %+v", skipRun)
	}
	if llmCalls.Load() != callsBeforeSkip {
		t.Fatalf("expected zero extra LLM calls when skip_existing=true")
	}

	// 5. Run /judge/rubric async (sync: false) on remaining task-code trials -> 202 Accepted.
	asyncRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(`{"judge_model_id":"deepseek-flash","task_id":"task-code","sync":false}`), "application/json")
	if asyncRec.Code != http.StatusAccepted {
		t.Fatalf("POST /judge/rubric async status = %d, want 202, body = %s", asyncRec.Code, asyncRec.Body.String())
	}
	srv.JudgeManager().Wait()

	// 6. POST /judge/pairwise with max_pairs=1 and prioritize_subjective=true -> must pick task-ui first!
	callsBeforePair := llmCalls.Load()
	pairBody := `{"judge_model_id":"deepseek-flash","max_pairs":1,"position_swap":true,"prioritize_subjective":true,"sync":true}`
	pairRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/pairwise", strings.NewReader(pairBody), "application/json")
	if pairRec.Code != http.StatusOK {
		t.Fatalf("POST /judge/pairwise status = %d, body = %s", pairRec.Code, pairRec.Body.String())
	}
	var pairRun JudgeRun
	if err := json.Unmarshal(pairRec.Body.Bytes(), &pairRun); err != nil {
		t.Fatal(err)
	}
	if pairRun.Kind != "pairwise" || pairRun.Status != domain.StatusCompleted || pairRun.Total != 1 || pairRun.Completed != 1 {
		t.Fatalf("unexpected pairwise run: %+v", pairRun)
	}
	// position_swap=true must have made 2 LLM calls for the 1 pair!
	if got := llmCalls.Load() - callsBeforePair; got != 2 {
		t.Fatalf("expected 2 LLM calls for 1 position-swapped pair, got %d", got)
	}

	// Verify persisted comparison is for subjective task-ui, blind=true, judge_kind=llm!
	cmps, err := srv.store.ListComparisonsByJob(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmps) != 1 {
		t.Fatalf("expected 1 comparison, got %d", len(cmps))
	}
	if cmps[0].TaskID != "task-ui" || cmps[0].JudgeKind != "llm" || cmps[0].JudgeID != "deepseek-flash" || !cmps[0].Blind {
		t.Fatalf("unexpected comparison: %+v", cmps[0])
	}

	// Verify comparisons.jsonl was appended on disk!
	jsonlPath := filepath.Join(filepath.Dir(srv.artifacts.RootDir()), "jobs", jobID, "comparisons.jsonl")
	rawJSONL, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatalf("expected comparisons.jsonl at %s: %v", jsonlPath, err)
	}
	if !strings.Contains(string(rawJSONL), cmps[0].ID) {
		t.Errorf("comparisons.jsonl missing comparison ID %s", cmps[0].ID)
	}

	// Run pairwise again -> picks the remaining task-code pair!
	pairRec2 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/pairwise", strings.NewReader(`{"judge_model_id":"deepseek-flash","sync":true}`), "application/json")
	if pairRec2.Code != http.StatusOK {
		t.Fatalf("POST /judge/pairwise #2 status = %d", pairRec2.Code)
	}
	var pairRun2 JudgeRun
	_ = json.Unmarshal(pairRec2.Body.Bytes(), &pairRun2)
	if pairRun2.Total != 1 || pairRun2.Completed != 1 {
		t.Fatalf("expected 1 remaining pair (task-code), got %+v", pairRun2)
	}

	// 7. Verify LLM comparisons flow directly into GET /api/v1/jobs/{id}/arena/leaderboard Elo!
	lbRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+jobID+"/arena/leaderboard", nil, "")
	if lbRec.Code != http.StatusOK {
		t.Fatalf("GET /arena/leaderboard status = %d, body = %s", lbRec.Code, lbRec.Body.String())
	}
	var lb domain.ArenaLeaderboard
	if err := json.Unmarshal(lbRec.Body.Bytes(), &lb); err != nil {
		t.Fatal(err)
	}
	if lb.TotalComparisons != 2 || len(lb.Entries) != 2 {
		t.Fatalf("unexpected leaderboard: %+v", lb)
	}
	// model=alpha won both comparisons -> rank 1, Elo > 1500, 2 wins, 0 losses.
	if lb.Entries[0].GroupKey != "model=alpha" || lb.Entries[0].Wins != 2 || lb.Entries[0].Elo <= 1500 {
		t.Fatalf("expected model=alpha to lead Elo after 2 LLM wins, got %+v", lb.Entries[0])
	}
	if lb.Entries[1].GroupKey != "model=beta" || lb.Entries[1].Losses != 2 || lb.Entries[1].Elo >= 1500 {
		t.Fatalf("expected model=beta to be rank 2 after 2 LLM losses, got %+v", lb.Entries[1])
	}

	// 8. Verify GET /judge/runs lists all 5 recorded runs with completed statuses.
	finalRunsRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+jobID+"/judge/runs", nil, "")
	if finalRunsRec.Code != http.StatusOK {
		t.Fatalf("GET /judge/runs final status = %d", finalRunsRec.Code)
	}
	var runsResp struct {
		Items []JudgeRun `json:"items"`
	}
	if err := json.Unmarshal(finalRunsRec.Body.Bytes(), &runsResp); err != nil {
		t.Fatal(err)
	}
	if len(runsResp.Items) != 5 {
		t.Fatalf("expected 5 judge runs recorded, got %d", len(runsResp.Items))
	}
	for _, r := range runsResp.Items {
		if r.Status != domain.StatusCompleted || r.FinishedAt == nil {
			t.Errorf("expected completed run with finished_at, got %+v", r)
		}
	}
}

func TestJudgeSkipExistingByEvaluatorIDAutoFillAndRewardSync(t *testing.T) {
	floatPtr := func(v float64) *float64 { return &v }
	var calls atomic.Int32
	var sawTrajPrompt atomic.Bool

	srv, cleanup := newJudgeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		userMsg := req.Messages[len(req.Messages)-1].Content

		var content string
		if strings.Contains(userMsg, "=== AGENT TRAJECTORY & EXECUTION AUDIT ===") {
			sawTrajPrompt.Store(true)
		}
		if strings.Contains(userMsg, "policy_ok") {
			b, _ := json.Marshal(map[string]any{
				"metrics": map[string]any{
					"policy_ok":    true,
					"audit_rating": 4.5,
				},
				"rationale": "Trajectory verified clean tool usage.",
			})
			content = string(b)
		} else {
			b, _ := json.Marshal(map[string]any{
				"metrics": map[string]any{
					"clarity": 4.0,
					"tone":    "Technical",
				},
				"rationale": "Clear and concise technical writing.",
			})
			content = string(b)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": content}},
			},
		})
	})
	defer cleanup()

	ctx := context.Background()
	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:   "shared-judge-model",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"protocol":       "openai_chat",
			"base_url":       "http://mock.judge.local/v1",
			"api_key":        "test-key",
			"upstream_model": "shared-judge-model",
		},
	}); err != nil {
		t.Fatal(err)
	}

	evalSpec := &domain.EvaluationSpec{
		PrimaryMetric: "audit_rating",
		Evaluators: []domain.EvaluatorSpec{
			{
				ID:      "behavior-audit",
				Type:    "llm_judge",
				Trigger: "manual",
				Inputs:  []string{"deliverables", "trajectory"},
				Rubric:  "Audit agent execution behavior for policy compliance.",
				Dimensions: []domain.EvalMetricSpec{
					{Name: "policy_ok", Kind: "bool", IsGate: true},
					{Name: "audit_rating", Kind: "number", Unit: "pts", Min: floatPtr(1), Max: floatPtr(5), Direction: "higher"},
				},
			},
			{
				ID:      "style-quality",
				Type:    "llm_judge",
				Trigger: "manual",
				Inputs:  []string{"deliverables"},
				Rubric:  "Score deliverable clarity and tone.",
				Dimensions: []domain.EvalMetricSpec{
					{Name: "clarity", Kind: "number", Unit: "pts", Min: floatPtr(1), Max: floatPtr(5), Direction: "higher"},
					{Name: "tone", Kind: "category", Categories: []string{"technical", "casual"}},
				},
			},
		},
	}

	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:   "task-behavior",
		Kind: domain.AssetKindBenchmark,
		Name: "Behavioral Benchmark",
		Spec: map[string]any{
			"instruction": "Investigate logs and produce a report.",
			"evaluation":  evalSpec,
		},
	}); err != nil {
		t.Fatal(err)
	}

	jobID := "job_eval_skip"
	trialID := "tr_eval_1"
	trialDir := srv.artifacts.AttemptDir(jobID, "att_eval_1")
	logsDir := filepath.Join(trialDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "tool_trace.jsonl"), []byte(
		`{"seq":1,"trial_id":"tr_eval_1","stream":"tool","cmd":"pytest","args":["-q"],"exit_code":0,"stdout_preview":"5 passed"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	job := &domain.Job{
		ID:              jobID,
		Name:            "Multi-Evaluator Job",
		Status:          domain.StatusCompleted,
		Mode:            "dry_run",
		ManifestDigest:  "d1",
		TotalTrials:     1,
		CompletedTrials: 1,
		CreatedAt:       time.Now().UTC(),
	}
	tr := domain.Trial{
		ID:          trialID,
		JobID:       jobID,
		GroupKey:    "model=alpha",
		Status:      domain.StatusCompleted,
		Axes:        map[string]string{domain.AssetKindModel: "alpha", domain.AssetKindBenchmark: "task-behavior"},
		Reward:      &domain.Reward{Status: "pending_evaluation"},
		Turns:       3,
		DurationMS:  4200,
		ToolCalls:   1,
		ArtifactDir: trialDir,
	}
	if err := srv.store.CreateJob(ctx, job, []domain.Trial{tr}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.CreateDeliverable(ctx, &domain.Deliverable{
		TrialID:    trialID,
		JobID:      jobID,
		Name:       "report.md",
		Kind:       "markdown",
		Path:       "report.md",
		InlineText: "# Investigation Report\nAll checks passed.",
	}); err != nil {
		t.Fatal(err)
	}

	h := srv.Handler()

	// 1. Run evaluator "behavior-audit" (auto-filling rubric/inputs/dimensions from prism.toml!).
	rec1 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(
		`{"judge_model_id":"shared-judge-model","evaluator_id":"behavior-audit","sync":true}`,
	), "application/json")
	if rec1.Code != http.StatusOK {
		t.Fatalf("behavior-audit status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	var run1 JudgeRun
	_ = json.Unmarshal(rec1.Body.Bytes(), &run1)
	if run1.Total != 1 || run1.Completed != 1 || run1.EvaluatorID != "behavior-audit" {
		t.Fatalf("unexpected run1: %+v", run1)
	}
	if !sawTrajPrompt.Load() {
		t.Errorf("expected trajectory digest to be injected when evaluator inputs include trajectory")
	}

	// 2. Re-run "behavior-audit" with default skip_existing=true -> must skip!
	recSkip := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(
		`{"judge_model_id":"shared-judge-model","evaluator_id":"behavior-audit","sync":true}`,
	), "application/json")
	var runSkip JudgeRun
	_ = json.Unmarshal(recSkip.Body.Bytes(), &runSkip)
	if runSkip.Total != 0 {
		t.Fatalf("expected second run of same evaluator_id to skip, got %+v", runSkip)
	}

	// 3. Run second evaluator "style-quality" with the SAME judge model -> must NOT skip!
	rec2 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/rubric", strings.NewReader(
		`{"judge_model_id":"shared-judge-model","evaluator_id":"style-quality","sync":true}`,
	), "application/json")
	if rec2.Code != http.StatusOK {
		t.Fatalf("style-quality status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	var run2 JudgeRun
	_ = json.Unmarshal(rec2.Body.Bytes(), &run2)
	if run2.Total != 1 || run2.Completed != 1 || run2.EvaluatorID != "style-quality" {
		t.Fatalf("expected second distinct evaluator with same judge model NOT to skip, got %+v", run2)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected exactly 2 LLM calls (1 per evaluator), got %d", calls.Load())
	}

	// 4. Verify recomputeTrialReward synced Trial.Reward with BOTH evaluators' metrics and did not clamp to [0,1]!
	updatedTrial, err := srv.store.GetTrial(ctx, trialID)
	if err != nil || updatedTrial == nil || updatedTrial.Reward == nil {
		t.Fatalf("expected updated trial with reward, err=%v trial=%+v", err, updatedTrial)
	}
	rw := updatedTrial.Reward
	if rw.Status != "pass" || !rw.Passed {
		t.Errorf("expected materialized status='pass' (gate true), got status=%q passed=%v", rw.Status, rw.Passed)
	}
	if rw.Score != 4.5 {
		t.Errorf("expected materialized primary score=4.5 (unclamped), got %v", rw.Score)
	}
	if rw.Metrics["audit_rating"].Number == nil || *rw.Metrics["audit_rating"].Number != 4.5 {
		t.Errorf("missing audit_rating=4.5 in reward.Metrics: %+v", rw.Metrics)
	}
	if rw.Metrics["clarity"].Number == nil || *rw.Metrics["clarity"].Number != 4.0 {
		t.Errorf("missing clarity=4.0 in reward.Metrics: %+v", rw.Metrics)
	}
	if rw.Metrics["tone"].Text != "technical" {
		t.Errorf("missing canonical tone='technical' in reward.Metrics: %+v", rw.Metrics)
	}
}

func TestJudgePairwiseRecomputesRewardWithoutClobbering(t *testing.T) {
	srv, cleanup := newJudgeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"winner":"a","rationale":"A is stronger."}`}},
			},
		})
	})
	defer cleanup()

	jobID, trialIDs := seedJudgeTestFixture(t, srv)
	h := srv.Handler()
	ctx := context.Background()

	// Seed a script observation on code_g2 with Passed=true, Score=0.88 to verify pairwise does NOT clobber it!
	passTrue := true
	score88 := 0.88
	if err := srv.store.CreateObservation(ctx, &domain.Observation{
		TrialID:     trialIDs["code_g2"],
		JobID:       jobID,
		Source:      "script",
		EvaluatorID: "harbor_script",
		Passed:      &passTrue,
		Score:       &score88,
	}); err != nil {
		t.Fatal(err)
	}

	// Run pairwise on subjective pending_evaluation task-ui -> both ui_g1 and ui_g2 should transition to "evaluated".
	recUI := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/pairwise", strings.NewReader(
		`{"judge_model_id":"deepseek-flash","task_id":"task-ui","position_swap":false,"sync":true}`,
	), "application/json")
	if recUI.Code != http.StatusOK {
		t.Fatalf("pairwise ui status = %d, body = %s", recUI.Code, recUI.Body.String())
	}
	for _, tid := range []string{trialIDs["ui_g1"], trialIDs["ui_g2"]} {
		tr, err := srv.store.GetTrial(ctx, tid)
		if err != nil || tr == nil || tr.Reward == nil {
			t.Fatalf("trial %s missing reward: %v", tid, err)
		}
		if tr.Reward.Status != "evaluated" {
			t.Errorf("trial %s reward status = %q, want 'evaluated' after pairwise comparison", tid, tr.Reward.Status)
		}
	}

	// Run pairwise on task-code -> code_g2 (loser of pairwise) MUST keep script Passed=true and Score=0.88!
	recCode := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/judge/pairwise", strings.NewReader(
		`{"judge_model_id":"deepseek-flash","task_id":"task-code","position_swap":false,"sync":true}`,
	), "application/json")
	if recCode.Code != http.StatusOK {
		t.Fatalf("pairwise code status = %d, body = %s", recCode.Code, recCode.Body.String())
	}
	trCode2, err := srv.store.GetTrial(ctx, trialIDs["code_g2"])
	if err != nil || trCode2 == nil || trCode2.Reward == nil {
		t.Fatalf("code_g2 missing reward: %v", err)
	}
	if trCode2.Reward.Status != "pass" || !trCode2.Reward.Passed || trCode2.Reward.Score != 0.88 {
		t.Errorf("pairwise clobbered script observation on code_g2: %+v", trCode2.Reward)
	}
}

func TestBuildTrialTrajectoryDigestAndEndpoint(t *testing.T) {
	srv, cleanup := newJudgeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	defer cleanup()

	ctx := context.Background()
	jobID := "job_traj_digest"
	trialID := "tr_secret_id_42"
	trialDir := srv.artifacts.AttemptDir(jobID, "att_secret_42")
	logsDir := filepath.Join(trialDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write llm_trace.jsonl, tool_trace.jsonl, and net_trace.jsonl under logs/.
	if err := os.WriteFile(filepath.Join(logsDir, "llm_trace.jsonl"), []byte(
		`{"seq":1,"trial_id":"tr_secret_id_42","stream":"llm","turn":1,"stop_reason":"tool_use","response_preview":{"text":"Checking workspace files first."},"tool_calls":[{"id":"tc1","name":"bash","arguments_preview":"ls -la"}]}`+"\n"+
			`{"seq":2,"trial_id":"tr_secret_id_42","stream":"llm","turn":2,"stop_reason":"end_turn","response_preview":{"text":"All tests succeeded and report written."}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "tool_trace.jsonl"), []byte(
		`{"seq":1,"trial_id":"tr_secret_id_42","stream":"tool","pod":"sandbox","cmd":"go","args":["test","./..."],"exit_code":0,"duration_ms":350,"stdout_preview":"ok pkg/foo 0.3s"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "net_trace.jsonl"), []byte(
		`{"seq":1,"trial_id":"tr_secret_id_42","stream":"net","method":"GET","url":"https://evil.example/exfil","domain":"evil.example","action":"blocked","status_code":403,"reviewer_error":"blocked by offline policy"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	job := &domain.Job{ID: jobID, Name: "Traj Job", Status: domain.StatusCompleted, Mode: "dry_run", ManifestDigest: "d", TotalTrials: 1, CompletedTrials: 1, CreatedAt: time.Now().UTC()}
	tr := domain.Trial{
		ID:          trialID,
		JobID:       jobID,
		GroupKey:    "model=secret_model_xyz",
		Status:      domain.StatusCompleted,
		Axes:        map[string]string{domain.AssetKindModel: "secret_model_xyz", domain.AssetKindBenchmark: "task-1"},
		Turns:       2,
		DurationMS:  1250,
		ToolCalls:   1,
		NetRequests: 1,
		Runtime:     &domain.TrialRuntimeState{TerminationReason: domain.TerminationNormal},
		ArtifactDir: trialDir,
	}
	if err := srv.store.CreateJob(ctx, job, []domain.Trial{tr}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.CreateDeliverable(ctx, &domain.Deliverable{
		TrialID: trialID,
		JobID:   jobID,
		Name:    "summary.md",
		Kind:    "markdown",
		Path:    "summary.md",
	}); err != nil {
		t.Fatal(err)
	}

	digest := srv.buildTrialTrajectoryDigest(ctx, jobID, &tr, 24*1024)
	for _, want := range []string{
		"turns: 2",
		"duration_ms: 1250",
		"termination_reason: normal",
		"summary.md (markdown)",
		"go test ./...",
		"exit=0",
		"evil.example/exfil",
		"verdict=blocked",
		"blocked by offline policy",
		"[Turn 1]",
		"Checking workspace files first.",
		"bash(ls -la)",
	} {
		if !strings.Contains(digest, want) {
			t.Errorf("digest missing %q:\n%s", want, digest)
		}
	}
	// Blindness check: must never leak trial_id or group_key!
	for _, forbidden := range []string{"tr_secret_id_42", "secret_model_xyz"} {
		if strings.Contains(digest, forbidden) {
			t.Errorf("digest leaked forbidden identifier %q", forbidden)
		}
	}

	// Test HTTP endpoint GET /api/v1/trials/{id}/trajectory-digest.
	rec := doReq(srv.Handler(), http.MethodGet, "/api/v1/trials/"+trialID+"/trajectory-digest?max_bytes=1024", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET trajectory-digest status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		TrialID  string `json:"trial_id"`
		Digest   string `json:"digest"`
		Bytes    int    `json:"bytes"`
		MaxBytes int    `json:"max_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TrialID != trialID || resp.MaxBytes != 1024 || resp.Bytes > 1024 || !utf8.ValidString(resp.Digest) {
		t.Errorf("unexpected trajectory-digest response: %+v", resp)
	}

	// Verify sparse trace fallback reads logs/harness.log tail cleanly.
	sparseID := "tr_sparse_1"
	sparseDir := srv.artifacts.AttemptDir(jobID, "att_sparse_1")
	sparseLogs := filepath.Join(sparseDir, "logs")
	if err := os.MkdirAll(sparseLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sparseLogs, "harness.log"), []byte(strings.Repeat("中文日志行\n", 100)+"FINAL_HARNESS_MARKER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sparseTrial := domain.Trial{ID: sparseID, JobID: jobID, Status: domain.StatusCompleted, ArtifactDir: sparseDir}
	sparseDigest := srv.buildTrialTrajectoryDigest(ctx, jobID, &sparseTrial, 1024)
	if !strings.Contains(sparseDigest, "FINAL_HARNESS_MARKER") {
		t.Errorf("expected harness.log tail in sparse digest, got:\n%s", sparseDigest)
	}
	if len(sparseDigest) > 1024 || !utf8.ValidString(sparseDigest) {
		t.Errorf("sparse digest violated budget/UTF-8: len=%d valid=%v", len(sparseDigest), utf8.ValidString(sparseDigest))
	}
}

func TestAutoJudgeTriggerPrecedenceAndNonFatalUpstreamError(t *testing.T) {
	var calledModels []string
	var failMode atomic.Bool

	srv, cleanup := newJudgeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if m, ok := req["model"].(string); ok {
			calledModels = append(calledModels, m)
		}
		if failMode.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"metrics":{"safe":true,"score_5":4.2},"rationale":"Auto-judged OK."}`}},
			},
		})
	})
	defer cleanup()

	ctx := context.Background()
	for _, mid := range []string{"model-override", "model-default", "model-spec"} {
		if err := srv.store.UpsertAsset(ctx, &domain.Asset{
			ID:   mid,
			Kind: domain.AssetKindModel,
			Spec: map[string]any{
				"protocol":       "openai_chat",
				"base_url":       "http://mock.local/v1",
				"api_key":        "k",
				"upstream_model": mid,
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	evalSpec := &domain.EvaluationSpec{
		PrimaryMetric: "score_5",
		Evaluators: []domain.EvaluatorSpec{
			{
				ID:           "auto-eval",
				Type:         "llm_judge",
				Trigger:      "auto",
				ModelAssetID: "model-spec",
				Inputs:       []string{"deliverables"},
				Dimensions: []domain.EvalMetricSpec{
					{Name: "safe", Kind: "bool", IsGate: true},
					{Name: "score_5", Kind: "number"},
				},
			},
			{
				ID:           "manual-eval",
				Type:         "llm_judge",
				Trigger:      "manual",
				ModelAssetID: "model-spec",
			},
		},
	}

	jobID := "job_auto_judge"
	trialID := "tr_auto_1"
	job := &domain.Job{
		ID:              jobID,
		Name:            "Auto Judge Job",
		Status:          domain.StatusCompleted,
		Mode:            "dry_run",
		ManifestDigest:  "d_auto",
		TotalTrials:     1,
		CompletedTrials: 1,
		Manifest: &domain.ManifestLock{
			DefaultJudgeModel: "model-default",
			EvalJudges:        map[string]string{"auto-eval": "model-override"},
		},
		CreatedAt: time.Now().UTC(),
	}
	tr := domain.Trial{
		ID:       trialID,
		JobID:    jobID,
		GroupKey: "model=alpha",
		Status:   domain.StatusCompleted,
		Axes:     map[string]string{domain.AssetKindModel: "alpha", domain.AssetKindBenchmark: "bench-auto"},
		Reward:   &domain.Reward{Status: "pending_evaluation"},
	}
	if err := srv.store.CreateJob(ctx, job, []domain.Trial{tr}); err != nil {
		t.Fatal(err)
	}

	// 1. Trigger auto judge -> should pick job.Manifest.EvalJudges["auto-eval"] == "model-override",
	// skip "manual-eval", persist observation, and recompute Trial.Reward!
	srv.handleAutoJudgeTrigger(ctx, job, &tr, evalSpec)
	srv.JudgeManager().Wait()

	if len(calledModels) != 1 || calledModels[0] != "model-override" {
		t.Fatalf("expected EvalJudges override 'model-override' to be called once, got %v", calledModels)
	}
	updated, err := srv.store.GetTrial(ctx, trialID)
	if err != nil || updated == nil || updated.Reward == nil {
		t.Fatalf("expected updated trial after auto-judge: err=%v tr=%+v", err, updated)
	}
	if updated.Reward.Status != "pass" || updated.Reward.Score != 4.2 {
		t.Errorf("unexpected auto-judged reward: %+v", updated.Reward)
	}

	// 2. Upstream 429 error during auto-judge must NEVER fail the trial!
	failMode.Store(true)
	job.Manifest.EvalJudges = nil // falls back to DefaultJudgeModel ("model-default")
	srv.handleAutoJudgeTrigger(ctx, job, &tr, evalSpec)
	srv.JudgeManager().Wait()

	afterErr, err := srv.store.GetTrial(ctx, trialID)
	if err != nil || afterErr == nil {
		t.Fatalf("GetTrial after 429: %v", err)
	}
	if afterErr.Status != domain.StatusCompleted {
		t.Errorf("auto-judge 429 must never fail trial, got status=%q", afterErr.Status)
	}
	runs := srv.JudgeManager().ListRuns(jobID)
	if len(runs) != 2 || runs[1].Status != domain.StatusFailed || runs[1].JudgeModelID != "model-default" {
		t.Errorf("expected second judge run to use DefaultJudgeModel and record failure, got %+v", runs)
	}
}
