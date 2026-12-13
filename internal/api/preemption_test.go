package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

func newPreemptionTestServer(t *testing.T, runFn shim.InProcessRunFunc) (*Server, *reconciler.Reconciler, *store.Store, string, func()) {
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
	exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc: runFn,
		OnNotify: func(string) {
			if rec != nil {
				rec.Poke()
			}
		},
	})
	rec = reconciler.New(reconciler.Config{
		Store:              st,
		Artifacts:          art,
		Bus:                bus,
		DataDir:            dir,
		DefaultMode:        "dry_run",
		DefaultExecutor:    exec,
		ActivePollInterval: 20 * time.Millisecond,
		IdlePollInterval:   200 * time.Millisecond,
	})
	rec.RegisterExecutor("dry_run", exec)
	srv := NewServer(ServerConfig{
		Version:    "test-preempt",
		DataDir:    dir,
		Store:      st,
		Artifacts:  art,
		Reconciler: rec,
		Bus:        bus,
	})
	rec.Start(context.Background())
	cleanup := func() {
		rec.Stop()
		srv.Close()
		_ = st.Close()
	}
	return srv, rec, st, dir, cleanup
}

func waitUntilAPI(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, desc)
}

func TestOneClickPauseAndResumeJobHTTP(t *testing.T) {
	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		extra := map[string]any{
			"num_events":        2,
			"event_interval_ms": 15,
			"swap_mode":         shim.SwapModeColdSwap,
			"passed":            true,
		}
		if spec.SliceNo == 1 {
			extra["block_until_control"] = true
		}
		spec.Extra = extra
		return shim.RunSimulatedAttempt(ctx, spec, ctrl, events, updateStatus)
	})
	defer cleanup()
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"t1", "t2"}, 2)
	waitUntilAPI(t, 4*time.Second, "both trials running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(context.Background(), jobID)
		return len(atts) == 2 && atts[0].State == domain.AttemptStateRunning && atts[1].State == domain.AttemptStateRunning
	})

	// Pause job via HTTP
	pRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/pause", nil, "")
	if pRec.Code != http.StatusOK {
		t.Fatalf("pause job: %d %s", pRec.Code, pRec.Body.String())
	}

	waitUntilAPI(t, 4*time.Second, "job and both trials cold-paused", func() bool {
		j, _ := st.GetJob(context.Background(), jobID)
		list, _ := st.ListTrialsByJob(context.Background(), jobID)
		if j == nil || j.Status != domain.StatusPaused || len(list) != 2 {
			return false
		}
		return list[0].Status == domain.StatusPaused && list[1].Status == domain.StatusPaused
	})

	// Resume trial while whole job is paused must return 409 Conflict
	rTrialRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/resume", nil, "")
	if rTrialRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 resuming trial while job paused, got %d %s", rTrialRec.Code, rTrialRec.Body.String())
	}

	// Resume job via HTTP -> both cold-paused trials resume slice 2 and complete!
	rRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/resume", nil, "")
	if rRec.Code != http.StatusOK {
		t.Fatalf("resume job: %d %s", rRec.Code, rRec.Body.String())
	}

	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("job did not finish after resume")
	}

	finalJob, _ := st.GetJob(context.Background(), jobID)
	if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 2 {
		t.Fatalf("expected 2/2 passed after pause/resume, got status=%s passed=%d", finalJob.Status, finalJob.PassedTrials)
	}
}

