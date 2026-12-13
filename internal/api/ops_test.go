package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

type opsTrialResult struct {
	Reward       *domain.Reward
	Turns        int
	InputTokens  int
	OutputTokens int
	CostNative   float64
	Currency     string
	CostUSD      float64
	DurationMS   int64
}

type controllableTrialRunner struct {
	mu       sync.Mutex
	runCount map[string]int
	started  map[string]chan struct{}
	release  map[string]chan struct{}
	handler  func(ctx context.Context, trial *domain.Trial, attempt int, emit func(domain.TraceEvent)) (*opsTrialResult, error)
}

func newControllableTrialRunner(
	handler func(ctx context.Context, trial *domain.Trial, attempt int, emit func(domain.TraceEvent)) (*opsTrialResult, error),
) *controllableTrialRunner {
	return &controllableTrialRunner{
		runCount: make(map[string]int),
		started:  make(map[string]chan struct{}),
		release:  make(map[string]chan struct{}),
		handler:  handler,
	}
}

func (r *controllableTrialRunner) runFunc() shim.InProcessRunFunc {
	return func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		trial := spec.Trial
		if trial == nil {
			trial = &domain.Trial{ID: spec.TrialID, JobID: spec.JobID}
		}
		now := time.Now().UTC()
		updateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateRunning
			st.StartedAt = &now
			st.Slices = append(st.Slices, domain.AttemptSlice{
				SliceID:   store.NewSliceID(spec.AttemptID, spec.SliceNo),
				AttemptID: spec.AttemptID,
				SliceNo:   spec.SliceNo,
				StartedAt: now,
			})
		})

		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stopWatch := make(chan struct{})
		defer close(stopWatch)
		if ctrl != nil {
			go func() {
				for {
					if ctrl.Mode() == shim.ModeCancel {
						cancel()
						return
					}
					select {
					case <-stopWatch:
						return
					case <-runCtx.Done():
						return
					case <-ctrl.Changed():
					}
				}
			}()
		}

		r.mu.Lock()
		r.runCount[trial.ID]++
		attempt := r.runCount[trial.ID]
		startCh := r.started[trial.ID]
		relCh := r.release[trial.ID]
		r.mu.Unlock()

		if startCh != nil {
			select {
			case <-startCh:
			default:
				close(startCh)
			}
		}
		if relCh != nil {
			select {
			case <-relCh:
			case <-runCtx.Done():
				fin := time.Now().UTC()
				updateStatus(func(st *shim.AttemptStatus) {
					st.State = domain.AttemptStateCancelled
					st.TerminationReason = domain.TerminationCancelled
					st.Error = "cancelled"
					st.FinishedAt = &fin
				})
				return nil
			}
		}

		emit := func(ev domain.TraceEvent) {
			if events != nil {
				_, _ = events.Append(ev)
			}
		}

		var res *opsTrialResult
		var err error
		if r.handler != nil {
			res, err = r.handler(runCtx, trial, attempt, emit)
		} else {
			res = &opsTrialResult{
				Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
				Turns:        2,
				InputTokens:  1000,
				OutputTokens: 200,
				CostNative:   0.01,
				Currency:     "USD",
				CostUSD:      0.01,
				DurationMS:   50,
			}
		}

		fin := time.Now().UTC()
		if runCtx.Err() != nil || (ctrl != nil && ctrl.Mode() == shim.ModeCancel) {
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateCancelled
				st.TerminationReason = domain.TerminationCancelled
				st.Error = "cancelled"
				st.FinishedAt = &fin
			})
			return nil
		}
		if err != nil {
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateFailed
				st.TerminationReason = domain.TerminationHarnessCrash
				st.Error = err.Error()
				st.FinishedAt = &fin
			})
			return nil
		}
		if res != nil && events != nil && res.Turns > 0 {
			_, _ = events.Append(domain.TraceEvent{
				Stream:       domain.StreamLLM,
				Turn:         res.Turns,
				InputTokens:  res.InputTokens,
				OutputTokens: res.OutputTokens,
				CostNative:   res.CostNative,
				Currency:     res.Currency,
				CostUSD:      res.CostUSD,
				DurationMS:   res.DurationMS,
			})
		}
		updateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateCompleted
			st.TerminationReason = domain.TerminationNormal
			if res != nil {
				st.Reward = res.Reward
				if res.Turns > 0 {
					st.Turns = res.Turns
				}
				if res.InputTokens > 0 {
					st.InputTokens = res.InputTokens
				}
				if res.OutputTokens > 0 {
					st.OutputTokens = res.OutputTokens
				}
				if res.CostNative > 0 {
					st.CostNative = res.CostNative
				}
				if res.Currency != "" {
					st.Currency = res.Currency
				}
				if res.CostUSD > 0 {
					st.CostUSD = res.CostUSD
				}
			}
			st.FinishedAt = &fin
		})
		return nil
	}
}

func (r *controllableTrialRunner) count(trialID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runCount[trialID]
}

func newOpsTestServer(t *testing.T, workspaceDir string, runner *controllableTrialRunner) (*Server, *reconciler.Reconciler, *store.Store, *store.ArtifactStore, func()) {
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
	var exec shim.AttemptExecutor
	if runner == nil {
		exec = NewDryRunExecutor(0, func(string) {
			if rec != nil {
				rec.Poke()
			}
		})
	} else {
		exec = shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
			RunFunc: runner.runFunc(),
			OnNotify: func(string) {
				if rec != nil {
					rec.Poke()
				}
			},
		})
	}
	rec = reconciler.New(reconciler.Config{
		Store:              st,
		Artifacts:          art,
		Bus:                bus,
		DataDir:            dir,
		WorkspaceDir:       workspaceDir,
		DefaultMode:        "dry_run",
		DefaultExecutor:    exec,
		ActivePollInterval: 20 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.RegisterExecutor("dry_run", exec)
	srv := NewServer(ServerConfig{
		Version:      "test-ops",
		WorkspaceDir: workspaceDir,
		DataDir:      dir,
		Store:        st,
		Artifacts:    art,
		Reconciler:   rec,
		Bus:          bus,
		LeaseManager: NewLeaseManager(),
	})
	rec.Start(context.Background())
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec.WaitIdle(ctx)
		cancel()
		rec.Stop()
		srv.Close()
		_ = st.Close()
	}
	return srv, rec, st, art, cleanup
}

