package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
)

func newTestServer(t *testing.T, stepDelay time.Duration) (*Server, *Scheduler, func()) {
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
	sched := NewScheduler(st, art, bus, NewDryRunRunner(stepDelay))
	srv := NewServer(ServerConfig{
		Version:   "test",
		Store:     st,
		Artifacts: art,
		Scheduler: sched,
		Bus:       bus,
	})
	cleanup := func() {
		sched.Wait()
		_ = st.Close()
	}
	return srv, sched, cleanup
}

func doReq(handler http.Handler, method, target string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndAssetsCRUD(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()

	// Health + CORS
	rec := doReq(h, http.MethodGet, "/api/v1/health", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("expected CORS header")
	}

	// Create asset
	body := `{"id":"demo-model","kind":"model","name":"Demo Model","tags":["fast"],"spec":{"provider":"anthropic"}}`
	rec2 := doReq(h, http.MethodPost, "/api/v1/assets", strings.NewReader(body), "application/json")
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create asset status = %d, body = %s", rec2.Code, rec2.Body.String())
	}

	// List filtered
	rec3 := doReq(h, http.MethodGet, "/api/v1/assets?kind=model", nil, "")
	if rec3.Code != http.StatusOK {
		t.Fatalf("list assets status = %d", rec3.Code)
	}
	var listRes struct {
		Items []domain.Asset `json:"items"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &listRes); err != nil {
		t.Fatal(err)
	}
	if len(listRes.Items) != 1 || listRes.Items[0].ID != "demo-model" {
		t.Fatalf("unexpected assets list: %+v", listRes.Items)
	}

	// Update asset
	rec4 := doReq(h, http.MethodPut, "/api/v1/assets/model/demo-model", strings.NewReader(`{"name":"Updated Model"}`), "application/json")
	if rec4.Code != http.StatusOK {
		t.Fatalf("update asset status = %d", rec4.Code)
	}

	// Delete asset
	rec5 := doReq(h, http.MethodDelete, "/api/v1/assets/model/demo-model", nil, "")
	if rec5.Code != http.StatusOK {
		t.Fatalf("delete asset status = %d", rec5.Code)
	}
}

func TestCompileAndDryRunJobEndToEnd(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 2*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	expYAML := `
version: "0.1"
name: "g1-g4-e2e"
repeats: 1
concurrency: 2
budget:
  max_turns: 20
  max_cost_usd: 1.5
matrix:
  model: ["claude-sonnet-4-5"]
  harness: ["claude-code"]
  prompt: ["default", "anti-abandonment"]
  context: ["empty"]
  net_profile: ["offline", "filtered-vcr"]
  benchmark: ["cve-2024-demo-01"]
exclude:
  - net_profile: "offline"
    prompt: "anti-abandonment"
`
	// 1. Compile endpoint
	compilePayload, _ := json.Marshal(map[string]any{"yaml": expYAML})
	rec := doReq(h, http.MethodPost, "/api/v1/experiments/compile", bytes.NewReader(compilePayload), "application/json")
	var compileOut struct {
		TrialCount          int                  `json:"trial_count"`
		EstimatedMaxCostUSD float64              `json:"estimated_max_cost_usd"`
		Manifest            *domain.ManifestLock `json:"manifest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &compileOut); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || compileOut.TrialCount != 3 {
		t.Fatalf("compile failed: status=%d count=%d body=%s", rec.Code, compileOut.TrialCount, rec.Body.String())
	}

	// 2. Create job (dry_run)
	jobPayload, _ := json.Marshal(map[string]any{"yaml": expYAML, "mode": "dry_run"})
	rec2 := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(jobPayload), "application/json")
	var createOut struct {
		ID     string         `json:"id"`
		Job    *domain.Job    `json:"job"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &createOut); err != nil {
		t.Fatal(err)
	}
	if rec2.Code != http.StatusCreated || createOut.ID == "" || len(createOut.Trials) != 3 {
		t.Fatalf("create job failed: status=%d out=%+v", rec2.Code, createOut)
	}

	// Wait for dry-run job to finish
	sched.Wait()

	// 3. Get Job detail
	rec3 := doReq(h, http.MethodGet, "/api/v1/jobs/"+createOut.ID, nil, "")
	var jobDetail struct {
		Job    *domain.Job    `json:"job"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &jobDetail); err != nil {
		t.Fatal(err)
	}
	if jobDetail.Job.Status != domain.StatusCompleted || jobDetail.Job.CompletedTrials != 3 {
		t.Fatalf("expected completed job with 3 trials, got status=%s completed=%d", jobDetail.Job.Status, jobDetail.Job.CompletedTrials)
	}

	// 4. Ablation report
	rec4 := doReq(h, http.MethodGet, "/api/v1/jobs/"+createOut.ID+"/ablation", nil, "")
	var ablation domain.AblationReport
	if err := json.Unmarshal(rec4.Body.Bytes(), &ablation); err != nil {
		t.Fatal(err)
	}
	if len(ablation.Groups) != 3 {
		t.Fatalf("expected 3 ablation groups, got %d", len(ablation.Groups))
	}
	if ablation.Overall.Currency != "USD" || ablation.Overall.TotalCostNative <= 0 {
		t.Fatalf("expected native currency cost aggregated in ablation report, got %+v", ablation.Overall)
	}

	// 5. Trial detail + merged three-stream traces + ATIF export
	var netTrialID string
	for _, tr := range jobDetail.Trials {
		if tr.Axes["net_profile"] == "filtered-vcr" {
			netTrialID = tr.ID
			break
		}
	}
	if netTrialID == "" {
		t.Fatalf("expected a filtered-vcr trial")
	}

	recTrial := doReq(h, http.MethodGet, "/api/v1/trials/"+netTrialID, nil, "")
	if recTrial.Code != http.StatusOK {
		t.Fatalf("get trial status = %d", recTrial.Code)
	}

	rec5 := doReq(h, http.MethodGet, "/api/v1/trials/"+netTrialID+"/traces", nil, "")
	var tracesOut struct {
		Count int                 `json:"count"`
		Items []domain.TraceEvent `json:"items"`
	}
	if err := json.Unmarshal(rec5.Body.Bytes(), &tracesOut); err != nil {
		t.Fatal(err)
	}
	streamsSeen := map[string]bool{}
	for _, ev := range tracesOut.Items {
		streamsSeen[ev.Stream] = true
	}
	if !streamsSeen[domain.StreamLLM] || !streamsSeen[domain.StreamTool] || !streamsSeen[domain.StreamNet] {
		t.Fatalf("expected all 3 streams (llm/tool/net), got %v", streamsSeen)
	}

	rec6 := doReq(h, http.MethodGet, "/api/v1/trials/"+netTrialID+"/atif", nil, "")
	var atif domain.ATIFTrajectory
	if err := json.Unmarshal(rec6.Body.Bytes(), &atif); err != nil {
		t.Fatal(err)
	}
	if atif.SchemaVersion != "ATIF-v1.2" || len(atif.Steps) != tracesOut.Count {
		t.Fatalf("unexpected ATIF export: version=%s steps=%d", atif.SchemaVersion, len(atif.Steps))
	}
}

