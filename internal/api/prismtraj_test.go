package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func handlerTransport(h http.Handler) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
}

func TestPrismTrajZIPUploadAndDeepLinks(t *testing.T) {
	var uploadedFiles []string
	var uploadedKey, uploadedLabel string
	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/health":
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": "0.1.0-test", "datasets": 1})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/datasets/upload":
			uploadedKey = r.FormValue("dataset_key")
			uploadedLabel = r.FormValue("label")
			file, _, err := r.FormFile("file")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			defer file.Close()
			raw, _ := io.ReadAll(file)
			zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid zip: "+err.Error())
				return
			}
			uploadedFiles = nil
			for _, f := range zr.File {
				uploadedFiles = append(uploadedFiles, f.Name)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"dataset": map[string]any{
					"id":          "ds_job_traj_abc123",
					"label":       uploadedLabel,
					"trial_count": 2,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/datasets/ds_job_traj_abc123/trials":
			// Simulate disambiguated trial ID for trial 2 to verify suffix resolution.
			writeJSON(w, http.StatusOK, map[string]any{
				"trials": []map[string]any{
					{"id": "tr_traj_001"},
					{"id": "ds_job_traj_abc123__tr_traj_002"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})

	srv, _ := newTestUploadServer(t)
	srv.prismTrajURL = "http://prismtraj.internal:8430"
	srv.prismTrajPublicURL = "http://traj.example.local:8430"
	srv.prismTrajClient = handlerTransport(mockHandler)

	ctx := context.Background()
	jobID := "job_traj"
	att1 := "att_traj_001"
	att2 := "att_traj_002"

	// Seed per-attempt events.jsonl for trial 1 so zip_upload synthesizes both events.jsonl and llm_trace.jsonl.
	ew, err := shim.NewEventLogWriter(srv.artifacts.EventsPath(jobID, att1), att1, "tr_traj_001", 0)
	if err != nil {
		t.Fatalf("NewEventLogWriter: %v", err)
	}
	_, _ = ew.Append(domain.TraceEvent{Stream: domain.StreamLLM, TrialID: "tr_traj_001", Model: "m1", Turn: 1})
	_, _ = ew.Append(domain.TraceEvent{Stream: domain.StreamTool, TrialID: "tr_traj_001", Cmd: "bash"})
	_ = ew.Close()

	job := &domain.Job{
		ID:          jobID,
		Name:        "Ablation Run",
		Status:      domain.StatusCompleted,
		Mode:        "docker",
		TotalTrials: 2,
		CreatedAt:   time.Now().UTC(),
	}
	trials := []domain.Trial{
		{ID: "tr_traj_001", JobID: jobID, ActiveAttemptID: att1, ArtifactDir: srv.artifacts.AttemptDir(jobID, att1), Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1"}},
		{ID: "tr_traj_002", JobID: jobID, ActiveAttemptID: att2, ArtifactDir: srv.artifacts.AttemptDir(jobID, att2), Status: domain.StatusFailed, Axes: map[string]string{"model": "m2"}},
	}
	if err := srv.store.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	// 1. Health endpoint
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/prismtraj", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var statusResp prismTrajStatusResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !statusResp.Enabled || !statusResp.Available || statusResp.URL != "http://traj.example.local:8430" || statusResp.Version != "0.1.0-test" {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}

	// 2. Compare deep-link + in-memory synthesized traces + disambiguated trialB resolution
	body := `{"view":"compare","trial_a":"tr_traj_001","trial_b":"tr_traj_002"}`
	rr2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr2, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+jobID+"/prismtraj", strings.NewReader(body)))
	if rr2.Code != http.StatusOK {
		t.Fatalf("open compare status=%d body=%s", rr2.Code, rr2.Body.String())
	}
	var openResp openPrismTrajResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &openResp); err != nil {
		t.Fatalf("decode open resp: %v", err)
	}
	if openResp.Mode != "zip_upload" || openResp.DatasetID != "ds_job_traj_abc123" {
		t.Fatalf("unexpected openResp: %+v", openResp)
	}
	if openResp.ResolvedTrialA != "tr_traj_001" || openResp.ResolvedTrialB != "ds_job_traj_abc123__tr_traj_002" {
		t.Fatalf("expected resolved trial IDs, got A=%q B=%q", openResp.ResolvedTrialA, openResp.ResolvedTrialB)
	}
	parsedURL, err := url.Parse(openResp.URL)
	if err != nil {
		t.Fatalf("parse url %q: %v", openResp.URL, err)
	}
	q := parsedURL.Query()
	if parsedURL.Host != "traj.example.local:8430" || q.Get("ds") != "ds_job_traj_abc123" || q.Get("view") != "compare" || q.Get("trialA") != "tr_traj_001" || q.Get("trialB") != "ds_job_traj_abc123__tr_traj_002" {
		t.Fatalf("unexpected deep link URL: %s", openResp.URL)
	}
	if uploadedKey != jobID || uploadedLabel != "Ablation Run (job_traj)" {
		t.Fatalf("unexpected upload metadata: key=%q label=%q", uploadedKey, uploadedLabel)
	}
	fileSet := map[string]bool{}
	for _, f := range uploadedFiles {
		fileSet[f] = true
	}
	for _, want := range []string{"schema.json", "traces/tr_traj_001/events.jsonl", "traces/tr_traj_001/llm_trace.jsonl", "traces/tr_traj_001/tool_trace.jsonl"} {
		if !fileSet[want] {
			t.Fatalf("expected %s in PrismTraj upload ZIP, got %v", want, uploadedFiles)
		}
	}

	// 3. Single trial with timeline tab
	rr3 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr3, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+jobID+"/prismtraj", strings.NewReader(`{"trial_id":"tr_traj_001","tab":"timeline"}`)))
	if rr3.Code != http.StatusOK {
		t.Fatalf("open trial status=%d body=%s", rr3.Code, rr3.Body.String())
	}
	var openResp3 openPrismTrajResponse
	_ = json.Unmarshal(rr3.Body.Bytes(), &openResp3)
	q3, _ := url.Parse(openResp3.URL)
	if q3.Query().Get("trial") != "tr_traj_001" || q3.Query().Get("tab") != "timeline" {
		t.Fatalf("unexpected trial URL: %s", openResp3.URL)
	}
}

