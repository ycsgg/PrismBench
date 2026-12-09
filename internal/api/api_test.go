package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