type syncBufferRecorder struct {
	mu      sync.Mutex
	header  http.Header
	code    int
	buf     bytes.Buffer
	flushed chan struct{}
}

func newSyncBufferRecorder() *syncBufferRecorder {
	return &syncBufferRecorder{
		header:  make(http.Header),
		flushed: make(chan struct{}, 16),
	}
}

func (r *syncBufferRecorder) Header() http.Header { return r.header }
func (r *syncBufferRecorder) WriteHeader(code int) {
	r.mu.Lock()
	r.code = code
	r.mu.Unlock()
}
func (r *syncBufferRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}
func (r *syncBufferRecorder) Flush() {
	select {
	case r.flushed <- struct{}{}:
	default:
	}
}
func (r *syncBufferRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func TestSSEStreamAndCancel(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 30*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	expYAML := `
name: "sse-cancel-test"
matrix:
  model: ["claude-sonnet-4-5"]
  benchmark: ["t1", "t2"]
`
	jobPayload, _ := json.Marshal(map[string]any{"yaml": expYAML})
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(jobPayload), "application/json")
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/"+created.ID+"/events", nil).WithContext(ctx)
	sseRec := newSyncBufferRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(sseRec, req)
	}()

	// Wait for at least the initial SSE event flush
	select {
	case <-sseRec.flushed:
	case <-time.After(1 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for SSE flush")
	}

	// Cancel job and disconnect SSE client
	cancelRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+created.ID+"/cancel", nil, "application/json")
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d", cancelRec.Code)
	}
	cancel()
	<-done
	sched.Wait()

	if !strings.Contains(sseRec.String(), "event: job.updated") {
		t.Fatalf("expected SSE output to contain job.updated event, got: %q", sseRec.String())
	}
}

