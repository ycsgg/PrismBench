package api

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/store"
)

// AutoJudgeHook is an optional callback invoked asynchronously after a Trial completes
// when the benchmark's EvaluationSpec declares auto-triggered LLM judge evaluators.
type AutoJudgeHook func(job *domain.Job, trial *domain.Trial, evalSpec *domain.EvaluationSpec)

// Scheduler coordinates concurrent Trial execution, round-robin time-slicing,
// cooperative cold-swap / hot-freeze pause-resume, cancellation, persistence, and SSE broadcasting.
type Scheduler struct {
	store         *store.Store
	artifacts     *store.ArtifactStore
	bus           *EventBus
	runners       map[string]execution.TrialRunner
	defaultOp     string
	autoJudgeHook AutoJudgeHook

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
	adopt         bool                    // true when adopting an already-running container across prismd reload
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
	jobCtx            context.Context
	jobPaused          bool
	detachingForReload bool
	reportedAllPaused  bool
	dispatchLoopTicks atomic.Int64
	userPausedTrials  map[string]bool
	cancelledTrials   map[string]bool
	retryingTrials    map[string]bool
	trialCtxs         map[string]context.Context
	trialCancels      map[string]context.CancelFunc
	pendingQueue      []*scheduledTrial
	pausedQueue       []*scheduledTrial
	running           map[string]*runningTrialEntry
	concurrency       int // 0 = unlimited, >0 = max concurrent slots, <0 = uninitialized
	activeSlots       int
	inFlight          int
	remaining         int
	frozenMem         *execution.FrozenMemoryTracker
}