func createOpsJob(t *testing.T, h http.Handler, benchmarks []string, concurrency int) (string, []domain.Trial) {
	t.Helper()
	payload := map[string]any{
		"mode": "dry_run",
		"name": "ops-test-job",
		"spec": map[string]any{
			"name":        "ops-test-job",
			"concurrency": concurrency,
			"repeats":     1,
			"matrix": map[string][]string{
				"model":       {"test-model"},
				"harness":     {"test-harness"},
				"benchmark":   benchmarks,
				"net_profile": {"offline"},
			},
		},
	}
	raw, _ := json.Marshal(payload)
	rec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(raw), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create job status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID     string         `json:"id"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode create job: %v", err)
	}
	return resp.ID, resp.Trials
}

func TestCancelSingleTrialLeavesSiblingsRunning(t *testing.T) {
	gate := make(chan struct{})
	startedCh := make(chan string, 3)

	runner := newControllableTrialRunner(func(ctx context.Context, trial *domain.Trial, _ int, _ func(domain.TraceEvent)) (*opsTrialResult, error) {
		startedCh <- trial.ID
		select {
		case <-gate:
			return &opsTrialResult{
				Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
				Turns:        2,
				InputTokens:  500,
				OutputTokens: 100,
				CostNative:   0.005,
				Currency:     "USD",
				CostUSD:      0.005,
				DurationMS:   40,
			}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	srv, sched, _, _, cleanup := newOpsTestServer(t, "", runner)
	defer cleanup()
	h := srv.Handler()

	// Cancelling unknown trial returns 404
	rec404 := doReq(h, http.MethodPost, "/api/v1/trials/tr_does_not_exist/cancel", nil, "")
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown trial, got %d", rec404.Code)
	}

	jobID, trials := createOpsJob(t, h, []string{"task-a", "task-b", "task-c"}, 3)
	if len(trials) != 3 {
		t.Fatalf("expected 3 trials, got %d", len(trials))
	}

	// Wait for all 3 trials to enter RunTrial concurrently
	for i := 0; i < 3; i++ {
		select {
		case <-startedCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for trial %d to start", i+1)
		}
	}

	targetTrial := trials[0]
	// Acquire a model lease for targetTrial to verify cancellation frees it
	if _, _, err := srv.LeaseManager().Acquire(context.Background(), "test-model", 1, targetTrial.ID, 60); err != nil {
		t.Fatalf("acquire lease: %v", err)
	}
	if srv.LeaseManager().ActiveCount() != 1 {
		t.Fatalf("expected 1 active lease, got %d", srv.LeaseManager().ActiveCount())
	}

	// Cancel ONLY targetTrial
	rec := doReq(h, http.MethodPost, "/api/v1/trials/"+targetTrial.ID+"/cancel", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel single trial status=%d body=%s", rec.Code, rec.Body.String())
	}
	var cancelled domain.Trial
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil {
		t.Fatalf("decode cancel trial: %v", err)
	}
	if cancelled.DesiredState != domain.TrialDesiredCancel {
		t.Fatalf("expected desired_state=cancel, got %q (status=%q)", cancelled.DesiredState, cancelled.Status)
	}
	waitUntilAPI(t, 3*time.Second, "cancelled trial reaches cancelled status", func() bool {
		tr, _ := srv.store.GetTrial(context.Background(), targetTrial.ID)
		return tr != nil && tr.Status == domain.StatusCancelled
	})
	if srv.LeaseManager().ActiveCount() != 0 {
		t.Fatalf("expected lease released after trial cancel, active=%d", srv.LeaseManager().ActiveCount())
	}

	// Unblock sibling trials and wait for job to finish
	close(gate)
	waitReconcilerIdle(t, sched)

	recJob := doReq(h, http.MethodGet, "/api/v1/jobs/"+jobID, nil, "")
	if recJob.Code != http.StatusOK {
		t.Fatalf("get job status=%d", recJob.Code)
	}
	var jobResp struct {
		Job    domain.Job     `json:"job"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(recJob.Body.Bytes(), &jobResp); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	if jobResp.Job.Status != domain.StatusCompleted {
		t.Fatalf("expected job completed after sibling trials succeeded, got %q", jobResp.Job.Status)
	}
	if jobResp.Job.PassedTrials != 2 || jobResp.Job.CompletedTrials != 3 || jobResp.Job.FailedTrials != 0 {
		t.Fatalf("unexpected job summary: completed=%d passed=%d failed=%d",
			jobResp.Job.CompletedTrials, jobResp.Job.PassedTrials, jobResp.Job.FailedTrials)
	}

	statusByID := map[string]string{}
	for _, tr := range jobResp.Trials {
		statusByID[tr.ID] = tr.Status
	}
	if statusByID[trials[0].ID] != domain.StatusCancelled {
		t.Fatalf("expected trial 0 cancelled, got %q", statusByID[trials[0].ID])
	}
	if statusByID[trials[1].ID] != domain.StatusCompleted || statusByID[trials[2].ID] != domain.StatusCompleted {
		t.Fatalf("expected sibling trials completed, got %+v", statusByID)
	}
}

