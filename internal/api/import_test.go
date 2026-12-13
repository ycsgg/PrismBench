package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

func uploadImportZIP(t *testing.T, handler http.Handler, filename string, zipBytes []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(zipBytes); err != nil {
		t.Fatalf("Write zipBytes: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/import", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func seedRichExportableJob(t *testing.T, srv *Server, jobID, name string, benchIDs []string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	trials := make([]domain.Trial, 0, len(benchIDs))
	for i, bench := range benchIDs {
		tid := "tr_" + strings.TrimPrefix(jobID, "job_") + "_" + string(rune('a'+i))
		aid := store.NewAttemptID()
		trDir := srv.artifacts.AttemptDir(jobID, aid)
		if err := os.MkdirAll(trDir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", trDir, err)
		}
		ew, err := shim.NewEventLogWriter(srv.artifacts.EventsPath(jobID, aid), aid, tid, 0)
		if err != nil {
			t.Fatalf("NewEventLogWriter: %v", err)
		}
		if _, err := ew.Append(domain.TraceEvent{
			TS:      now.Add(time.Duration(i) * time.Second),
			Stream:  domain.StreamLLM,
			TrialID: tid,
			Model:   "gpt-5",
			Turn:    1,
		}); err != nil {
			t.Fatalf("Append llm: %v", err)
		}
		if _, err := ew.Append(domain.TraceEvent{
			TS:      now.Add(time.Duration(i)*time.Second + 500*time.Millisecond),
			Stream:  domain.StreamTool,
			TrialID: tid,
			Cmd:     "bash",
		}); err != nil {
			t.Fatalf("Append tool: %v", err)
		}
		_ = ew.Close()
		rw := &domain.Reward{Passed: i%2 == 0, Score: float64((i + 1) % 2), Status: "graded"}
		if err := srv.artifacts.WriteReward(jobID, aid, rw); err != nil {
			t.Fatalf("WriteReward: %v", err)
		}

		trials = append(trials, domain.Trial{
			ID:              tid,
			JobID:           jobID,
			ActiveAttemptID: aid,
			GroupKey:        "model=gpt-5|harness=claude-code",
			RepeatIndex:     1,
			Status:          domain.StatusCompleted,
			Axes:            map[string]string{"model": "gpt-5", "harness": "claude-code", "benchmark": bench},
			Reward:          rw,
			Turns:           3,
			InputTokens:     1200,
			OutputTokens:    300,
			CostNative:      0.15,
			Currency:        "USD",
			CostUSD:         0.15,
			DurationMS:      1500,
			ToolCalls:       2,
			ArtifactDir:     trDir,
		})
	}

	job := &domain.Job{
		ID:             jobID,
		Name:           name,
		Description:    "seed job for import tests",
		Status:         domain.StatusCompleted,
		Mode:           "docker",
		ExperimentYAML: "name: " + name + "\n",
		Manifest: &domain.ManifestLock{
			AxesOrder: []string{"model", "harness", "benchmark"},
			Repeats:   1,
		},
		TotalTrials: len(trials),
		CreatedAt:   now,
	}
	seedAggregateJob(t, srv, job, trials)

	if len(trials) >= 2 {
		passed := true
		score := 1.0
		if err := srv.store.CreateObservation(ctx, &domain.Observation{
			ID:        "obs_" + jobID,
			TrialID:   trials[0].ID,
			JobID:     jobID,
			Source:    "human",
			JudgeID:   "reviewer-1",
			Passed:    &passed,
			Score:     &score,
			Rationale: "solid solution",
		}); err != nil {
			t.Fatalf("CreateObservation: %v", err)
		}
		if err := srv.store.CreateComparison(ctx, &domain.Comparison{
			ID:        "cmp_" + jobID,
			JobID:     jobID,
			TaskID:    benchIDs[0],
			Mode:      "pairwise",
			JudgeKind: "human",
			TrialAID:  trials[0].ID,
			TrialBID:  trials[1].ID,
			Winner:    "a",
			Ranking:   []string{trials[0].ID, trials[1].ID},
			Rationale: "A was cleaner",
		}); err != nil {
			t.Fatalf("CreateComparison: %v", err)
		}
		if err := srv.store.CreateDeliverable(ctx, &domain.Deliverable{
			ID:         "dlv_" + jobID,
			TrialID:    trials[0].ID,
			JobID:      jobID,
			Name:       "report.md",
			Kind:       "markdown",
			Path:       "report.md",
			PreviewURL: "/previews/" + trials[0].ID + "/report.md",
			InlineText: "# Hello",
		}); err != nil {
			t.Fatalf("CreateDeliverable: %v", err)
		}
	}
}

func TestImportSingleJobRoundTripAndConflicts(t *testing.T) {
	// Server 1: export a rich job ZIP
	srcSrv, _, srcCleanup := newTestServer(t, 0)
	defer srcCleanup()
	seedRichExportableJob(t, srcSrv, "job_src001", "Source Single Job", []string{"bench-1", "bench-2"})

	exportRR := doReq(srcSrv.Handler(), http.MethodGet, "/api/v1/jobs/job_src001/export?format=zip", nil, "")
	if exportRR.Code != http.StatusOK {
		t.Fatalf("export expected 200, got %d: %s", exportRR.Code, exportRR.Body.String())
	}
	zipBytes := exportRR.Body.Bytes()

	// Server 2: fresh instance -> should preserve original job_id and trial_ids
	dstSrv, _, dstCleanup := newTestServer(t, 0)
	defer dstCleanup()
	dstH := dstSrv.Handler()

	impRR := uploadImportZIP(t, dstH, "job_src001-export.zip", zipBytes, nil)
	if impRR.Code != http.StatusCreated {
		t.Fatalf("fresh import expected 201, got %d: %s", impRR.Code, impRR.Body.String())
	}
	var resp1 importJobResponse
	if err := json.Unmarshal(impRR.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if resp1.Job == nil || resp1.Job.ID != "job_src001" {
		t.Fatalf("expected preserved job id job_src001, got %+v", resp1.Job)
	}
	if resp1.Summary.RemappedIDs {
		t.Fatalf("expected remapped_ids=false on clean import")
	}
	if resp1.Summary.TrialsImported != 2 || resp1.Summary.TraceFilesImported != 4 {
		t.Fatalf("expected 2 trials and 4 v2 artifact files (2*(events.jsonl+reward.json)), got %+v", resp1.Summary)
	}
	if resp1.Summary.ObservationsImported != 1 || resp1.Summary.ComparisonsImported != 1 || resp1.Summary.DeliverablesImported != 1 {
		t.Fatalf("expected 1 obs/cmp/dlv, got %+v", resp1.Summary)
	}
	if imported, _ := resp1.Job.Extra["imported"].(bool); !imported {
		t.Fatalf("expected job.extra.imported=true, got %+v", resp1.Job.Extra)
	}

	// Verify traces are readable through the live API
	trID := resp1.Trials[0].ID
	traceRR := doReq(dstH, http.MethodGet, "/api/v1/trials/"+trID+"/traces", nil, "")
	if traceRR.Code != http.StatusOK {
		t.Fatalf("GET traces expected 200, got %d: %s", traceRR.Code, traceRR.Body.String())
	}
	var traceBody struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(traceRR.Body.Bytes(), &traceBody); err != nil || traceBody.Count != 2 {
		t.Fatalf("expected 2 trace events for imported trial %s, got count=%d err=%v", trID, traceBody.Count, err)
	}

	// Verify PrismTraj metadata files were synced to disk
	if _, err := os.Stat(filepath.Join(dstSrv.artifacts.JobDir("job_src001"), "job.json")); err != nil {
		t.Fatalf("expected synced job.json on disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstSrv.artifacts.JobDir("job_src001"), "trials.jsonl")); err != nil {
		t.Fatalf("expected synced trials.jsonl on disk: %v", err)
	}

	// Conflict test 1: on_conflict=reject -> 409
	rejRR := uploadImportZIP(t, dstH, "job_src001-export.zip", zipBytes, map[string]string{"on_conflict": "reject"})
	if rejRR.Code != http.StatusConflict {
		t.Fatalf("expected 409 on reject conflict, got %d: %s", rejRR.Code, rejRR.Body.String())
	}

	// Conflict test 2: on_conflict=rename (default) + custom name -> new job_imp_* ID + remapped trials/obs/cmp/dlv
	renRR := uploadImportZIP(t, dstH, "job_src001-export.zip", zipBytes, map[string]string{
		"on_conflict": "rename",
		"name":        "Renamed Clone",
	})
	if renRR.Code != http.StatusCreated {
		t.Fatalf("expected 201 on rename conflict, got %d: %s", renRR.Code, renRR.Body.String())
	}
	var resp2 importJobResponse
	if err := json.Unmarshal(renRR.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode rename response: %v", err)
	}
	if resp2.Job.ID == "job_src001" || !strings.HasPrefix(resp2.Job.ID, "job_imp_") {
		t.Fatalf("expected job_imp_* id, got %q", resp2.Job.ID)
	}
	if resp2.Job.Name != "Renamed Clone" {
		t.Fatalf("expected name override 'Renamed Clone', got %q", resp2.Job.Name)
	}
	if !resp2.Summary.RemappedIDs {
		t.Fatalf("expected remapped_ids=true")
	}
	if resp2.Trials[0].ID == resp1.Trials[0].ID {
		t.Fatalf("expected remapped trial id, got same %q", resp2.Trials[0].ID)
	}

	// Verify remapped traces and remapped comparison/deliverable references
	traceRR2 := doReq(dstH, http.MethodGet, "/api/v1/trials/"+resp2.Trials[0].ID+"/traces", nil, "")
	if traceRR2.Code != http.StatusOK {
		t.Fatalf("remapped trial traces expected 200, got %d", traceRR2.Code)
	}
	cmps, err := dstSrv.store.ListComparisonsByJob(context.Background(), resp2.Job.ID)
	if err != nil || len(cmps) != 1 {
		t.Fatalf("expected 1 remapped comparison, got %d err=%v", len(cmps), err)
	}
	if cmps[0].TrialAID != resp2.Trials[0].ID || cmps[0].TrialBID != resp2.Trials[1].ID {
		t.Fatalf("comparison trial refs not remapped: %+v vs trials %s, %s", cmps[0], resp2.Trials[0].ID, resp2.Trials[1].ID)
	}
	dlvs, err := dstSrv.store.ListDeliverablesByJob(context.Background(), resp2.Job.ID)
	if err != nil || len(dlvs) != 1 || !strings.Contains(dlvs[0].PreviewURL, "/previews/"+resp2.Trials[0].ID+"/") {
		t.Fatalf("deliverable preview_url not remapped: %+v err=%v", dlvs, err)
	}

	// Conflict test 3: on_conflict=replace -> replaces terminal job_src001 cleanly
	repRR := uploadImportZIP(t, dstH, "job_src001-export.zip", zipBytes, map[string]string{
		"on_conflict": "replace",
		"name":        "Replaced Job",
	})
	if repRR.Code != http.StatusCreated {
		t.Fatalf("expected 201 on replace, got %d: %s", repRR.Code, repRR.Body.String())
	}
	var resp3 importJobResponse
	if err := json.Unmarshal(repRR.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("decode replace response: %v", err)
	}
	if resp3.Job.ID != "job_src001" || !resp3.Summary.ReplacedExisting || resp3.Job.Name != "Replaced Job" {
		t.Fatalf("unexpected replace result: job=%+v summary=%+v", resp3.Job, resp3.Summary)
	}
}

func TestImportAggregatedZIPRoundTrip(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()

	seedRichExportableJob(t, srv, "job_one", "Run One", []string{"bench-x", "bench-y"})
	seedRichExportableJob(t, srv, "job_two", "Run Two", []string{"bench-x", "bench-z"})

	// Export aggregated intersection ZIP
	aggPayload, _ := json.Marshal(map[string]any{
		"job_ids":         []string{"job_one", "job_two"},
		"benchmark_align": "intersection",
		"format":          "zip",
	})
	aggRR := doReq(h, http.MethodPost, "/api/v1/analytics/aggregate", bytes.NewReader(aggPayload), "application/json")
	if aggRR.Code != http.StatusOK {
		t.Fatalf("aggregate zip export expected 200, got %d: %s", aggRR.Code, aggRR.Body.String())
	}

	// Import aggregated ZIP back into the SAME server!
	impRR := uploadImportZIP(t, h, "prism-aggregate-2jobs-intersection.zip", aggRR.Body.Bytes(), nil)
	if impRR.Code != http.StatusCreated {
		t.Fatalf("import aggregated zip expected 201, got %d: %s", impRR.Code, impRR.Body.String())
	}
	var resp importJobResponse
	if err := json.Unmarshal(impRR.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if !strings.HasPrefix(resp.Job.ID, "job_agg_") {
		t.Fatalf("expected job_agg_* id, got %q", resp.Job.ID)
	}
	if !resp.Summary.IsAggregate || !resp.Summary.RemappedIDs {
		t.Fatalf("expected is_aggregate=true and remapped_ids=true, got %+v", resp.Summary)
	}
	if resp.Summary.TrialsImported != 2 || resp.Summary.TraceFilesImported != 4 {
		t.Fatalf("expected 2 aligned trials and 4 v2 artifact files, got %+v", resp.Summary)
	}

	// Every imported trial should preserve its axes["job"] and have readable traces
	jobAxisVals := map[string]bool{}
	for _, tr := range resp.Trials {
		jobAxisVals[tr.Axes["job"]] = true
		traceRR := doReq(h, http.MethodGet, "/api/v1/trials/"+tr.ID+"/traces", nil, "")
		if traceRR.Code != http.StatusOK {
			t.Fatalf("GET traces(%s) expected 200, got %d", tr.ID, traceRR.Code)
		}
		var tb struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(traceRR.Body.Bytes(), &tb); err != nil || tb.Count != 2 {
			t.Fatalf("expected 2 traces for %s, got %d err=%v", tr.ID, tb.Count, err)
		}
	}
	if !jobAxisVals["Run One"] || !jobAxisVals["Run Two"] {
		t.Fatalf("expected preserved axes.job labels Run One & Run Two, got %+v", jobAxisVals)
	}

	// Ablation endpoint should work cleanly on the imported aggregated job
	ablRR := doReq(h, http.MethodGet, "/api/v1/jobs/"+resp.Job.ID+"/ablation", nil, "")
	if ablRR.Code != http.StatusOK {
		t.Fatalf("GET ablation on imported aggregate job expected 200, got %d: %s", ablRR.Code, ablRR.Body.String())
	}
}

func TestImportJobSecurityAndValidation(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()
	h := srv.Handler()

	makeZip := func(entries map[string]string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, content := range entries {
			fw, err := zw.Create(name)
			if err != nil {
				t.Fatalf("zip create %s: %v", name, err)
			}
			if _, err := fw.Write([]byte(content)); err != nil {
				t.Fatalf("zip write %s: %v", name, err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("zip close: %v", err)
		}
		return buf.Bytes()
	}

	// 1. Corrupt non-ZIP payload
	rr := uploadImportZIP(t, h, "broken.zip", []byte("not a zip file"), nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for corrupt zip, got %d", rr.Code)
	}

	// 2. ZipSlip path traversal
	slipZip := makeZip(map[string]string{
		"../evil.txt":  "pwned",
		"job.json":     `{"id":"job_slip","name":"Slip"}`,
		"trials.jsonl": "",
	})
	rr = uploadImportZIP(t, h, "slip.zip", slipZip, nil)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "traversal") {
		t.Fatalf("expected 400 traversal error, got %d: %s", rr.Code, rr.Body.String())
	}

	// 3. Unsupported schema_version
	badSchema := makeZip(map[string]string{
		"schema.json":  `{"schema_version":"prismbench.export.v99"}`,
		"job.json":     `{"id":"job_v99","name":"Future"}`,
		"trials.jsonl": "",
	})
	rr = uploadImportZIP(t, h, "future.zip", badSchema, nil)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "schema_version") {
		t.Fatalf("expected 400 schema_version error, got %d: %s", rr.Code, rr.Body.String())
	}

	// 4. Wrapped single top-level directory + non-terminal status normalization
	wrappedZip := makeZip(map[string]string{
		"my-export/schema.json":  `{"schema_version":"prismbench.export.v1"}`,
		"my-export/job.json":     `{"id":"job_wrapped","name":"Wrapped Job","status":"running"}`,
		"my-export/trials.jsonl": `{"id":"tr_w_1","job_id":"job_wrapped","status":"running","axes":{"model":"m1","benchmark":"b1"}}` + "\n",
	})
	rr = uploadImportZIP(t, h, "wrapped.zip", wrappedZip, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 for wrapped zip, got %d: %s", rr.Code, rr.Body.String())
	}
	var wrappedResp importJobResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &wrappedResp); err != nil {
		t.Fatalf("decode wrapped response: %v", err)
	}
	if wrappedResp.Job.Status != domain.StatusCancelled || wrappedResp.Trials[0].Status != domain.StatusCancelled {
		t.Fatalf("expected non-terminal status normalized to cancelled, got job=%s trial=%s", wrappedResp.Job.Status, wrappedResp.Trials[0].Status)
	}

	// 5. Refuse replacing an active (running) job
	seedAggregateJob(t, srv, &domain.Job{
		ID:        "job_active_run",
		Name:      "Active Running Job",
		Status:    domain.StatusRunning,
		CreatedAt: time.Now().UTC(),
	}, []domain.Trial{{
		ID:     "tr_active_run_1",
		JobID:  "job_active_run",
		Status: domain.StatusRunning,
	}})
	activeZip := makeZip(map[string]string{
		"job.json":     `{"id":"job_active_run","name":"Overwrite Attempt","status":"completed"}`,
		"trials.jsonl": "",
	})
	rr = uploadImportZIP(t, h, "active.zip", activeZip, map[string]string{"on_conflict": "replace"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409 when replacing active job, got %d: %s", rr.Code, rr.Body.String())
	}
}