func TestSingleTrialPauseResumeAndCancelPausedJob(t *testing.T) {
	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		extra := map[string]any{
			"num_events":        1,
			"event_interval_ms": 10,
			"swap_mode":         shim.SwapModeColdSwap,
			"passed":            true,
		}
		if spec.SliceNo == 1 {
			extra["block_until_control"] = true
		}
		spec.Extra = extra
		return shim.RunSimulatedAttempt(ctx, spec, ctrl, events, updateStatus)
	})
	defer cleanup()
	h := srv.Handler()

	jobID, trials := createOpsJob(t, h, []string{"t1", "t2"}, 2)
	waitUntilAPI(t, 4*time.Second, "both trials running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(context.Background(), jobID)
		return len(atts) == 2 && atts[0].State == domain.AttemptStateRunning && atts[1].State == domain.AttemptStateRunning
	})

	// Pause only trial 0
	if pRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/pause", nil, ""); pRec.Code != http.StatusOK {
		t.Fatalf("pause trial 0: %d %s", pRec.Code, pRec.Body.String())
	}
	waitUntilAPI(t, 4*time.Second, "trial 0 paused while trial 1 still running", func() bool {
		t0, _ := st.GetTrial(context.Background(), trials[0].ID)
		t1, _ := st.GetTrial(context.Background(), trials[1].ID)
		return t0 != nil && t0.Status == domain.StatusPaused && t1 != nil && t1.Status == domain.StatusRunning
	})

	// Resume trial 0 -> completes slice 2
	if rRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[0].ID+"/resume", nil, ""); rRec.Code != http.StatusOK {
		t.Fatalf("resume trial 0: %d %s", rRec.Code, rRec.Body.String())
	}
	waitUntilAPI(t, 4*time.Second, "trial 0 completed", func() bool {
		t0, _ := st.GetTrial(context.Background(), trials[0].ID)
		return t0 != nil && t0.Status == domain.StatusCompleted
	})

	// Pause remaining trial 1 -> whole job projects as paused, then CancelJob cancels it cleanly!
	if pRec := doReq(h, http.MethodPost, "/api/v1/trials/"+trials[1].ID+"/pause", nil, ""); pRec.Code != http.StatusOK {
		t.Fatalf("pause trial 1: %d %s", pRec.Code, pRec.Body.String())
	}
	waitUntilAPI(t, 4*time.Second, "job projected paused when only paused trial remains", func() bool {
		j, _ := st.GetJob(context.Background(), jobID)
		return j != nil && j.Status == domain.StatusPaused
	})

	if cRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+jobID+"/cancel", nil, ""); cRec.Code != http.StatusOK {
		t.Fatalf("cancel paused job: %d %s", cRec.Code, cRec.Body.String())
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("paused job did not cancel cleanly")
	}
	t1, _ := st.GetTrial(context.Background(), trials[1].ID)
	if t1.Status != domain.StatusCancelled {
		t.Fatalf("expected trial 1 cancelled, got %s", t1.Status)
	}
}

func TestHotFreezeFallbackWithinAndOverMemoryLimitHTTP(t *testing.T) {
	srv, rec, st, _, cleanup := newPreemptionTestServer(t, func(ctx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
		spec.Extra = map[string]any{
			"num_events":          1,
			"event_interval_ms":   10,
			"swap_mode":           shim.SwapModeHotFreeze,
			"frozen_memory_mb":    250,
			"block_until_control": true,
			"passed":              true,
		}
		return shim.RunSimulatedAttempt(ctx, spec, ctrl, events, updateStatus)
	})
	defer cleanup()
	h := srv.Handler()

	expYAML := `
version: "0.2"
name: "hot-freeze-http"
concurrency: 2
preemption:
  max_paused_memory_mb: 300
sweep:
  model: ["m1"]
  benchmark: ["hf-1", "hf-2"]
`
	payload, _ := json.Marshal(map[string]any{"yaml": expYAML, "mode": "dry_run"})
	cRec := doReq(h, http.MethodPost, "/api/v1/jobs", bytes.NewReader(payload), "application/json")
	if cRec.Code != http.StatusCreated {
		t.Fatalf("create job: %d %s", cRec.Code, cRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cRec.Body.Bytes(), &created)

	waitUntilAPI(t, 4*time.Second, "both hot-freeze trials running", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(context.Background(), created.ID)
		return len(atts) == 2 && atts[0].State == domain.AttemptStateRunning && atts[1].State == domain.AttemptStateRunning
	})

	// Pause job -> 1st freezes (250MB <= 300MB), 2nd fails fail-closed OOM.
	if pRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+created.ID+"/pause", nil, ""); pRec.Code != http.StatusOK {
		t.Fatalf("pause job: %d %s", pRec.Code, pRec.Body.String())
	}
	waitUntilAPI(t, 4*time.Second, "1 hot-frozen and 1 OOM failed", func() bool {
		list, _ := st.ListTrialsByJob(context.Background(), created.ID)
		paused, oom := 0, 0
		for _, tr := range list {
			if tr.Status == domain.StatusPaused && tr.Runtime != nil && tr.Runtime.SwapMode == shim.SwapModeHotFreeze {
				paused++
			}
			if tr.Status == domain.StatusFailed && tr.Runtime != nil && tr.Runtime.TerminationReason == domain.TerminationHotFreezeOOM {
				oom++
			}
		}
		return paused == 1 && oom == 1
	})

	// Resume -> the hot-frozen trial unfreezes and completes!
	if rRec := doReq(h, http.MethodPost, "/api/v1/jobs/"+created.ID+"/resume", nil, ""); rRec.Code != http.StatusOK {
		t.Fatalf("resume job: %d %s", rRec.Code, rRec.Body.String())
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if !rec.WaitJobTerminal(waitCtx, created.ID) {
		t.Fatalf("hot-freeze job did not finish after resume")
	}
	j, _ := st.GetJob(context.Background(), created.ID)
	if j.PassedTrials != 1 || j.FailedTrials != 1 {
		t.Fatalf("expected 1 passed + 1 OOM failed, got passed=%d failed=%d", j.PassedTrials, j.FailedTrials)
	}
}