func TestRetryFailedTrialsPreservesPassedAndRerunsFailures(t *testing.T) {
	blockCh := make(chan struct{})
	firstStart := make(chan struct{}, 3)

	runner := newControllableTrialRunner(func(ctx context.Context, trial *domain.Trial, attempt int, _ func(domain.TraceEvent)) (*opsTrialResult, error) {
		bench := trial.Axes[domain.AssetKindBenchmark]
		if attempt == 1 {
			firstStart <- struct{}{}
			select {
			case <-blockCh:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		switch bench {
		case "task-pass":
			return &opsTrialResult{
				Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
				Turns:        3,
				InputTokens:  1200,
				OutputTokens: 300,
				CostNative:   0.02,
				Currency:     "USD",
				CostUSD:      0.02,
				DurationMS:   100,
			}, nil
		case "task-fail":
			if attempt == 1 {
				return nil, errors.New("transient docker error")
			}
			return &opsTrialResult{
				Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
				Turns:        4,
				InputTokens:  1500,
				OutputTokens: 400,
				CostNative:   0.03,
				Currency:     "USD",
				CostUSD:      0.03,
				DurationMS:   120,
			}, nil
		case "task-timeout":
			if attempt == 1 {
				return &opsTrialResult{
					Reward:       &domain.Reward{Passed: false, Score: 0.0, Status: "timeout", GradedAt: time.Now().UTC()},
					Turns:        10,
					InputTokens:  5000,
					OutputTokens: 500,
					CostNative:   0.05,
					Currency:     "USD",
					CostUSD:      0.05,
					DurationMS:   500,
				}, nil
			}
			return &opsTrialResult{
				Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
				Turns:        2,
				InputTokens:  900,
				OutputTokens: 200,
				CostNative:   0.01,
				Currency:     "USD",
				CostUSD:      0.01,
				DurationMS:   80,
			}, nil
		default:
			return nil, errors.New("unexpected benchmark")
		}
	})

	srv, sched, _, _, cleanup := newOpsTestServer(t, "", runner)
	defer cleanup()
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"task-pass", "task-fail", "task-timeout"}, 3)
	trialByBench := map[string]domain.Trial{}
	for _, tr := range trials {
		trialByBench[tr.Axes[domain.AssetKindBenchmark]] = tr
	}

	// Wait until all 3 trials are running
	for i := 0; i < 3; i++ {
		select {
		case <-firstStart:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for initial trials to start")
		}
	}

	// Retry while job is running must return 409 Conflict
	rec409 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/retry-failed", nil, "")
	if rec409.Code != http.StatusConflict {
		t.Fatalf("expected 409 while job running, got %d body=%s", rec409.Code, rec409.Body.String())
	}

	// Let attempt 1 finish
	close(blockCh)
	waitReconcilerIdle(t, sched)

	// Retry failed/cancelled ONLY (default include_timeout=false)
	recRetry1 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/retry-failed", strings.NewReader(`{}`), "application/json")
	if recRetry1.Code != http.StatusOK {
		t.Fatalf("retry-failed status=%d body=%s", recRetry1.Code, recRetry1.Body.String())
	}
	var retryResp1 struct {
		Job             domain.Job `json:"job"`
		RetriedTrialIDs []string   `json:"retried_trial_ids"`
	}
	if err := json.Unmarshal(recRetry1.Body.Bytes(), &retryResp1); err != nil {
		t.Fatalf("decode retry resp: %v", err)
	}
	if len(retryResp1.RetriedTrialIDs) != 1 || retryResp1.RetriedTrialIDs[0] != trialByBench["task-fail"].ID {
		t.Fatalf("expected only task-fail retried, got %v", retryResp1.RetriedTrialIDs)
	}
	waitReconcilerIdle(t, sched)

	// Verify task-pass was NOT re-executed and task-fail now passed
	if runner.count(trialByBench["task-pass"].ID) != 1 {
		t.Fatalf("passed trial should not have been re-run, count=%d", runner.count(trialByBench["task-pass"].ID))
	}
	if runner.count(trialByBench["task-fail"].ID) != 2 {
		t.Fatalf("failed trial should have run twice, count=%d", runner.count(trialByBench["task-fail"].ID))
	}
	if runner.count(trialByBench["task-timeout"].ID) != 1 {
		t.Fatalf("timeout trial should not have re-run with include_timeout=false, count=%d", runner.count(trialByBench["task-timeout"].ID))
	}

	// Now retry with include_timeout=true -> should pick up task-timeout and pass it
	recRetry2 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/retry-failed", strings.NewReader(`{"include_timeout":true}`), "application/json")
	if recRetry2.Code != http.StatusOK {
		t.Fatalf("retry include_timeout status=%d body=%s", recRetry2.Code, recRetry2.Body.String())
	}
	var retryResp2 struct {
		Job             domain.Job `json:"job"`
		RetriedTrialIDs []string   `json:"retried_trial_ids"`
	}
	_ = json.Unmarshal(recRetry2.Body.Bytes(), &retryResp2)
	if len(retryResp2.RetriedTrialIDs) != 1 || retryResp2.RetriedTrialIDs[0] != trialByBench["task-timeout"].ID {
		t.Fatalf("expected only task-timeout retried, got %v", retryResp2.RetriedTrialIDs)
	}
	waitReconcilerIdle(t, sched)

	// Verify final job summary: all 3 passed, 0 failed!
	recJob := doReq(h, http.MethodGet, "/api/v1/jobs/"+jobID, nil, "")
	var jobResp struct {
		Job domain.Job `json:"job"`
	}
	_ = json.Unmarshal(recJob.Body.Bytes(), &jobResp)
	if jobResp.Job.Status != domain.StatusCompleted || jobResp.Job.PassedTrials != 3 || jobResp.Job.FailedTrials != 0 {
		t.Fatalf("expected 3/3 passed after retries, got status=%s passed=%d failed=%d",
			jobResp.Job.Status, jobResp.Job.PassedTrials, jobResp.Job.FailedTrials)
	}

	// Calling retry-failed again with no eligible trials returns 400
	rec400 := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/retry-failed", nil, "")
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no eligible trials, got %d body=%s", rec400.Code, rec400.Body.String())
	}

	// Explicit trial_ids can retry a specific trial
	explicitBody, _ := json.Marshal(map[string]any{"trial_ids": []string{trialByBench["task-pass"].ID}})
	recExplicit := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/retry-failed", bytes.NewReader(explicitBody), "application/json")
	if recExplicit.Code != http.StatusOK {
		t.Fatalf("explicit trial_ids retry status=%d body=%s", recExplicit.Code, recExplicit.Body.String())
	}
	waitReconcilerIdle(t, sched)
	if runner.count(trialByBench["task-pass"].ID) != 2 {
		t.Fatalf("expected explicit trial_id to re-run, count=%d", runner.count(trialByBench["task-pass"].ID))
	}
}