func TestV02ComposeCompileAndJobMountedPersistence(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	v02YAML := `
version: "0.2"
name: "v02-api-compose-test"
sweep:
  model: ["claude-sonnet-4-5"]
  benchmark: ["cve-2024-demo-01"]
compose:
  toolset:
    mount: ["web-tools", "reverse-tools"]
  context:
    mount: ["skill-web-triage"]
    ablate: ["skill-gdb"]
`
	compilePayload, _ := json.Marshal(map[string]any{"yaml": v02YAML})
	rec := doReq(h, http.MethodPost, "/api/v1/experiments/compile", bytes.NewReader(compilePayload), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("compile status=%d body=%s", rec.Code, rec.Body.String())
	}
	var compileOut struct {
		TrialCount int                    `json:"trial_count"`
		Formula    []domain.FormulaFactor `json:"formula"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &compileOut); err != nil {
		t.Fatal(err)
	}
	if compileOut.TrialCount != 2 || len(compileOut.Formula) == 0 {
		t.Fatalf("expected 2 trials and formula, got count=%d formula=%+v", compileOut.TrialCount, compileOut.Formula)
	}

	jobPayload, _ := json.Marshal(map[string]any{"yaml": v02YAML, "mode": "dry_run"})
	rec2 := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(jobPayload), "application/json")
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create job status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &created)
	sched.Wait()

	rec3 := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID, nil, "")
	var detail struct {
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Trials) != 2 {
		t.Fatalf("expected 2 trials persisted, got %d", len(detail.Trials))
	}
	for _, tr := range detail.Trials {
		if len(tr.Mounted["toolset"]) != 2 || tr.Mounted["toolset"][0] != "web-tools" || tr.Mounted["toolset"][1] != "reverse-tools" {
			t.Fatalf("expected Mounted[toolset] persisted through SQLite, got %+v", tr.Mounted)
		}
	}
}

func TestJobBudgetEnforcementCancelsRemainingTrials(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 5*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	// Concurrency=1 so after trial 1 exceeds total_max_tokens=1000, remaining trials cancel!
	expYAML := `
version: "0.2"
name: "job-budget-limit-test"
concurrency: 1
job_budget:
  total_max_tokens: 1000
sweep:
  model: ["claude-sonnet-4-5"]
  benchmark: ["t1", "t2", "t3", "t4"]
`
	payload, _ := json.Marshal(map[string]any{"yaml": expYAML, "mode": "dry_run"})
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payload), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create job status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	sched.Wait()

	rec2 := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID, nil, "")
	var detail struct {
		Job    *domain.Job    `json:"job"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail.Job.Error, "job_budget_exceeded") {
		t.Fatalf("expected job_budget_exceeded error on job, got status=%s err=%q", detail.Job.Status, detail.Job.Error)
	}
	cancelled := 0
	for _, tr := range detail.Trials {
		if tr.Status == domain.StatusCancelled {
			cancelled++
		}
	}
	if cancelled == 0 {
		t.Fatalf("expected remaining trials cancelled after job budget exceeded, got trials=%+v", detail.Trials)
	}
}

