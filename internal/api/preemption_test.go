package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/store"
)

// controllableRunner lets unit tests precisely coordinate cold-swap slices,
// hot-freeze fallbacks, and user pause/resume transitions without flakiness.
type controllableRunner struct {
	mu           sync.Mutex
	order        []string
	resumeCounts map[string]int
	hotFreezeIDs map[string]int // trialID -> simulated frozen memory MB (uses Path B hot-freeze)
	slowIDs      map[string]bool
	startedCh    chan string
	frozenCh     chan string
	unfrozenCh   chan string
	releaseSlow  chan struct{}
}

func newControllableRunner() *controllableRunner {
	return &controllableRunner{
		resumeCounts: map[string]int{},
		hotFreezeIDs: map[string]int{},
		slowIDs:      map[string]bool{},
		startedCh:    make(chan string, 32),
		frozenCh:     make(chan string, 32),
		unfrozenCh:   make(chan string, 32),
		releaseSlow:  make(chan struct{}),
	}
}

func (r *controllableRunner) RunTrial(ctx context.Context, _ *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl, emit func(domain.TraceEvent)) (*execution.TrialRunResult, error) {
	rc := 0
	if ctrl != nil {
		rc = ctrl.ResumeCount()
	}

	r.mu.Lock()
	r.order = append(r.order, trial.ID)
	r.resumeCounts[trial.ID] = rc
	memMB, isHotFreeze := r.hotFreezeIDs[trial.ID]
	isSlow := r.slowIDs[trial.ID]
	r.mu.Unlock()

	select {
	case r.startedCh <- trial.ID:
	default:
	}

	// Emit one turn per slice to prove telemetry accumulates without double-counting.
	if emit != nil {
		emit(domain.TraceEvent{
			Stream:       domain.StreamLLM,
			Turn:         rc + 1,
			InputTokens:  100,
			OutputTokens: 20,
			CostNative:   0.01,
			Currency:     "USD",
			CostUSD:      0.01,
			DurationMS:   50,
		})
	}

	if isHotFreeze && ctrl != nil {
		for {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ctrl.PauseCh():
				if err := ctrl.TryReserveHotFreeze(memMB); err != nil {
					return nil, err
				}
				ctrl.MarkHotFrozen()
				select {
				case r.frozenCh <- trial.ID:
				default:
				}
				select {
				case <-ctx.Done():
					ctrl.ReleaseHotFreeze()
					return nil, ctx.Err()
				case <-ctrl.UnpauseCh():
					ctrl.CompleteHotUnfreeze()
					select {
					case r.unfrozenCh <- trial.ID:
					default:
					}
					return &execution.TrialRunResult{
						Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
						Turns:        1,
						InputTokens:  100,
						OutputTokens: 20,
						CostNative:   0.01,
						Currency:     "USD",
						CostUSD:      0.01,
						DurationMS:   80,
					}, nil
				}
			case <-r.releaseSlow:
				return &execution.TrialRunResult{
					Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
					Turns:        1,
					InputTokens:  100,
					OutputTokens: 20,
					CostNative:   0.01,
					Currency:     "USD",
					CostUSD:      0.01,
					DurationMS:   80,
				}, nil
			}
		}
	}

	if isSlow && rc == 0 {
		// On slice 0, wait until preempted (cold-swap) or released.
		if ctrl != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ctrl.PauseCh():
				return &execution.TrialRunResult{
					Turns:        1,
					InputTokens:  100,
					OutputTokens: 20,
					CostNative:   0.01,
					Currency:     "USD",
					CostUSD:      0.01,
					DurationMS:   100,
				}, execution.ErrTrialPreempted
			case <-r.releaseSlow:
			}
		} else {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-r.releaseSlow:
			}
		}
	} else if !isSlow && ctrl != nil {
		// Fast trials still check if pause was already requested.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ctrl.PauseCh():
			return &execution.TrialRunResult{
				Turns:        1,
				InputTokens:  100,
				OutputTokens: 20,
				CostNative:   0.01,
				Currency:     "USD",
				CostUSD:      0.01,
				DurationMS:   50,
			}, execution.ErrTrialPreempted
		case <-time.After(15 * time.Millisecond):
		}
	}

	return &execution.TrialRunResult{
		Reward:       &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
		Turns:        rc + 1,
		InputTokens:  100 * (rc + 1),
		OutputTokens: 20 * (rc + 1),
		CostNative:   0.01 * float64(rc+1),
		Currency:     "USD",
		CostUSD:      0.01 * float64(rc+1),
		DurationMS:   50 * int64(rc+1),
	}, nil
}

