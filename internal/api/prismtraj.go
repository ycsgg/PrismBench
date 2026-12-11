package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
)

const DefaultPrismTrajURL = "http://127.0.0.1:8430"

type prismTrajStatusResponse struct {
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	URL       string `json:"url"`
	Version   string `json:"version,omitempty"`
	Datasets  int    `json:"datasets,omitempty"`
	Error     string `json:"error,omitempty"`
}

type openPrismTrajRequest struct {
	TrialID string `json:"trial_id,omitempty"`
	TrialA  string `json:"trial_a,omitempty"`
	TrialB  string `json:"trial_b,omitempty"`
	View    string `json:"view,omitempty"` // workspace | analytics | compare | search
	Sub     string `json:"sub,omitempty"`  // pareto | ab | funnel
	Tab     string `json:"tab,omitempty"`  // trace | changes | timeline | raw
}

type openPrismTrajResponse struct {
	URL             string `json:"url"`
	DatasetID       string `json:"dataset_id"`
	Mode            string `json:"mode"` // local_mount | zip_upload
	TrialCount      int    `json:"trial_count"`
	ResolvedTrialID string `json:"resolved_trial_id,omitempty"`
	ResolvedTrialA  string `json:"resolved_trial_a,omitempty"`
	ResolvedTrialB  string `json:"resolved_trial_b,omitempty"`
}

type prismTrajDatasetDTO struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	TrialCount int    `json:"trial_count"`
}

func (s *Server) prismTrajEndpoints() (internalURL, publicURL string, enabled bool) {
	return s.prismTrajEndpointsForRequest(nil)
}

func (s *Server) prismTrajEndpointsForRequest(r *http.Request) (internalURL, publicURL string, enabled bool) {
	raw := strings.TrimSpace(s.prismTrajURL)
	switch strings.ToLower(raw) {
	case "off", "disabled", "none", "false":
		return "", "", false
	}
	if raw == "" {
		raw = DefaultPrismTrajURL
	}
	internalURL = strings.TrimRight(raw, "/")
	publicURL = strings.TrimRight(strings.TrimSpace(s.prismTrajPublicURL), "/")
	if publicURL == "" {
		publicURL = deriveBrowserPrismTrajURL(r, internalURL)
	}
	return internalURL, publicURL, true
}

// deriveBrowserPrismTrajURL rewrites a loopback PrismTraj URL (e.g. http://127.0.0.1:8430)
// to match the browser's incoming host (e.g. http://yangchengshuo.dev.biasmoe.com:8430)
// whenever PrismBench is accessed over a remote hostname/IP instead of localhost.
func deriveBrowserPrismTrajURL(r *http.Request, internalURL string) string {
	if r == nil {
		return internalURL
	}
	iu, err := url.Parse(internalURL)
	if err != nil || iu.Host == "" {
		return internalURL
	}
	internalHost := strings.ToLower(iu.Hostname())
	if internalHost != "127.0.0.1" && internalHost != "localhost" && internalHost != "::1" {
		return internalURL
	}
	reqHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if idx := strings.Index(reqHost, ","); idx >= 0 {
		reqHost = strings.TrimSpace(reqHost[:idx])
	}
	if reqHost == "" {
		reqHost = strings.TrimSpace(r.Host)
	}
	if reqHost == "" {
		return internalURL
	}
	hostOnly := reqHost
	if strings.HasPrefix(hostOnly, "[") {
		if end := strings.Index(hostOnly, "]"); end > 0 {
			hostOnly = hostOnly[1:end]
		}
	} else if colon := strings.LastIndex(hostOnly, ":"); colon > 0 {
		hostOnly = hostOnly[:colon]
	}
	lowerReqHost := strings.ToLower(strings.TrimSpace(hostOnly))
	if lowerReqHost == "" || lowerReqHost == "127.0.0.1" || lowerReqHost == "localhost" || lowerReqHost == "::1" {
		return internalURL
	}
	scheme := iu.Scheme
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		if idx := strings.Index(proto, ","); idx >= 0 {
			proto = strings.TrimSpace(proto[:idx])
		}
		if proto == "http" || proto == "https" {
			scheme = proto
		}
	}
	port := iu.Port()
	outHost := hostOnly
	if strings.Contains(outHost, ":") {
		outHost = "[" + outHost + "]"
	}
	if port != "" {
		outHost += ":" + port
	}
	iu.Scheme = scheme
	iu.Host = outHost
	return strings.TrimRight(iu.String(), "/")
}