func TestDeliverablesPreviewsObservationsAndBlindArenaFlow(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	expYAML := `
version: "0.2"
name: "arena-ui-test"
sweep:
  model: ["model-a", "model-b", "model-c"]
  benchmark: ["saas-pricing-ui"]
`
	payload, _ := json.Marshal(map[string]any{"yaml": expYAML, "mode": "dry_run"})
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payload), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create job: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID     string         `json:"id"`
		Trials []domain.Trial `json:"trials"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	sched.Wait()

	// Seed deliverables on disk + SQLite for each trial
	for _, tr := range created.Trials {
		delivDir := filepath.Join(srv.artifacts.TrialDir(created.ID, tr.ID), "deliverables")
		_ = os.MkdirAll(delivDir, 0o755)
		_ = os.WriteFile(filepath.Join(delivDir, "index.html"), []byte("<h1>"+tr.ID+"</h1>"), 0o644)
		_ = srv.store.CreateDeliverable(context.Background(), &domain.Deliverable{
			TrialID:    tr.ID,
			JobID:      created.ID,
			Name:       "pricing_page",
			Kind:       "web_preview",
			Path:       "index.html",
			MIME:       "text/html; charset=utf-8",
			SizeBytes:  20,
			PreviewURL: "/previews/" + tr.ID + "/index.html",
		})
	}

	// 1. Preview endpoint with CSP + nosniff + traversal rejection
	t0 := created.Trials[0]
	prevRec := doReq(h, http.MethodGet, "/previews/"+t0.ID+"/index.html", nil, "")
	if prevRec.Code != http.StatusOK || !strings.Contains(prevRec.Body.String(), t0.ID) {
		t.Fatalf("preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}
	if prevRec.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(prevRec.Header().Get("Content-Security-Policy"), "connect-src 'none'") {
		t.Fatalf("missing preview security headers: %+v", prevRec.Header())
	}
	travRec := doReq(h, http.MethodGet, "/previews/"+t0.ID+"/%2e%2e/reward.json", nil, "")
	if travRec.Code != http.StatusBadRequest && travRec.Code != http.StatusForbidden {
		t.Fatalf("expected encoded traversal rejected (400/403), got %d %s", travRec.Code, travRec.Body.String())
	}
	rawTravRec := doReq(h, http.MethodGet, "/previews/"+t0.ID+"/../reward.json", nil, "")
	if rawTravRec.Code == http.StatusOK {
		t.Fatalf("expected raw traversal blocked, got 200")
	}

	// 2. Deliverables & Observations endpoints
	dlvRec := doReq(h, http.MethodGet, "/api/v1/trials/"+t0.ID+"/deliverables", nil, "")
	if dlvRec.Code != http.StatusOK || !strings.Contains(dlvRec.Body.String(), "pricing_page") {
		t.Fatalf("list deliverables failed: %d %s", dlvRec.Code, dlvRec.Body.String())
	}
	obsBody := `{"source":"human","judge_id":"reviewer-1","passed":true,"score":0.9,"metrics":{"visual_polish":0.95},"rationale":"Clean toggle"}`
	obsPost := doReq(h, http.MethodPost, "/api/v1/trials/"+t0.ID+"/observations", strings.NewReader(obsBody), "application/json")
	if obsPost.Code != http.StatusCreated {
		t.Fatalf("create observation failed: %d %s", obsPost.Code, obsPost.Body.String())
	}
	obsList := doReq(h, http.MethodGet, "/api/v1/trials/"+t0.ID+"/observations", nil, "")
	if obsList.Code != http.StatusOK || !strings.Contains(obsList.Body.String(), "Clean toggle") {
		t.Fatalf("list observations failed: %d %s", obsList.Code, obsList.Body.String())
	}

	// 3. Single-blind Arena Next (must NOT leak axes, group_key, or model_slots!)
	nextRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/arena/next?mode=pairwise", nil, "")
	if nextRec.Code != http.StatusOK {
		t.Fatalf("arena next failed: %d %s", nextRec.Code, nextRec.Body.String())
	}
	rawNext := nextRec.Body.String()
	if strings.Contains(rawNext, `"group_key"`) || strings.Contains(rawNext, `"axes"`) || strings.Contains(rawNext, `"model_slots"`) || strings.Contains(rawNext, "model-a") {
		t.Fatalf("BLIND VIOLATION: arena/next leaked identity fields: %s", rawNext)
	}
	var arenaNext domain.ArenaNextResponse
	if err := json.Unmarshal(nextRec.Body.Bytes(), &arenaNext); err != nil {
		t.Fatal(err)
	}
	if len(arenaNext.Candidates) != 2 || arenaNext.RemainingPairs != 3 {
		t.Fatalf("unexpected arena next response: %+v", arenaNext)
	}

	// 4. Submit pairwise comparison + verify reveal & JSONL persistence
	cmpPayload, _ := json.Marshal(map[string]any{
		"mode":       "pairwise",
		"judge_kind": "human",
		"judge_id":   "reviewer-1",
		"blind":      true,
		"trial_a_id": created.Trials[0].ID,
		"trial_b_id": created.Trials[1].ID,
		"winner":     "a",
		"rationale":  "Better responsive table",
	})
	cmpRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+created.ID+"/comparisons", bytes.NewReader(cmpPayload), "application/json")
	if cmpRec.Code != http.StatusCreated {
		t.Fatalf("create comparison failed: %d %s", cmpRec.Code, cmpRec.Body.String())
	}
	var cmpResp struct {
		Comparison domain.Comparison         `json:"comparison"`
		Revealed   map[string]map[string]any `json:"revealed"`
	}
	if err := json.Unmarshal(cmpRec.Body.Bytes(), &cmpResp); err != nil {
		t.Fatal(err)
	}
	if len(cmpResp.Revealed) != 2 || cmpResp.Revealed[created.Trials[0].ID]["group_key"] == "" {
		t.Fatalf("expected revealed identities after comparison, got %+v", cmpResp.Revealed)
	}

	// Submit a ranking comparison across all 3 trials
	rankPayload, _ := json.Marshal(map[string]any{
		"mode":       "ranking",
		"judge_kind": "human",
		"blind":      true,
		"ranking":    []string{created.Trials[0].ID, created.Trials[1].ID, created.Trials[2].ID},
	})
	rankRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+created.ID+"/comparisons", bytes.NewReader(rankPayload), "application/json")
	if rankRec.Code != http.StatusCreated {
		t.Fatalf("create ranking comparison failed: %d %s", rankRec.Code, rankRec.Body.String())
	}

	// 5. Leaderboard Elo ordering + Ablation Elo merge
	lbRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/arena/leaderboard", nil, "")
	if lbRec.Code != http.StatusOK {
		t.Fatalf("leaderboard failed: %d %s", lbRec.Code, lbRec.Body.String())
	}
	var lb domain.ArenaLeaderboard
	if err := json.Unmarshal(lbRec.Body.Bytes(), &lb); err != nil {
		t.Fatal(err)
	}
	if lb.TotalComparisons != 2 || len(lb.Entries) != 3 || lb.Entries[0].Elo <= 1500 {
		t.Fatalf("unexpected leaderboard: %+v", lb)
	}

	ablRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/ablation", nil, "")
	var abl domain.AblationReport
	_ = json.Unmarshal(ablRec.Body.Bytes(), &abl)
	if len(abl.Groups) != 3 || abl.Groups[0].Elo == nil || abl.Groups[0].ArenaMatches == 0 {
		t.Fatalf("expected Elo and ArenaMatches populated on ablation groups, got %+v", abl.Groups)
	}
}

type barrierTrialRunner struct {
	mu           sync.Mutex
	active       int
	maxActive    int
	target       int
	allReached   chan struct{}
	closed       bool
}

func newBarrierTrialRunner(target int) *barrierTrialRunner {
	return &barrierTrialRunner{
		target:     target,
		allReached: make(chan struct{}),
	}
}

func (b *barrierTrialRunner) RunTrial(ctx context.Context, _ *domain.Job, _ *domain.Trial, _ func(domain.TraceEvent)) (*TrialRunResult, error) {
	b.mu.Lock()
	b.active++
	if b.active > b.maxActive {
		b.maxActive = b.active
	}
	if b.active >= b.target && !b.closed {
		b.closed = true
		close(b.allReached)
	}
	b.mu.Unlock()

	select {
	case <-b.allReached:
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
	}

	b.mu.Lock()
	b.active--
	b.mu.Unlock()

	return &TrialRunResult{
		DurationMS: 5,
		Reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
	}, nil
}

func TestConcurrencyZeroRunsAllTrialsConcurrently(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	// 1. Test via YAML with concurrency: 0 and 6 trials (> default 4!)
	runnerYAML := newBarrierTrialRunner(6)
	sched.RegisterRunner("barrier_yaml", runnerYAML)
	yamlBody := `
