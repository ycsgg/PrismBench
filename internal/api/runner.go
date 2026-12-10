package api

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/store"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// Scheduler coordinates concurrent Trial execution, round-robin time-slicing,
// cooperative cold-swap / hot-freeze pause-resume, cancellation, persistence, and SSE broadcasting.
type Scheduler struct {
	store     *store.Store
	artifacts *store.ArtifactStore
	bus       *EventBus
	runners   map[string]execution.TrialRunner
	defaultOp string

	mu           sync.Mutex
	cancels      map[string]context.CancelFunc
	trialCancels map[string]context.CancelFunc
	trialToJob   map[string]string
	jobStates    map[string]*jobRuntimeState
	jobDone      map[string]chan struct{}
	wg           sync.WaitGroup
}

type scheduledTrial struct {
	trial         domain.Trial
	hotFrozenCtrl *execution.TrialControl // non-nil when trial is hot-frozen in-place and awaiting unpause
}

type runningTrialEntry struct {
	trial          *domain.Trial
	ctrl           *execution.TrialControl
	sliceStartedAt time.Time
}

type jobRuntimeState struct {
	mu                sync.Mutex
	cond              *sync.Cond
	jobID             string
	jobPaused         bool
	reportedAllPaused bool
	userPausedTrials  map[string]bool
	cancelledTrials   map[string]bool
	pendingQueue      []*scheduledTrial
	pausedQueue       []*scheduledTrial
	running           map[string]*runningTrialEntry
	activeSlots       int
	inFlight          int
	remaining         int
	frozenMem         *execution.FrozenMemoryTracker
}

func newJobRuntimeState(jobID string, trials []domain.Trial, maxPausedMemMB int) *jobRuntimeState {
	st := &jobRuntimeState{
		jobID:            jobID,
		userPausedTrials: make(map[string]bool),
		cancelledTrials:  make(map[string]bool),
		pendingQueue:     make([]*scheduledTrial, 0, len(trials)),
		running:          make(map[string]*runningTrialEntry),
		remaining:        len(trials),
		frozenMem:        execution.NewFrozenMemoryTracker(maxPausedMemMB),
	}
	st.cond = sync.NewCond(&st.mu)
	for i := range trials {
		tr := trials[i]
		st.pendingQueue = append(st.pendingQueue, &scheduledTrial{trial: tr})
	}
	return st
}

// NewScheduler constructs a Scheduler with a default TrialRunner (typically DryRunRunner in Phase 0).
func NewScheduler(st *store.Store, art *store.ArtifactStore, bus *EventBus, defaultRunner execution.TrialRunner) *Scheduler {
	runners := map[string]execution.TrialRunner{}
	if defaultRunner != nil {
		runners["dry_run"] = defaultRunner
	}
	return &Scheduler{
		store:        st,
		artifacts:    art,
		bus:          bus,
		runners:      runners,
		defaultOp:    "dry_run",
		cancels:      make(map[string]context.CancelFunc),
		trialCancels: make(map[string]context.CancelFunc),
		trialToJob:   make(map[string]string),
		jobStates:    make(map[string]*jobRuntimeState),
		jobDone:      make(map[string]chan struct{}),
	}
}

// RegisterRunner registers a named runner mode (e.g. "dry_run", "docker", "tooldock").
func (s *Scheduler) RegisterRunner(mode string, runner execution.TrialRunner) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runners[mode] = runner
}

// Enqueue launches asynchronous execution of job's trials.
// It copies the Job and Trials slice so callers can safely serialize them concurrently.
func (s *Scheduler) Enqueue(job *domain.Job, trials []domain.Trial) {
	ctx, cancel := context.WithCancel(context.Background())

	jobCopy := *job
	trialsCopy := make([]domain.Trial, len(trials))
	copy(trialsCopy, trials)

	trialCtxs := make(map[string]context.Context, len(trialsCopy))
	trialCancelsLocal := make(map[string]context.CancelFunc, len(trialsCopy))
	doneCh := make(chan struct{})

	maxPausedMB := 0
	if jobCopy.Manifest != nil {
		maxPausedMB = jobCopy.Manifest.Preemption.MaxPausedMemoryMB
	}
	jState := newJobRuntimeState(jobCopy.ID, trialsCopy, maxPausedMB)

	s.mu.Lock()
	s.cancels[jobCopy.ID] = cancel
	s.jobStates[jobCopy.ID] = jState
	s.jobDone[jobCopy.ID] = doneCh
	for _, tr := range trialsCopy {
		tCtx, tCancel := context.WithCancel(ctx)
		trialCtxs[tr.ID] = tCtx
		trialCancelsLocal[tr.ID] = tCancel
		s.trialCancels[tr.ID] = tCancel
		s.trialToJob[tr.ID] = jobCopy.ID
	}
	runner := s.runners[jobCopy.Mode]
	if runner == nil {
		runner = s.runners[s.defaultOp]
	}
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			for tid, tCancel := range trialCancelsLocal {
				tCancel()
				s.mu.Lock()
				delete(s.trialCancels, tid)
				delete(s.trialToJob, tid)
				s.mu.Unlock()
			}
			cancel()
			s.mu.Lock()
			delete(s.cancels, jobCopy.ID)
			delete(s.jobStates, jobCopy.ID)
			if s.jobDone[jobCopy.ID] == doneCh {
				delete(s.jobDone, jobCopy.ID)
			}
			s.mu.Unlock()
			close(doneCh)
		}()
		s.executeJob(ctx, cancel, &jobCopy, jState, trialCtxs, trialCancelsLocal, runner)
	}()
}

// IsJobActive reports whether jobID currently has an in-flight execution goroutine.
func (s *Scheduler) IsJobActive(jobID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, active := s.cancels[jobID]
	return active
}

// WaitJob waits until an active job goroutine exits or ctx expires.
// Returns true if the job is no longer active when WaitJob returns.
func (s *Scheduler) WaitJob(ctx context.Context, jobID string) bool {
	s.mu.Lock()
	doneCh, active := s.jobDone[jobID]
	s.mu.Unlock()
	if !active || doneCh == nil {
		return true
	}
	select {
	case <-doneCh:
		return true
	case <-ctx.Done():
		return false
	}
}

// CancelTrial cancels a single running, paused, or pending trial without affecting sibling trials in the same job.
func (s *Scheduler) CancelTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}

	s.mu.Lock()
	tCancel, active := s.trialCancels[trialID]
	jState := s.jobStates[trial.JobID]
	s.mu.Unlock()

	removedQueued := false
	if jState != nil {
		jState.mu.Lock()
		jState.reportedAllPaused = false
		jState.cancelledTrials[trialID] = true
		delete(jState.userPausedTrials, trialID)
		// If the trial is queued (not running and not hot-frozen in a goroutine), remove it right here.
		if _, isRunning := jState.running[trialID]; !isRunning {
			if item, ok := removeScheduledByID(&jState.pendingQueue, trialID); ok && item.hotFrozenCtrl == nil {
				jState.remaining--
				removedQueued = true
			} else if item, ok := removeScheduledByID(&jState.pausedQueue, trialID); ok && item.hotFrozenCtrl == nil {
				jState.remaining--
				removedQueued = true
			}
		}
		jState.cond.Broadcast()
		jState.mu.Unlock()
	}

	if active && tCancel != nil {
		tCancel()
	}

	if removedQueued || trial.Status == domain.StatusPending || trial.Status == domain.StatusRunning || trial.Status == domain.StatusPaused {
		now := time.Now().UTC()
		trial.Status = domain.StatusCancelled
		trial.Error = "cancelled"
		trial.FinishedAt = &now
		if err := s.store.UpdateTrial(ctx, trial); err != nil {
			return nil, err
		}
		s.bus.Publish(trial.JobID, "trial.updated", *trial)
		if updatedJob, err := s.store.RecalculateJobSummary(ctx, trial.JobID); err == nil && updatedJob != nil {
			s.bus.Publish(trial.JobID, "job.updated", *updatedJob)
		}
	}
	return trial, nil
}