func TestDeleteJobConflictForceAndCascadeCleanup(t *testing.T) {
	started := make(chan struct{}, 2)
	runner := newControllableTrialRunner(func(ctx context.Context, _ *domain.Trial, _ int, _ func(domain.TraceEvent)) (*opsTrialResult, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})

	srv, sched, st, art, cleanup := newOpsTestServer(t, "", runner)
	defer cleanup()
	h := srv.Handler()

	// 1. Running job: DELETE without ?force=true -> 409 Conflict
	runningJobID, runningTrials := createOpsJob(t, h, []string{"task-1"}, 1)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for running job to start")
	}

	rec409 := doReq(h, http.MethodDelete, "/api/v1/jobs/"+runningJobID, nil, "")
	if rec409.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting running job, got %d body=%s", rec409.Code, rec409.Body.String())
	}

	// Seed dependent rows (deliverable, observation, comparison) and disk dir
	ctx := context.Background()
	passed := true
	score := 1.0
	if err := st.CreateDeliverable(ctx, &domain.Deliverable{
		TrialID: runningTrials[0].ID, JobID: runningJobID, Name: "report.md", Kind: "report", Path: "report.md",
	}); err != nil {
		t.Fatalf("CreateDeliverable: %v", err)
	}
	if err := st.CreateObservation(ctx, &domain.Observation{
		TrialID: runningTrials[0].ID, JobID: runningJobID, Source: "human", JudgeID: "tester", Passed: &passed, Score: &score,
	}); err != nil {
		t.Fatalf("CreateObservation: %v", err)
	}
	if err := st.CreateComparison(ctx, &domain.Comparison{
		JobID: runningJobID, TaskID: "task-1", TrialAID: runningTrials[0].ID, TrialBID: runningTrials[0].ID, Winner: "tie",
	}); err != nil {
		t.Fatalf("CreateComparison: %v", err)
	}

	runDir := art.JobDir(runningJobID)
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("expected run dir %s to exist before delete: %v", runDir, err)
	}

	// 2. DELETE with ?force=true -> cancels, cleans SQLite cascade, removes disk dir
	recForce := doReq(h, http.MethodDelete, "/api/v1/jobs/"+runningJobID+"?force=true", nil, "")
	if recForce.Code != http.StatusOK {
		t.Fatalf("force delete status=%d body=%s", recForce.Code, recForce.Body.String())
	}
	var delResp struct {
		Deleted bool   `json:"deleted"`
		ID      string `json:"id"`
	}
	if err := json.Unmarshal(recForce.Body.Bytes(), &delResp); err != nil {
		t.Fatalf("decode delete resp: %v", err)
	}
	if !delResp.Deleted || delResp.ID != runningJobID {
		t.Fatalf("unexpected delete response: %+v", delResp)
	}

	waitReconcilerIdle(t, sched)

	// Verify job & dependent rows are gone
	if got, _ := st.GetJob(ctx, runningJobID); got != nil {
		t.Fatalf("expected job deleted from sqlite")
	}
	if trials, _ := st.ListTrialsByJob(ctx, runningJobID); len(trials) != 0 {
		t.Fatalf("expected 0 trials remaining, got %d", len(trials))
	}
	if dlvs, _ := st.ListDeliverablesByTrial(ctx, runningTrials[0].ID, ""); len(dlvs) != 0 {
		t.Fatalf("expected 0 deliverables remaining, got %d", len(dlvs))
	}
	if obs, _ := st.ListObservationsByTrial(ctx, runningTrials[0].ID, ""); len(obs) != 0 {
		t.Fatalf("expected 0 observations remaining, got %d", len(obs))
	}
	if cmps, _ := st.ListComparisonsByJob(ctx, runningJobID); len(cmps) != 0 {
		t.Fatalf("expected 0 comparisons remaining, got %d", len(cmps))
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("expected run dir %s removed from disk, stat err=%v", runDir, err)
	}

	// 3. Deleting again returns 404
	rec404 := doReq(h, http.MethodDelete, "/api/v1/jobs/"+runningJobID, nil, "")
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting already-deleted job, got %d", rec404.Code)
	}
}