func TestCrossRestartDurableColdPausedResume(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}

	makeEnv := func() (*Server, *reconciler.Reconciler) {
		bus := NewEventBus()
		var rec *reconciler.Reconciler
		exec := shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
			RunFunc: func(rCtx context.Context, spec shim.AttemptSpec, ctrl shim.ControlWatcher, events *shim.EventLogWriter, updateStatus func(func(*shim.AttemptStatus))) error {
				extra := map[string]any{
					"num_events":        1,
					"event_interval_ms": 10,
					"swap_mode":         shim.SwapModeColdSwap,
					"passed":            true,
				}
				if spec.SliceNo == 1 {
					extra["block_until_control"] = true
				}
				spec.Extra = extra
				return shim.RunSimulatedAttempt(rCtx, spec, ctrl, events, updateStatus)
			},
			OnNotify: func(string) {
				if rec != nil {
					rec.Poke()
				}
			},
		})
		rec = reconciler.New(reconciler.Config{
			Store:              st,
			Artifacts:          art,
			Bus:                bus,
			DataDir:            dir,
			DefaultMode:        "dry_run",
			DefaultExecutor:    exec,
			ActivePollInterval: 20 * time.Millisecond,
			IdlePollInterval:   200 * time.Millisecond,
		})
		rec.RegisterExecutor("dry_run", exec)
		srv := NewServer(ServerConfig{
			Version:    "test",
			DataDir:    dir,
			Store:      st,
			Artifacts:  art,
			Reconciler: rec,
			Bus:        bus,
		})
		rec.Start(ctx)
		return srv, rec
	}

	// Instance #1: start job, pause it (cold-swap), then shut down completely.
	srv1, rec1 := makeEnv()
	jobID, _ := createOpsJob(t, srv1.Handler(), []string{"t1", "t2"}, 2)
	waitUntilAPI(t, 4*time.Second, "trials running on instance 1", func() bool {
		atts, _ := st.ListActiveAttemptsByJob(ctx, jobID)
		return len(atts) == 2 && atts[0].State == domain.AttemptStateRunning && atts[1].State == domain.AttemptStateRunning
	})
	if pRec := doReq(srv1.Handler(), http.MethodPost, "/api/v1/jobs/"+jobID+"/pause", nil, ""); pRec.Code != http.StatusOK {
		t.Fatalf("pause job: %d", pRec.Code)
	}
	waitUntilAPI(t, 4*time.Second, "both trials cold-paused on instance 1", func() bool {
		j, _ := st.GetJob(ctx, jobID)
		return j != nil && j.Status == domain.StatusPaused
	})
	rec1.Stop()
	srv1.Close()

	// Instance #2 (fresh Reconciler + Server against same SQLite DB): ResumeJob -> completes!
	srv2, rec2 := makeEnv()
	defer func() {
		rec2.Stop()
		srv2.Close()
	}()

	if rRec := doReq(srv2.Handler(), http.MethodPost, "/api/v1/jobs/"+jobID+"/resume", nil, ""); rRec.Code != http.StatusOK {
		t.Fatalf("resume on instance 2: %d %s", rRec.Code, rRec.Body.String())
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !rec2.WaitJobTerminal(waitCtx, jobID) {
		t.Fatalf("job did not finish after cross-restart resume")
	}
	finalJob, _ := st.GetJob(ctx, jobID)
	if finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 2 {
		t.Fatalf("expected 2/2 passed after cross-restart resume, got status=%s passed=%d", finalJob.Status, finalJob.PassedTrials)
	}
}