func setupPreemptionTestServer(t *testing.T, runner execution.TrialRunner) (*Server, *store.Store, *Scheduler) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("new artifact store: %v", err)
	}
	bus := NewEventBus()
	sched := NewScheduler(st, art, bus, runner)
	srv := NewServer(ServerConfig{
		Store:        st,
		Artifacts:    art,
		Bus:          bus,
		Scheduler:    sched,
		WorkspaceDir: dir,
	})
	t.Cleanup(func() {
		sched.Wait()
		srv.Close()
	})
	return srv, st, sched
}

func createJobWithTrials(t *testing.T, st *store.Store, jobID string, concurrency int, pre domain.PreemptionPolicy, trialIDs []string) (*domain.Job, []domain.Trial) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	job := &domain.Job{
		ID:          jobID,
		Name:        "preemption-test",
		Status:      domain.StatusPending,
		Mode:        "dry_run",
		TotalTrials: len(trialIDs),
		CreatedAt:   now,
		Manifest: &domain.ManifestLock{
			Concurrency: concurrency,
			Preemption:  pre,
		},
	}
	trials := make([]domain.Trial, 0, len(trialIDs))
	for _, tid := range trialIDs {
		tr := domain.Trial{
			ID:       tid,
			JobID:    jobID,
			GroupKey: "g1",
			Status:   domain.StatusPending,
			Axes:     map[string]string{"benchmark": tid, "harness": "codex-cli", "model": "m1"},
		}
		trials = append(trials, tr)
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("create job: %v", err)
	}
	return job, trials
}

func TestTimeSliceRoundRobinColdSwapFairness(t *testing.T) {
	runner := newControllableRunner()
	runner.slowIDs["tr_slow"] = true

	_, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_rr", 1, domain.PreemptionPolicy{
		TimeSliceSec: 1,
	}, []string{"tr_slow", "tr_fast_1", "tr_fast_2"})

	sched.Enqueue(job, trials)
	doneCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !sched.WaitJob(doneCtx, job.ID) {
		t.Fatalf("timed out waiting for round-robin job")
	}

	runner.mu.Lock()
	order := append([]string(nil), runner.order...)
	slowResumes := runner.resumeCounts["tr_slow"]
	runner.mu.Unlock()

	// Expect round-robin order: tr_slow (slice 0) -> tr_fast_1 -> tr_fast_2 -> tr_slow (slice 1)!
	expected := []string{"tr_slow", "tr_fast_1", "tr_fast_2", "tr_slow"}
	if strings.Join(order, ",") != strings.Join(expected, ",") {
		t.Fatalf("expected round-robin execution order %v, got %v", expected, order)
	}
	if slowResumes != 1 {
		t.Fatalf("expected tr_slow ResumeCount=1, got %d", slowResumes)
	}

	trSlow, err := st.GetTrial(context.Background(), "tr_slow")
	if err != nil || trSlow == nil {
		t.Fatalf("get tr_slow: %v", err)
	}
	if trSlow.Status != domain.StatusCompleted {
		t.Fatalf("expected tr_slow completed, got %s", trSlow.Status)
	}
	if trSlow.Runtime == nil || trSlow.Runtime.SwapMode != execution.SwapModeColdSwap {
		t.Fatalf("expected runtime swap_mode=%q, got runtime=%+v", execution.SwapModeColdSwap, trSlow.Runtime)
	}
	if trialPauseCount(trSlow) != 1 || trialColdSwapCount(trSlow) != 1 {
		t.Fatalf("expected pause_count=1 cold_swap_count=1, got runtime=%+v", trSlow.Runtime)
	}
	if _, polluted := trSlow.Extra["swap_mode"]; polluted {
		t.Fatalf("expected Extra unpolluted by runtime keys, got extra=%v", trSlow.Extra)
	}
	gotJob, _ := st.GetJob(context.Background(), job.ID)
	if gotJob.Status != domain.StatusCompleted || gotJob.PassedTrials != 3 {
		t.Fatalf("expected job completed with 3 passed, got status=%s passed=%d", gotJob.Status, gotJob.PassedTrials)
	}
}