func newJobRuntimeState(jobID string, jobCtx context.Context, trials []domain.Trial, maxPausedMemMB int) *jobRuntimeState {
	st := &jobRuntimeState{
		jobID:            jobID,
		jobCtx:           jobCtx,
		userPausedTrials: make(map[string]bool),
		cancelledTrials:  make(map[string]bool),
		retryingTrials:   make(map[string]bool),
		trialCtxs:        make(map[string]context.Context, len(trials)),
		trialCancels:     make(map[string]context.CancelFunc, len(trials)),
		pendingQueue:     make([]*scheduledTrial, 0, len(trials)),
		running:          make(map[string]*runningTrialEntry),
		concurrency:      -1,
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

// SetAutoJudgeHook registers an optional asynchronous hook invoked when a completed trial's
// benchmark EvaluationSpec declares auto-triggered llm_judge evaluators.
func (s *Scheduler) SetAutoJudgeHook(fn AutoJudgeHook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autoJudgeHook = fn
}

// Enqueue launches asynchronous execution of job's trials.
// It copies the Job and Trials slice so callers can safely serialize them concurrently.
func (s *Scheduler) Enqueue(job *domain.Job, trials []domain.Trial) {
	ctx, cancel := context.WithCancel(context.Background())

	jobCopy := *job
	trialsCopy := make([]domain.Trial, len(trials))
	copy(trialsCopy, trials)

	doneCh := make(chan struct{})

	maxPausedMB := 0
	if jobCopy.Manifest != nil {
		maxPausedMB = jobCopy.Manifest.Preemption.MaxPausedMemoryMB
	}
	jState := newJobRuntimeState(jobCopy.ID, ctx, trialsCopy, maxPausedMB)

	s.mu.Lock()
	s.cancels[jobCopy.ID] = cancel
	s.jobStates[jobCopy.ID] = jState
	s.jobDone[jobCopy.ID] = doneCh
	for _, tr := range trialsCopy {
		tCtx, tCancel := context.WithCancel(ctx)
		jState.trialCtxs[tr.ID] = tCtx
		jState.trialCancels[tr.ID] = tCancel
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
			jState.mu.Lock()
			cancelsCopy := make(map[string]context.CancelFunc, len(jState.trialCancels))
			for tid, tCancel := range jState.trialCancels {
				cancelsCopy[tid] = tCancel
			}
			jState.mu.Unlock()
			for tid, tCancel := range cancelsCopy {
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
		s.executeJob(ctx, cancel, &jobCopy, jState, runner)
	}()
}

// DetachForReload cleanly detaches all active jobs and running Docker trials so prismd
// can exit and be replaced by a new binary without stopping or killing any running containers.
// Returns the number of jobs detached.
func (s *Scheduler) DetachForReload() int {
	s.mu.Lock()
	states := make([]*jobRuntimeState, 0, len(s.jobStates))
	for _, st := range s.jobStates {
		states = append(states, st)
	}
	s.mu.Unlock()

	for _, jState := range states {
		jState.mu.Lock()
		jState.detachingForReload = true
		for _, entry := range jState.running {
			if entry != nil && entry.ctrl != nil {
				entry.ctrl.RequestDetach()
			}
		}
		jState.cond.Broadcast()
		jState.mu.Unlock()
	}
	s.Wait()
	return len(states)
}

// AdoptDetachedJobs scans SQLite on startup for running jobs that were detached during a
// zero-downtime prismd reload, reattaching workers to their live containers and re-queueing
// any remaining pending/paused trials.
func (s *Scheduler) AdoptDetachedJobs(ctx context.Context) (adoptedJobs int, adoptedTrials int, err error) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return 0, 0, err
	}
	for i := range jobs {
		j := jobs[i]
		if j.Status != domain.StatusRunning {
			continue
		}
		trials, lErr := s.store.ListTrialsByJob(ctx, j.ID)
		if lErr != nil {
			continue
		}
		var adopting, pending, paused []domain.Trial
		allRunningDetached := true
		for _, tr := range trials {
			switch tr.Status {
			case domain.StatusRunning:
				if tr.Runtime == nil || !tr.Runtime.DetachedForReload {
					allRunningDetached = false
				} else {
					adopting = append(adopting, tr)
				}
			case domain.StatusPending:
				pending = append(pending, tr)
			case domain.StatusPaused:
				paused = append(paused, tr)
			}
		}
		if !allRunningDetached || len(adopting) == 0 {
			continue
		}

		// Build queue: adopting live trials FIRST, then time-slice paused trials, then pending trials.
		// Individually user-paused trials stay in pausedQueue.
		var runnable []domain.Trial
		runnable = append(runnable, adopting...)
		var userPaused []domain.Trial
		for _, tr := range paused {
			if tr.Runtime != nil && tr.Runtime.PausedReason == execution.PauseReasonUserTrial {
				userPaused = append(userPaused, tr)
			} else {
				runnable = append(runnable, tr)
			}
		}
		runnable = append(runnable, pending...)

		allScheduled := make([]domain.Trial, 0, len(runnable)+len(userPaused))
		allScheduled = append(allScheduled, runnable...)
		allScheduled = append(allScheduled, userPaused...)

		// ListJobs omits Manifest/ExperimentYAML for list-view lean payloads; reload full Job
		// so adopted jobs preserve their Manifest.Concurrency, Preemption, and JobBudget.
		jobCopy := j
		if fullJob, gErr := s.store.GetJob(ctx, j.ID); gErr == nil && fullJob != nil {
			jobCopy = *fullJob
		}
		jobCtx, jobCancel := context.WithCancel(context.Background())
		doneCh := make(chan struct{})
		maxPausedMB := 0
		if jobCopy.Manifest != nil {
			maxPausedMB = jobCopy.Manifest.Preemption.MaxPausedMemoryMB
		}
		jState := newJobRuntimeState(jobCopy.ID, jobCtx, nil, maxPausedMB)
		jState.remaining = len(allScheduled)
		for _, tr := range adopting {
			jState.pendingQueue = append(jState.pendingQueue, &scheduledTrial{trial: tr, adopt: true})
		}
		for _, tr := range runnable[len(adopting):] {
			jState.pendingQueue = append(jState.pendingQueue, &scheduledTrial{trial: tr})
		}
		for _, tr := range userPaused {
			jState.userPausedTrials[tr.ID] = true
			jState.pausedQueue = append(jState.pausedQueue, &scheduledTrial{trial: tr})
		}

		s.mu.Lock()
		s.cancels[jobCopy.ID] = jobCancel
		s.jobStates[jobCopy.ID] = jState
		s.jobDone[jobCopy.ID] = doneCh
		for _, tr := range allScheduled {
			tCtx, tCancel := context.WithCancel(jobCtx)
			jState.trialCtxs[tr.ID] = tCtx
			jState.trialCancels[tr.ID] = tCancel
			s.trialCancels[tr.ID] = tCancel
			s.trialToJob[tr.ID] = jobCopy.ID
		}
		runner := s.runners[jobCopy.Mode]
		if runner == nil {
			runner = s.runners[s.defaultOp]
		}
		s.mu.Unlock()

		s.wg.Add(1)
		go func(jc domain.Job, st *jobRuntimeState, r execution.TrialRunner, jCtx context.Context, jCancel context.CancelFunc, done chan struct{}) {
			defer s.wg.Done()
			defer func() {
				st.mu.Lock()
				cancelsCopy := make(map[string]context.CancelFunc, len(st.trialCancels))
				for tid, tc := range st.trialCancels {
					cancelsCopy[tid] = tc
				}
				st.mu.Unlock()
				for tid, tc := range cancelsCopy {
					tc()
					s.mu.Lock()
					delete(s.trialCancels, tid)
					delete(s.trialToJob, tid)
					s.mu.Unlock()
				}
				jCancel()
				s.mu.Lock()
				delete(s.cancels, jc.ID)
				delete(s.jobStates, jc.ID)
				if s.jobDone[jc.ID] == done {
					delete(s.jobDone, jc.ID)
				}
				s.mu.Unlock()
				close(done)
			}()
			s.executeJob(jCtx, jCancel, &jc, st, r)
		}(jobCopy, jState, runner, jobCtx, jobCancel, doneCh)

		adoptedJobs++
		adoptedTrials += len(adopting)
	}
	return adoptedJobs, adoptedTrials, nil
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
		return nil, fmt.Errorf("job %q: %w", jobID, ErrJobNotActive)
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
// Supports both in-memory paused jobs and durable cold-swapped paused jobs surviving a prismd restart.
func (s *Scheduler) ResumeJob(ctx context.Context, jobID string) (*domain.Job, error) {
	s.mu.Lock()
	jState := s.jobStates[jobID]
	s.mu.Unlock()
	if jState == nil {
		job, err := s.store.GetJob(ctx, jobID)
		if err != nil || job == nil {
			return job, err
		}
		if job.Status != domain.StatusPaused {
			return nil, fmt.Errorf("job %q: %w", jobID, ErrJobNotActive)
		}
		trials, err := s.store.ListTrialsByJob(ctx, jobID)
		if err != nil {
			return nil, err
		}
		var pausedTrials, pendingTrials []domain.Trial
		for _, tr := range trials {
			switch tr.Status {
			case domain.StatusPaused:
				pausedTrials = append(pausedTrials, tr)
			case domain.StatusPending:
				pendingTrials = append(pendingTrials, tr)
			}
		}
		resumable := make([]domain.Trial, 0, len(pausedTrials)+len(pendingTrials))
		resumable = append(resumable, pausedTrials...)
		resumable = append(resumable, pendingTrials...)
		if len(resumable) == 0 {
			refreshed, rErr := s.store.RecalculateJobSummary(ctx, jobID)
			if rErr != nil || refreshed == nil {
				refreshed = job
			}
			now := time.Now().UTC()
			refreshed.FinishedAt = &now
			if refreshed.FailedTrials > 0 && refreshed.FailedTrials == refreshed.TotalTrials {
				refreshed.Status = domain.StatusFailed
			} else {
				refreshed.Status = domain.StatusCompleted
			}
			_ = s.store.UpdateJob(ctx, refreshed)
			s.bus.Publish(jobID, "job.updated", *refreshed)
			return refreshed, nil
		}
		updated, changed, err := s.store.SetJobStatusIfIn(ctx, jobID, domain.StatusRunning, domain.StatusPaused)
		if err != nil {
			return nil, err
		}
		if !changed || updated == nil {
			return updated, nil
		}
		s.bus.Publish(jobID, "job.updated", *updated)
		s.Enqueue(updated, resumable)
		return updated, nil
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
	if isTerminalTrialStatus(trial.Status) {
		return nil, fmt.Errorf("trial %q (%s): %w", trialID, trial.Status, ErrTrialTerminal)
	}

	s.mu.Lock()
	jState := s.jobStates[trial.JobID]
	s.mu.Unlock()
	if jState == nil {
		return nil, fmt.Errorf("job %q for trial %q: %w", trial.JobID, trialID, ErrJobNotActive)
	}

	var queuedSnap *domain.Trial
	jState.mu.Lock()
	jState.userPausedTrials[trialID] = true
	if entry, isRunning := jState.running[trialID]; isRunning {
		entry.ctrl.RequestPause(execution.PauseReasonUserTrial)
	} else if item, ok := removeScheduledByID(&jState.pendingQueue, trialID); ok {
		item.trial.Status = domain.StatusPaused
		var existingMem int
		var existingSwap string
		if item.trial.Runtime != nil {
			existingMem = item.trial.Runtime.FrozenMemoryMB
			existingSwap = item.trial.Runtime.SwapMode
		}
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
	if isTerminalTrialStatus(trial.Status) {
		return nil, fmt.Errorf("trial %q (%s): %w", trialID, trial.Status, ErrTrialTerminal)
	}

	s.mu.Lock()
	jState := s.jobStates[trial.JobID]
	s.mu.Unlock()
	if jState == nil {
		if job, jErr := s.store.GetJob(ctx, trial.JobID); jErr == nil && job != nil && job.Status == domain.StatusPaused {
			return nil, fmt.Errorf("job %q: %w; resume the job first", trial.JobID, ErrJobPaused)
		}
		return nil, fmt.Errorf("job %q for trial %q: %w", trial.JobID, trialID, ErrJobNotActive)
	}

	jState.mu.Lock()
	if jState.jobPaused {
		jState.mu.Unlock()
		return nil, fmt.Errorf("job %q: %w; resume the job first", trial.JobID, ErrJobPaused)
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

// RetryTrial resets a single terminal trial (completed, failed, or cancelled) back to pending
// and re-schedules it — working seamlessly whether the parent job is finished OR still running/paused.
func (s *Scheduler) RetryTrial(ctx context.Context, trialID string) (*domain.Job, *domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return nil, trial, err
	}
	if trial.Status != domain.StatusCompleted && trial.Status != domain.StatusFailed && trial.Status != domain.StatusCancelled {
		return nil, nil, fmt.Errorf("trial %q (status=%s): %w", trialID, trial.Status, ErrTrialActive)
	}

	job, err := s.store.GetJob(ctx, trial.JobID)
	if err != nil {
		return nil, nil, err
	}
	if job == nil {
		return nil, nil, fmt.Errorf("job %q: %w", trial.JobID, ErrNotFound)
	}

	// Check if parent job currently has an active scheduler loop.
	s.mu.Lock()
	jState := s.jobStates[trial.JobID]
	s.mu.Unlock()

	injectedIntoActive := false
	if jState != nil {
		jState.mu.Lock()
		_, isRunning := jState.running[trialID]
		alreadyQueued := hasScheduledByID(jState.pendingQueue, trialID) || hasScheduledByID(jState.pausedQueue, trialID)
		alreadyRetrying := jState.retryingTrials[trialID]
		if isRunning || alreadyQueued || alreadyRetrying {
			jState.mu.Unlock()
			return nil, nil, fmt.Errorf("trial %q: %w", trialID, ErrTrialActive)
		}
		if jState.remaining > 0 && jState.jobCtx != nil && jState.jobCtx.Err() == nil {
			// Reserve slot so executeJob cannot exit while we reset SQLite & artifacts.
			jState.retryingTrials[trialID] = true
			jState.remaining++
			injectedIntoActive = true
		}
		jState.mu.Unlock()
	}

	if injectedIntoActive {
		resetTrial, rErr := s.store.ResetTrialForRetry(ctx, trialID)
		if rErr != nil || resetTrial == nil {
			jState.mu.Lock()
			delete(jState.retryingTrials, trialID)
			jState.remaining--
			jState.cond.Broadcast()
			jState.mu.Unlock()
			if rErr != nil {
				return nil, nil, fmt.Errorf("reset trial %q: %w", trialID, rErr)
			}
			return nil, nil, nil
		}
		if s.artifacts != nil {
			if rmErr := s.artifacts.RemoveTrialDir(job.ID, resetTrial.ID); rmErr != nil {
				jState.mu.Lock()
				delete(jState.retryingTrials, trialID)
				jState.remaining--
				jState.cond.Broadcast()
				jState.mu.Unlock()
				return nil, nil, fmt.Errorf("clean previous trial dir %q: %w", resetTrial.ID, rmErr)
			}
		}
		tCtx, tCancel := context.WithCancel(jState.jobCtx)
		s.mu.Lock()
		s.trialCancels[resetTrial.ID] = tCancel
		s.trialToJob[resetTrial.ID] = job.ID
		s.mu.Unlock()

		jState.mu.Lock()
		delete(jState.retryingTrials, trialID)
		delete(jState.cancelledTrials, trialID)
		delete(jState.userPausedTrials, trialID)
		jState.reportedAllPaused = false
		jState.trialCtxs[resetTrial.ID] = tCtx
		jState.trialCancels[resetTrial.ID] = tCancel
		jState.pendingQueue = append(jState.pendingQueue, &scheduledTrial{trial: *resetTrial})
		isPaused := jState.jobPaused
		jState.cond.Broadcast()
		jState.mu.Unlock()

		s.bus.Publish(job.ID, "trial.updated", *resetTrial)
		refreshed, err := s.store.RecalculateJobSummary(ctx, job.ID)
		if err != nil {
			return nil, nil, err
		}
		if refreshed == nil {
			refreshed = job
		}
		if isPaused {
			refreshed.Status = domain.StatusPaused
		} else {
			refreshed.Status = domain.StatusRunning
		}
		_ = s.store.UpdateJob(ctx, refreshed)
		s.bus.Publish(job.ID, "job.updated", *refreshed)
		return refreshed, resetTrial, nil
	}

	// If parent job was just finishing its goroutine, wait briefly for it to exit cleanly before re-enqueueing.
	if s.IsJobActive(job.ID) {
		waitCtx, cancelWait := context.WithTimeout(ctx, 5*time.Second)
		ok := s.WaitJob(waitCtx, job.ID)
		cancelWait()
		if !ok {
			return nil, nil, fmt.Errorf("job %q is still finalizing: %w", job.ID, ErrTrialActive)
		}
	}

	resetTrial, err := s.store.ResetTrialForRetry(ctx, trialID)
	if err != nil {
		return nil, nil, fmt.Errorf("reset trial %q: %w", trialID, err)
	}
	if resetTrial == nil {
		return nil, nil, nil
	}
	if s.artifacts != nil {
		if rmErr := s.artifacts.RemoveTrialDir(job.ID, resetTrial.ID); rmErr != nil {
			return nil, nil, fmt.Errorf("clean previous trial dir %q: %w", resetTrial.ID, rmErr)
		}
	}
	s.bus.Publish(job.ID, "trial.updated", *resetTrial)

	refreshed, err := s.store.RecalculateJobSummary(ctx, job.ID)
	if err != nil {
		return nil, nil, err
	}
	if refreshed == nil {
		refreshed = job
	}
	refreshed.Error = ""
	refreshed.FinishedAt = nil
	if job.Status == domain.StatusPaused {
		// Parent job is durably paused (e.g. across prismd restart): leave reset trial pending
		// until the user explicitly calls ResumeJob.
		refreshed.Status = domain.StatusPaused
		if err := s.store.UpdateJob(ctx, refreshed); err != nil {
			return nil, nil, err
		}
		s.bus.Publish(job.ID, "job.updated", *refreshed)
		return refreshed, resetTrial, nil
	}
	refreshed.Status = domain.StatusRunning
	if err := s.store.UpdateJob(ctx, refreshed); err != nil {
		return nil, nil, err
	}
	s.bus.Publish(job.ID, "job.updated", *refreshed)

	s.Enqueue(refreshed, []domain.Trial{*resetTrial})
	return refreshed, resetTrial, nil
}

func hasScheduledByID(queue []*scheduledTrial, trialID string) bool {
	for _, item := range queue {
		if item != nil && item.trial.ID == trialID {
			return true
		}
	}
	return false
}

// UpdateJobConcurrency updates a job's concurrency limit (0 = unlimited, >0 = max concurrent slots),
// persisting it to the job manifest and immediately waking the scheduler if the job is currently active.
// Scaling up immediately dispatches waiting trials; scaling down lets in-flight trials finish gracefully.
func (s *Scheduler) UpdateJobConcurrency(ctx context.Context, jobID string, concurrency int) (*domain.Job, error) {
	if concurrency < 0 {
		return nil, fmt.Errorf("concurrency must be >= 0 (0 = unlimited)")
	}
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, nil
	}
	if job.Manifest == nil {
		job.Manifest = &domain.ManifestLock{}
	}
	job.Manifest.Concurrency = concurrency
	if err := s.store.UpdateJobManifest(ctx, job.ID, job.Manifest); err != nil {
		return nil, err
	}

	s.mu.Lock()
	jState := s.jobStates[jobID]
	s.mu.Unlock()
	if jState != nil {
		jState.mu.Lock()
		jState.concurrency = concurrency
		jState.cond.Broadcast()
		jState.mu.Unlock()
	}

	s.bus.Publish(job.ID, "job.updated", *job)
	return job, nil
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
		if !active && jState == nil {
			if trials, tErr := s.store.ListTrialsByJob(ctx, jobID); tErr == nil {
				for i := range trials {
					if trials[i].Status == domain.StatusPaused || trials[i].Status == domain.StatusPending {
						s.markTrialCancelled(ctx, jobID, &trials[i])
					}
				}
			}
			if refreshed, rErr := s.store.RecalculateJobSummary(ctx, jobID); rErr == nil && refreshed != nil {
				job = refreshed
			}
		}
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

func isTerminalTrialStatus(status string) bool {
	return status == domain.StatusCompleted || status == domain.StatusFailed || status == domain.StatusCancelled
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

func trialPauseCount(tr *domain.Trial) int {
	if tr == nil || tr.Runtime == nil {
		return 0
	}
	return tr.Runtime.PauseCount
}

func trialColdSwapCount(tr *domain.Trial) int {
	if tr == nil || tr.Runtime == nil {
		return 0
	}
	return tr.Runtime.ColdSwapCount
}

func setTrialPauseMeta(tr *domain.Trial, reason, swapMode string, frozenMemMB int, incCount bool) {
	if tr == nil {
		return
	}
	rt := tr.EnsureRuntime()
	if incCount {
		rt.PauseCount++
	}
	if reason != "" {
		rt.PausedReason = reason
	}
	if swapMode != "" {
		rt.SwapMode = swapMode
	}
	if frozenMemMB > 0 {
		rt.FrozenMemoryMB = frozenMemMB
	} else {
		rt.FrozenMemoryMB = 0
	}
}

func clearTrialPauseActiveMeta(tr *domain.Trial) {
	if tr == nil || tr.Runtime == nil {
		return
	}
	tr.Runtime.PausedReason = ""
	tr.Runtime.FrozenMemoryMB = 0
}

func cloneTrialSnapshot(tr *domain.Trial) domain.Trial {
	if tr == nil {
		return domain.Trial{}
	}
	snap := *tr
	if tr.Runtime != nil {
		rtCopy := *tr.Runtime
		if len(tr.Runtime.ActiveSlices) > 0 {
			rtCopy.ActiveSlices = make([]domain.TimeInterval, len(tr.Runtime.ActiveSlices))
			for i, sl := range tr.Runtime.ActiveSlices {
				slCopy := sl
				if sl.End != nil {
					endCopy := *sl.End
					slCopy.End = &endCopy
				}
				rtCopy.ActiveSlices[i] = slCopy
			}
		}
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

func (s *Scheduler) executeJob(
	ctx context.Context,
	jobCancel context.CancelFunc,
	job *domain.Job,
	jState *jobRuntimeState,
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

	initialConcurrency := 4
	var timeSlice time.Duration
	graceSec := 10
	if job.Manifest != nil {
		if job.Manifest.Concurrency >= 0 {
			initialConcurrency = job.Manifest.Concurrency
		}
		if job.Manifest.Preemption.TimeSliceSec > 0 {
			timeSlice = time.Duration(job.Manifest.Preemption.TimeSliceSec) * time.Second
		}
		if job.Manifest.Preemption.ResumeGraceSec > 0 {
			graceSec = job.Manifest.Preemption.ResumeGraceSec
		}
	}
	jState.mu.Lock()
	if jState.concurrency < 0 {
		jState.concurrency = initialConcurrency
	}
	jState.mu.Unlock()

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
		jState.dispatchLoopTicks.Add(1)
		jState.mu.Lock()

		// Exit when all trials finished, job cancelled, or detaching for zero-downtime reload.
		if jState.detachingForReload {
			jState.mu.Unlock()
			break
		}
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
						resetTrial.EnsureRuntime().AutoRetryCount = nextAttempt
						_ = s.store.UpdateTrial(bg, resetTrial)
						if s.artifacts != nil {
							if rmErr := s.artifacts.RemoveTrialDir(job.ID, resetTrial.ID); rmErr != nil {
								continue
							}
						}
						tCtx, tCancel := context.WithCancel(ctx)
						jState.mu.Lock()
						jState.trialCtxs[resetTrial.ID] = tCtx
						jState.trialCancels[resetTrial.ID] = tCancel
						jState.mu.Unlock()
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
		for !jState.jobPaused && !jState.detachingForReload && (jState.concurrency == 0 || jState.activeSlots < jState.concurrency) && len(jState.pendingQueue) > 0 && ctx.Err() == nil {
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
			tCtx := jState.trialCtxs[tid]
			if tCtx == nil {
				tCtx = ctx
			}
			tCancel := jState.trialCancels[tid]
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
					trialPtr.EnsureRuntime().SliceStartedAt = ""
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
					trialPtr.EnsureRuntime().SliceStartedAt = time.Now().UTC().Format(time.RFC3339Nano)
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
			if item.adopt {
				ctrl.SetAdopt(true)
			}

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

		if jState.remaining > 0 && ctx.Err() == nil && !jState.detachingForReload {
			jState.cond.Wait()
		}
		jState.mu.Unlock()
	}

	trialWG.Wait()

	jState.mu.Lock()
	detachedForReload := jState.detachingForReload
	jState.mu.Unlock()
	if detachedForReload {
		// Zero-downtime reload: leave job.Status = running and all detached trials untouched in DB.
		return
	}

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