version: "0.2"
name: "unlimited-conc-yaml"
concurrency: 0
sweep:
  benchmark: ["t1", "t2", "t3", "t4", "t5", "t6"]
`
	payloadYAML, _ := json.Marshal(map[string]any{"yaml": yamlBody, "mode": "barrier_yaml"})
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payloadYAML), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create yaml job failed: %d %s", rec.Code, rec.Body.String())
	}
	var createdYAML struct {
		ID  string      `json:"id"`
		Job *domain.Job `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createdYAML); err != nil {
		t.Fatal(err)
	}
	if createdYAML.Job == nil || createdYAML.Job.Manifest == nil || createdYAML.Job.Manifest.Concurrency != 0 {
		t.Fatalf("expected compiled manifest concurrency=0 for YAML, got %+v", createdYAML.Job)
	}
	sched.Wait()
	if runnerYAML.maxActive != 6 {
		t.Fatalf("expected all 6 trials to execute simultaneously under concurrency: 0, peak active=%d", runnerYAML.maxActive)
	}

	// 2. Test via JSON {"spec": {"concurrency": 0, ...}} with 5 trials (> default 4!)
	runnerJSON := newBarrierTrialRunner(5)
	sched.RegisterRunner("barrier_json", runnerJSON)
	payloadJSON := []byte(`{
		"mode": "barrier_json",
		"spec": {
			"version": "0.2",
			"name": "unlimited-conc-json",
			"concurrency": 0,
			"sweep": { "benchmark": ["b1", "b2", "b3", "b4", "b5"] }
		}
	}`)
	rec2 := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payloadJSON), "application/json")
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create json job failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var createdJSON struct {
		ID  string      `json:"id"`
		Job *domain.Job `json:"job"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &createdJSON); err != nil {
		t.Fatal(err)
	}
	if createdJSON.Job == nil || createdJSON.Job.Manifest == nil || createdJSON.Job.Manifest.Concurrency != 0 {
		t.Fatalf("expected compiled manifest concurrency=0 for JSON spec, got %+v", createdJSON.Job)
	}
	sched.Wait()
	if runnerJSON.maxActive != 5 {
		t.Fatalf("expected all 5 trials to execute simultaneously under JSON concurrency: 0, peak active=%d", runnerJSON.maxActive)
	}
}

func TestListAssetsFilterByQueryAndTag(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	assets := []domain.Asset{
		{ID: "bench-re-01", Kind: domain.AssetKindBenchmark, Name: "Vault Binary", Description: "ELF reversing", Tags: []string{"reversing", "ctf-2025"}},
		{ID: "bench-web-01", Kind: domain.AssetKindBenchmark, Name: "Pricing Page", Description: "SaaS frontend", Tags: []string{"frontend", "subjective"}},
	}
	for _, a := range assets {
		b, _ := json.Marshal(a)
		rec := doReq(h, http.MethodPost, "/api/v1/assets", bytes.NewReader(b), "application/json")
		if rec.Code != http.StatusCreated {
			t.Fatalf("create asset failed: %d %s", rec.Code, rec.Body.String())
		}
	}

	// ?q matches tag case-insensitively
	rec := doReq(h, http.MethodGet, "/api/v1/assets?kind=benchmark&q=CTF-2025", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list assets q failed: %d", rec.Code)
	}
	var resp struct {
		Items []domain.Asset `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Items) != 1 || resp.Items[0].ID != "bench-re-01" {
		t.Fatalf("expected ?q=CTF-2025 to match tag on bench-re-01, got %+v", resp.Items)
	}

	// ?tag matches case-insensitively
	recTag := doReq(h, http.MethodGet, "/api/v1/assets?kind=benchmark&tag=Subjective", nil, "")
	_ = json.Unmarshal(recTag.Body.Bytes(), &resp)
	if len(resp.Items) != 1 || resp.Items[0].ID != "bench-web-01" {
		t.Fatalf("expected ?tag=Subjective to match bench-web-01, got %+v", resp.Items)
	}

	// Omitted q/tag returns both
	recAll := doReq(h, http.MethodGet, "/api/v1/assets?kind=benchmark", nil, "")
	_ = json.Unmarshal(recAll.Body.Bytes(), &resp)
	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 benchmarks without filter, got %d", len(resp.Items))
	}
}