func TestOneClickPauseAndResumeJobHTTP(t *testing.T) {
	runner := newControllableRunner()
	runner.slowIDs["tr_1"] = true
	runner.slowIDs["tr_2"] = true

	srv, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_pause", 2, domain.PreemptionPolicy{}, []string{"tr_1", "tr_2", "tr_3", "tr_4"})
	sched.Enqueue(job, trials)

	// Wait until both concurrency slots are actively running tr_1 and tr_2.
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case id := <-runner.startedCh:
			seen[id] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for initial trials to start, seen=%v", seen)
		}
	}

	// POST /api/v1/jobs/job_pause/pause
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_pause/pause", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause job status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pausedJob domain.Job
	_ = json.Unmarshal(rec.Body.Bytes(), &pausedJob)
	if pausedJob.Status != domain.StatusPaused {
		t.Fatalf("expected paused job status, got %s", pausedJob.Status)
	}

	// Wait briefly and verify tr_1 & tr_2 transitioned to paused and tr_3/tr_4 stayed pending!
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		t1, _ := st.GetTrial(context.Background(), "tr_1")
		t2, _ := st.GetTrial(context.Background(), "tr_2")
		if t1.Status == domain.StatusPaused && t2.Status == domain.StatusPaused {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t1, _ := st.GetTrial(context.Background(), "tr_1")
	t3, _ := st.GetTrial(context.Background(), "tr_3")
	if t1.Status != domain.StatusPaused {
		t.Fatalf("expected tr_1 paused, got %s", t1.Status)
	}
	if t3.Status != domain.StatusPending {
		t.Fatalf("expected tr_3 still pending while job is paused, got %s", t3.Status)
	}

	// POST /api/v1/jobs/job_pause/resume
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_pause/resume", nil)
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("resume job status=%d body=%s", rec2.Code, rec2.Body.String())
	}

	doneCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !sched.WaitJob(doneCtx, job.ID) {
		t.Fatalf("timed out waiting for resumed job to finish")
	}

	gotJob, _ := st.GetJob(context.Background(), job.ID)
	if gotJob.Status != domain.StatusCompleted || gotJob.PassedTrials != 4 {
		t.Fatalf("expected completed job with 4 passed, got status=%s passed=%d", gotJob.Status, gotJob.PassedTrials)
	}
}