func (s *Server) prismTrajHTTPClient(timeout time.Duration) *http.Client {
	if s.prismTrajClient != nil {
		return s.prismTrajClient
	}
	return &http.Client{Timeout: timeout}
}

func (s *Server) handlePrismTrajStatus(w http.ResponseWriter, r *http.Request) {
	internalURL, publicURL, enabled := s.prismTrajEndpointsForRequest(r)
	if !enabled {
		writeJSON(w, http.StatusOK, prismTrajStatusResponse{
			Enabled:   false,
			Available: false,
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, internalURL+"/api/v1/health", nil)
	if err != nil {
		writeJSON(w, http.StatusOK, prismTrajStatusResponse{
			Enabled:   true,
			Available: false,
			URL:       publicURL,
			Error:     err.Error(),
		})
		return
	}

	resp, err := s.prismTrajHTTPClient(1500 * time.Millisecond).Do(req)
	if err != nil {
		writeJSON(w, http.StatusOK, prismTrajStatusResponse{
			Enabled:   true,
			Available: false,
			URL:       publicURL,
			Error:     err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusOK, prismTrajStatusResponse{
			Enabled:   true,
			Available: false,
			URL:       publicURL,
			Error:     fmt.Sprintf("health check returned HTTP %d", resp.StatusCode),
		})
		return
	}

	var payload struct {
		Status   string `json:"status"`
		Version  string `json:"version"`
		Datasets int    `json:"datasets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		writeJSON(w, http.StatusOK, prismTrajStatusResponse{
			Enabled:   true,
			Available: false,
			URL:       publicURL,
			Error:     "invalid health payload: " + err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, prismTrajStatusResponse{
		Enabled:   true,
		Available: payload.Status == "" || payload.Status == "ok",
		URL:       publicURL,
		Version:   payload.Version,
		Datasets:  payload.Datasets,
	})
}

func (s *Server) handleOpenJobInPrismTraj(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	jobID := strings.TrimSpace(r.PathValue("id"))
	if jobID == "" {
		writeError(w, http.StatusBadRequest, "job id is required")
		return
	}

	internalURL, publicURL, enabled := s.prismTrajEndpointsForRequest(r)
	if !enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "PrismTraj integration is disabled",
			"code":  "prismtraj_disabled",
		})
		return
	}

	var reqBody openPrismTrajRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&reqBody); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
			return
		}
	}

	bundle, statusCode, err := s.collectJobExportBundle(ctx, jobID)
	if err != nil {
		writeError(w, statusCode, err.Error())
		return
	}

	// Build a clean human-readable label for the PrismTraj dataset switcher.
	label := strings.TrimSpace(bundle.Job.Name)
	if label == "" {
		label = jobID
	} else if !strings.Contains(label, jobID) {
		label = fmt.Sprintf("%s (%s)", label, jobID)
	}

	// Sync lightweight SQLite metadata files into data/runs/<job_id>/ so zero-copy local mount
	// receives exact trial statuses, axes, latency metrics, human observations, and arena comparisons.
	var absJobDir string
	if s.artifacts != nil {
		jobDir := s.artifacts.JobDir(jobID)
		if err := syncJobMetadataToDisk(jobDir, bundle); err == nil {
			if abs, absErr := filepath.Abs(jobDir); absErr == nil {
				absJobDir = abs
			}
		}
	}

	client := s.prismTrajHTTPClient(30 * time.Second)
	var ds *prismTrajDatasetDTO
	mode := "local_mount"

	if absJobDir != "" {
		mounted, unreachable, mountErr := mountLocalDirInPrismTraj(ctx, client, internalURL, absJobDir, label)
		if unreachable {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": fmt.Sprintf("Cannot reach PrismTraj at %s: %v", publicURL, mountErr),
				"code":  "prismtraj_unreachable",
				"url":   publicURL,
				"hint":  "prismtraj --port 8430",
			})
			return
		}
		if mountErr == nil && mounted != nil {
			ds = mounted
		}
	}

	// Remote fallback: if PrismTraj runs on another host/container and cannot stat absJobDir,
	// stream a lossless prismbench.export.v1 ZIP archive directly to /api/v1/datasets/upload.
	if ds == nil {
		mode = "zip_upload"
		zipBytes, zipErr := s.buildJobExportZIPBytes(bundle)
		if zipErr != nil {
			writeError(w, http.StatusInternalServerError, "build export zip for PrismTraj: "+zipErr.Error())
			return
		}
		filename := sanitizeFilenameSegment(jobID) + "-export.zip"
		uploaded, unreachable, uploadErr := uploadZIPToPrismTraj(ctx, client, internalURL, filename, jobID, label, zipBytes)
		if unreachable {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": fmt.Sprintf("Cannot reach PrismTraj at %s: %v", publicURL, uploadErr),
				"code":  "prismtraj_unreachable",
				"url":   publicURL,
				"hint":  "prismtraj --port 8430",
			})
			return
		}
		if uploadErr != nil || uploaded == nil {
			writeError(w, http.StatusBadGateway, fmt.Sprintf("PrismTraj rejected dataset upload: %v", uploadErr))
			return
		}
		ds = uploaded
	}

	// Resolve exact trial IDs in PrismTraj (handling `<dsID>__<trialID>` disambiguation if another dataset already claimed the ID).
	resolvedTrial := strings.TrimSpace(reqBody.TrialID)
	resolvedTrialA := strings.TrimSpace(reqBody.TrialA)
	resolvedTrialB := strings.TrimSpace(reqBody.TrialB)
	if resolvedTrial != "" || resolvedTrialA != "" || resolvedTrialB != "" {
		if trialIDs, err := fetchPrismTrajDatasetTrialIDs(ctx, client, internalURL, ds.ID); err == nil && len(trialIDs) > 0 {
			if resolvedTrial != "" {
				resolvedTrial = resolvePrismTrajTrialID(ds.ID, resolvedTrial, trialIDs)
			}
			if resolvedTrialA != "" {
				resolvedTrialA = resolvePrismTrajTrialID(ds.ID, resolvedTrialA, trialIDs)
			}
			if resolvedTrialB != "" {
				resolvedTrialB = resolvePrismTrajTrialID(ds.ID, resolvedTrialB, trialIDs)
			}
		}
	}

	live := mode == "local_mount" && isJobLiveForPrismTraj(bundle)
	deepLink := buildPrismTrajDeepLink(publicURL, ds.ID, openPrismTrajRequest{
		TrialID: resolvedTrial,
		TrialA:  resolvedTrialA,
		TrialB:  resolvedTrialB,
		View:    strings.TrimSpace(reqBody.View),
		Sub:     strings.TrimSpace(reqBody.Sub),
		Tab:     strings.TrimSpace(reqBody.Tab),
	}, live)

	writeJSON(w, http.StatusOK, openPrismTrajResponse{
		URL:             deepLink,
		DatasetID:       ds.ID,
		Mode:            mode,
		TrialCount:      ds.TrialCount,
		ResolvedTrialID: resolvedTrial,
		ResolvedTrialA:  resolvedTrialA,
		ResolvedTrialB:  resolvedTrialB,
	})
}

func syncJobMetadataToDisk(jobDir string, b *jobExportBundle) error {
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return err
	}

	writeAtomicJSON := func(name string, v any) error {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		return writeFileAtomicIfChanged(filepath.Join(jobDir, name), data)
	}

	if err := writeAtomicJSON("job.json", b.Job); err != nil {
		return err
	}
	if b.Manifest != nil {
		if _, err := os.Stat(filepath.Join(jobDir, "manifest.lock.json")); os.IsNotExist(err) {
			_ = writeAtomicJSON("manifest.lock.json", b.Manifest)
		}
	}

	if data, err := marshalJSONLines(b.Trials); err == nil {
		if err := writeFileAtomicIfChanged(filepath.Join(jobDir, "trials.jsonl"), data); err != nil {
			return err
		}
	}
	if data, err := marshalJSONLines(b.Observations); err == nil {
		if err := writeFileAtomicIfChanged(filepath.Join(jobDir, "observations.jsonl"), data); err != nil {
			return err
		}
	}
	if data, err := marshalJSONLines(b.Comparisons); err == nil {
		if err := writeFileAtomicIfChanged(filepath.Join(jobDir, "comparisons.jsonl"), data); err != nil {
			return err
		}
	}
	if data, err := marshalJSONLines(b.Deliverables); err == nil {
		if err := writeFileAtomicIfChanged(filepath.Join(jobDir, "deliverables.jsonl"), data); err != nil {
			return err
		}
	}
	return nil
}

// syncLiveJobProgressToDisk updates job.json, trials.jsonl, and (when observations exist
// or have changed on disk) observations.jsonl using writeFileAtomicIfChanged, so PrismTraj's
// live directory watcher keeps its O(changed trials) incremental path during normal progress
// while also picking up post-hoc observation/reward updates immediately.
func syncLiveJobProgressToDisk(jobDir string, job *domain.Job, trials []domain.Trial, observations []domain.Observation) error {
	if job == nil || strings.TrimSpace(jobDir) == "" {
		return nil
	}
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return err
	}
	jobBytes, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return err
	}
	jobBytes = append(jobBytes, '\n')
	if err := writeFileAtomicIfChanged(filepath.Join(jobDir, "job.json"), jobBytes); err != nil {
		return err
	}
	if trialsBytes, err := marshalJSONLines(trials); err == nil {
		if err := writeFileAtomicIfChanged(filepath.Join(jobDir, "trials.jsonl"), trialsBytes); err != nil {
			return err
		}
	}
	obsPath := filepath.Join(jobDir, "observations.jsonl")
	_, obsExistsErr := os.Stat(obsPath)
	if len(observations) > 0 || obsExistsErr == nil {
		if obsBytes, err := marshalJSONLines(observations); err == nil {
			if err := writeFileAtomicIfChanged(obsPath, obsBytes); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeFileAtomicIfChanged(path string, data []byte) error {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	return writeFileAtomic(path, data)
}

func isActivePrismTrajStatus(st string) bool {
	return st == domain.StatusPending || st == domain.StatusRunning || st == domain.StatusPaused
}

func isJobLiveForPrismTraj(b *jobExportBundle) bool {
	if b == nil {
		return false
	}
	if b.Job != nil && isActivePrismTrajStatus(b.Job.Status) {
		return true
	}
	for i := range b.Trials {
		if isActivePrismTrajStatus(b.Trials[i].Status) {
			return true
		}
	}
	return false
}

// liveMetadataSyncer observes EventBus job.updated and trial.updated events and keeps
// data/runs/<job_id>/{job.json,trials.jsonl} fresh for PrismTraj's live watcher:
// status transitions and new grading rewards flush immediately, while high-frequency
// in-flight turn/token/cost ticks are debounced (~1.5s) per job.
type liveMetadataSyncer struct {
	store     *store.Store
	artifacts *store.ArtifactStore
	debounce  time.Duration

	mu          sync.Mutex
	flushMu     sync.Mutex
	closed      bool
	wg          sync.WaitGroup
	jobs        map[string]*liveJobSyncState
	deletedJobs map[string]bool
}

type liveJobSyncState struct {
	timer          *time.Timer
	lastJobStatus  string
	trialStatuses  map[string]string
	trialRewardSig map[string]string
	deleted        bool
}

func trialRewardSignature(r *domain.Reward) string {
	if r == nil {
		return ""
	}
	return fmt.Sprintf("%s|%t|%.6f|%d|%d|%d",
		strings.ToLower(strings.TrimSpace(r.Status)),
		r.Passed,
		r.Score,
		r.GradedAt.UnixNano(),
		len(r.Metrics),
		len(r.Milestones),
	)
}

func newLiveMetadataSyncer(st *store.Store, art *store.ArtifactStore) *liveMetadataSyncer {
	if st == nil || art == nil {
		return nil
	}
	return &liveMetadataSyncer{
		store:       st,
		artifacts:   art,
		debounce:    1500 * time.Millisecond,
		jobs:        make(map[string]*liveJobSyncState),
		deletedJobs: make(map[string]bool),
	}
}

func (l *liveMetadataSyncer) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.closed = true
	for jobID, st := range l.jobs {
		st.deleted = true
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		delete(l.jobs, jobID)
	}
	l.mu.Unlock()
	l.wg.Wait()
}

func (l *liveMetadataSyncer) CancelJob(jobID string) {
	if l == nil || strings.TrimSpace(jobID) == "" {
		return
	}
	l.mu.Lock()
	if l.deletedJobs == nil {
		l.deletedJobs = make(map[string]bool)
	}
	l.deletedJobs[jobID] = true
	if st, ok := l.jobs[jobID]; ok {
		st.deleted = true
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		delete(l.jobs, jobID)
	}
	l.mu.Unlock()
	// Wait for any in-flight disk flush to finish before the caller removes the job directory.
	l.flushMu.Lock()
	l.flushMu.Unlock()
}

func (l *liveMetadataSyncer) HandleEvent(ev SSEEvent) {
	if l == nil || strings.TrimSpace(ev.JobID) == "" {
		return
	}
	if ev.Type != "job.updated" && ev.Type != "trial.updated" && ev.Type != "observation.created" {
		return
	}

	immediate := false
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	st := l.jobs[ev.JobID]
	if st == nil {
		st = &liveJobSyncState{
			trialStatuses:  make(map[string]string),
			trialRewardSig: make(map[string]string),
		}
		l.jobs[ev.JobID] = st
	}
	switch ev.Type {
	case "observation.created":
		immediate = true
	case "job.updated":
		var jStatus string
		switch v := ev.Data.(type) {
		case domain.Job:
			jStatus = v.Status
		case *domain.Job:
			if v != nil {
				jStatus = v.Status
			}
		}
		if jStatus != "" && (jStatus != st.lastJobStatus || !isActivePrismTrajStatus(jStatus)) {
			st.lastJobStatus = jStatus
			immediate = true
		}
	case "trial.updated":
		var tr domain.Trial
		var ok bool
		switch v := ev.Data.(type) {
		case domain.Trial:
			tr, ok = v, true
		case *domain.Trial:
			if v != nil {
				tr, ok = *v, true
			}
		}
		if ok && tr.ID != "" {
			prevSt, seen := st.trialStatuses[tr.ID]
			rewardSig := trialRewardSignature(tr.Reward)
			prevRewardSig := st.trialRewardSig[tr.ID]
			if !seen || prevSt != tr.Status || rewardSig != prevRewardSig {
				st.trialStatuses[tr.ID] = tr.Status
				st.trialRewardSig[tr.ID] = rewardSig
				immediate = true
			}
		}
	}

	if immediate {
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		l.wg.Add(1)
		l.mu.Unlock()
		go func(jobID string) {
			defer l.wg.Done()
			l.flush(jobID)
		}(ev.JobID)
		return
	}

	if st.timer == nil {
		jobID := ev.JobID
		delay := l.debounce
		if delay <= 0 {
			delay = 1500 * time.Millisecond
		}
		st.timer = time.AfterFunc(delay, func() {
			l.mu.Lock()
			if l.closed {
				l.mu.Unlock()
				return
			}
			if cur, exists := l.jobs[jobID]; exists {
				cur.timer = nil
				if cur.deleted {
					l.mu.Unlock()
					return
				}
			}
			l.wg.Add(1)
			l.mu.Unlock()
			defer l.wg.Done()
			l.flush(jobID)
		})
	}
	l.mu.Unlock()
}

func (l *liveMetadataSyncer) flush(jobID string) {
	if l == nil || l.store == nil || l.artifacts == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	job, err := l.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return
	}
	trials, err := l.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return
	}
	observations, _ := l.store.ListObservationsByJob(ctx, jobID)

	// Serialize disk writes with CancelJob/Close and re-check deletion state right before touching disk.
	l.flushMu.Lock()
	l.mu.Lock()
	skip := l.closed || l.deletedJobs[jobID]
	if !skip {
		if st, ok := l.jobs[jobID]; ok && st.deleted {
			skip = true
		}
	}
	l.mu.Unlock()
	if !skip {
		_ = syncLiveJobProgressToDisk(l.artifacts.JobDir(jobID), job, trials, observations)
	}
	l.flushMu.Unlock()
	if skip {
		return
	}

	if !isActivePrismTrajStatus(job.Status) {
		allTerminal := true
		for i := range trials {
			if isActivePrismTrajStatus(trials[i].Status) {
				allTerminal = false
				break
			}
		}
		if allTerminal {
			l.mu.Lock()
			if st, ok := l.jobs[jobID]; ok && st.timer == nil {
				delete(l.jobs, jobID)
			}
			l.mu.Unlock()
		}
	}
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".prismtraj-sync-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func mountLocalDirInPrismTraj(ctx context.Context, client *http.Client, baseURL, absPath, label string) (*prismTrajDatasetDTO, bool, error) {
	payload, err := json.Marshal(map[string]string{
		"path":  absPath,
		"label": label,
	})
	if err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/datasets", bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var env struct {
		Dataset prismTrajDatasetDTO `json:"dataset"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.Dataset.ID == "" {
		return nil, false, fmt.Errorf("invalid mount response: %s", strings.TrimSpace(string(body)))
	}
	return &env.Dataset, false, nil
}

func uploadZIPToPrismTraj(ctx context.Context, client *http.Client, baseURL, filename, datasetKey, label string, zipBytes []byte) (*prismTrajDatasetDTO, bool, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if datasetKey != "" {
		if err := mw.WriteField("dataset_key", datasetKey); err != nil {
			return nil, false, err
		}
	}
	if label != "" {
		if err := mw.WriteField("label", label); err != nil {
			return nil, false, err
		}
	}
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, false, err
	}
	if _, err := part.Write(zipBytes); err != nil {
		return nil, false, err
	}
	if err := mw.Close(); err != nil {
		return nil, false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/datasets/upload", &body)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var env struct {
		Dataset prismTrajDatasetDTO `json:"dataset"`
	}
	if err := json.Unmarshal(respBody, &env); err != nil || env.Dataset.ID == "" {
		return nil, false, fmt.Errorf("invalid upload response: %s", strings.TrimSpace(string(respBody)))
	}
	return &env.Dataset, false, nil
}

func fetchPrismTrajDatasetTrialIDs(ctx context.Context, client *http.Client, baseURL, datasetID string) ([]string, error) {
	endpoint := baseURL + "/api/v1/datasets/" + url.PathEscape(datasetID) + "/trials"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var env struct {
		Trials []struct {
			ID string `json:"id"`
		} `json:"trials"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&env); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(env.Trials))
	for _, tr := range env.Trials {
		out = append(out, tr.ID)
	}
	return out, nil
}

func resolvePrismTrajTrialID(datasetID, trialID string, available []string) string {
	for _, id := range available {
		if id == trialID {
			return id
		}
	}
	prefixed := datasetID + "__" + trialID
	for _, id := range available {
		if id == prefixed {
			return id
		}
	}
	return trialID
}

func buildPrismTrajDeepLink(publicURL, datasetID string, req openPrismTrajRequest, live bool) string {
	q := url.Values{}
	q.Set("ds", datasetID)
	if live {
		q.Set("live", "1")
	}

	view := strings.ToLower(strings.TrimSpace(req.View))
	sub := strings.ToLower(strings.TrimSpace(req.Sub))
	tab := strings.ToLower(strings.TrimSpace(req.Tab))

	switch {
	case (view == "compare" || (view == "" && req.TrialA != "" && req.TrialB != "")) && req.TrialA != "" && req.TrialB != "":
		q.Set("view", "compare")
		q.Set("trialA", req.TrialA)
		q.Set("trialB", req.TrialB)
	case view == "analytics":
		q.Set("view", "analytics")
		if sub == "ab" || sub == "funnel" {
			q.Set("sub", sub)
		}
	case view == "search":
		q.Set("view", "search")
	default:
		if req.TrialID != "" {
			q.Set("trial", req.TrialID)
		}
		if tab == "changes" || tab == "timeline" || tab == "raw" {
			q.Set("tab", tab)
		}
	}

	return strings.TrimRight(publicURL, "/") + "/?" + q.Encode()
}