func TestBenchmarkGroupsCRUDAndValidation(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	// 1. Initial list returns [] (never null)
	emptyRec := doReq(h, http.MethodGet, "/api/v1/benchmark-groups", nil, "")
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("list empty groups status=%d body=%s", emptyRec.Code, emptyRec.Body.String())
	}
	if strings.Contains(emptyRec.Body.String(), `"items":null`) {
		t.Fatalf("expected non-null empty items array, got %s", emptyRec.Body.String())
	}

	// 2. Create validation: empty name -> 400
	badCreate := doReq(h, http.MethodPost, "/api/v1/benchmark-groups", strings.NewReader(`{"name":"   ","task_ids":["a"]}`), "application/json")
	if badCreate.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty group name, got %d %s", badCreate.Code, badCreate.Body.String())
	}

	// 3. Create group with auto-generated ID and duplicate/blank task_ids -> 201
	c1Rec := doReq(h, http.MethodPost, "/api/v1/benchmark-groups", strings.NewReader(`{
		"name": "Cyber Core",
		"description": "Priority cyber suite",
		"task_ids": ["cve-1", "", "  ", "re-vault", "cve-1", "pwn-2"]
	}`), "application/json")
	if c1Rec.Code != http.StatusCreated {
		t.Fatalf("create group 1 failed: %d %s", c1Rec.Code, c1Rec.Body.String())
	}
	var g1 domain.BenchmarkGroup
	if err := json.Unmarshal(c1Rec.Body.Bytes(), &g1); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(g1.ID, "grp_") || len(g1.ID) != 12 {
		t.Fatalf("expected auto-generated grp_<8hex> id, got %q", g1.ID)
	}
	if len(g1.TaskIDs) != 3 || g1.TaskIDs[0] != "cve-1" || g1.TaskIDs[1] != "re-vault" || g1.TaskIDs[2] != "pwn-2" {
		t.Fatalf("expected deduplicated order-preserved task_ids, got %v", g1.TaskIDs)
	}

	// 4. Create second group with explicit custom ID and empty task_ids
	time.Sleep(5 * time.Millisecond)
	c2Rec := doReq(h, http.MethodPost, "/api/v1/benchmark-groups", strings.NewReader(`{
		"id": "grp_custom_ui",
		"name": "Frontend UI"
	}`), "application/json")
	if c2Rec.Code != http.StatusCreated {
		t.Fatalf("create group 2 failed: %d %s", c2Rec.Code, c2Rec.Body.String())
	}
	if strings.Contains(c2Rec.Body.String(), `"task_ids":null`) {
		t.Fatalf("expected non-null task_ids array, got %s", c2Rec.Body.String())
	}

	// 5. List returns most recently updated first
	listRec := doReq(h, http.MethodGet, "/api/v1/benchmark-groups", nil, "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list groups failed: %d", listRec.Code)
	}
	var listResp struct {
		Items []domain.BenchmarkGroup `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 2 || listResp.Items[0].ID != "grp_custom_ui" || listResp.Items[1].ID != g1.ID {
		t.Fatalf("unexpected group list ordering: %+v", listResp.Items)
	}

	// 6. Update non-existent group -> 404; empty name -> 400
	notFoundUpd := doReq(h, http.MethodPut, "/api/v1/benchmark-groups/grp_missing", strings.NewReader(`{"name":"X"}`), "application/json")
	if notFoundUpd.Code != http.StatusNotFound {
		t.Fatalf("expected 404 updating missing group, got %d", notFoundUpd.Code)
	}
	badUpd := doReq(h, http.MethodPut, "/api/v1/benchmark-groups/"+g1.ID, strings.NewReader(`{"name":""}`), "application/json")
	if badUpd.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 updating with empty name, got %d", badUpd.Code)
	}

	// 7. Valid update -> 200, deduplicates task_ids, preserves created_at
	updRec := doReq(h, http.MethodPut, "/api/v1/benchmark-groups/"+g1.ID, strings.NewReader(`{
		"name": "Cyber Core v2",
		"description": "Updated",
		"task_ids": ["re-vault", "re-vault", "new-task"]
	}`), "application/json")
	if updRec.Code != http.StatusOK {
		t.Fatalf("update group failed: %d %s", updRec.Code, updRec.Body.String())
	}
	var updated domain.BenchmarkGroup
	if err := json.Unmarshal(updRec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Cyber Core v2" || len(updated.TaskIDs) != 2 || updated.TaskIDs[0] != "re-vault" || updated.TaskIDs[1] != "new-task" {
		t.Fatalf("unexpected updated group: %+v", updated)
	}
	if !updated.CreatedAt.Equal(g1.CreatedAt) {
		t.Fatalf("expected created_at preserved (%v vs %v)", updated.CreatedAt, g1.CreatedAt)
	}

	// 8. Delete missing -> 404; delete existing -> 200; verify removed
	delMissing := doReq(h, http.MethodDelete, "/api/v1/benchmark-groups/grp_missing", nil, "")
	if delMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing group, got %d", delMissing.Code)
	}
	delRec := doReq(h, http.MethodDelete, "/api/v1/benchmark-groups/"+g1.ID, nil, "")
	if delRec.Code != http.StatusOK || !strings.Contains(delRec.Body.String(), `"deleted":true`) {
		t.Fatalf("delete group failed: %d %s", delRec.Code, delRec.Body.String())
	}

	listAfter := doReq(h, http.MethodGet, "/api/v1/benchmark-groups", nil, "")
	_ = json.Unmarshal(listAfter.Body.Bytes(), &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].ID != "grp_custom_ui" {
		t.Fatalf("expected 1 group remaining after delete, got %+v", listResp.Items)
	}
}

func TestTrialTTFTAndTPSPersistenceAblationAndLegacyBackfill(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	// Create a dry_run job (which emits real LLM trace events with TTFTMS, DurationMS, OutputTokens)
	expYAML := `
version: "0.2"
name: "latency-metrics-test"
sweep:
  model: ["m1"]
  benchmark: ["b1", "b2"]
`
	payload, _ := json.Marshal(map[string]any{"yaml": expYAML, "mode": "dry_run"})
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payload), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create job failed: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	sched.Wait()

	// 1. Freshly completed trials should have non-zero AvgTTFTMS & TPS persisted in SQLite
	getRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID, nil, "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("get job failed: %d", getRec.Code)
	}
	var detail struct {
		Job    *domain.Job    `json:"job"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Trials) != 2 {
		t.Fatalf("expected 2 trials, got %d", len(detail.Trials))
	}
	for _, tr := range detail.Trials {
		if tr.AvgTTFTMS <= 0 || tr.TPS <= 0 {
			t.Fatalf("expected positive avg_ttft_ms and tps on trial %s, got ttft=%v tps=%v", tr.ID, tr.AvgTTFTMS, tr.TPS)
		}
	}

	// 2. Simulate legacy DB rows where avg_ttft_ms & tps were 0 before upgrade, then verify lazy backfill on GET /jobs/{id}
	origTTFT := detail.Trials[0].AvgTTFTMS
	origTPS := detail.Trials[0].TPS
	for i := range detail.Trials {
		tr := detail.Trials[i]
		tr.AvgTTFTMS = 0
		tr.TPS = 0
		if err := srv.store.UpdateTrial(context.Background(), &tr); err != nil {
			t.Fatalf("zero out legacy trial metrics: %v", err)
		}
	}

	// GET /api/v1/jobs/{id} should backfill from llm_trace.jsonl and persist back to SQLite!
	backfillRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID, nil, "")
	var backfilled struct {
		Trials []domain.Trial `json:"trials"`
	}
	_ = json.Unmarshal(backfillRec.Body.Bytes(), &backfilled)
	if backfilled.Trials[0].AvgTTFTMS != origTTFT || backfilled.Trials[0].TPS != origTPS {
		t.Fatalf("expected backfilled ttft=%v tps=%v, got ttft=%v tps=%v", origTTFT, origTPS, backfilled.Trials[0].AvgTTFTMS, backfilled.Trials[0].TPS)
	}
	// Confirm persisted in SQLite
	persisted, err := srv.store.GetTrial(context.Background(), detail.Trials[0].ID)
	if err != nil || persisted.AvgTTFTMS != origTTFT || persisted.TPS != origTPS {
		t.Fatalf("expected backfilled metrics persisted to SQLite, got %+v (err=%v)", persisted, err)
	}

	// 3. Ablation endpoint should expose AvgTTFTMS & AvgTPS on AblationGroup
	ablRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/ablation", nil, "")
	if ablRec.Code != http.StatusOK {
		t.Fatalf("ablation failed: %d %s", ablRec.Code, ablRec.Body.String())
	}
	var abl domain.AblationReport
	if err := json.Unmarshal(ablRec.Body.Bytes(), &abl); err != nil {
		t.Fatal(err)
	}
	if len(abl.Groups) != 1 || abl.Groups[0].AvgTTFTMS <= 0 || abl.Groups[0].AvgTPS <= 0 {
		t.Fatalf("expected positive avg_ttft_ms and avg_tps on ablation group, got %+v", abl.Groups)
	}
}