func TestSingleTrialPauseResumeAndCancelPausedJob(t *testing.T) {
	runner := newControllableRunner()
	runner.slowIDs["tr_a"] = true

	srv, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_single_pause", 1, domain.PreemptionPolicy{}, []string{"tr_a", "tr_b"})
	sched.Enqueue(job, trials)

	select {
	case id := <-runner.startedCh:
		if id != "tr_a" {
			t.Fatalf("expected tr_a to start first, got %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for tr_a")
	}

	// Pause ONLY tr_a -> tr_b should immediately run and finish!
	req := httptest.NewRequest(http.MethodPost, "/api/v1/trials/tr_a/pause", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause trial status=%d body=%s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tb, _ := st.GetTrial(context.Background(), "tr_b")
		ta, _ := st.GetTrial(context.Background(), "tr_a")
		if tb.Status == domain.StatusCompleted && ta.Status == domain.StatusPaused {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	tb, _ := st.GetTrial(context.Background(), "tr_b")
	if tb.Status != domain.StatusCompleted {
		t.Fatalf("expected sibling tr_b to complete while tr_a is paused, got %s", tb.Status)
	}

	// Cancel job while tr_a is still paused -> must exit cleanly without deadlock!
	reqC := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_single_pause/cancel", nil)
	recC := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recC, reqC)
	if recC.Code != http.StatusOK {
		t.Fatalf("cancel paused job status=%d body=%s", recC.Code, recC.Body.String())
	}

	doneCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !sched.WaitJob(doneCtx, job.ID) {
		t.Fatalf("paused job did not exit cleanly after CancelJob")
	}
	ta, _ := st.GetTrial(context.Background(), "tr_a")
	if ta.Status != domain.StatusCancelled {
		t.Fatalf("expected paused tr_a cancelled after job cancel, got %s", ta.Status)
	}
}

func TestHotFreezeFallbackWithinAndOverMemoryLimit(t *testing.T) {
	t.Run("within_memory_cap_unpauses_after_sibling", func(t *testing.T) {
		runner := newControllableRunner()
		runner.hotFreezeIDs["tr_hot"] = 250

		_, st, sched := setupPreemptionTestServer(t, runner)
		job, trials := createJobWithTrials(t, st, "job_hot_ok", 1, domain.PreemptionPolicy{
			TimeSliceSec:      1,
			MaxPausedMemoryMB: 512,
		}, []string{"tr_hot", "tr_fast"})
		sched.Enqueue(job, trials)

		select {
		case id := <-runner.frozenCh:
			if id != "tr_hot" {
				t.Fatalf("expected tr_hot frozen, got %s", id)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("timed out waiting for tr_hot to hot-freeze")
		}

		doneCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if !sched.WaitJob(doneCtx, job.ID) {
			t.Fatalf("timed out waiting for hot-freeze job")
		}

		trHot, _ := st.GetTrial(context.Background(), "tr_hot")
		trFast, _ := st.GetTrial(context.Background(), "tr_fast")
		if trHot.Status != domain.StatusCompleted || trFast.Status != domain.StatusCompleted {
			t.Fatalf("expected both completed, got hot=%s fast=%s", trHot.Status, trFast.Status)
		}
		if trHot.Runtime == nil || trHot.Runtime.SwapMode != execution.SwapModeHotFreeze {
			t.Fatalf("expected runtime swap_mode=%q, got runtime=%+v", execution.SwapModeHotFreeze, trHot.Runtime)
		}
	})

	t.Run("over_memory_cap_aborts_trial_as_failed", func(t *testing.T) {
		runner := newControllableRunner()
		runner.hotFreezeIDs["tr_hot_1"] = 200
		runner.hotFreezeIDs["tr_hot_2"] = 200

		srv, st, sched := setupPreemptionTestServer(t, runner)
		job, trials := createJobWithTrials(t, st, "job_hot_oom", 2, domain.PreemptionPolicy{
			MaxPausedMemoryMB: 300, // Only room to freeze ONE 200MB trial; second 200MB must fail!
		}, []string{"tr_hot_1", "tr_hot_2"})
		sched.Enqueue(job, trials)

		// Wait until both are running
		var started atomic.Int32
		for started.Load() < 2 {
			select {
			case <-runner.startedCh:
				started.Add(1)
			case <-time.After(3 * time.Second):
				t.Fatalf("timed out waiting for both hot trials to start")
			}
		}

		// Pause job -> one freezes (200 <= 300), the second exceeds 300 MB and fails!
		req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_hot_oom/pause", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("pause job status=%d", rec.Code)
		}

		deadline := time.Now().Add(3 * time.Second)
		var failedTrial *domain.Trial
		var pausedTrial *domain.Trial
		for time.Now().Before(deadline) {
			t1, _ := st.GetTrial(context.Background(), "tr_hot_1")
			t2, _ := st.GetTrial(context.Background(), "tr_hot_2")
			if (t1.Status == domain.StatusFailed && t2.Status == domain.StatusPaused) ||
				(t2.Status == domain.StatusFailed && t1.Status == domain.StatusPaused) {
				if t1.Status == domain.StatusFailed {
					failedTrial, pausedTrial = t1, t2
				} else {
					failedTrial, pausedTrial = t2, t1
				}
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if failedTrial == nil || pausedTrial == nil {
			t1, _ := st.GetTrial(context.Background(), "tr_hot_1")
			t2, _ := st.GetTrial(context.Background(), "tr_hot_2")
			t.Fatalf("expected 1 failed + 1 paused, got t1=%s(%s) t2=%s(%s)", t1.Status, t1.Error, t2.Status, t2.Error)
		}
		if !strings.Contains(failedTrial.Error, execution.ErrHotFreezeMemoryExceeded.Error()) {
			t.Fatalf("expected ErrHotFreezeMemoryExceeded in failed trial error, got %q", failedTrial.Error)
		}

		// Resume job -> the surviving paused trial unpauses and completes!
		reqR := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_hot_oom/resume", nil)
		recR := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recR, reqR)
		if recR.Code != http.StatusOK {
			t.Fatalf("resume job status=%d", recR.Code)
		}

		doneCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !sched.WaitJob(doneCtx, job.ID) {
			t.Fatalf("timed out waiting for resumed job")
		}
		surv, _ := st.GetTrial(context.Background(), pausedTrial.ID)
		if surv.Status != domain.StatusCompleted {
			t.Fatalf("expected surviving trial %s completed, got %s", surv.ID, surv.Status)
		}
	})
}

func TestResetTrialForRetryClearsPreemptionMetadata(t *testing.T) {
	_, st, _ := setupPreemptionTestServer(t, newControllableRunner())
	ctx := context.Background()
	_, trials := createJobWithTrials(t, st, "job_retry_meta", 1, domain.PreemptionPolicy{}, []string{"tr_rm1"})
	tr := trials[0]
	tr.Status = domain.StatusFailed
	tr.Extra = map[string]any{
		"pause_count":             2,
		"cold_swap_count":         2,
		"swap_mode":               execution.SwapModeColdSwap,
		"paused_reason":           execution.PauseReasonTimeSlice,
		"frozen_memory_mb":        256,
		"mode_b_checkpoint_image": "prismbench/trial-ckpt-tr_rm1:slice-2",
		"harness_env":             map[string]any{"FOO": "bar"},
	}
	if err := st.UpdateTrial(ctx, &tr); err != nil {
		t.Fatalf("UpdateTrial: %v", err)
	}
	reset, err := st.ResetTrialForRetry(ctx, tr.ID)
	if err != nil || reset == nil {
		t.Fatalf("ResetTrialForRetry: %v", err)
	}
	if trialPauseCount(reset) != 0 || trialColdSwapCount(reset) != 0 {
		t.Fatalf("expected pause/cold_swap counts cleared, got extra=%v", reset.Extra)
	}
	if _, exists := reset.Extra["swap_mode"]; exists {
		t.Fatalf("expected swap_mode cleared, got extra=%v", reset.Extra)
	}
	if _, ok := reset.Extra["harness_env"]; !ok {
		t.Fatalf("expected static harness_env preserved, got extra=%v", reset.Extra)
	}
}

func TestResumeTrialRejectedWhileWholeJobPaused(t *testing.T) {
	runner := newControllableRunner()
	runner.slowIDs["tr_1"] = true
	srv, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_rej_rt", 1, domain.PreemptionPolicy{}, []string{"tr_1"})
	sched.Enqueue(job, trials)
	<-runner.startedCh

	// Pause whole job
	recP := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recP, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_rej_rt/pause", nil))
	if recP.Code != http.StatusOK {
		t.Fatalf("pause job failed: %d", recP.Code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tr1, _ := st.GetTrial(context.Background(), "tr_1")
		if tr1.Status == domain.StatusPaused {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Single-trial resume MUST return 409 Conflict while whole job is paused!
	recR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recR, httptest.NewRequest(http.MethodPost, "/api/v1/trials/tr_1/resume", nil))
	if recR.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for ResumeTrial while job paused, got %d (%s)", recR.Code, recR.Body.String())
	}

	// Resume whole job -> finishes cleanly!
	recRJ := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recRJ, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/job_rej_rt/resume", nil))
	if recRJ.Code != http.StatusOK {
		t.Fatalf("resume job failed: %d", recRJ.Code)
	}
	doneCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !sched.WaitJob(doneCtx, job.ID) {
		t.Fatalf("job did not complete after ResumeJob")
	}
}

type flakyRetryRunner struct {
	mu           sync.Mutex
	attempts     map[string]int
	failBefore   map[string]int // fail when attempt <= failBefore[id]
	delay        map[string]time.Duration
	eventOrder   []string
}

func (r *flakyRetryRunner) RunTrial(ctx context.Context, _ *domain.Job, trial *domain.Trial, _ *execution.TrialControl, _ func(domain.TraceEvent)) (*execution.TrialRunResult, error) {
	r.mu.Lock()
	r.attempts[trial.ID]++
	att := r.attempts[trial.ID]
	d := r.delay[trial.ID]
	fb := r.failBefore[trial.ID]
	r.eventOrder = append(r.eventOrder, fmt.Sprintf("start:%s#%d", trial.ID, att))
	r.mu.Unlock()

	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	r.mu.Lock()
	r.eventOrder = append(r.eventOrder, fmt.Sprintf("end:%s#%d", trial.ID, att))
	r.mu.Unlock()

	if att <= fb {
		return nil, fmt.Errorf("simulated transient infra error on attempt %d", att)
	}
	return &execution.TrialRunResult{
		Reward: &domain.Reward{Passed: true, Score: 1, Status: "pass"},
		Turns:  1,
	}, nil
}

func TestAutoRetryErrorsRunsAfterAllOtherTrialsFinish(t *testing.T) {
	runner := &flakyRetryRunner{
		attempts:   map[string]int{},
		failBefore: map[string]int{"tr_1": 1},
		delay:      map[string]time.Duration{"tr_2": 120 * time.Millisecond, "tr_3": 160 * time.Millisecond},
	}
	_, st, sched := setupPreemptionTestServer(t, runner)
	job, trials := createJobWithTrials(t, st, "job_auto_retry", 2, domain.PreemptionPolicy{
		AutoRetryErrors: true,
		MaxErrorRetries: 1,
	}, []string{"tr_1", "tr_2", "tr_3"})

	sched.Enqueue(job, trials)
	doneCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !sched.WaitJob(doneCtx, job.ID) {
		t.Fatalf("job_auto_retry did not finish")
	}

	runner.mu.Lock()
	order := append([]string(nil), runner.eventOrder...)
	att1 := runner.attempts["tr_1"]
	att2 := runner.attempts["tr_2"]
	att3 := runner.attempts["tr_3"]
	runner.mu.Unlock()

	if att1 != 2 || att2 != 1 || att3 != 1 {
		t.Fatalf("expected attempts tr_1=2 tr_2=1 tr_3=1, got %d/%d/%d (order=%v)", att1, att2, att3, order)
	}
	// Verify tr_1#2 started ONLY AFTER BOTH tr_2#1 and tr_3#1 ended!
	idxStartRetry, idxEnd2, idxEnd3 := -1, -1, -1
	for i, ev := range order {
		switch ev {
		case "start:tr_1#2":
			idxStartRetry = i
		case "end:tr_2#1":
			idxEnd2 = i
		case "end:tr_3#1":
			idxEnd3 = i
		}
	}
	if idxStartRetry < 0 || idxEnd2 < 0 || idxEnd3 < 0 || idxStartRetry < idxEnd2 || idxStartRetry < idxEnd3 {
		t.Fatalf("expected tr_1#2 to start after tr_2#1 and tr_3#1 finished; order=%v", order)
	}

	gotJob, _ := st.GetJob(context.Background(), job.ID)
	if gotJob.Status != domain.StatusCompleted || gotJob.PassedTrials != 3 || gotJob.FailedTrials != 0 {
		t.Fatalf("expected completed with 3 passed / 0 failed, got status=%s passed=%d failed=%d", gotJob.Status, gotJob.PassedTrials, gotJob.FailedTrials)
	}
	gotTr1, _ := st.GetTrial(context.Background(), "tr_1")
	if gotTr1.Runtime == nil || gotTr1.Runtime.AutoRetryCount != 1 {
		t.Fatalf("expected tr_1 runtime auto_retry_count=1, got runtime=%+v", gotTr1.Runtime)
	}
}

func TestAutoRetryErrorsPolicyLimits(t *testing.T) {
	cases := []struct {
		name               string
		jobID              string
		trialID            string
		failBefore         int
		policy             domain.PreemptionPolicy
		wantAttempts       int
		wantAutoRetryCount int
	}{
		{
			name:       "respects_max_retries_cap",
			jobID:      "job_auto_retry_cap",
			trialID:    "tr_perm",
			failBefore: 99,
			policy: domain.PreemptionPolicy{
				AutoRetryErrors: true,
				MaxErrorRetries: 2,
			},
			wantAttempts:       3, // 1 initial + 2 retries
			wantAutoRetryCount: 2,
		},
		{
			name:       "disabled_does_not_retry",
			jobID:      "job_no_auto_retry",
			trialID:    "tr_once",
			failBefore: 1,
			policy: domain.PreemptionPolicy{
				AutoRetryErrors: false,
			},
			wantAttempts:       1,
			wantAutoRetryCount: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &flakyRetryRunner{
				attempts:   map[string]int{},
				failBefore: map[string]int{tc.trialID: tc.failBefore},
			}
			_, st, sched := setupPreemptionTestServer(t, runner)
			job, trials := createJobWithTrials(t, st, tc.jobID, 1, tc.policy, []string{tc.trialID})

			sched.Enqueue(job, trials)
			doneCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if !sched.WaitJob(doneCtx, job.ID) {
				t.Fatalf("%s did not finish", tc.jobID)
			}
			runner.mu.Lock()
			att := runner.attempts[tc.trialID]
			runner.mu.Unlock()
			if att != tc.wantAttempts {
				t.Fatalf("expected %d attempts, got %d", tc.wantAttempts, att)
			}
			gotTr, _ := st.GetTrial(context.Background(), tc.trialID)
			gotCount := 0
			if gotTr.Runtime != nil {
				gotCount = gotTr.Runtime.AutoRetryCount
			}
			if gotTr.Status != domain.StatusFailed || gotCount != tc.wantAutoRetryCount {
				t.Fatalf("expected failed with auto_retry_count=%d, got status=%s runtime=%+v", tc.wantAutoRetryCount, gotTr.Status, gotTr.Runtime)
			}
		})
	}
}

func TestAllIndividuallyPausedTrialsBlockWithoutBusySpin(t *testing.T) {
	t.Run("resume_completes_cleanly", func(t *testing.T) {
		runner := newControllableRunner()
		runner.slowIDs["tr_p1"] = true
		runner.slowIDs["tr_p2"] = true

		srv, st, sched := setupPreemptionTestServer(t, runner)
		job, trials := createJobWithTrials(t, st, "job_all_paused_resume", 1, domain.PreemptionPolicy{}, []string{"tr_p1", "tr_p2"})
		sched.Enqueue(job, trials)

		select {
		case <-runner.startedCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for tr_p1 to start")
		}

		// Individually pause EVERY trial in the job (without calling PauseJob).
		for _, tid := range []string{"tr_p2", "tr_p1"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/trials/"+tid+"/pause", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("pause %s failed: %d %s", tid, rec.Code, rec.Body.String())
			}
		}

		// Wait until both trials are paused AND job surfaces paused status.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			t1, _ := st.GetTrial(context.Background(), "tr_p1")
			t2, _ := st.GetTrial(context.Background(), "tr_p2")
			jb, _ := st.GetJob(context.Background(), job.ID)
			if t1.Status == domain.StatusPaused && t2.Status == domain.StatusPaused && jb.Status == domain.StatusPaused {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		jb, _ := st.GetJob(context.Background(), job.ID)
		if jb.Status != domain.StatusPaused {
			t.Fatalf("expected job status=paused when all remaining trials paused, got %s", jb.Status)
		}

		// P0 regression check: coordinator must park on cond.Wait() with zero busy-spin over 150ms!
		sched.mu.Lock()
		jState := sched.jobStates[job.ID]
		sched.mu.Unlock()
		if jState == nil {
			t.Fatalf("expected active jState for paused job")
		}
		time.Sleep(20 * time.Millisecond) // allow coordinator to settle into cond.Wait()
		beforeTicks := jState.dispatchLoopTicks.Load()
		time.Sleep(150 * time.Millisecond)
		afterTicks := jState.dispatchLoopTicks.Load()
		if delta := afterTicks - beforeTicks; delta > 2 {
			t.Fatalf("P0 busy-spin regression: coordinator executed %d loop iterations in 150ms while all trials paused", delta)
		}

		// Resume both trials individually -> job must transition back to running and complete cleanly!
		close(runner.releaseSlow)
		for _, tid := range []string{"tr_p1", "tr_p2"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/trials/"+tid+"/resume", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("resume %s failed: %d %s", tid, rec.Code, rec.Body.String())
			}
		}

		doneCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !sched.WaitJob(doneCtx, job.ID) {
			t.Fatalf("timed out waiting for resumed job to finish")
		}
		finalJob, _ := st.GetJob(context.Background(), job.ID)
		if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 2 {
			t.Fatalf("expected completed job with 2 passed, got status=%s passed=%d", finalJob.Status, finalJob.PassedTrials)
		}
	})

	t.Run("cancel_while_all_paused_exits_cleanly", func(t *testing.T) {
		runner := newControllableRunner()
		runner.slowIDs["tr_c1"] = true

		srv, st, sched := setupPreemptionTestServer(t, runner)
		job, trials := createJobWithTrials(t, st, "job_all_paused_cancel", 1, domain.PreemptionPolicy{}, []string{"tr_c1"})
		sched.Enqueue(job, trials)

		select {
		case <-runner.startedCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for tr_c1 to start")
		}

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/trials/tr_c1/pause", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("pause tr_c1 failed: %d", rec.Code)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			jb, _ := st.GetJob(context.Background(), job.ID)
			if jb.Status == domain.StatusPaused {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		recC := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recC, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+job.ID+"/cancel", nil))
		if recC.Code != http.StatusOK {
			t.Fatalf("cancel job failed: %d %s", recC.Code, recC.Body.String())
		}
		doneCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if !sched.WaitJob(doneCtx, job.ID) {
			t.Fatalf("all-paused job did not exit cleanly on cancel")
		}
	})
}

func TestCrossRestartDurableColdPausedResumeAndCancel(t *testing.T) {
	ctx := context.Background()
	runner := newControllableRunner()
	srv, st, sched := setupPreemptionTestServer(t, runner)
	sched.RegisterRunner("docker", runner)

	now := time.Now().UTC()
	job := &domain.Job{
		ID:          "job_restart_resume",
		Name:        "restart-resume",
		Status:      domain.StatusPaused,
		Mode:        "docker",
		TotalTrials: 3,
		Manifest:    &domain.ManifestLock{Concurrency: 2},
		CreatedAt:   now,
	}
	trials := []domain.Trial{
		{ID: "tr_r_done", JobID: job.ID, Status: domain.StatusCompleted, Reward: &domain.Reward{Passed: true, Score: 1, Status: "pass"}},
		{
			ID: "tr_r_cold", JobID: job.ID, Status: domain.StatusPaused, Turns: 42, DurationMS: 90000,
			Runtime: &domain.TrialRuntimeState{PauseCount: 2, ColdSwapCount: 2, SwapMode: execution.SwapModeColdSwap},
		},
		{ID: "tr_r_pend", JobID: job.ID, Status: domain.StatusPending},
	}
	if err := st.CreateJob(ctx, job, trials); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	// Startup recovery MUST keep this cold-paused job intact.
	rec, err := st.RecoverInterruptedRuns(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedRuns: %v", err)
	}
	if len(rec.RecoveredJobs) != 0 {
		t.Fatalf("expected 0 recovered jobs for cold-paused job, got %+v", rec)
	}

	// Single-trial resume while whole job is durably paused must return 409 Conflict (ErrJobPaused).
	recT := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recT, httptest.NewRequest(http.MethodPost, "/api/v1/trials/tr_r_cold/resume", nil))
	if recT.Code != http.StatusConflict {
		t.Fatalf("expected 409 for ResumeTrial while durably paused, got %d: %s", recT.Code, recT.Body.String())
	}

	// ResumeJob must rehydrate from SQLite, pass ColdSwapCount=2 into TrialControl, and finish cleanly.
	recJ := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recJ, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+job.ID+"/resume", nil))
	if recJ.Code != http.StatusOK {
		t.Fatalf("ResumeJob failed: %d %s", recJ.Code, recJ.Body.String())
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !sched.WaitJob(waitCtx, job.ID) {
		t.Fatalf("rehydrated job did not complete in time")
	}

	runner.mu.Lock()
	coldRC := runner.resumeCounts["tr_r_cold"]
	pendRC := runner.resumeCounts["tr_r_pend"]
	runner.mu.Unlock()
	if coldRC != 2 {
		t.Fatalf("expected tr_r_cold resumed with ResumeCount=2, got %d", coldRC)
	}
	if pendRC != 0 {
		t.Fatalf("expected tr_r_pend started fresh with ResumeCount=0, got %d", pendRC)
	}

	finalJob, _ := st.GetJob(ctx, job.ID)
	if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 3 {
		t.Fatalf("expected completed job with 3 passed trials, got %+v", finalJob)
	}

	// Also verify CancelJob on a persisted paused job (jState == nil) cancels its paused/pending trials.
	cancelJob := &domain.Job{ID: "job_restart_cancel", Name: "restart-cancel", Status: domain.StatusPaused, Mode: "docker", TotalTrials: 1, CreatedAt: now}
	cancelTrials := []domain.Trial{
		{
			ID: "tr_rc_1", JobID: cancelJob.ID, Status: domain.StatusPaused,
			Runtime: &domain.TrialRuntimeState{PauseCount: 1, ColdSwapCount: 1, SwapMode: execution.SwapModeColdSwap},
		},
	}
	if err := st.CreateJob(ctx, cancelJob, cancelTrials); err != nil {
		t.Fatalf("CreateJob cancel: %v", err)
	}
	recC := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recC, httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+cancelJob.ID+"/cancel", nil))
	if recC.Code != http.StatusOK {
		t.Fatalf("CancelJob on persisted paused job failed: %d %s", recC.Code, recC.Body.String())
	}
	gotCancelJob, _ := st.GetJob(ctx, cancelJob.ID)
	gotCancelTrial, _ := st.GetTrial(ctx, "tr_rc_1")
	if gotCancelJob.Status != domain.StatusCancelled || gotCancelTrial.Status != domain.StatusCancelled {
		t.Fatalf("expected job+trial cancelled, got job=%s trial=%s", gotCancelJob.Status, gotCancelTrial.Status)
	}
}