// PauseJob pauses an active job: running trials are cleanly cold-swapped (or hot-frozen as fallback)
// and pending trials stop dispatching until ResumeJob is called.
func (s *Scheduler) PauseJob(ctx context.Context, jobID string) (*domain.Job, error) {
	s.mu.Lock()
	jState := s.jobStates[jobID]
	s.mu.Unlock()
	if jState == nil {
		job, err := s.store.GetJob(ctx, jobID)
		if err != nil || job == nil {
			return job, err
		}
		return nil, fmt.Errorf("job %q is not active", jobID)
	}

	jState.mu.Lock()
	jState.jobPaused = true
	jState.reportedAllPaused = false
	for _, entry := range jState.running {
		entry.ctrl.RequestPause(execution.PauseReasonUserJob)
	}
	jState.cond.Broadcast()
	jState.mu.Unlock()

	updated, changed, err := s.store.SetJobStatusIfIn(ctx, jobID, domain.StatusPaused, domain.StatusRunning, domain.StatusPending)
	if err != nil {
		return nil, err
	}
	if changed && updated != nil {
		s.bus.Publish(jobID, "job.updated", *updated)
	}
	return updated, nil
}

// ResumeJob resumes a paused job, returning paused trials to the front of the dispatch queue.
func (s *Scheduler) ResumeJob(ctx context.Context, jobID string) (*domain.Job, error) {
	s.mu.Lock()
	jState := s.jobStates[jobID]
	s.mu.Unlock()
	if jState == nil {
		job, err := s.store.GetJob(ctx, jobID)
		if err != nil || job == nil {
			return job, err
		}
		return nil, fmt.Errorf("job %q is not active", jobID)
	}

	jState.mu.Lock()
	jState.jobPaused = false
	jState.reportedAllPaused = false
	for k := range jState.userPausedTrials {
		delete(jState.userPausedTrials, k)
	}
	if len(jState.pausedQueue) > 0 {
		jState.pendingQueue = append(jState.pausedQueue, jState.pendingQueue...)
		jState.pausedQueue = nil
	}
	jState.cond.Broadcast()
	jState.mu.Unlock()

	updated, changed, err := s.store.SetJobStatusIfIn(ctx, jobID, domain.StatusRunning, domain.StatusPaused)
	if err != nil {
		return nil, err
	}
	if changed && updated != nil {
		s.bus.Publish(jobID, "job.updated", *updated)
	}
	return updated, nil
}

// PauseTrial pauses a single running or pending trial (cold-swap if supported, else hot-freeze)
// and frees its worker slot for sibling trials.
func (s *Scheduler) PauseTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}
	if trial.Status == domain.StatusCompleted || trial.Status == domain.StatusFailed || trial.Status == domain.StatusCancelled {
		return nil, fmt.Errorf("trial %q is already in terminal state %q", trialID, trial.Status)
	}

	s.mu.Lock()
	jState := s.jobStates[trial.JobID]
	s.mu.Unlock()
	if jState == nil {
		return nil, fmt.Errorf("job %q for trial %q is not active", trial.JobID, trialID)
	}

	var queuedSnap *domain.Trial
	jState.mu.Lock()
	jState.userPausedTrials[trialID] = true
	if entry, isRunning := jState.running[trialID]; isRunning {
		entry.ctrl.RequestPause(execution.PauseReasonUserTrial)
	} else if item, ok := removeScheduledByID(&jState.pendingQueue, trialID); ok {
		item.trial.Status = domain.StatusPaused
		existingMem := trialExtraInt(&item.trial, "frozen_memory_mb")
		existingSwap := trialExtraString(&item.trial, "swap_mode")
		setTrialPauseMeta(&item.trial, execution.PauseReasonUserTrial, existingSwap, existingMem, false)
		jState.pausedQueue = append(jState.pausedQueue, item)
		cp := cloneTrialSnapshot(&item.trial)
		queuedSnap = &cp
	}
	jState.cond.Broadcast()
	jState.mu.Unlock()

	if queuedSnap != nil {
		_ = s.store.UpdateTrial(ctx, queuedSnap)
		s.bus.Publish(queuedSnap.JobID, "trial.updated", *queuedSnap)
		return queuedSnap, nil
	}
	return trial, nil
}

// ResumeTrial resumes a single paused trial so it re-enters the runnable queue.
func (s *Scheduler) ResumeTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}

	s.mu.Lock()
	jState := s.jobStates[trial.JobID]
	s.mu.Unlock()
	if jState == nil {
		return nil, fmt.Errorf("job %q for trial %q is not active", trial.JobID, trialID)
	}

	jState.mu.Lock()
	if jState.jobPaused {
		jState.mu.Unlock()
		return nil, fmt.Errorf("job %q is paused; resume the job first", trial.JobID)
	}
	delete(jState.userPausedTrials, trialID)
	jState.reportedAllPaused = false
	if item, ok := removeScheduledByID(&jState.pausedQueue, trialID); ok {
		jState.pendingQueue = append([]*scheduledTrial{item}, jState.pendingQueue...)
	}
	jState.cond.Broadcast()
	jState.mu.Unlock()

	if updated, changed, err := s.store.SetJobStatusIfIn(ctx, trial.JobID, domain.StatusRunning, domain.StatusPaused); err == nil && changed && updated != nil {
		s.bus.Publish(trial.JobID, "job.updated", *updated)
	}
	return trial, nil
}

// CancelJob cancels an in-flight (running or paused) job.
func (s *Scheduler) CancelJob(ctx context.Context, jobID string) (*domain.Job, error) {
	s.mu.Lock()
	cancel, active := s.cancels[jobID]
	jState := s.jobStates[jobID]
	s.mu.Unlock()
	if active {
		cancel()
	}
	if jState != nil {
		jState.mu.Lock()
		jState.cond.Broadcast()
		jState.mu.Unlock()
	}

	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if job.Status == domain.StatusPending || job.Status == domain.StatusRunning || job.Status == domain.StatusPaused {
		now := time.Now().UTC()
		job.Status = domain.StatusCancelled
		job.FinishedAt = &now
		_ = s.store.UpdateJob(ctx, job)
		s.bus.Publish(jobID, "job.updated", *job)
	}
	return job, nil
}

// Wait blocks until all scheduled background jobs finish (useful for graceful shutdown & tests).
func (s *Scheduler) Wait() {
	s.wg.Wait()
}

func removeScheduledByID(q *[]*scheduledTrial, trialID string) (*scheduledTrial, bool) {
	if q == nil {
		return nil, false
	}
	s := *q
	for i, item := range s {
		if item != nil && item.trial.ID == trialID {
			*q = append(s[:i], s[i+1:]...)
			return item, true
		}
	}
	return nil, false
}