func TestJobExportZipCSVAndJSON(t *testing.T) {
	srv, sched, cleanup := newTestServer(t, 1*time.Millisecond)
	defer cleanup()
	h := srv.Handler()

	expYAML := `
version: "0.2"
name: "export-lossless-test"
sweep:
  model: ["m-alpha", "m-beta"]
  benchmark: ["task-1"]
`
	payload, _ := json.Marshal(map[string]any{"yaml": expYAML, "mode": "dry_run"})
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payload), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create job failed: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID     string         `json:"id"`
		Trials []domain.Trial `json:"trials"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	sched.Wait()

	// Add an observation, comparison, and deliverable so all JSONL files in export are populated
	passed := true
	score := 0.95
	_ = srv.store.CreateObservation(context.Background(), &domain.Observation{
		TrialID:   created.Trials[0].ID,
		JobID:     created.ID,
		Source:    "human",
		JudgeID:   "reviewer-1",
		Passed:    &passed,
		Score:     &score,
		Rationale: "Solid solution",
	})
	_ = srv.store.CreateComparison(context.Background(), &domain.Comparison{
		JobID:     created.ID,
		TaskID:    "task-1",
		Mode:      "pairwise",
		JudgeKind: "human",
		Blind:     true,
		TrialAID:  created.Trials[0].ID,
		TrialBID:  created.Trials[1].ID,
		Winner:    "a",
	})
	_ = srv.store.CreateDeliverable(context.Background(), &domain.Deliverable{
		TrialID:   created.Trials[0].ID,
		JobID:     created.ID,
		Name:      "report",
		Kind:      "markdown",
		Path:      "report.md",
		SizeBytes: 42,
	})

	// Zero out latency metrics on trial 0 to prove export triggers backfill before writing CSV/JSONL
	tr0, _ := srv.store.GetTrial(context.Background(), created.Trials[0].ID)
	tr0.AvgTTFTMS = 0
	tr0.TPS = 0
	_ = srv.store.UpdateTrial(context.Background(), tr0)

	// 1. Invalid format -> 400; missing job -> 404
	badFmt := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/export?format=xml", nil, "")
	if badFmt.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid format, got %d", badFmt.Code)
	}
	missingJob := doReq(h, http.MethodGet, "/api/v1/jobs/job_missing/export?format=zip", nil, "")
	if missingJob.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing job, got %d", missingJob.Code)
	}

	// 2. format=zip (default)
	zipRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/export?format=zip", nil, "")
	if zipRec.Code != http.StatusOK {
		t.Fatalf("zip export failed: %d %s", zipRec.Code, zipRec.Body.String())
	}
	if ct := zipRec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("unexpected zip Content-Type: %q", ct)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip archive: %v", err)
	}
	entryMap := map[string]*zip.File{}
	for _, f := range zr.File {
		entryMap[f.Name] = f
	}
	required := []string{
		"schema.json",
		"job.json",
		"manifest.lock.json",
		"experiment.yaml",
		"trials.csv",
		"trials.jsonl",
		"ablation.json",
		"arena_leaderboard.json",
		"observations.jsonl",
		"comparisons.jsonl",
		"deliverables.jsonl",
		"traces/" + created.Trials[0].ID + "/llm_trace.jsonl",
		"traces/" + created.Trials[0].ID + "/reward.json",
	}
	for _, name := range required {
		if _, ok := entryMap[name]; !ok {
			t.Fatalf("zip export missing required file %q (present: %v)", name, entryMap)
		}
	}

	// Verify schema.json content
	readZipEntry := func(name string) []byte {
		t.Helper()
		rc, err := entryMap[name].Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", name, err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return b
	}
	var schemaDoc struct {
		SchemaVersion string   `json:"schema_version"`
		JobID         string   `json:"job_id"`
		Files         []string `json:"files"`
	}
	if err := json.Unmarshal(readZipEntry("schema.json"), &schemaDoc); err != nil {
		t.Fatal(err)
	}
	if schemaDoc.SchemaVersion != "prismbench.export.v1" || schemaDoc.JobID != created.ID || len(schemaDoc.Files) < len(required) {
		t.Fatalf("unexpected schema.json: %+v", schemaDoc)
	}
	if !strings.Contains(string(readZipEntry("observations.jsonl")), "Solid solution") {
		t.Fatalf("observations.jsonl missing expected observation")
	}
	if !strings.Contains(string(readZipEntry("comparisons.jsonl")), `"winner":"a"`) {
		t.Fatalf("comparisons.jsonl missing expected comparison")
	}

	// 3. format=csv
	csvRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/export?format=csv", nil, "")
	if csvRec.Code != http.StatusOK || !strings.Contains(csvRec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("csv export failed: %d ct=%q", csvRec.Code, csvRec.Header().Get("Content-Type"))
	}
	rows, err := csv.NewReader(bytes.NewReader(csvRec.Body.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("parse exported csv: %v", err)
	}
	if len(rows) != 3 { // 1 header + 2 trials
		t.Fatalf("expected 3 csv rows, got %d", len(rows))
	}
	headerIdx := map[string]int{}
	for idx, col := range rows[0] {
		headerIdx[col] = idx
	}
	for _, mustCol := range []string{"trial_id", "axis.benchmark", "axis.model", "avg_ttft_ms", "tps", "cache_hit_rate", "cost_native"} {
		if _, ok := headerIdx[mustCol]; !ok {
			t.Fatalf("csv missing header %q (headers=%v)", mustCol, rows[0])
		}
	}
	// Backfilled avg_ttft_ms & tps must be non-zero in exported CSV!
	if rows[1][headerIdx["avg_ttft_ms"]] == "0" || rows[1][headerIdx["tps"]] == "0" {
		t.Fatalf("expected backfilled non-zero avg_ttft_ms and tps in csv row, got %v", rows[1])
	}

	// 4. format=json
	jsonRec := doReq(h, http.MethodGet, "/api/v1/jobs/"+created.ID+"/export?format=json", nil, "")
	if jsonRec.Code != http.StatusOK || !strings.Contains(jsonRec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("json export failed: %d ct=%q", jsonRec.Code, jsonRec.Header().Get("Content-Type"))
	}
	var snap struct {
		SchemaVersion string               `json:"schema_version"`
		Job           *domain.Job          `json:"job"`
		Trials        []domain.Trial       `json:"trials"`
		Observations  []domain.Observation `json:"observations"`
		Comparisons   []domain.Comparison  `json:"comparisons"`
		Deliverables  []domain.Deliverable `json:"deliverables"`
	}
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("parse exported json: %v", err)
	}
	if snap.SchemaVersion != "prismbench.export.v1" || snap.Job == nil || len(snap.Trials) != 2 || len(snap.Observations) != 1 || len(snap.Comparisons) != 1 || len(snap.Deliverables) != 1 {
		t.Fatalf("unexpected json export snapshot: %+v", snap)
	}
}