func TestHotSyncWorkspaceAssets(t *testing.T) {
	ws := t.TempDir()
	modelsDir := filepath.Join(ws, "adapters", "models")
	promptsDir := filepath.Join(ws, "adapters", "prompts")
	taskDir := filepath.Join(ws, "examples", "tasks", "hot-task-01")
	for _, d := range []string{modelsDir, promptsDir, taskDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	modelYAML := "id: hot-model-01\nkind: model\nname: Hot Model\nspec:\n  provider: magpie\n"
	if err := os.WriteFile(filepath.Join(modelsDir, "hot-model-01.yaml"), []byte(modelYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	taskTOML := "[metadata]\nid = \"hot-task-01\"\nname = \"Hot Task 01\"\ndifficulty = \"easy\"\n"
	if err := os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte(taskTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, _, _, _, cleanup := newOpsTestServer(t, ws, nil)
	defer cleanup()
	h := srv.Handler()

	// Sync #1: picks up 1 YAML asset + 1 Harbor task
	rec1 := doReq(h, http.MethodPost, "/api/v1/assets/sync", nil, "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("sync #1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var sum1 struct {
		AssetsLoaded int      `json:"assets_loaded"`
		TasksLoaded  int      `json:"tasks_loaded"`
		Warnings     []string `json:"warnings"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &sum1); err != nil {
		t.Fatalf("decode sync #1: %v", err)
	}
	if sum1.AssetsLoaded != 1 || sum1.TasksLoaded != 1 {
		t.Fatalf("expected 1 asset + 1 task, got %+v", sum1)
	}
	if sum1.Warnings == nil {
		t.Fatalf("expected non-nil warnings slice in JSON")
	}

	if rec := doReq(h, http.MethodGet, "/api/v1/assets/model/hot-model-01", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("expected hot-model-01 synced, got %d", rec.Code)
	}
	if rec := doReq(h, http.MethodGet, "/api/v1/assets/benchmark/hot-task-01", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("expected hot-task-01 synced, got %d", rec.Code)
	}

	// Add a new prompt YAML live on disk and hot-sync again without restarting server
	promptYAML := "id: hot-prompt-01\nkind: prompt\nname: Hot Prompt\nspec:\n  strategy: append\n  content: Stay focused.\n"
	if err := os.WriteFile(filepath.Join(promptsDir, "hot-prompt-01.yaml"), []byte(promptYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	rec2 := doReq(h, http.MethodPost, "/api/v1/assets/sync", nil, "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("sync #2 status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var sum2 struct {
		AssetsLoaded int `json:"assets_loaded"`
		TasksLoaded  int `json:"tasks_loaded"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &sum2)
	if sum2.AssetsLoaded != 2 || sum2.TasksLoaded != 1 {
		t.Fatalf("expected 2 assets + 1 task on sync #2, got %+v", sum2)
	}
	if rec := doReq(h, http.MethodGet, "/api/v1/assets/prompt/hot-prompt-01", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("expected hot-prompt-01 available immediately after hot-sync, got %d", rec.Code)
	}
}

func TestOpsControlPlaneSentinelHTTPStatusTable(t *testing.T) {
	ctx := context.Background()
	gate := make(chan struct{})
	started := make(chan string, 4)

	runner := newControllableTrialRunner(func(rCtx context.Context, tr *domain.Trial, _ int, _ func(domain.TraceEvent)) (*opsTrialResult, error) {
		started <- tr.ID
		select {
		case <-gate:
			return &opsTrialResult{
				Reward: &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
				Turns:  1,
			}, nil
		case <-rCtx.Done():
			return nil, rCtx.Err()
		}
	})

	srv, _, st, _, cleanup := newOpsTestServer(t, "", runner)
	defer func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		cleanup()
	}()
	h := srv.Handler()

	// Seed a completed (inactive) job + terminal trial directly in SQLite.
	now := time.Now().UTC()
	doneJob := &domain.Job{ID: "job_done_ops", Name: "done", Status: domain.StatusCompleted, Mode: "dry_run", TotalTrials: 1, CompletedTrials: 1, PassedTrials: 1, CreatedAt: now}
	doneTrial := domain.Trial{ID: "tr_done_ops", JobID: doneJob.ID, GroupKey: "g1", Status: domain.StatusCompleted, Axes: map[string]string{"benchmark": "t1"}, Reward: &domain.Reward{Passed: true, Score: 1}}
	if err := st.CreateJob(ctx, doneJob, []domain.Trial{doneTrial}); err != nil {
		t.Fatalf("CreateJob done: %v", err)
	}

	// Seed an active running job (and pause it mid-table to test ErrJobPaused -> 409).
	activeJobID, activeTrials := createOpsJob(t, h, []string{"task-active-1"}, 1)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for active trial to start")
	}

	// Verify typed sentinel error wrapping on Server control-plane methods directly.
	if _, err := srv.PauseJob(ctx, doneJob.ID); !errors.Is(err, ErrJobNotActive) {
		t.Fatalf("expected ErrJobNotActive from PauseJob on completed job, got %v", err)
	}
	if _, err := srv.ResumeJob(ctx, doneJob.ID); !errors.Is(err, ErrJobNotActive) {
		t.Fatalf("expected ErrJobNotActive from ResumeJob on completed job, got %v", err)
	}
	if _, err := srv.PauseTrial(ctx, doneTrial.ID); !errors.Is(err, ErrTrialTerminal) {
		t.Fatalf("expected ErrTrialTerminal from PauseTrial on completed trial, got %v", err)
	}
	if _, err := srv.ResumeTrial(ctx, doneTrial.ID); !errors.Is(err, ErrTrialTerminal) {
		t.Fatalf("expected ErrTrialTerminal from ResumeTrial on completed trial, got %v", err)
	}

	// Seed a cancelled (inactive) job with a pending (non-terminal) trial to test ErrJobNotActive on trial endpoints.
	staleJob := &domain.Job{ID: "job_stale_ops", Name: "stale", Status: domain.StatusCancelled, DesiredState: domain.JobDesiredCancelled, Mode: "dry_run", TotalTrials: 1, CreatedAt: now}
	staleTrial := domain.Trial{ID: "tr_stale_ops", JobID: staleJob.ID, GroupKey: "g1", Status: domain.StatusPending, Axes: map[string]string{"benchmark": "t2"}}
	if err := st.CreateJob(ctx, staleJob, []domain.Trial{staleTrial}); err != nil {
		t.Fatalf("CreateJob stale: %v", err)
	}

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		// 404 Not Found
		{name: "pause_unknown_job", method: http.MethodPost, path: "/api/v1/jobs/job_missing/pause", wantStatus: http.StatusNotFound},
		{name: "resume_unknown_job", method: http.MethodPost, path: "/api/v1/jobs/job_missing/resume", wantStatus: http.StatusNotFound},
		{name: "pause_unknown_trial", method: http.MethodPost, path: "/api/v1/trials/tr_missing/pause", wantStatus: http.StatusNotFound},
		{name: "resume_unknown_trial", method: http.MethodPost, path: "/api/v1/trials/tr_missing/resume", wantStatus: http.StatusNotFound},
		{name: "cancel_unknown_trial", method: http.MethodPost, path: "/api/v1/trials/tr_missing/cancel", wantStatus: http.StatusNotFound},
		{name: "retry_unknown_trial", method: http.MethodPost, path: "/api/v1/trials/tr_missing/retry", wantStatus: http.StatusNotFound},
		{name: "retry_unknown_job", method: http.MethodPost, path: "/api/v1/jobs/job_missing/retry-failed", wantStatus: http.StatusNotFound},
		{name: "delete_unknown_job", method: http.MethodDelete, path: "/api/v1/jobs/job_missing", wantStatus: http.StatusNotFound},

		// 409 Conflict (typed sentinel errors & active-job guards)
		{name: "pause_inactive_job", method: http.MethodPost, path: "/api/v1/jobs/" + doneJob.ID + "/pause", wantStatus: http.StatusConflict},
		{name: "resume_inactive_job", method: http.MethodPost, path: "/api/v1/jobs/" + doneJob.ID + "/resume", wantStatus: http.StatusConflict},
		{name: "pause_terminal_trial", method: http.MethodPost, path: "/api/v1/trials/" + doneTrial.ID + "/pause", wantStatus: http.StatusConflict},
		{name: "resume_terminal_trial", method: http.MethodPost, path: "/api/v1/trials/" + doneTrial.ID + "/resume", wantStatus: http.StatusConflict},
		{name: "pause_trial_of_inactive_job", method: http.MethodPost, path: "/api/v1/trials/" + staleTrial.ID + "/pause", wantStatus: http.StatusConflict},
		{name: "resume_trial_of_inactive_job", method: http.MethodPost, path: "/api/v1/trials/" + staleTrial.ID + "/resume", wantStatus: http.StatusConflict},
		{name: "retry_active_job", method: http.MethodPost, path: "/api/v1/jobs/" + activeJobID + "/retry-failed", wantStatus: http.StatusConflict},
		{name: "retry_active_trial", method: http.MethodPost, path: "/api/v1/trials/" + activeTrials[0].ID + "/retry", wantStatus: http.StatusConflict},
		{name: "delete_active_job_without_force", method: http.MethodDelete, path: "/api/v1/jobs/" + activeJobID, wantStatus: http.StatusConflict},

		// 400 Bad Request
		{name: "retry_invalid_json", method: http.MethodPost, path: "/api/v1/jobs/" + doneJob.ID + "/retry-failed", body: "{invalid", wantStatus: http.StatusBadRequest},
		{name: "retry_foreign_trial_id", method: http.MethodPost, path: "/api/v1/jobs/" + doneJob.ID + "/retry-failed", body: `{"trial_ids":["tr_other"]}`, wantStatus: http.StatusBadRequest},
		{name: "retry_no_eligible_trials", method: http.MethodPost, path: "/api/v1/jobs/" + doneJob.ID + "/retry-failed", body: `{}`, wantStatus: http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bodyReader *strings.Reader
			ct := ""
			if tc.body != "" {
				bodyReader = strings.NewReader(tc.body)
				ct = "application/json"
			}
			var r *strings.Reader
			if bodyReader != nil {
				r = bodyReader
			}
			var rec *httptest.ResponseRecorder
			if r != nil {
				rec = doReq(h, tc.method, tc.path, r, ct)
			} else {
				rec = doReq(h, tc.method, tc.path, nil, "")
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s: expected status %d, got %d (body=%s)", tc.method, tc.path, tc.wantStatus, rec.Code, rec.Body.String())
			}
		})
	}

	// Pause active job -> ResumeTrial while whole job is paused must return ErrJobPaused -> HTTP 409!
	if rec := doReq(h, http.MethodPost, "/api/v1/jobs/"+activeJobID+"/pause", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("pause active job failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := srv.ResumeTrial(ctx, activeTrials[0].ID); !errors.Is(err, ErrJobPaused) {
		t.Fatalf("expected ErrJobPaused from ResumeTrial while job paused, got %v", err)
	}
	if rec := doReq(h, http.MethodPost, "/api/v1/trials/"+activeTrials[0].ID+"/resume", nil, ""); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict resuming trial while job paused, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestRetrySingleTrialCompletedAndWhileSiblingRunning(t *testing.T) {
	var (
		mu       sync.Mutex
		attempts = map[string]int{}
		blockCh  = make(chan struct{})
		slowUp   = make(chan struct{}, 1)
		fastDone = make(chan struct{}, 2)
	)
	runner := newControllableTrialRunner(func(rCtx context.Context, trial *domain.Trial, _ int, _ func(domain.TraceEvent)) (*opsTrialResult, error) {
		task := trial.Axes[domain.AssetKindBenchmark]
		mu.Lock()
		attempts[task]++
		att := attempts[task]
		mu.Unlock()

		if task == "task-slow" {
			select {
			case slowUp <- struct{}{}:
			default:
			}
			select {
			case <-blockCh:
				return &opsTrialResult{Reward: &domain.Reward{Passed: true, Score: 1, Status: "pass"}, Turns: 1}, nil
			case <-rCtx.Done():
				return nil, rCtx.Err()
			}
		}
		defer func() {
			select {
			case fastDone <- struct{}{}:
			default:
			}
		}()
		if att == 1 {
			return nil, errors.New("simulated transient error")
		}
		return &opsTrialResult{Reward: &domain.Reward{Passed: true, Score: 1, Status: "pass"}, Turns: 2}, nil
	})

	srv, sched, st, _, cleanup := newOpsTestServer(t, "", runner)
	defer func() {
		select {
		case <-blockCh:
		default:
			close(blockCh)
		}
		cleanup()
	}()
	h := srv.Handler()
	ctx := context.Background()

	jobID, trials := createOpsJob(t, h, []string{"task-slow", "task-flaky"}, 2)
	var flakyID, slowID string
	for _, tr := range trials {
		if tr.Axes[domain.AssetKindBenchmark] == "task-flaky" {
			flakyID = tr.ID
		} else {
			slowID = tr.ID
		}
	}

	// Wait until task-slow is running and task-flaky has finished attempt #1 (failed).
	select {
	case <-slowUp:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for task-slow to start")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tr, _ := st.GetTrial(ctx, flakyID)
		if tr != nil && tr.Status == domain.StatusFailed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Case 1: Retry single failed trial LIVE while sibling task-slow is still running!
	rec := doReq(h, http.MethodPost, "/api/v1/trials/"+flakyID+"/retry", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("live RetryTrial failed: %d %s", rec.Code, rec.Body.String())
	}

	// Unblock task-slow and wait for job to complete with BOTH trials passed.
	close(blockCh)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !sched.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("job did not finish after live single-trial retry")
	}
	gotJob, _ := st.GetJob(ctx, jobID)
	if gotJob.Status != domain.StatusCompleted || gotJob.PassedTrials != 2 || gotJob.FailedTrials != 0 {
		t.Fatalf("expected completed 2/2 passed after live retry, got status=%s passed=%d failed=%d", gotJob.Status, gotJob.PassedTrials, gotJob.FailedTrials)
	}

	// Case 2: Retry a single COMPLETED trial on a terminal job (sibling task-slow must NOT re-run!).
	rec2 := doReq(h, http.MethodPost, "/api/v1/trials/"+flakyID+"/retry", nil, "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("terminal RetryTrial failed: %d %s", rec2.Code, rec2.Body.String())
	}
	waitCtx2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel2()
	if !sched.WaitJobTerminal(waitCtx2, jobID) {
		t.Fatalf("job did not finish after terminal single-trial retry")
	}

	mu.Lock()
	slowAtt := attempts["task-slow"]
	flakyAtt := attempts["task-flaky"]
	mu.Unlock()
	if slowAtt != 1 || flakyAtt != 3 {
		t.Fatalf("expected task-slow=1 attempt and task-flaky=3 attempts, got slow=%d flaky=%d", slowAtt, flakyAtt)
	}
	slowTr, _ := st.GetTrial(ctx, slowID)
	if slowTr == nil || slowTr.Status != domain.StatusCompleted || slowTr.Reward == nil || !slowTr.Reward.Passed {
		t.Fatalf("sibling trial should remain passed intact, got %+v", slowTr)
	}
}

func TestUpdateJobConcurrencyLiveScaleUp(t *testing.T) {
	started := make(chan string, 10)
	release := make(chan struct{})

	runner := newControllableTrialRunner(func(ctx context.Context, trial *domain.Trial, _ int, _ func(domain.TraceEvent)) (*opsTrialResult, error) {
		started <- trial.ID
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &opsTrialResult{
			Reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: time.Now().UTC()},
			Turns:      1,
			DurationMS: 10,
		}, nil
	})

	srv, sched, st, _, cleanup := newOpsTestServer(t, "", runner)
	defer cleanup()
	h := srv.Handler()

	// Create a job with 4 trials and initial concurrency=1
	jobID, _ := createOpsJob(t, h, []string{"t1", "t2", "t3", "t4"}, 1)

	// Exactly 1 trial starts initially
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first trial to start")
	}
	select {
	case id := <-started:
		t.Fatalf("expected only 1 trial running at concurrency=1, but %s also started", id)
	case <-time.After(120 * time.Millisecond):
	}

	// Negative concurrency returns 400
	rec400 := doReq(h, http.MethodPatch, "/api/v1/jobs/"+jobID+"/concurrency", strings.NewReader(`{"concurrency":-1}`), "application/json")
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative concurrency, got %d body=%s", rec400.Code, rec400.Body.String())
	}

	// Unknown job returns 404
	rec404 := doReq(h, http.MethodPatch, "/api/v1/jobs/job_missing/concurrency", strings.NewReader(`{"concurrency":4}`), "application/json")
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown job, got %d body=%s", rec404.Code, rec404.Body.String())
	}

	// Live scale-up: 1 -> 3 must immediately dispatch 2 more waiting trials while trial 1 is still blocked!
	recUp := doReq(h, http.MethodPatch, "/api/v1/jobs/"+jobID+"/concurrency", strings.NewReader(`{"concurrency":3}`), "application/json")
	if recUp.Code != http.StatusOK {
		t.Fatalf("PATCH concurrency=3 failed: %d %s", recUp.Code, recUp.Body.String())
	}
	var updatedJob domain.Job
	if err := json.Unmarshal(recUp.Body.Bytes(), &updatedJob); err != nil {
		t.Fatalf("decode updated job: %v", err)
	}
	if updatedJob.Manifest == nil || updatedJob.Manifest.Concurrency != 3 {
		t.Fatalf("expected updated manifest.concurrency=3, got %+v", updatedJob.Manifest)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for scaled-up trial %d to dispatch", i+2)
		}
	}
	// Trial 4 must still wait at concurrency=3
	select {
	case id := <-started:
		t.Fatalf("expected at most 3 trials running at concurrency=3, but 4th (%s) started", id)
	case <-time.After(120 * time.Millisecond):
	}

	// Live scale to 0 (unlimited) must immediately dispatch trial 4!
	recUnlim := doReq(h, http.MethodPatch, "/api/v1/jobs/"+jobID+"/concurrency", strings.NewReader(`{"concurrency":0}`), "application/json")
	if recUnlim.Code != http.StatusOK {
		t.Fatalf("PATCH concurrency=0 failed: %d %s", recUnlim.Code, recUnlim.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for 4th trial after scaling to unlimited (0)")
	}

	close(release)
	waitReconcilerIdle(t, sched)

	persisted, err := st.GetJob(context.Background(), jobID)
	if err != nil || persisted == nil || persisted.Manifest == nil || persisted.Manifest.Concurrency != 0 {
		t.Fatalf("expected persisted manifest.concurrency=0, got %+v err=%v", persisted, err)
	}
	if persisted.Status != domain.StatusCompleted || persisted.PassedTrials != 4 {
		t.Fatalf("expected 4/4 passed, got status=%s passed=%d", persisted.Status, persisted.PassedTrials)
	}
}

