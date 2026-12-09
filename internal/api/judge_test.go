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

	"github.com/prismbench/prismbench/internal/domain"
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
	sched := NewScheduler(st, art, bus, NewDryRunRunner(0))
	mockClient := &http.Client{
		Transport: judgeMockRoundTripper(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			llmHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	srv := NewServer(ServerConfig{
		Version:         "test",
		Store:           st,
		Artifacts:       art,
		Scheduler:       sched,
		Bus:             bus,
		ProbeHTTPClient: mockClient,
	})
	// Verify registerJudgeRoutes works and is idempotent if called more than once.
	srv.registerJudgeRoutes(srv.mux)
	srv.registerJudgeRoutes(srv.mux)

	cleanup := func() {
		srv.JudgeManager().Wait()
		sched.Wait()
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
			ID:          trialIDs["ui_g1"],
			JobID:       jobID,
			GroupKey:    "model=alpha",
			Status:      domain.StatusCompleted,
			Axes:        map[string]string{domain.AssetKindModel: "alpha", domain.AssetKindBenchmark: "task-ui"},
			Reward:      &domain.Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}},
			ArtifactDir: srv.artifacts.TrialDir(jobID, trialIDs["ui_g1"]),
		},
		{
			ID:          trialIDs["ui_g2"],
			JobID:       jobID,
			GroupKey:    "model=beta",
			Status:      domain.StatusCompleted,
			Axes:        map[string]string{domain.AssetKindModel: "beta", domain.AssetKindBenchmark: "task-ui"},
			Reward:      &domain.Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}},
			ArtifactDir: srv.artifacts.TrialDir(jobID, trialIDs["ui_g2"]),
		},
		{
			ID:          trialIDs["code_g1"],
			JobID:       jobID,
			GroupKey:    "model=alpha",
			Status:      domain.StatusCompleted,
			Axes:        map[string]string{domain.AssetKindModel: "alpha", domain.AssetKindBenchmark: "task-code"},
			Reward:      &domain.Reward{Passed: true, Score: 1.0, Status: "passed"},
			ArtifactDir: srv.artifacts.TrialDir(jobID, trialIDs["code_g1"]),
		},
		{
			ID:          trialIDs["code_g2"],
			JobID:       jobID,
			GroupKey:    "model=beta",
			Status:      domain.StatusCompleted,
			Axes:        map[string]string{domain.AssetKindModel: "beta", domain.AssetKindBenchmark: "task-code"},
			Reward:      &domain.Reward{Passed: true, Score: 1.0, Status: "passed"},
			ArtifactDir: srv.artifacts.TrialDir(jobID, trialIDs["code_g2"]),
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
