package api

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/shim"
)

// TestV2Invariant_ConcurrentRetryTrialExecutesExactlyOnce verifies that 10 concurrent
// POST /api/v1/trials/{id}/retry calls against a single terminal trial result in exactly
// 1 HTTP 200 (creating attempt #2) and 9 HTTP 409 Conflicts (ErrTrialActive), while
// keeping attempt #1 immutable.
func TestV2Invariant_ConcurrentRetryTrialExecutesExactlyOnce(t *testing.T) {
	var runCount atomic.Int32
	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		runCount.Add(1)
		spec.Extra = map[string]any{
			"num_events":        1,
			"event_interval_ms": 25,
			"passed":            true,
		}
		if spec.AttemptNo == 1 {
			spec.Extra["fail_error"] = "attempt 1 fail"
		}
		return shim.RunSimulatedAttempt(ctx, spec, ctrl, events, updateStatus)
	})
	defer cleanup()
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"t1"}, 1)
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("initial run did not finish")
	}

	const N = 10
	var wg sync.WaitGroup
	var ok200, conflict409 atomic.Int32
	startBarrier := make(chan struct{})
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startBarrier
			r := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/retry", nil, "")
			switch r.Code {
			case http.StatusOK:
				ok200.Add(1)
			case http.StatusConflict:
				conflict409.Add(1)
			default:
				t.Errorf("unexpected status %d: %s", r.Code, r.Body.String())
			}
		}()
	}
	close(startBarrier)
	wg.Wait()

	if ok200.Load() != 1 || conflict409.Load() != N-1 {
		t.Fatalf("expected exactly 1x200 and %dx409, got 200=%d 409=%d", N-1, ok200.Load(), conflict409.Load())
	}

	waitCtx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if !rec.WaitJobTerminal(waitCtx2, jobID) {
		t.Fatalf("retry run did not finish")
	}
	if runCount.Load() != 2 {
		t.Fatalf("expected exactly 2 total executions (initial + 1 retry), got %d", runCount.Load())
	}
	atts, err := st.ListAttemptsByTrial(context.Background(), trials[0].ID)
	if err != nil || len(atts) != 2 {
		t.Fatalf("expected 2 immutable attempts, got %d (err=%v)", len(atts), err)
	}
	if atts[0].State != domain.AttemptStateFailed || atts[1].State != domain.AttemptStateCompleted {
		t.Fatalf("unexpected attempt states: #1=%s #2=%s", atts[0].State, atts[1].State)
	}
}

// TestV2Invariant_PauseJobNeverClobberedByTrialProgress verifies that because desired_state
// and actual attempt state are completely decoupled in v2, rapid trial progress updates
// can NEVER clobber a concurrent PauseJob intent.
func TestV2Invariant_PauseJobNeverClobberedByTrialProgress(t *testing.T) {
	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		spec.Extra = map[string]any{
			"num_events":        20,
			"event_interval_ms": 15,
			"swap_mode":         shim.SwapModeColdSwap,
			"passed":            true,
		}
		return shim.RunSimulatedAttempt(ctx, spec, ctrl, events, updateStatus)
	})
	defer cleanup()
	h := srv.Handler()

	jobID, _ := createOpsJob(t, h, []string{"t1", "t2", "t3", "t4"}, 2)
	// Pause immediately while trials are booting/emitting progress rapidly.
	pRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/pause", nil, "")
	if pRec.Code != http.StatusOK {
		t.Fatalf("pause job: %d %s", pRec.Code, pRec.Body.String())
	}

	waitUntilAPI(t, 5*time.Second, "job reaches paused status", func() bool {
		j, _ := st.GetJob(context.Background(), jobID)
		return j != nil && j.Status == domain.StatusPaused && j.DesiredState == domain.JobDesiredPaused
	})

	// Resume and verify all 4 trials complete cleanly.
	if rRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/resume", nil, ""); rRec.Code != http.StatusOK {
		t.Fatalf("resume job: %d", rRec.Code)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("job did not complete after resume")
	}
}