func TestPrismTrajRemoteZIPUploadAnalyticsDeepLink(t *testing.T) {
	var uploadedFiles []string
	var uploadedKey, uploadedLabel string
	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/datasets/upload":
			uploadedKey = r.FormValue("dataset_key")
			uploadedLabel = r.FormValue("label")
			file, _, err := r.FormFile("file")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			defer file.Close()
			raw, _ := io.ReadAll(file)
			zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid zip: "+err.Error())
				return
			}
			for _, f := range zr.File {
				uploadedFiles = append(uploadedFiles, f.Name)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"dataset": map[string]any{
					"id":          "ds_uploaded_999",
					"label":       "job_remote-export.zip",
					"trial_count": 1,
				},
			})
		default:
			http.NotFound(w, r)
		}
	})

	srv, _ := newTestUploadServer(t)
	srv.prismTrajURL = "http://remote-prismtraj:8430"
	srv.prismTrajClient = handlerTransport(mockHandler)

	ctx := context.Background()
	job := &domain.Job{ID: "job_remote", Name: "Remote Job", Status: domain.StatusCompleted, TotalTrials: 1, CreatedAt: time.Now().UTC()}
	trials := []domain.Trial{{ID: "tr_rem_001", JobID: "job_remote", Status: domain.StatusCompleted}}
	if err := srv.store.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_remote/prismtraj", strings.NewReader(`{"view":"analytics","sub":"ab"}`)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp openPrismTrajResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Mode != "zip_upload" || resp.DatasetID != "ds_uploaded_999" {
		t.Fatalf("expected zip_upload, got %+v", resp)
	}
	if !strings.Contains(resp.URL, "view=analytics") || !strings.Contains(resp.URL, "sub=ab") {
		t.Fatalf("unexpected analytics URL: %s", resp.URL)
	}
	foundSchema := false
	for _, f := range uploadedFiles {
		if f == "schema.json" {
			foundSchema = true
		}
	}
	if !foundSchema {
		t.Fatalf("expected valid prismbench.export.v1 zip with schema.json, got %v", uploadedFiles)
	}
	if uploadedKey != "job_remote" || uploadedLabel != "Remote Job (job_remote)" {
		t.Fatalf("expected dataset_key=job_remote & label='Remote Job (job_remote)', got key=%q label=%q", uploadedKey, uploadedLabel)
	}
}