func TestResumeFailedTrialAndBatchResumeVsFullRetry(t *testing.T) {
	type observedRun struct {
		attemptID string
		attemptNo int
		sliceNo   int
		resume    bool
	}
	var mu sync.Mutex
	history := map[string][]observedRun{}

	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
			mu.Lock()
			history[spec.TrialID] = append(history[spec.TrialID], observedRun{
				attemptID: spec.AttemptID,
				attemptNo: spec.AttemptNo,
				sliceNo:   spec.SliceNo,
				resume:    spec.Resume,
			})
			runIdx := len(history[spec.TrialID])
			mu.Unlock()

			now := time.Now().UTC()
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateRunning
				st.StartedAt = &now
				st.Slices = append(st.Slices, domain.AttemptSlice{
					SliceID:   store.NewSliceID(spec.AttemptID, spec.SliceNo),
					AttemptID: spec.AttemptID,
					SliceNo:   spec.SliceNo,
					StartedAt: now,
				})
			})
			_, _ = events.Append(domain.TraceEvent{
				Stream: domain.StreamLLM, InputTokens: 100, OutputTokens: 20, CostUSD: 0.01, Currency: "USD", CostNative: 0.01,
			})

			fin := time.Now().UTC()
			// First run of every trial fails; resumed slice (or fresh retry) succeeds!
			if runIdx == 1 {
				updateStatus(func(st *shim.AttemptStatus) {
					st.State = domain.AttemptStateFailed
					st.TerminationReason = domain.TerminationShimCrash
					st.Error = "simulated crash"
					st.FinishedAt = &fin
					for i := range st.Slices {
						if st.Slices[i].EndedAt == nil {
							st.Slices[i].EndedAt = &fin
						}
					}
				})
				return nil
			}
			updateStatus(func(st *shim.AttemptStatus) {
				st.State = domain.AttemptStateCompleted
				st.TerminationReason = domain.TerminationNormal
				st.Reward = &domain.Reward{Passed: true, Score: 1.0, Status: "pass", GradedAt: fin}
				st.FinishedAt = &fin
				for i := range st.Slices {
					if st.Slices[i].EndedAt == nil {
						st.Slices[i].EndedAt = &fin
					}
				}
			})
			return nil
		},
	})

	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	bus := NewEventBus()
	rec := reconciler.New(reconciler.Config{
		Store:              st,
		Artifacts:          art,
		Bus:                bus,
		DataDir:            dir,
		ActivePollInterval: 20 * time.Millisecond,
		IdlePollInterval:   50 * time.Millisecond,
	})
	rec.RegisterExecutor("dry_run", exec)
	rec.Start(context.Background())
	t.Cleanup(func() { rec.Stop() })

	srv := NewServer(ServerConfig{
		Store:      st,
		Artifacts:  art,
		Bus:        bus,
		Reconciler: rec,
	})
	t.Cleanup(func() { srv.Close() })
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"task-a", "task-b"}, 2)
	waitReconcilerIdle(t, rec)

	trA := trials[0]
	trB := trials[1]

	// 1. Single-trial Resume on failed trA -> MUST reuse Attempt #1 with SliceNo=2 and Resume=true!
	resSingle := doReq(h, http.MethodPost, "/api/v1/trials/"+trA.ID+"/resume", nil, "")
	if resSingle.Code != http.StatusOK {
		t.Fatalf("POST /trials/%s/resume failed: %d %s", trA.ID, resSingle.Code, resSingle.Body.String())
	}
	waitReconcilerIdle(t, rec)

	mu.Lock()
	runsA := append([]observedRun(nil), history[trA.ID]...)
	mu.Unlock()
	if len(runsA) != 2 {
		t.Fatalf("expected 2 runs for trA, got %+v", runsA)
	}
	if runsA[1].attemptID != runsA[0].attemptID || runsA[1].attemptNo != 1 || runsA[1].sliceNo != 2 || !runsA[1].resume {
		t.Fatalf("expected resumed run on same attempt #1 slice 2 resume=true, got run0=%+v run1=%+v", runsA[0], runsA[1])
	}

	// Completed trA MUST reject /resume with 409 Conflict (must use /retry for completed trials).
	resCompleted := doReq(h, http.MethodPost, "/api/v1/trials/"+trA.ID+"/resume", nil, "")
	if resCompleted.Code != http.StatusConflict {
		t.Fatalf("expected 409 on /resume of completed trial, got %d %s", resCompleted.Code, resCompleted.Body.String())
	}

	// 2. Batch Resume Failed on job -> MUST resume remaining failed trB (same Attempt #1, SliceNo=2, Resume=true)!
	resBatch := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/resume-failed", strings.NewReader(`{}`), "application/json")
	if resBatch.Code != http.StatusOK {
		t.Fatalf("POST /jobs/%s/resume-failed failed: %d %s", jobID, resBatch.Code, resBatch.Body.String())
	}
	var batchBody struct {
		ResumedTrialIDs []string `json:"resumed_trial_ids"`
	}
	if err := json.Unmarshal(resBatch.Body.Bytes(), &batchBody); err != nil {
		t.Fatalf("decode batch resume: %v", err)
	}
	if len(batchBody.ResumedTrialIDs) != 1 || batchBody.ResumedTrialIDs[0] != trB.ID {
		t.Fatalf("expected resumed_trial_ids=[%s], got %+v", trB.ID, batchBody.ResumedTrialIDs)
	}
	waitReconcilerIdle(t, rec)

	mu.Lock()
	runsB := append([]observedRun(nil), history[trB.ID]...)
	mu.Unlock()
	if len(runsB) != 2 || runsB[1].attemptID != runsB[0].attemptID || runsB[1].sliceNo != 2 || !runsB[1].resume {
		t.Fatalf("expected batch-resumed trB on same attempt #1 slice 2 resume=true, got %+v", runsB)
	}

	// 3. Full Retry on trA -> MUST still create brand-new Attempt #2 with SliceNo=1 and Resume=false!
	resRetry := doReq(h, http.MethodPost, "/api/v1/trials/"+trA.ID+"/retry", nil, "")
	if resRetry.Code != http.StatusOK {
		t.Fatalf("POST /trials/%s/retry failed: %d %s", trA.ID, resRetry.Code, resRetry.Body.String())
	}
	waitReconcilerIdle(t, rec)

	mu.Lock()
	runsAAfterRetry := append([]observedRun(nil), history[trA.ID]...)
	mu.Unlock()
	if len(runsAAfterRetry) != 3 {
		t.Fatalf("expected 3 runs for trA after full retry, got %+v", runsAAfterRetry)
	}
	r3 := runsAAfterRetry[2]
	if r3.attemptID == runsAAfterRetry[0].attemptID || r3.attemptNo != 2 || r3.sliceNo != 1 || r3.resume {
		t.Fatalf("expected fresh full retry Attempt #2 slice 1 resume=false, got %+v", r3)
	}
}