// TestV2Invariant_CancelTrialNeverClobbersCompletedTrial verifies that calling CancelTrial
// on an already-completed trial is a safe no-op that never overwrites its completed status or reward.
func TestV2Invariant_CancelTrialNeverClobbersCompletedTrial(t *testing.T) {
	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		spec.Extra = map[string]any{"num_events": 1, "event_interval_ms": 5, "passed": true}
		return shim.RunSimulatedAttempt(ctx, spec, ctrl, events, updateStatus)
	})
	defer cleanup()
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"t1"}, 1)
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("job did not complete")
	}

	cRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/cancel", nil, "")
	if cRec.Code != http.StatusOK {
		t.Fatalf("cancel completed trial: %d %s", cRec.Code, cRec.Body.String())
	}
	tr, _ := st.GetTrial(context.Background(), trials[0].ID)
	if tr.Status != domain.StatusCompleted || tr.Reward == nil || !tr.Reward.Passed {
		t.Fatalf("CancelTrial clobbered completed trial: %+v", tr)
	}
}

// TestV2Invariant_CancelHotFrozenTrialRejectsPrematureRetry verifies that while a hot-frozen
// trial is tearing down after cancel, premature RetryTrial returns 409 until it is truly terminal.
func TestV2Invariant_CancelHotFrozenTrialRejectsPrematureRetry(t *testing.T) {
	teardownGate := make(chan struct{})
	teardownEntered := make(chan struct{}, 1)

	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		now := time.Now().UTC()
		updateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateRunning
			st.StartedAt = &now
			st.Slices = []domain.AttemptSlice{{
				SliceID:   "slc_" + spec.AttemptID + "_1",
				AttemptID: spec.AttemptID,
				SliceNo:   1,
				StartedAt: now,
			}}
		})
		for {
			switch ctrl.Mode() {
			case shim.ModePause:
				end := time.Now().UTC()
				updateStatus(func(st *shim.AttemptStatus) {
					st.State = domain.AttemptStatePaused
					st.SwapMode = shim.SwapModeHotFreeze
					st.PausedReason = ctrl.Current().PauseReason
					st.FrozenMemoryMB = 64
					st.Slices[0].EndedAt = &end
					st.Slices[0].SwapMode = shim.SwapModeHotFreeze
					st.Slices[0].PauseReason = ctrl.Current().PauseReason
				})
			case shim.ModeCancel:
				select {
				case teardownEntered <- struct{}{}:
				default:
				}
				<-teardownGate
				fin := time.Now().UTC()
				updateStatus(func(st *shim.AttemptStatus) {
					st.State = domain.AttemptStateCancelled
					st.TerminationReason = domain.TerminationCancelled
					st.FinishedAt = &fin
				})
				return nil
			}
			select {
			case <-ctx.Done():
				return nil
			case <-ctrl.Changed():
			}
		}
	})
	defer func() {
		select {
		case <-teardownGate:
		default:
			close(teardownGate)
		}
		cleanup()
	}()
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"t1"}, 1)
	waitUntilAPI(t, 4*time.Second, "trial running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(context.Background(), jobID)
		return len(atts) == 1 && atts[0].State == domain.AttemptStateRunning
	})

	// Hot-freeze the trial.
	if pRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/pause", nil, ""); pRec.Code != http.StatusOK {
		t.Fatalf("pause trial: %d", pRec.Code)
	}
	waitUntilAPI(t, 4*time.Second, "trial hot-frozen", func() bool {
		tr, _ := st.GetTrial(context.Background(), trials[0].ID)
		return tr != nil && tr.Status == domain.StatusPaused
	})

	// Cancel the hot-frozen trial -> enters slow teardown.
	if cRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/cancel", nil, ""); cRec.Code != http.StatusOK {
		t.Fatalf("cancel trial: %d", cRec.Code)
	}
	select {
	case <-teardownEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for hot-frozen trial to enter teardown")
	}

	// Premature RetryTrial while teardown is still in flight MUST be rejected with 409 Conflict!
	premature := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/retry", nil, "")
	if premature.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for premature retry during cancel teardown, got %d %s", premature.Code, premature.Body.String())
	}

	// Allow teardown to finish -> attempt becomes cancelled, job becomes terminal!
	close(teardownGate)
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("job did not finish after teardown release")
	}
	tr, _ := st.GetTrial(context.Background(), trials[0].ID)
	if tr.Status != domain.StatusCancelled {
		t.Fatalf("expected cancelled after teardown, got %s", tr.Status)
	}
}
