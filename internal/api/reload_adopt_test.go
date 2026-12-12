package api

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/store"
)

func TestZeroDowntimeReloadDetachAndAdopt(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	runsDir := filepath.Join(dir, "runs")

	st1, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open sqlite #1: %v", err)
	}
	art1, err := store.NewArtifactStore(runsDir)
	if err != nil {
		t.Fatalf("artifact store #1: %v", err)
	}
	bus1 := NewEventBus()

	startedCh := make(chan string, 2)
	var mu sync.Mutex
	adoptedSeen := map[string]bool{}
	freshSeen := map[string]bool{}

	runner1 := &retentionStubRunner{
		runFn: func(ctx context.Context, _ *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl) (*execution.TrialRunResult, error) {
			startedCh <- trial.ID
			select {
			case <-ctrl.DetachCh():
				return &execution.TrialRunResult{
					DurationMS:        1200,
					Turns:             3,
					InputTokens:       500,
					OutputTokens:      120,
					DetachedForReload: true,
				}, execution.ErrTrialDetachedForReload
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	sched1 := NewScheduler(st1, art1, bus1, runner1)
	job, trials := createJobWithTrials(t, st1, "job_reload_01", 1, domain.PreemptionPolicy{}, []string{"tr_reload_1", "tr_reload_2"})
	sched1.Enqueue(job, trials)

	// Wait until trial #1 is actively running inside runner1.
	select {
	case tid := <-startedCh:
		if tid != "tr_reload_1" {
			t.Fatalf("expected tr_reload_1 to start first, got %s", tid)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for tr_reload_1 to start")
	}

	// Trigger zero-downtime detach!
	detachedJobs := sched1.DetachForReload()
	if detachedJobs != 1 {
		t.Fatalf("expected 1 detached job, got %d", detachedJobs)
	}
	_ = st1.Close()

	// Simulate brand-new prismd process opening the same SQLite DB.
	st2, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open sqlite #2: %v", err)
	}
	defer st2.Close()
	art2, err := store.NewArtifactStore(runsDir)
	if err != nil {
		t.Fatalf("artifact store #2: %v", err)
	}
	bus2 := NewEventBus()

	// 1. RecoverInterruptedRuns MUST skip the detached-for-reload job!
	rec, err := st2.RecoverInterruptedRuns(context.Background())
	if err != nil {
		t.Fatalf("RecoverInterruptedRuns: %v", err)
	}
	if len(rec.RecoveredJobs) != 0 || rec.RecoveredTrials != 0 {
		t.Fatalf("RecoverInterruptedRuns must NOT zombie-kill detached reload job, got %+v", rec)
	}

	// Verify tr_reload_1 kept StatusRunning, DetachedForReload=true, and prior DurationMS=1200.
	tr1Before, _ := st2.GetTrial(context.Background(), "tr_reload_1")
	if tr1Before == nil || tr1Before.Status != domain.StatusRunning || tr1Before.Runtime == nil || !tr1Before.Runtime.DetachedForReload || tr1Before.DurationMS != 1200 {
		t.Fatalf("unexpected detached trial state: %+v", tr1Before)
	}

	// 2. AdoptDetachedJobs adopts tr_reload_1 with ctrl.IsAdopt()==true and runs tr_reload_2 normally!
	runner2 := &retentionStubRunner{
		runFn: func(ctx context.Context, _ *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl) (*execution.TrialRunResult, error) {
			mu.Lock()
			if ctrl != nil && ctrl.IsAdopt() {
				adoptedSeen[trial.ID] = true
			} else {
				freshSeen[trial.ID] = true
			}
			mu.Unlock()
			return &execution.TrialRunResult{
				DurationMS: 800,
				Turns:      5,
				Reward: &domain.Reward{
					Passed: true,
					Score:  1.0,
					Status: "pass",
				},
			}, nil
		},
	}

	sched2 := NewScheduler(st2, art2, bus2, runner2)
	adoptedJobs, adoptedTrials, err := sched2.AdoptDetachedJobs(context.Background())
	if err != nil {
		t.Fatalf("AdoptDetachedJobs: %v", err)
	}
	if adoptedJobs != 1 || adoptedTrials != 1 {
		t.Fatalf("expected adoptedJobs=1 adoptedTrials=1, got jobs=%d trials=%d", adoptedJobs, adoptedTrials)
	}

	sched2.Wait()

	mu.Lock()
	wasAdopted := adoptedSeen["tr_reload_1"]
	wasFresh := freshSeen["tr_reload_2"]
	mu.Unlock()
	if !wasAdopted {
		t.Fatalf("expected tr_reload_1 to be executed with ctrl.IsAdopt()==true")
	}
	if !wasFresh {
		t.Fatalf("expected tr_reload_2 to be executed freshly after tr_reload_1")
	}

	finalJob, _ := st2.GetJob(context.Background(), "job_reload_01")
	if finalJob == nil || finalJob.Status != domain.StatusCompleted || finalJob.PassedTrials != 2 || finalJob.FailedTrials != 0 {
		t.Fatalf("unexpected final job after adopt: %+v", finalJob)
	}
	finalTr1, _ := st2.GetTrial(context.Background(), "tr_reload_1")
	if finalTr1 == nil || finalTr1.DurationMS != 2000 || (finalTr1.Runtime != nil && finalTr1.Runtime.DetachedForReload) {
		t.Fatalf("expected tr_reload_1 accumulated DurationMS=2000 and DetachedForReload=false, got %+v", finalTr1)
	}
}

func TestZeroDowntimeReloadPreservesHighConcurrency(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	runsDir := filepath.Join(dir, "runs")

	st1, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open sqlite #1: %v", err)
	}
	art1, err := store.NewArtifactStore(runsDir)
	if err != nil {
		t.Fatalf("artifact store #1: %v", err)
	}

	const wantConc = 6 // strictly > default initialConcurrency (4)
	startedCh := make(chan string, wantConc)
	runner1 := &retentionStubRunner{
		runFn: func(ctx context.Context, _ *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl) (*execution.TrialRunResult, error) {
			startedCh <- trial.ID
			select {
			case <-ctrl.DetachCh():
				return &execution.TrialRunResult{DurationMS: 100, DetachedForReload: true}, execution.ErrTrialDetachedForReload
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	sched1 := NewScheduler(st1, art1, NewEventBus(), runner1)
	ids := []string{"tr_hc_1", "tr_hc_2", "tr_hc_3", "tr_hc_4", "tr_hc_5", "tr_hc_6"}
	job, trials := createJobWithTrials(t, st1, "job_reload_hc", wantConc, domain.PreemptionPolicy{TimeSliceSec: 1800}, ids)
	sched1.Enqueue(job, trials)

	for i := 0; i < wantConc; i++ {
		select {
		case <-startedCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for trial %d/%d to start before reload", i+1, wantConc)
		}
	}
	if n := sched1.DetachForReload(); n != 1 {
		t.Fatalf("expected 1 detached job, got %d", n)
	}
	_ = st1.Close()

	st2, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open sqlite #2: %v", err)
	}
	defer st2.Close()
	art2, err := store.NewArtifactStore(runsDir)
	if err != nil {
		t.Fatalf("artifact store #2: %v", err)
	}

	// Barrier requiring ALL 6 adopted trials to run simultaneously (fails if concurrency regressed to 4!).
	var mu sync.Mutex
	inFlight := 0
	allArrived := make(chan struct{})
	var seenManifestConc int
	runner2 := &retentionStubRunner{
		runFn: func(ctx context.Context, j *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl) (*execution.TrialRunResult, error) {
			mu.Lock()
			if j.Manifest != nil {
				seenManifestConc = j.Manifest.Concurrency
			}
			inFlight++
			if inFlight == wantConc {
				close(allArrived)
			}
			mu.Unlock()
			select {
			case <-allArrived:
			case <-time.After(3 * time.Second):
				t.Errorf("concurrency barrier timed out for %s (only %d/%d ran simultaneously)", trial.ID, inFlight, wantConc)
			}
			return &execution.TrialRunResult{
				DurationMS: 50,
				Reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
			}, nil
		},
	}

	sched2 := NewScheduler(st2, art2, NewEventBus(), runner2)
	adoptedJobs, adoptedTrials, err := sched2.AdoptDetachedJobs(context.Background())
	if err != nil || adoptedJobs != 1 || adoptedTrials != wantConc {
		t.Fatalf("AdoptDetachedJobs: jobs=%d trials=%d err=%v", adoptedJobs, adoptedTrials, err)
	}
	sched2.Wait()
	if seenManifestConc != wantConc {
		t.Fatalf("adopted job Manifest.Concurrency = %d, want %d", seenManifestConc, wantConc)
	}
}