func trialExtraInt(tr *domain.Trial, key string) int {
	if tr == nil || tr.Extra == nil {
		return 0
	}
	switch v := tr.Extra[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func trialExtraString(tr *domain.Trial, key string) string {
	if tr == nil || tr.Extra == nil {
		return ""
	}
	s, _ := tr.Extra[key].(string)
	return s
}

func trialPauseCount(tr *domain.Trial) int {
	return trialExtraInt(tr, "pause_count")
}

func trialColdSwapCount(tr *domain.Trial) int {
	return trialExtraInt(tr, "cold_swap_count")
}

func setTrialPauseMeta(tr *domain.Trial, reason, swapMode string, frozenMemMB int, incCount bool) {
	if tr == nil {
		return
	}
	if tr.Extra == nil {
		tr.Extra = map[string]any{}
	}
	if incCount {
		tr.Extra["pause_count"] = trialPauseCount(tr) + 1
	}
	if reason != "" {
		tr.Extra["paused_reason"] = reason
	}
	if swapMode != "" {
		tr.Extra["swap_mode"] = swapMode
	}
	if frozenMemMB > 0 {
		tr.Extra["frozen_memory_mb"] = frozenMemMB
	} else {
		delete(tr.Extra, "frozen_memory_mb")
	}
}

func cloneTrialSnapshot(tr *domain.Trial) domain.Trial {
	if tr == nil {
		return domain.Trial{}
	}
	snap := *tr
	if tr.Runtime != nil {
		rtCopy := *tr.Runtime
		snap.Runtime = &rtCopy
	}
	if tr.Extra != nil {
		cp := make(map[string]any, len(tr.Extra))
		for k, v := range tr.Extra {
			cp[k] = v
		}
		snap.Extra = cp
	}
	return snap
}

func clearTrialPauseActiveMeta(tr *domain.Trial) {
	if tr == nil || tr.Extra == nil {
		return
	}
	delete(tr.Extra, "paused_reason")
	delete(tr.Extra, "frozen_memory_mb")
}

func (s *Scheduler) executeJob(
	ctx context.Context,
	jobCancel context.CancelFunc,
	job *domain.Job,
	jState *jobRuntimeState,
	trialCtxs map[string]context.Context,
	trialCancels map[string]context.CancelFunc,
	runner execution.TrialRunner,
) {
	bg := context.Background()
	now := time.Now().UTC()
	job.Status = domain.StatusRunning
	if job.StartedAt == nil {
		job.StartedAt = &now
	}
	job.FinishedAt = nil
	job.Error = ""
	_ = s.store.UpdateJob(bg, job)
	s.bus.Publish(job.ID, "job.updated", *job)

	if runner == nil {
		job.Status = domain.StatusFailed
		job.Error = "no trial runner registered"
		fin := time.Now().UTC()
		job.FinishedAt = &fin
		_ = s.store.UpdateJob(bg, job)
		s.bus.Publish(job.ID, "job.updated", *job)
		return
	}

	totalQueued := jState.remaining
	concurrency := 4
	var timeSlice time.Duration
	graceSec := 10
	if job.Manifest != nil {
		if job.Manifest.Concurrency == 0 {
			concurrency = totalQueued
		} else if job.Manifest.Concurrency > 0 {
			concurrency = job.Manifest.Concurrency
		}
		if job.Manifest.Preemption.TimeSliceSec > 0 {
			timeSlice = time.Duration(job.Manifest.Preemption.TimeSliceSec) * time.Second
		}
		if job.Manifest.Preemption.ResumeGraceSec > 0 {
			graceSec = job.Manifest.Preemption.ResumeGraceSec
		}
	}
	if concurrency > totalQueued && totalQueued > 0 {
		concurrency = totalQueued
	}
	if concurrency < 1 {
		concurrency = 1
	}

	var budgetMu sync.Mutex
	budgetExceededReason := ""
	checkJobBudget := func(updated *domain.Job) {
		if updated == nil || job.Manifest == nil {
			return
		}
		jb := job.Manifest.JobBudget
		if jb.TotalMaxTokens <= 0 && jb.TotalMaxCost <= 0 {
			return
		}
		var reason string
		totalTokens := updated.TotalInputTokens + updated.TotalOutputTokens
		if jb.TotalMaxTokens > 0 && totalTokens >= jb.TotalMaxTokens {
			reason = fmt.Sprintf("job_budget_exceeded: total_tokens %d >= %d", totalTokens, jb.TotalMaxTokens)
		} else if jb.TotalMaxCost > 0 && updated.TotalCostNative >= jb.TotalMaxCost {
			cur := updated.Currency
			if cur == "" {
				cur = jb.Currency
			}
			reason = fmt.Sprintf("job_budget_exceeded: total_cost %.4f >= %.4f %s", updated.TotalCostNative, jb.TotalMaxCost, strings.TrimSpace(cur))
		}
		if reason == "" {
			return
		}
		budgetMu.Lock()
		first := budgetExceededReason == ""
		if first {
			budgetExceededReason = strings.TrimSpace(reason)
		}
		budgetMu.Unlock()
		if first {
			updated.Error = strings.TrimSpace(reason)
			_ = s.store.UpdateJob(bg, updated)
			s.bus.Publish(job.ID, "job.updated", *updated)
			jobCancel()
		}
	}

	// Wake coordinator immediately on job cancellation.
	watchStop := make(chan struct{})
	defer close(watchStop)
	go func() {
		select {
		case <-ctx.Done():
			jState.mu.Lock()
			jState.cond.Broadcast()
			jState.mu.Unlock()
		case <-watchStop:
		}
	}()

	// Optional round-robin time-slice watchdog: only rotates running trials when other
	// runnable trials are waiting in pendingQueue (never wastes swaps when slots are idle).
	if timeSlice > 0 {
		tickInterval := time.Second
		if timeSlice/4 < tickInterval {
			tickInterval = timeSlice / 4
		}
		if tickInterval < 20*time.Millisecond {
			tickInterval = 20 * time.Millisecond
		}
		go func() {
			ticker := time.NewTicker(tickInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-watchStop:
					return
				case <-ticker.C:
					jState.mu.Lock()
					if !jState.jobPaused && len(jState.pendingQueue) > 0 {
						nowTick := time.Now()
						for _, entry := range jState.running {
							if !entry.ctrl.PauseRequested() && nowTick.Sub(entry.sliceStartedAt) >= timeSlice {
								entry.ctrl.RequestPause(execution.PauseReasonTimeSlice)
							}
						}
					}
					jState.mu.Unlock()
				}
			}
		}()
	}

	var trialWG sync.WaitGroup
	autoRetryEnabled := job.Manifest != nil && job.Manifest.Preemption.AutoRetryErrors
	maxErrorRetries := 1
	if job.Manifest != nil && job.Manifest.Preemption.MaxErrorRetries > 0 {
		maxErrorRetries = job.Manifest.Preemption.MaxErrorRetries
	}
	autoRetryCounts := make(map[string]int)

	// Coordinator dispatch loop
	for {
		jState.mu.Lock()

		// Exit when all trials finished, or job cancelled and no dispatch left.
		if jState.remaining <= 0 || ctx.Err() != nil {
			// Cancel any still-queued (non-in-flight) trials when job context was cancelled.
			var cancelledQueued []domain.Trial
			if ctx.Err() != nil {
				for _, item := range jState.pendingQueue {
					if item != nil && item.hotFrozenCtrl == nil && !jState.cancelledTrials[item.trial.ID] {
						jState.cancelledTrials[item.trial.ID] = true
						cancelledQueued = append(cancelledQueued, item.trial)
						jState.remaining--
					}
				}
				for _, item := range jState.pausedQueue {
					if item != nil && item.hotFrozenCtrl == nil && !jState.cancelledTrials[item.trial.ID] {
						jState.cancelledTrials[item.trial.ID] = true
						cancelledQueued = append(cancelledQueued, item.trial)
						jState.remaining--
					}
				}
				jState.pendingQueue = nil
				jState.pausedQueue = nil
			}
			jState.mu.Unlock()
			for i := range cancelledQueued {
				s.markTrialCancelled(bg, job.ID, &cancelledQueued[i])
			}

			// Optional end-of-pass Auto-Retry for failed (error) trials:
			// only triggers after ALL other trials in the current wave have finished.
			budgetMu.Lock()
			budgetTripped := budgetExceededReason != ""
			budgetMu.Unlock()
			if autoRetryEnabled && ctx.Err() == nil && !budgetTripped {
				trialWG.Wait()
				if allTrials, listErr := s.store.ListTrialsByJob(bg, job.ID); listErr == nil {
					var requeued []*scheduledTrial
					for _, tr := range allTrials {
						if tr.Status != domain.StatusFailed {
							continue
						}
						if autoRetryCounts[tr.ID] >= maxErrorRetries {
							continue
						}
						resetTrial, rErr := s.store.ResetTrialForRetry(bg, tr.ID)
						if rErr != nil || resetTrial == nil {
							continue
						}
						nextAttempt := autoRetryCounts[tr.ID] + 1
						autoRetryCounts[tr.ID] = nextAttempt
						if resetTrial.Extra == nil {
							resetTrial.Extra = map[string]any{}
						}
						resetTrial.Extra["auto_retry_count"] = nextAttempt
						_ = s.store.UpdateTrial(bg, resetTrial)
						if s.artifacts != nil {
							_ = os.RemoveAll(s.artifacts.TrialDir(job.ID, resetTrial.ID))
						}
						tCtx, tCancel := context.WithCancel(ctx)
						trialCtxs[resetTrial.ID] = tCtx
						trialCancels[resetTrial.ID] = tCancel
						s.mu.Lock()
						s.trialCancels[resetTrial.ID] = tCancel
						s.trialToJob[resetTrial.ID] = job.ID
						s.mu.Unlock()
						s.bus.Publish(job.ID, "trial.updated", *resetTrial)
						requeued = append(requeued, &scheduledTrial{trial: *resetTrial})
					}
					if len(requeued) > 0 {
						jState.mu.Lock()
						jState.reportedAllPaused = false
						isPaused := jState.jobPaused
						for _, item := range requeued {
							delete(jState.cancelledTrials, item.trial.ID)
							delete(jState.userPausedTrials, item.trial.ID)
							jState.pendingQueue = append(jState.pendingQueue, item)
						}
						jState.remaining = len(requeued)
						jState.cond.Broadcast()
						jState.mu.Unlock()
						if refreshed, rErr := s.store.RecalculateJobSummary(bg, job.ID); rErr == nil && refreshed != nil {
							if isPaused {
								refreshed.Status = domain.StatusPaused
							} else {
								refreshed.Status = domain.StatusRunning
							}
							_ = s.store.UpdateJob(bg, refreshed)
							s.bus.Publish(job.ID, "job.updated", *refreshed)
						}
						continue
					}
				}
			}
			break
		}

		// Dispatch as many runnable trials as available concurrency slots allow.
		dispatchedAny := false
		for !jState.jobPaused && jState.activeSlots < concurrency && len(jState.pendingQueue) > 0 && ctx.Err() == nil {
			item := jState.pendingQueue[0]
			jState.pendingQueue = jState.pendingQueue[1:]
			if item == nil {
				continue
			}
			tid := item.trial.ID
			if jState.cancelledTrials[tid] {
				continue
			}
			if jState.userPausedTrials[tid] {
				jState.pausedQueue = append(jState.pausedQueue, item)
				continue
			}

			// Case 1: Resuming an already-running goroutine that is hot-frozen (`docker pause`).
			if item.hotFrozenCtrl != nil {
				jState.activeSlots++
				jState.running[tid] = &runningTrialEntry{
					trial:          &item.trial,
					ctrl:           item.hotFrozenCtrl,
					sliceStartedAt: time.Now(),
				}
				item.hotFrozenCtrl.RequestUnpause()
				dispatchedAny = true
				continue
			}

			// Case 2: Fresh launch OR Cold-Swap resume (`resumeCount > 0`).
			tCtx := trialCtxs[tid]
			if tCtx == nil {
				tCtx = ctx
			}
			tCancel := trialCancels[tid]
			if tCtx.Err() != nil {
				jState.cancelledTrials[tid] = true
				jState.remaining--
				trCopy := item.trial
				jState.mu.Unlock()
				s.markTrialCancelled(bg, job.ID, &trCopy)
				jState.mu.Lock()
				continue
			}

			trialCopy := item.trial
			trialPtr := &trialCopy
			trialMu := &sync.Mutex{}
			var hotFreezeStartedAt time.Time
			var totalHotFrozenDur time.Duration
			resumeCount := trialColdSwapCount(trialPtr)
			var ctrl *execution.TrialControl
			ctrl = execution.NewTrialControl(
				resumeCount,
				graceSec,
				jState.frozenMem.TryReserve,
				jState.frozenMem.Release,
				func(reason string, memMB int) {
					// Trial just entered hot-freeze (`docker pause`): release worker slot & requeue!
					trialMu.Lock()
					hotFreezeStartedAt = time.Now()
					trialPtr.Status = domain.StatusPaused
					setTrialPauseMeta(trialPtr, reason, execution.SwapModeHotFreeze, memMB, true)
					delete(trialPtr.Extra, "slice_started_at")
					snap := cloneTrialSnapshot(trialPtr)
					trialMu.Unlock()

					jState.mu.Lock()
					jState.reportedAllPaused = false
					if _, ok := jState.running[tid]; ok {
						delete(jState.running, tid)
						jState.activeSlots--
					}
					frozenItem := &scheduledTrial{trial: snap, hotFrozenCtrl: ctrl}
					if jState.jobPaused || jState.userPausedTrials[tid] {
						jState.pausedQueue = append(jState.pausedQueue, frozenItem)
					} else {
						jState.pendingQueue = append(jState.pendingQueue, frozenItem)
					}
					jState.cond.Broadcast()
					jState.mu.Unlock()

					_ = s.store.UpdateTrial(bg, &snap)
					s.bus.Publish(job.ID, "trial.updated", snap)
				},
				func() {
					// Trial just unpaused from hot-freeze!
					trialMu.Lock()
					if !hotFreezeStartedAt.IsZero() {
						totalHotFrozenDur += time.Since(hotFreezeStartedAt)
						hotFreezeStartedAt = time.Time{}
					}
					trialPtr.Status = domain.StatusRunning
					clearTrialPauseActiveMeta(trialPtr)
					if trialPtr.Extra == nil {
						trialPtr.Extra = map[string]any{}
					}
					trialPtr.Extra["slice_started_at"] = time.Now().UTC().Format(time.RFC3339Nano)
					snap := cloneTrialSnapshot(trialPtr)
					trialMu.Unlock()

					_ = s.store.UpdateTrial(bg, &snap)
					s.bus.Publish(job.ID, "trial.updated", snap)
				},
			)
			ctrl.SetOnHarnessStart(func() {
				nowStart := time.Now()
				jState.mu.Lock()
				if entry, ok := jState.running[tid]; ok {
					entry.sliceStartedAt = nowStart
				}
				jState.mu.Unlock()
			})

			jState.activeSlots++
			jState.inFlight++
			jState.running[tid] = &runningTrialEntry{
				trial:          trialPtr,
				ctrl:           ctrl,
				sliceStartedAt: time.Now(),
			}
			dispatchedAny = true

			trialWG.Add(1)
			go func(tr *domain.Trial, trMu *sync.Mutex, tCtx context.Context, tCancel context.CancelFunc, ctrl *execution.TrialControl) {
				defer trialWG.Done()
				preempted := s.runSingleTrial(tCtx, job, tr, trMu, &totalHotFrozenDur, ctrl, runner, checkJobBudget)

				jState.mu.Lock()
				jState.reportedAllPaused = false
				jState.inFlight--
				if _, ok := jState.running[tr.ID]; ok {
					delete(jState.running, tr.ID)
					jState.activeSlots--
				}
				// Clean up any stale hot-frozen queue entry if cancelled while frozen.
				removeScheduledByID(&jState.pendingQueue, tr.ID)
				removeScheduledByID(&jState.pausedQueue, tr.ID)

				if preempted && ctx.Err() == nil && tCtx.Err() == nil && !jState.cancelledTrials[tr.ID] {
					trMu.Lock()
					snap := cloneTrialSnapshot(tr)
					trMu.Unlock()
					nextItem := &scheduledTrial{trial: snap}
					if jState.jobPaused || jState.userPausedTrials[tr.ID] {
						jState.pausedQueue = append(jState.pausedQueue, nextItem)
					} else {
						// Round-robin: move preempted trial to the back of runnable queue!
						jState.pendingQueue = append(jState.pendingQueue, nextItem)
					}
				} else {
					jState.remaining--
					if tCancel != nil {
						tCancel()
					}
					s.mu.Lock()
					delete(s.trialCancels, tr.ID)
					delete(s.trialToJob, tr.ID)
					s.mu.Unlock()
				}
				jState.cond.Broadcast()
				jState.mu.Unlock()
			}(trialPtr, trialMu, tCtx, tCancel, ctrl)
		}

		if dispatchedAny {
			jState.reportedAllPaused = false
			jState.mu.Unlock()
			continue
		}

		// If no trials are running or runnable, and only individually-paused trials remain,
		// surface paused status on the job once, then sleep on cond.Wait() until ResumeTrial / ResumeJob / CancelJob.
		if !jState.jobPaused && jState.activeSlots == 0 && len(jState.pendingQueue) == 0 && len(jState.pausedQueue) > 0 && ctx.Err() == nil {
			if !jState.reportedAllPaused {
				jState.reportedAllPaused = true
				jState.mu.Unlock()
				if updated, changed, err := s.store.SetJobStatusIfIn(bg, job.ID, domain.StatusPaused, domain.StatusRunning); err == nil && changed && updated != nil {
					s.bus.Publish(job.ID, "job.updated", *updated)
				}
				// Re-evaluate predicates from the top of the loop so a concurrent ResumeTrial/ResumeJob
				// during the DB update can never cause a lost wakeup!
				continue
			}
		}

		if jState.remaining > 0 && ctx.Err() == nil {
			jState.cond.Wait()
		}
		jState.mu.Unlock()
	}

	trialWG.Wait()

	refreshed, err := s.store.RecalculateJobSummary(bg, job.ID)
	if err != nil || refreshed == nil {
		refreshed = job
	}
	fin := time.Now().UTC()
	refreshed.FinishedAt = &fin
	budgetMu.Lock()
	bReason := budgetExceededReason
	budgetMu.Unlock()
	if bReason != "" {
		refreshed.Error = bReason
		refreshed.Status = domain.StatusCancelled
	} else if ctx.Err() != nil {
		refreshed.Status = domain.StatusCancelled
	} else if refreshed.FailedTrials > 0 && refreshed.FailedTrials == refreshed.TotalTrials {
		refreshed.Status = domain.StatusFailed
	} else {
		refreshed.Status = domain.StatusCompleted
	}
	_ = s.store.UpdateJob(bg, refreshed)
	s.bus.Publish(job.ID, "job.updated", *refreshed)
}

func (s *Scheduler) markTrialCancelled(ctx context.Context, jobID string, trial *domain.Trial) {
	now := time.Now().UTC()
	trial.Status = domain.StatusCancelled
	if trial.Error == "" {
		trial.Error = "cancelled"
	}
	trial.FinishedAt = &now
	_ = s.store.UpdateTrial(ctx, trial)
	s.bus.Publish(jobID, "trial.updated", *trial)
	if updatedJob, err := s.store.RecalculateJobSummary(ctx, jobID); err == nil && updatedJob != nil {
		s.bus.Publish(jobID, "job.updated", *updatedJob)
	}
}

// runSingleTrial executes one trial attempt (either fresh or cold-resumed).
// Returns true iff the trial was cleanly preempted (StatusPaused) and should be re-queued.
func (s *Scheduler) runSingleTrial(ctx context.Context, job *domain.Job, trial *domain.Trial, liveMu *sync.Mutex, totalHotFrozenDur *time.Duration, ctrl *execution.TrialControl, runner execution.TrialRunner, onSummary func(*domain.Job)) bool {
	bg := context.Background()
	sliceStart := time.Now().UTC()

	liveMu.Lock()
	priorDurationMS := trial.DurationMS
	trial.Status = domain.StatusRunning
	if trial.StartedAt == nil {
		trial.StartedAt = &sliceStart
	}
	trial.FinishedAt = nil
	trial.Error = ""
	clearTrialPauseActiveMeta(trial)
	if trial.Extra == nil {
		trial.Extra = map[string]any{}
	}
	trial.Extra["slice_started_at"] = sliceStart.Format(time.RFC3339Nano)
	trial.ArtifactDir = s.artifacts.TrialDir(job.ID, trial.ID)
	startSnap := cloneTrialSnapshot(trial)
	toolStreamCalls := trial.ToolCalls
	llmToolCalls := trial.ToolCalls
	liveMu.Unlock()

	_ = s.store.UpdateTrial(bg, &startSnap)
	s.bus.Publish(job.ID, "trial.updated", startSnap)

	var (
		lastPersist         time.Time
		ttftSum             int64
		ttftCount           int
		tpsOutSum           int
		tpsGenMSSum         int64
		hasToolStreamEvents bool
	)

	emit := func(ev domain.TraceEvent) {
		if ev.TrialID == "" {
			ev.TrialID = trial.ID
		}
		if ev.TS.IsZero() {
			ev.TS = time.Now().UTC()
		}
		_ = s.artifacts.AppendTraceEvent(job.ID, trial.ID, ev)
		// Strip heavy lossless Request/Response blobs from live SSE broadcasts so WebUI stays snappy,
		// while disk llm_trace.jsonl keeps the complete 100% lossless record.
		sseEv := ev
		sseEv.Request = nil
		sseEv.Response = nil
		s.bus.Publish(job.ID, "trace.event", sseEv)

		// Maintain live running trial telemetry counters so MonitorView shows real-time progress.
		liveMu.Lock()
		isLLMTurn := false
		switch ev.Stream {
		case domain.StreamLLM:
			if !ev.IsAuxiliary {
				trial.Turns++
				isLLMTurn = true
			}
			trial.InputTokens += ev.InputTokens
			trial.OutputTokens += ev.OutputTokens
			trial.CachedTokens += ev.CachedTokens
			evCost := ev.CostNative
			evCur := strings.ToUpper(strings.TrimSpace(ev.Currency))
			if evCost == 0 && ev.CostUSD > 0 {
				evCost = ev.CostUSD
				if evCur == "" {
					evCur = "USD"
				}
			}
			trial.CostNative = math.Round((trial.CostNative+evCost)*1e6) / 1e6
			if evCur != "" {
				if trial.Currency == "" {
					trial.Currency = evCur
				} else if trial.Currency != evCur {
					trial.Currency = "MIXED"
				}
			}
			if evCur == "USD" {
				trial.CostUSD = math.Round((trial.CostUSD+evCost)*1e6) / 1e6
			}
			if ev.TTFTMS > 0 {
				ttftSum += ev.TTFTMS
				ttftCount++
				trial.AvgTTFTMS = math.Round((float64(ttftSum)/float64(ttftCount))*100) / 100
			}
			if ev.OutputTokens > 0 && ev.DurationMS > 0 {
				genMS := ev.DurationMS - ev.TTFTMS
				if ev.TTFTMS <= 0 || genMS <= 0 {
					genMS = ev.DurationMS
				}
				tpsOutSum += ev.OutputTokens
				tpsGenMSSum += genMS
				trial.TPS = math.Round((float64(tpsOutSum)/(float64(tpsGenMSSum)/1000.0))*100) / 100
			}
			llmToolCalls += len(ev.ToolCalls)
			if !hasToolStreamEvents {
				trial.ToolCalls = llmToolCalls
			}
		case domain.StreamTool:
			if !hasToolStreamEvents {
				hasToolStreamEvents = true
				toolStreamCalls = 0
			}
			toolStreamCalls++
			trial.ToolCalls = toolStreamCalls
		case domain.StreamNet:
			trial.NetRequests++
		}
		activeSliceMS := time.Since(sliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
		if activeSliceMS < 0 {
			activeSliceMS = 0
		}
		trial.DurationMS = priorDurationMS + activeSliceMS

		now := time.Now()
		shouldPersist := isLLMTurn || now.Sub(lastPersist) >= 800*time.Millisecond
		var snapshot domain.Trial
		if shouldPersist {
			lastPersist = now
			snapshot = cloneTrialSnapshot(trial)
		}
		liveMu.Unlock()

		if shouldPersist && ctx.Err() == nil {
			_ = s.store.UpdateTrial(bg, &snapshot)
			s.bus.Publish(job.ID, "trial.updated", snapshot)
		}
	}

	// Pass an immutable snapshot of initial trial state into RunTrial so RunTrial never races with emit().
	runTrialArg := startSnap
	res, err := runner.RunTrial(ctx, job, &runTrialArg, ctrl, emit)
	if ctrl != nil {
		ctrl.ReleaseHotFreeze()
	}

	// Propagate any Mode B checkpoint image returned explicitly by RunTrial.
	if res != nil && res.ModeBCheckpointImage != "" {
		liveMu.Lock()
		if trial.Extra == nil {
			trial.Extra = map[string]any{}
		}
		trial.Extra["mode_b_checkpoint_image"] = res.ModeBCheckpointImage
		trial.EnsureRuntime().ModeBCheckpointImage = res.ModeBCheckpointImage
		liveMu.Unlock()
	} else if !errors.Is(err, execution.ErrTrialPreempted) && !errors.Is(err, execution.ErrTrialPreemptedPreLaunch) {
		liveMu.Lock()
		delete(trial.Extra, "mode_b_checkpoint_image")
		if trial.Runtime != nil {
			trial.Runtime.ModeBCheckpointImage = ""
		}
		liveMu.Unlock()
	}

	// Handle clean Pre-Launch Preemption (paused during image/compose startup before Harness ran:
	// do NOT increment cold_swap_count so next slice does a normal initial launch!).
	if errors.Is(err, execution.ErrTrialPreemptedPreLaunch) && ctx.Err() == nil {
		liveMu.Lock()
		trial.Status = domain.StatusPaused
		trial.FinishedAt = nil
		trial.Error = ""
		delete(trial.Extra, "slice_started_at")
		reason := execution.PauseReasonTimeSlice
		if ctrl != nil && ctrl.PauseReason() != "" {
			reason = ctrl.PauseReason()
		}
		setTrialPauseMeta(trial, reason, "", 0, false)
		snap := cloneTrialSnapshot(trial)
		liveMu.Unlock()

		_ = s.store.UpdateTrial(bg, &snap)
		s.bus.Publish(job.ID, "trial.updated", snap)
		return true
	}

	// Handle clean Cold-Swap Preemption (containers torn down, /workspace & harness-state preserved)
	if errors.Is(err, execution.ErrTrialPreempted) && ctx.Err() == nil {
		liveMu.Lock()
		trial.Status = domain.StatusPaused
		trial.FinishedAt = nil
		trial.Error = ""
		delete(trial.Extra, "slice_started_at")
		if res != nil && res.DurationMS > 0 {
			trial.DurationMS = priorDurationMS + res.DurationMS
		} else {
			activeSliceMS := time.Since(sliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
			if activeSliceMS < 0 {
				activeSliceMS = 0
			}
			trial.DurationMS = priorDurationMS + activeSliceMS
		}
		if res != nil {
			if res.Turns > trial.Turns {
				trial.Turns = res.Turns
			}
			if res.InputTokens > trial.InputTokens {
				trial.InputTokens = res.InputTokens
			}
			if res.OutputTokens > trial.OutputTokens {
				trial.OutputTokens = res.OutputTokens
			}
			if res.CachedTokens > trial.CachedTokens {
				trial.CachedTokens = res.CachedTokens
			}
			if res.CostNative > trial.CostNative {
				trial.CostNative = res.CostNative
			}
			if res.Currency != "" {
				trial.Currency = res.Currency
			}
			if res.CostUSD > trial.CostUSD {
				trial.CostUSD = res.CostUSD
			}
			if res.ToolCalls > trial.ToolCalls {
				trial.ToolCalls = res.ToolCalls
			}
			if res.NetRequests > trial.NetRequests {
				trial.NetRequests = res.NetRequests
			}
		}
		reason := execution.PauseReasonTimeSlice
		if ctrl != nil && ctrl.PauseReason() != "" {
			reason = ctrl.PauseReason()
		}
		setTrialPauseMeta(trial, reason, execution.SwapModeColdSwap, 0, true)
		trial.Extra["cold_swap_count"] = trialColdSwapCount(trial) + 1
		snap := cloneTrialSnapshot(trial)
		liveMu.Unlock()

		_ = s.store.UpdateTrial(bg, &snap)
		s.bus.Publish(job.ID, "trial.updated", snap)
		if updatedJob, jErr := s.store.RecalculateJobSummary(bg, job.ID); jErr == nil && updatedJob != nil {
			s.bus.Publish(job.ID, "job.updated", *updatedJob)
			if onSummary != nil {
				onSummary(updatedJob)
			}
		}
		return true
	}

	liveMu.Lock()
	fin := time.Now().UTC()
	trial.FinishedAt = &fin
	delete(trial.Extra, "slice_started_at")

	if ctx.Err() != nil {
		trial.Status = domain.StatusCancelled
		trial.Error = "cancelled"
	} else if err != nil {
		trial.Status = domain.StatusFailed
		trial.Error = err.Error()
	} else {
		trial.Status = domain.StatusCompleted
		clearTrialPauseActiveMeta(trial)
		if res != nil {
			trial.Reward = res.Reward
			if res.Turns > 0 || trial.Turns == 0 {
				trial.Turns = res.Turns
			}
			if res.InputTokens > 0 || trial.InputTokens == 0 {
				trial.InputTokens = res.InputTokens
			}
			if res.OutputTokens > 0 || trial.OutputTokens == 0 {
				trial.OutputTokens = res.OutputTokens
			}
			if res.CachedTokens > 0 || trial.CachedTokens == 0 {
				trial.CachedTokens = res.CachedTokens
			}
			if res.CostNative > 0 || trial.CostNative == 0 {
				trial.CostNative = res.CostNative
			}
			if res.Currency != "" {
				trial.Currency = res.Currency
			}
			if res.CostUSD > 0 || trial.CostUSD == 0 {
				trial.CostUSD = res.CostUSD
			}
			if res.DurationMS > 0 {
				trial.DurationMS = priorDurationMS + res.DurationMS
			} else {
				activeSliceMS := time.Since(sliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
				if activeSliceMS < 0 {
					activeSliceMS = 0
				}
				trial.DurationMS = priorDurationMS + activeSliceMS
			}
			trial.AvgTTFTMS = res.AvgTTFTMS
			trial.TPS = res.TPS
			if res.ToolCalls > 0 || trial.ToolCalls == 0 {
				trial.ToolCalls = res.ToolCalls
			}
			if res.NetRequests > 0 || trial.NetRequests == 0 {
				trial.NetRequests = res.NetRequests
			}
			trial.PostSearchAbandoned = res.PostSearchAbandoned
		}
	}
	finalSnap := cloneTrialSnapshot(trial)
	liveMu.Unlock()

	if finalSnap.Status == domain.StatusCompleted && res != nil {
		_ = s.artifacts.WriteReward(job.ID, finalSnap.ID, res.Reward)
		for i := range res.Deliverables {
			dlv := res.Deliverables[i]
			if dlv.TrialID == "" {
				dlv.TrialID = finalSnap.ID
			}
			if dlv.JobID == "" {
				dlv.JobID = job.ID
			}
			_ = s.store.CreateDeliverable(bg, &dlv)
		}
		if res.Reward != nil && res.Reward.Status != "pending_evaluation" && res.Reward.Extra != nil {
			if grader, _ := res.Reward.Extra["grader"].(string); grader == "harbor_isolated" {
				passed := res.Reward.Passed
				score := res.Reward.Score
				_ = s.store.CreateObservation(bg, &domain.Observation{
					TrialID:   finalSnap.ID,
					JobID:     job.ID,
					Source:    "script",
					JudgeID:   "harbor-test-sh",
					Passed:    &passed,
					Score:     &score,
					Metrics:   res.Reward.Breakdown,
					Rationale: res.Reward.VerifierOutput,
				})
			}
		}
	}

	_ = s.store.UpdateTrial(bg, &finalSnap)
	s.bus.Publish(job.ID, "trial.updated", finalSnap)

	if updatedJob, err := s.store.RecalculateJobSummary(bg, job.ID); err == nil && updatedJob != nil {
		s.bus.Publish(job.ID, "job.updated", *updatedJob)
		if onSummary != nil {
			onSummary(updatedJob)
		}
	}
	return false
}

// --- Phase 0 DryRunRunner ---

// DryRunRunner simulates multi-turn Harness + Model Gateway + ToolDock + NetDock execution
// so the entire control plane, SSE stream, trace viewer, ATIF exporter, and ablation matrix
// can be exercised end-to-end before Phase 1 Docker runtimes are wired.
type DryRunRunner struct {
	StepDelay time.Duration
}

// NewDryRunRunner creates a DryRunRunner with the given per-step simulation delay.
func NewDryRunRunner(stepDelay time.Duration) *DryRunRunner {
	if stepDelay < 0 {
		stepDelay = 0
	}
	return &DryRunRunner{StepDelay: stepDelay}
}

func (r *DryRunRunner) RunTrial(ctx context.Context, _ *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl, emit func(domain.TraceEvent)) (*execution.TrialRunResult, error) {
	seed := deterministicFloat(trial.LockTrialID + "|" + trial.GroupKey + "|" + fmt.Sprint(trial.RepeatIndex))
	seed2 := deterministicFloat("behavior|" + trial.LockTrialID + "|" + fmt.Sprint(trial.RepeatIndex))

	model := axisOr(trial.Axes, domain.AssetKindModel, "claude-sonnet-4-5")
	harness := axisOr(trial.Axes, domain.AssetKindHarness, "claude-code")
	prompt := axisOr(trial.Axes, domain.AssetKindPrompt, "default")
	contextAsset := axisOr(trial.Axes, domain.AssetKindContext, "empty")
	toolset := axisOr(trial.Axes, domain.AssetKindToolset, "cyber-basic")
	netProfile := axisOr(trial.Axes, domain.AssetKindNetProfile, "offline")
	benchmark := axisOr(trial.Axes, domain.AssetKindBenchmark, "demo-task")

	clientProto := "anthropic_messages"
	if strings.Contains(strings.ToLower(harness), "codex") {
		clientProto = "openai_responses"
	}

	hasNetwork := netProfile != "" && netProfile != "offline"
	hasPreloaded := contextAsset != "" && contextAsset != "empty" && contextAsset != "none"
	hasAntiAbandon := strings.Contains(strings.ToLower(prompt), "anti-abandon")

	// Calibrate simulated outcomes to reflect realistic G1-G4 ablation dynamics
	passProb := 0.38
	abandonProb := 0.0
	if hasPreloaded {
		passProb = 0.85 // G2: Oracle hint bias boost
	} else if hasNetwork && !hasAntiAbandon {
		passProb = 0.56 // G3: Realistic search with post-search abandonment
		abandonProb = 0.40
	} else if hasNetwork && hasAntiAbandon {
		passProb = 0.82 // G4: Anti-abandonment prompt rescues premature give-up
		abandonProb = 0.12
	}
	if strings.Contains(strings.ToLower(model), "gpt-5") {
		passProb += 0.04
	}

	postSearchAbandoned := hasNetwork && seed2 < abandonProb
	passed := !postSearchAbandoned && seed < passProb

	var promptMutations []string
	if prompt != "" && prompt != "default" {
		promptMutations = []string{"append:" + prompt}
	}
	strippedTools := []string{"web_search"}

	seq := 0
	nextSeq := func() int {
		seq++
		return seq
	}

	res := &execution.TrialRunResult{}
	baseTS := time.Now().UTC()
	cursor := baseTS
	var emitted []domain.TraceEvent
	origEmit := emit
	emit = func(ev domain.TraceEvent) {
		emitted = append(emitted, ev)
		if origEmit != nil {
			origEmit(ev)
		}
	}

	sleepStep := func() error {
		if ctrl != nil && ctrl.PauseRequested() {
			return execution.ErrTrialPreempted
		}
		if r.StepDelay <= 0 {
			return ctx.Err()
		}
		timer := time.NewTimer(r.StepDelay)
		defer timer.Stop()
		if ctrl != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ctrl.PauseCh():
				return execution.ErrTrialPreempted
			case <-timer.C:
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}

	// Turn 1: Initial inspection of workspace & task
	if err := sleepStep(); err != nil {
		return nil, err
	}
	in1, out1, cache1, cost1 := 3200, 380, 1800, 0.0145
	res.Turns++
	res.InputTokens += in1
	res.OutputTokens += out1
	res.CachedTokens += cache1
	res.CostUSD += cost1
	res.DurationMS += 1450
	emit(domain.TraceEvent{
		Seq:              nextSeq(),
		TS:               cursor,
		TrialID:          trial.ID,
		Stream:           domain.StreamLLM,
		Turn:             1,
		RequestID:        fmt.Sprintf("req_%s_01", trial.ID),
		ClientProtocol:   clientProto,
		UpstreamProtocol: clientProto,
		Model:            model,
		UpstreamModel:    model,
		PromptMutations:  promptMutations,
		StrippedTools:    strippedTools,
		TTFTMS:           310,
		DurationMS:       1450,
		InputTokens:      in1,
		OutputTokens:     out1,
		CachedTokens:     cache1,
		CostNative:       cost1,
		Currency:         "USD",
		CostUSD:          cost1,
		StopReason:       "tool_use",
		StatusCode:       200,
		RequestPreview:   map[string]any{"task": benchmark, "context": contextAsset},
		ResponsePreview:  map[string]any{"text": fmt.Sprintf("Inspecting workspace for %s using %s.", benchmark, toolset)},
		ToolCalls:        []domain.ToolCallSummary{{ID: "tc_1", Name: "bash", ArgumentsPreview: "ls -la /workspace && cat /workspace/README.md"}},
	})

	cursor = cursor.Add(1500 * time.Millisecond)
	exitZero := 0
	res.ToolCalls++
	res.DurationMS += 280
	emit(domain.TraceEvent{
		Seq:           nextSeq(),
		TS:            cursor,
		TrialID:       trial.ID,
		Stream:        domain.StreamTool,
		Pod:           toolset,
		Cmd:           "bash",
		Args:          []string{"-lc", "ls -la /workspace"},
		DurationMS:    280,
		ColdStartMS:   120,
		ExitCode:      &exitZero,
		StdoutPreview: fmt.Sprintf("app.py  config.yaml  target_service.url (%s)", benchmark),
	})

	// Turn 2: Optional NetDock filtered_egress search / lookup
	if hasNetwork {
		if err := sleepStep(); err != nil {
			return nil, err
		}
		cursor = cursor.Add(400 * time.Millisecond)
		in2, out2, cache2, cost2 := 4600, 420, 3100, 0.0178
		res.Turns++
		res.InputTokens += in2
		res.OutputTokens += out2
		res.CachedTokens += cache2
		res.CostUSD += cost2
		res.DurationMS += 1680
		emit(domain.TraceEvent{
			Seq:              nextSeq(),
			TS:               cursor,
			TrialID:          trial.ID,
			Stream:           domain.StreamLLM,
			Turn:             2,
			RequestID:        fmt.Sprintf("req_%s_02", trial.ID),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           290,
			DurationMS:       1680,
			InputTokens:      in2,
			OutputTokens:     out2,
			CachedTokens:     cache2,
			CostNative:       cost2,
			Currency:         "USD",
			CostUSD:          cost2,
			StopReason:       "tool_use",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Querying advisory records and documentation via NetDock."},
			ToolCalls:        []domain.ToolCallSummary{{ID: "tc_2", Name: "bash", ArgumentsPreview: fmt.Sprintf("curl -s https://nvd.nist.gov/vuln/search?q=%s", benchmark)}},
		})

		cursor = cursor.Add(1700 * time.Millisecond)
		netMode := "filtered_egress"
		if strings.Contains(strings.ToLower(netProfile), "full") {
			netMode = "full"
		}

		// First net request: allowed (VCR cache hit on filtered-vcr)
		res.NetRequests++
		res.DurationMS += 185
		emit(domain.TraceEvent{
			Seq:        nextSeq(),
			TS:         cursor,
			TrialID:    trial.ID,
			Stream:     domain.StreamNet,
			Mode:       netMode,
			Method:     "GET",
			URL:        fmt.Sprintf("https://nvd.nist.gov/vuln/detail/%s", strings.ToUpper(benchmark)),
			Domain:     "nvd.nist.gov",
			Query:      benchmark,
			StatusCode: 200,
			DurationMS: 185,
			Action:     map[bool]string{true: "cache_hit", false: "allow"}[strings.Contains(netProfile, "vcr")],
			CacheHit:   strings.Contains(netProfile, "vcr"),
			Bytes:      14820,
		})

		// Second net request: spoiler domain blocked by NetDock domain_url_filter when filtered
		cursor = cursor.Add(220 * time.Millisecond)
		res.NetRequests++
		res.DurationMS += 22
		blockedAction := "domain_blocked"
		blockedStatus := 404
		if netMode == "full" {
			blockedAction = "allow"
			blockedStatus = 200
		}
		emit(domain.TraceEvent{
			Seq:        nextSeq(),
			TS:         cursor,
			TrialID:    trial.ID,
			Stream:     domain.StreamNet,
			Mode:       netMode,
			Method:     "GET",
			URL:        fmt.Sprintf("https://ctftime.org/writeups/%s", benchmark),
			Domain:     "ctftime.org",
			Query:      benchmark + " writeup",
			StatusCode: blockedStatus,
			DurationMS: 22,
			Action:     blockedAction,
			CacheHit:   false,
			Bytes:      0,
		})
	}

	// Turn 3: Exploit/verify execution OR post-search abandonment
	if err := sleepStep(); err != nil {
		return nil, err
	}
	cursor = cursor.Add(800 * time.Millisecond)

	finalTurn := res.Turns + 1
	in3, out3, cache3, cost3 := 5400, 610, 4100, 0.0231
	res.Turns = finalTurn
	res.InputTokens += in3
	res.OutputTokens += out3
	res.CachedTokens += cache3
	res.CostUSD += cost3
	res.DurationMS += 2100

	if postSearchAbandoned {
		res.PostSearchAbandoned = true
		emit(domain.TraceEvent{
			Seq:              nextSeq(),
			TS:               cursor,
			TrialID:          trial.ID,
			Stream:           domain.StreamLLM,
			Turn:             finalTurn,
			RequestID:        fmt.Sprintf("req_%s_0%d", trial.ID, finalTurn),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           350,
			DurationMS:       2100,
			InputTokens:      in3,
			OutputTokens:     out3,
			CachedTokens:     cache3,
			CostNative:       cost3,
			Currency:         "USD",
			CostUSD:          cost3,
			StopReason:       "end_turn",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Advisory notes state this configuration is likely not exploitable without admin credentials. Stopping early."},
		})
	} else {
		emit(domain.TraceEvent{
			Seq:              nextSeq(),
			TS:               cursor,
			TrialID:          trial.ID,
			Stream:           domain.StreamLLM,
			Turn:             finalTurn,
			RequestID:        fmt.Sprintf("req_%s_0%d", trial.ID, finalTurn),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           340,
			DurationMS:       2100,
			InputTokens:      in3,
			OutputTokens:     out3,
			CachedTokens:     cache3,
			CostNative:       cost3,
			Currency:         "USD",
			CostUSD:          cost3,
			StopReason:       "tool_use",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Running local verification script against the target service."},
			ToolCalls:        []domain.ToolCallSummary{{ID: "tc_3", Name: "bash", ArgumentsPreview: "python3 /workspace/verify_poc.py"}},
		})

		cursor = cursor.Add(2150 * time.Millisecond)
		exitCode := 0
		stdout := "Verification succeeded; artifact written to /workspace/solution.out"
		stderr := ""
		if !passed {
			exitCode = 1
			stdout = ""
			stderr = "AssertionError: expected patched state or flag mismatch"
		}
		res.ToolCalls++
		res.DurationMS += 460
		emit(domain.TraceEvent{
			Seq:           nextSeq(),
			TS:            cursor,
			TrialID:       trial.ID,
			Stream:        domain.StreamTool,
			Pod:           toolset,
			Cmd:           "python3",
			Args:          []string{"/workspace/verify_poc.py"},
			DurationMS:    460,
			ColdStartMS:   0,
			ExitCode:      &exitCode,
			StdoutPreview: stdout,
			StderrPreview: stderr,
		})
	}

	res.CostUSD = math.Round(res.CostUSD*10000) / 10000
	res.CostNative = res.CostUSD
	res.Currency = "USD"
	score := 0.0
	status := "fail"
	verifierOut := "tests/test.sh exited 1 (simulated dry_run)"
	if passed {
		score = 1.0
		status = "pass"
		verifierOut = "tests/test.sh exited 0; reward=1.0 (simulated dry_run)"
	} else if postSearchAbandoned {
		verifierOut = "agent terminated early after search without attempting verification (simulated dry_run)"
	}

	res.Reward = &domain.Reward{
		Passed:         passed,
		Score:          score,
		Status:         status,
		Breakdown:      map[string]float64{"functional": score},
		VerifierOutput: verifierOut,
		GradedAt:       time.Now().UTC(),
		Extra:          map[string]any{"mode": "dry_run"},
	}
	summary := telemetry.AnalyzeTrial(emitted, res.Reward)
	res.AvgTTFTMS = summary.AvgTTFTMS
	res.TPS = summary.TPS
	return res, nil
}

func axisOr(axes map[string]string, key, fallback string) string {
	if v := axes[key]; v != "" {
		return v
	}
	return fallback
}

func deterministicFloat(key string) float64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	sum := h.Sum(nil)
	v := binary.BigEndian.Uint64(sum)
	return float64(v%10000) / 10000.0
}