func TestPrismTrajUnreachableReturns503(t *testing.T) {
	srv, _ := newTestUploadServer(t)
	srv.prismTrajURL = "http://127.0.0.1:8430"
	srv.prismTrajClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp 127.0.0.1:8430: connection refused")
		}),
	}

	ctx := context.Background()
	job := &domain.Job{ID: "job_down", Name: "Down Test", Status: domain.StatusCompleted, TotalTrials: 1, CreatedAt: time.Now().UTC()}
	trials := []domain.Trial{{ID: "tr_down_001", JobID: "job_down", Status: domain.StatusCompleted}}
	if err := srv.store.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_down/prismtraj", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", rr.Code, rr.Body.String())
	}
	var payload map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &payload)
	if payload["code"] != "prismtraj_unreachable" {
		t.Fatalf("expected prismtraj_unreachable code, got %+v", payload)
	}
}

func TestPrismTrajIncrementalMetadataSync(t *testing.T) {
	srv, _ := newTestUploadServer(t)
	srv.liveSync.debounce = 40 * time.Millisecond

	ctx := context.Background()
	attID := "att_live_001"
	job := &domain.Job{ID: "job_live_1", Name: "Live Job", Status: domain.StatusRunning, TotalTrials: 1, CreatedAt: time.Now().UTC()}
	trial := domain.Trial{ID: "tr_live_001", JobID: "job_live_1", ActiveAttemptID: attID, Status: domain.StatusRunning, Turns: 2}
	if err := srv.store.CreateJob(ctx, job, []domain.Trial{trial}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	bundle, _, err := srv.collectJobExportBundle(ctx, job.ID)
	if err != nil {
		t.Fatalf("collectJobExportBundle: %v", err)
	}
	jobDir := srv.artifacts.JobDir(job.ID)
	if err := syncJobMetadataToDisk(jobDir, bundle); err != nil {
		t.Fatalf("syncJobMetadataToDisk: %v", err)
	}
	obsPath := filepath.Join(jobDir, "observations.jsonl")
	obsInfoBefore, err := os.Stat(obsPath)
	if err != nil {
		t.Fatalf("stat observations.jsonl: %v", err)
	}

	// Finalize attempt via v2 Store and publish trial.updated; liveSync must flush trials.jsonl
	// WITHOUT modifying observations.jsonl.
	time.Sleep(25 * time.Millisecond)
	if _, err := srv.store.FinalizeAttempt(ctx, attID, store.AttemptFinalization{
		State:      domain.AttemptStateCompleted,
		Turns:      7,
		Reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
		FinishedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("FinalizeAttempt: %v", err)
	}
	updatedTrial, _ := srv.store.GetTrial(ctx, "tr_live_001")
	updatedJob, _ := srv.store.GetJob(ctx, job.ID)
	srv.bus.Publish(job.ID, "trial.updated", *updatedTrial)
	srv.bus.Publish(job.ID, "job.updated", *updatedJob)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(filepath.Join(jobDir, "trials.jsonl"))
		if err == nil && strings.Contains(string(raw), `"turns":7`) && strings.Contains(string(raw), `"status":"completed"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	trialsRaw, err := os.ReadFile(filepath.Join(jobDir, "trials.jsonl"))
	if err != nil || !strings.Contains(string(trialsRaw), `"turns":7`) || !strings.Contains(string(trialsRaw), `"status":"completed"`) {
		t.Fatalf("expected live-synced trials.jsonl with turns=7 completed, got err=%v body=%s", err, string(trialsRaw))
	}
	obsInfoAfter, err := os.Stat(obsPath)
	if err != nil {
		t.Fatalf("stat observations.jsonl after: %v", err)
	}
	if !obsInfoAfter.ModTime().Equal(obsInfoBefore.ModTime()) {
		t.Fatalf("expected observations.jsonl mtime untouched during live progress sync, before=%v after=%v", obsInfoBefore.ModTime(), obsInfoAfter.ModTime())
	}
}
