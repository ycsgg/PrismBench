package reconciler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

const (
	defaultActivePollInterval = 200 * time.Millisecond
	defaultIdlePollInterval   = 2 * time.Second
	defaultCancelGraceTimeout = 30 * time.Second
	defaultReapTimeout        = 60 * time.Second
	defaultReapWorkers        = 8
	minDynamicPollInterval    = 20 * time.Millisecond
	terminationInterrupted    = "interrupted"
)

// EventPublisher broadcasts job, trial, and live trace events to SSE subscribers.
// Implemented by *api.EventBus.
type EventPublisher interface {
	Publish(jobID, eventType string, data any)
}

// AutoJudgeHook is invoked asynchronously after a trial attempt completes with
// an auto-triggered llm_judge evaluator in its benchmark EvaluationSpec.
type AutoJudgeHook func(job *domain.Job, trial *domain.Trial, evalSpec *domain.EvaluationSpec)

// DockerReaperFunc reaps all Docker resources associated with a jobID.
type DockerReaperFunc func(ctx context.Context, jobID string) error

type sliceForgetter interface {
	Forget(handle shim.AttemptHandle)
}

// Config configures a single-actor level-triggered Reconciler.
type Config struct {
	Store              *store.Store
	Artifacts          *store.ArtifactStore
	Bus                EventPublisher
	DataDir            string
	WorkspaceDir       string
	DefaultMode        string
	DefaultExecutor    shim.AttemptExecutor
	Executors          map[string]shim.AttemptExecutor
	ActivePollInterval time.Duration
	IdlePollInterval   time.Duration
	CancelGraceTimeout time.Duration

	// Runtime config copied onto AttemptSpecs for the in-process Docker runner.
	GatewayImage           string
	NetDockImage           string
	ToolDockBin            string
	ToolDockStack          string
	ToolBusMCPBin          string
	HostGatewayBaseURL     string
	ResumeGraceSec         int
	DefaultWallTimeoutSec  int
	SidecarReadyTimeoutSec int

	// Optional hooks.
	OnTrialCleanup func(trialID string)
	DockerReaper   DockerReaperFunc
	SpecMutator    func(spec *shim.AttemptSpec)
}

type reapOutcome struct {
	attemptID  string
	trialID    string
	jobID      string
	finalState domain.AttemptState
	termReason string
	errMsg     string
}

// Reconciler is the single-goroutine level-triggered desired/actual control loop
// for PrismBench v2. All attempt executors run in-process inside prismd: Status()
// and Control() are instant in-memory operations, live TraceEvents stream directly
// through HandleTraceEvent to the EventBus, and SQLite remains the single source of truth.
type Reconciler struct {
	cfg Config

	mu             sync.RWMutex
	defaultExec    shim.AttemptExecutor
	executors      map[string]shim.AttemptExecutor
	autoJudgeHook  AutoJudgeHook
	dockerReaper   DockerReaperFunc
	onTrialCleanup func(trialID string)

	// Actor lifecycle.
	lifeMu  sync.Mutex
	started bool
	cancel  context.CancelFunc
	doneCh  chan struct{}
	pokeCh  chan struct{}

	// Waiter broadcast channel replaced on every reconcile pass.
	notifyMu sync.Mutex
	notifyCh chan struct{}

	// Async Reap coordination (shared between actor and reap goroutines).
	reapMu      sync.Mutex
	reaping     map[string]string // attemptID -> jobID
	reapResults []reapOutcome
	reapWG      sync.WaitGroup

	// Live in-process trace event tracking (shared between executor callbacks and actor).
	eventMu      sync.Mutex
	attemptJobs  map[string]string // attemptID -> jobID
	eventLastSeq map[string]int64  // attemptID -> highest observed seq

	// Single-actor-owned state (accessed ONLY inside run() / reconcileOnce()).
	cancelSentAt map[string]time.Time
	lastTrialSig map[string]string
	lastJobSig   map[string]string
	jobTrialIDs  map[string][]string
	activeJobSet map[string]bool
	activeJobMu  sync.RWMutex
}

// New constructs a Reconciler ready to be started via Start(ctx).
func New(cfg Config) *Reconciler {
	if cfg.ActivePollInterval <= 0 {
		cfg.ActivePollInterval = defaultActivePollInterval
	}
	if cfg.IdlePollInterval <= 0 {
		cfg.IdlePollInterval = defaultIdlePollInterval
	}
	if cfg.CancelGraceTimeout <= 0 {
		cfg.CancelGraceTimeout = defaultCancelGraceTimeout
	}
	execs := make(map[string]shim.AttemptExecutor, len(cfg.Executors))
	for k, v := range cfg.Executors {
		if v != nil {
			execs[strings.ToLower(strings.TrimSpace(k))] = v
		}
	}
	return &Reconciler{
		cfg:            cfg,
		defaultExec:    cfg.DefaultExecutor,
		executors:      execs,
		dockerReaper:   cfg.DockerReaper,
		onTrialCleanup: cfg.OnTrialCleanup,
		pokeCh:         make(chan struct{}, 1),
		notifyCh:       make(chan struct{}),
		reaping:        make(map[string]string),
		attemptJobs:    make(map[string]string),
		eventLastSeq:   make(map[string]int64),
		cancelSentAt:   make(map[string]time.Time),
		lastTrialSig:   make(map[string]string),
		lastJobSig:     make(map[string]string),
		jobTrialIDs:    make(map[string][]string),
		activeJobSet:   make(map[string]bool),
	}
}

// RegisterExecutor registers an AttemptExecutor for the given job execution mode.
func (r *Reconciler) RegisterExecutor(mode string, exec shim.AttemptExecutor) {
	if exec == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(mode))
	r.mu.Lock()
	if key == "" {
		r.defaultExec = exec
	} else {
		r.executors[key] = exec
		if r.defaultExec == nil {
			r.defaultExec = exec
		}
	}
	r.mu.Unlock()
}

// SetAutoJudgeHook registers the asynchronous post-completion LLM judge callback.
func (r *Reconciler) SetAutoJudgeHook(fn AutoJudgeHook) {
	r.mu.Lock()
	r.autoJudgeHook = fn
	r.mu.Unlock()
}

// SetDockerReaper registers a job-level Docker cleanup hook used by ReapJobNow and RecoverInterrupted.
func (r *Reconciler) SetDockerReaper(fn DockerReaperFunc) {
	r.mu.Lock()
	r.dockerReaper = fn
	r.mu.Unlock()
}

// SetOnTrialCleanup registers a callback invoked when an attempt finishes or cold-pauses
// (e.g. to release cross-trial model concurrency leases).
func (r *Reconciler) SetOnTrialCleanup(fn func(trialID string)) {
	r.mu.Lock()
	r.onTrialCleanup = fn
	r.mu.Unlock()
}

func (r *Reconciler) executorFor(mode string) shim.AttemptExecutor {
	key := strings.ToLower(strings.TrimSpace(mode))
	r.mu.RLock()
	defer r.mu.RUnlock()
	if key != "" {
		if ex, ok := r.executors[key]; ok && ex != nil {
			return ex
		}
	}
	if r.defaultExec != nil {
		return r.defaultExec
	}
	for _, ex := range r.executors {
		if ex != nil {
			return ex
		}
	}
	return nil
}

// HandleTraceEvent streams a committed TraceEvent directly from an in-process executor
// to the EventBus (stripping heavy raw Request/Response blobs for SSE) and updates
// monotonic per-attempt sequence tracking without disk polling.
func (r *Reconciler) HandleTraceEvent(ev domain.TraceEvent) {
	if r == nil || ev.AttemptID == "" {
		return
	}
	r.eventMu.Lock()
	jobID := r.attemptJobs[ev.AttemptID]
	lastSeq := r.eventLastSeq[ev.AttemptID]
	if ev.Seq > 0 && ev.Seq <= lastSeq {
		r.eventMu.Unlock()
		return
	}
	if ev.Seq > lastSeq {
		r.eventLastSeq[ev.AttemptID] = ev.Seq
	}
	r.eventMu.Unlock()

	if r.cfg.Bus != nil && jobID != "" {
		pub := ev
		pub.Request = nil
		pub.Response = nil
		r.cfg.Bus.Publish(jobID, "trace.event", pub)
	}
}

func (r *Reconciler) registerAttemptJob(attemptID, jobID string, priorLastSeq int64) {
	r.eventMu.Lock()
	r.attemptJobs[attemptID] = jobID
	if priorLastSeq > r.eventLastSeq[attemptID] {
		r.eventLastSeq[attemptID] = priorLastSeq
	}
	r.eventMu.Unlock()
}

func (r *Reconciler) getEventLastSeq(attemptID string) int64 {
	r.eventMu.Lock()
	seq := r.eventLastSeq[attemptID]
	r.eventMu.Unlock()
	return seq
}

// RecoverInterrupted finalizes any attempts left in an active state (starting, running, grading,
// or hot-frozen paused) from a prior prismd process or shutdown, marking them failed with
// termination_reason="interrupted" and reaping any associated Docker containers/networks.
// Cleanly cold-swapped paused attempts are preserved untouched.
func (r *Reconciler) RecoverInterrupted(ctx context.Context) (int, error) {
	if r == nil || r.cfg.Store == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultReapTimeout)
		defer cancel()
	}

	attempts, err := r.cfg.Store.ListActiveAttempts(ctx)
	if err != nil {
		return 0, fmt.Errorf("list active attempts for recovery: %w", err)
	}

	var interrupted []domain.Attempt
	for _, att := range attempts {
		if att.State.IsActive() || (att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeHotFreeze) {
			interrupted = append(interrupted, att)
		}
	}
	if len(interrupted) == 0 {
		return 0, nil
	}

	jobModes := make(map[string]string)
	affectedJobs := make(map[string]bool)
	now := time.Now().UTC()
	recovered := 0
	var firstErr error

	for _, att := range interrupted {
		jobMode, ok := jobModes[att.JobID]
		if !ok {
			if job, jErr := r.cfg.Store.GetJob(ctx, att.JobID); jErr == nil && job != nil {
				jobMode = job.Mode
			}
			jobModes[att.JobID] = jobMode
		}
		if exec := r.executorFor(jobMode); exec != nil {
			if rErr := exec.Reap(ctx, attemptHandleFromRow(att)); rErr != nil && firstErr == nil {
				firstErr = rErr
			}
		}
		_, finErr := r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
			State:             domain.AttemptStateFailed,
			Turns:             att.Turns,
			InputTokens:       att.InputTokens,
			OutputTokens:      att.OutputTokens,
			CachedTokens:      att.CachedTokens,
			CostNative:        att.CostNative,
			Currency:          att.Currency,
			CostUSD:           att.CostUSD,
			AvgTTFTMS:         att.AvgTTFTMS,
			TPS:               att.TPS,
			ToolCalls:         att.ToolCalls,
			NetRequests:       att.NetRequests,
			LastEventSeq:      max(att.LastEventSeq, r.getEventLastSeq(att.ID)),
			Reward:            att.Reward,
			TerminationReason: terminationInterrupted,
			Error:             "prismd restarted while attempt was active",
			StartedAt:         att.StartedAt,
			FinishedAt:        now,
		})
		if finErr != nil && !errors.Is(finErr, store.ErrInvalidTransition) {
			log.Printf("[reconciler] RecoverInterrupted FinalizeAttempt(%s) failed: %v", att.ID, finErr)
			if firstErr == nil {
				firstErr = finErr
			}
		} else {
			recovered++
		}
		r.cleanupAttemptTracking(att.ID, att.TrialID)
		affectedJobs[att.JobID] = true
	}

	r.mu.RLock()
	dockerReaper := r.dockerReaper
	r.mu.RUnlock()
	if dockerReaper != nil {
		for jobID := range affectedJobs {
			if dErr := dockerReaper(ctx, jobID); dErr != nil && firstErr == nil {
				firstErr = dErr
			}
		}
	}
	return recovered, firstErr
}

// Start launches the single-goroutine Reconciler loop. Idempotent if already running.
func (r *Reconciler) Start(ctx context.Context) {
	r.lifeMu.Lock()
	if r.started {
		r.lifeMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	r.doneCh = make(chan struct{})
	r.started = true
	r.lifeMu.Unlock()

	go r.run(runCtx)
}

// Stop stops the Reconciler loop and waits for any in-flight async reaps/prunes to finish.
func (r *Reconciler) Stop() {
	r.lifeMu.Lock()
	if !r.started {
		r.lifeMu.Unlock()
		return
	}
	cancel := r.cancel
	done := r.doneCh
	r.lifeMu.Unlock()

	cancel()
	<-done
	r.reapWG.Wait()

	r.lifeMu.Lock()
	r.started = false
	r.lifeMu.Unlock()
}

// Poke wakes the Reconciler loop immediately (coalesced, non-blocking).
func (r *Reconciler) Poke() {
	select {
	case r.pokeCh <- struct{}{}:
	default:
	}
}

// IsJobActive reports whether jobID currently has non-terminal attempts in SQLite or active tracking.
func (r *Reconciler) IsJobActive(jobID string) bool {
	if r == nil || strings.TrimSpace(jobID) == "" {
		return false
	}
	r.activeJobMu.RLock()
	active := r.activeJobSet[jobID]
	r.activeJobMu.RUnlock()
	if active {
		return true
	}
	if r.cfg.Store == nil {
		return false
	}
	attempts, err := r.cfg.Store.ListActiveAttemptsByJob(context.Background(), jobID)
	if err != nil {
		return false
	}
	for _, att := range attempts {
		if !att.State.IsTerminal() {
			return true
		}
	}
	return false
}

// WaitJobTerminal blocks until jobID is deleted or all of its trials are terminal
// (with no pending auto-retries or in-flight async reaps), or ctx expires.
func (r *Reconciler) WaitJobTerminal(ctx context.Context, jobID string) bool {
	if r == nil || r.cfg.Store == nil || strings.TrimSpace(jobID) == "" {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		waitCh := r.currentNotifyCh()
		if r.isJobTerminalNow(ctx, jobID) {
			return true
		}
		r.Poke()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return r.isJobTerminalNow(context.Background(), jobID)
		}
	}
}

func (r *Reconciler) isJobTerminalNow(ctx context.Context, jobID string) bool {
	job, err := r.cfg.Store.GetJob(ctx, jobID)
	if err != nil {
		return false
	}
	if job == nil {
		return true
	}
	if r.hasReapingForJob(jobID) {
		return false
	}
	attempts, err := r.cfg.Store.ListActiveAttemptsByJob(ctx, jobID)
	if err != nil {
		return false
	}
	hasFailed := false
	for _, att := range attempts {
		if !att.State.IsTerminal() {
			return false
		}
		if att.State == domain.AttemptStateFailed {
			hasFailed = true
		}
	}
	// If auto_retry_errors is enabled and there are eligible failed trials, not terminal yet.
	if hasFailed && job.DesiredState == domain.JobDesiredActive && job.Manifest != nil && job.Manifest.Preemption.AutoRetryErrors {
		maxRetries := job.Manifest.Preemption.MaxErrorRetries
		if maxRetries <= 0 {
			maxRetries = 1
		}
		trials, err := r.cfg.Store.ListTrialsByJob(ctx, jobID)
		if err == nil {
			for _, tr := range trials {
				if tr.Status == domain.StatusFailed {
					cnt := 0
					if tr.Runtime != nil {
						cnt = tr.Runtime.AutoRetryCount
					}
					if cnt < maxRetries {
						return false
					}
				}
			}
		}
	}
	return true
}

// WaitIdle blocks until no jobs need reconciliation and no async reaps remain in flight.
func (r *Reconciler) WaitIdle(ctx context.Context) bool {
	if r == nil || r.cfg.Store == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		waitCh := r.currentNotifyCh()
		jobs, err := r.cfg.Store.ListJobsNeedingReconcile(ctx)
		if err == nil && len(jobs) == 0 && !r.hasAnyReaping() {
			return true
		}
		if err == nil && !r.hasAnyReaping() && r.allJobsStablePaused(ctx, jobs) {
			return true
		}
		r.Poke()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return false
		}
	}
}

func (r *Reconciler) allJobsStablePaused(ctx context.Context, jobs []domain.Job) bool {
	if len(jobs) == 0 {
		return true
	}
	for _, job := range jobs {
		if job.DesiredState == domain.JobDesiredCancelled {
			return false
		}
		attempts, err := r.cfg.Store.ListActiveAttemptsByJob(ctx, job.ID)
		if err != nil {
			return false
		}
		trials, err := r.cfg.Store.ListTrialsByJob(ctx, job.ID)
		if err != nil {
			return false
		}
		trialMap := make(map[string]domain.Trial, len(trials))
		for _, tr := range trials {
			trialMap[tr.ID] = tr
		}
		for _, att := range attempts {
			if att.State.IsActive() {
				return false
			}
			if att.State.IsTerminal() {
				continue
			}
			tr := trialMap[att.TrialID]
			eff := effectiveDesiredMode(job.DesiredState, tr.DesiredState)
			if eff != shim.ModePause {
				return false
			}
		}
	}
	return true
}

// ReapJobNow synchronously reaps all non-terminal attempts for jobID via their executor
// and invokes the optional job-level DockerReaper (used by DELETE /jobs/{id}?force=true).
func (r *Reconciler) ReapJobNow(ctx context.Context, jobID string) error {
	if r == nil || r.cfg.Store == nil || strings.TrimSpace(jobID) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultReapTimeout)
		defer cancel()
	}
	var firstErr error
	job, err := r.cfg.Store.GetJob(ctx, jobID)
	if err == nil && job != nil {
		exec := r.executorFor(job.Mode)
		attempts, aErr := r.cfg.Store.ListActiveAttemptsByJob(ctx, jobID)
		if aErr == nil && exec != nil {
			var live []domain.Attempt
			for _, att := range attempts {
				if !att.State.IsTerminal() {
					live = append(live, att)
				}
			}
			if len(live) > 0 {
				reapErrs := make([]error, len(live))
				workers := defaultReapWorkers
				if len(live) < workers {
					workers = len(live)
				}
				idxCh := make(chan int, len(live))
				for i := range live {
					idxCh <- i
				}
				close(idxCh)
				var wg sync.WaitGroup
				for w := 0; w < workers; w++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for idx := range idxCh {
							reapErrs[idx] = exec.Reap(ctx, attemptHandleFromRow(live[idx]))
						}
					}()
				}
				wg.Wait()
				now := time.Now().UTC()
				for i, att := range live {
					if reapErrs[i] != nil && firstErr == nil {
						firstErr = reapErrs[i]
					}
					_, finErr := r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
						State:             domain.AttemptStateCancelled,
						Turns:             att.Turns,
						InputTokens:       att.InputTokens,
						OutputTokens:      att.OutputTokens,
						CachedTokens:      att.CachedTokens,
						CostNative:        att.CostNative,
						Currency:          att.Currency,
						CostUSD:           att.CostUSD,
						AvgTTFTMS:         att.AvgTTFTMS,
						TPS:               att.TPS,
						ToolCalls:         att.ToolCalls,
						NetRequests:       att.NetRequests,
						LastEventSeq:      max(att.LastEventSeq, r.getEventLastSeq(att.ID)),
						Reward:            att.Reward,
						TerminationReason: domain.TerminationCancelled,
						Error:             "cancelled",
						StartedAt:         att.StartedAt,
						FinishedAt:        now,
					})
					if finErr != nil && !errors.Is(finErr, store.ErrInvalidTransition) {
						log.Printf("[reconciler] ReapJobNow FinalizeAttempt(%s) failed: %v", att.ID, finErr)
					}
					r.cleanupAttemptTracking(att.ID, att.TrialID)
				}
			}
		}
	}
	r.mu.RLock()
	dockerReaper := r.dockerReaper
	r.mu.RUnlock()
	if dockerReaper != nil {
		if dErr := dockerReaper(ctx, jobID); dErr != nil && firstErr == nil {
			firstErr = dErr
		}
	}
	r.Poke()
	return firstErr
}

// --- Single-Actor Main Loop ---

func (r *Reconciler) run(ctx context.Context) {
	defer close(r.doneCh)

	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-r.pokeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}

		if ctx.Err() != nil {
			return
		}
		nextWait := r.reconcileOnce(ctx)
		r.broadcastNotify()

		if ctx.Err() != nil {
			return
		}
		timer.Reset(nextWait)
	}
}

func (r *Reconciler) currentNotifyCh() <-chan struct{} {
	r.notifyMu.Lock()
	ch := r.notifyCh
	r.notifyMu.Unlock()
	return ch
}

func (r *Reconciler) broadcastNotify() {
	r.notifyMu.Lock()
	close(r.notifyCh)
	r.notifyCh = make(chan struct{})
	r.notifyMu.Unlock()
}

// reconcileOnce performs one desired/actual reconciliation pass:
//  1. Drain completed async Reap results.
//  2. Observe live in-process attempts via instant in-memory Status() and commit progress/finalizations to SQLite.
//  3. Per-job reconciliation: job_budget, cancel/pause/time-slice controls, auto-retry, fair round-robin dispatch.
//  4. Publish changed trial.updated / job.updated diffs to EventBus.
func (r *Reconciler) reconcileOnce(ctx context.Context) time.Duration {
	if r.cfg.Store == nil {
		return r.cfg.IdlePollInterval
	}

	// Phase 0: Commit completed async Reap outcomes serially.
	dirtyJobs := make(map[string]bool)
	r.drainReapResults(ctx, dirtyJobs)

	jobs, err := r.cfg.Store.ListJobsNeedingReconcile(ctx)
	if err != nil {
		return r.cfg.ActivePollInterval
	}

	nextActiveJobs := make(map[string]bool, len(jobs))
	for _, j := range jobs {
		nextActiveJobs[j.ID] = true
	}
	r.activeJobMu.Lock()
	r.activeJobSet = nextActiveJobs
	r.activeJobMu.Unlock()

	if len(jobs) == 0 && len(dirtyJobs) == 0 {
		for jid := range r.lastJobSig {
			if !nextActiveJobs[jid] {
				r.pruneJobSigs(jid)
			}
		}
		if r.hasAnyReaping() {
			return r.cfg.ActivePollInterval
		}
		return r.cfg.IdlePollInterval
	}

	// Phase 1: Observe live & hot-frozen in-process attempts and commit status updates to SQLite.
	observedDesiredMode := make(map[string]shim.DesiredMode)
	for _, job := range jobs {
		attempts, aErr := r.cfg.Store.ListActiveAttemptsByJob(ctx, job.ID)
		if aErr != nil {
			continue
		}
		exec := r.executorFor(job.Mode)
		for _, att := range attempts {
			needsProbe := att.State.IsActive() || (att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeHotFreeze)
			if !needsProbe || r.isReaping(att.ID) {
				continue
			}
			dirtyJobs[att.JobID] = true
			if exec == nil {
				continue
			}
			st, sErr := exec.Status(ctx, attemptHandleFromRow(att))
			if sErr != nil {
				if errors.Is(sErr, shim.ErrShimDead) {
					r.handleDeadShim(ctx, job.Mode, att)
				}
				continue
			}
			observedDesiredMode[att.ID] = st.DesiredMode
			r.commitProbeStatus(ctx, job.Mode, att, st)
		}
	}

	// Phase 2: Per-job desired/actual reconciliation.
	hasActiveWork := r.hasAnyReaping()
	minNextWait := r.cfg.IdlePollInterval

	for _, job := range jobs {
		jobActive, sliceWait := r.reconcileJob(ctx, job.ID, observedDesiredMode)
		if jobActive {
			hasActiveWork = true
		}
		if sliceWait > 0 && sliceWait < minNextWait {
			minNextWait = sliceWait
		}
		delete(dirtyJobs, job.ID)
	}

	// Publish final diffs for any jobs that finished during Phase 0/1 and left ListJobsNeedingReconcile,
	// then prune signature caches for inactive jobs so maps remain bounded.
	for jid := range dirtyJobs {
		r.publishJobDiffs(ctx, jid)
	}
	for jid := range r.lastJobSig {
		if !nextActiveJobs[jid] {
			r.pruneJobSigs(jid)
		}
	}

	if hasActiveWork {
		if minNextWait > r.cfg.ActivePollInterval {
			minNextWait = r.cfg.ActivePollInterval
		}
		if minNextWait < minDynamicPollInterval {
			minNextWait = minDynamicPollInterval
		}
		return minNextWait
	}
	return r.cfg.IdlePollInterval
}

func (r *Reconciler) launchAsyncPrune(artifactDir string, policy string) {
	if strings.TrimSpace(artifactDir) == "" {
		return
	}
	r.reapWG.Add(1)
	go func() {
		defer r.reapWG.Done()
		if _, err := runtime.PruneTrialArtifacts(artifactDir, policy); err != nil {
			log.Printf("[reconciler] async PruneTrialArtifacts(%s) failed: %v", artifactDir, err)
		}
	}()
}

func (r *Reconciler) handleDeadShim(ctx context.Context, jobMode string, att domain.Attempt) {
	finalState := domain.AttemptStateFailed
	termReason := domain.TerminationShimCrash
	errMsg := "attempt worker exited unexpectedly"

	if _, cancelled := r.cancelSentAt[att.ID]; cancelled {
		finalState = domain.AttemptStateCancelled
		termReason = domain.TerminationCancelled
		errMsg = "cancelled"
	} else if job, err := r.cfg.Store.GetJob(ctx, att.JobID); err == nil && job != nil {
		if job.DesiredState == domain.JobDesiredCancelled {
			finalState = domain.AttemptStateCancelled
			termReason = domain.TerminationCancelled
			errMsg = "cancelled"
		} else if tr, tErr := r.cfg.Store.GetTrial(ctx, att.TrialID); tErr == nil && tr != nil && tr.DesiredState == domain.TrialDesiredCancel {
			finalState = domain.AttemptStateCancelled
			termReason = domain.TerminationCancelled
			errMsg = "cancelled"
		}
	}

	exec := r.executorFor(jobMode)
	r.launchAsyncReap(exec, attemptHandleFromRow(att), finalState, termReason, errMsg)
}

func (r *Reconciler) forgetExecutorAttempt(jobMode string, att domain.Attempt) {
	exec := r.executorFor(jobMode)
	if f, ok := exec.(sliceForgetter); ok {
		f.Forget(attemptHandleFromRow(att))
	}
}

func (r *Reconciler) commitProbeStatus(ctx context.Context, jobMode string, att domain.Attempt, st shim.AttemptStatus) {
	lastSeq := st.LastEventSeq
	if seen := r.getEventLastSeq(att.ID); seen > lastSeq {
		lastSeq = seen
	}

	if st.State.IsTerminal() {
		finAt := time.Now().UTC()
		if st.FinishedAt != nil && !st.FinishedAt.IsZero() {
			finAt = st.FinishedAt.UTC()
		}
		observations := append([]domain.Observation(nil), st.Observations...)
		if st.State == domain.AttemptStateCompleted && st.Reward != nil && !hasScriptObservation(observations) {
			if synth := synthesizeScriptObservation(att, st.Reward); synth != nil {
				observations = append(observations, *synth)
			}
		}

		fin := store.AttemptFinalization{
			State:             st.State,
			Turns:             st.Turns,
			InputTokens:       st.InputTokens,
			OutputTokens:      st.OutputTokens,
			CachedTokens:      st.CachedTokens,
			CostNative:        st.CostNative,
			Currency:          st.Currency,
			CostUSD:           st.CostUSD,
			AvgTTFTMS:         st.AvgTTFTMS,
			TPS:               st.TPS,
			ToolCalls:         st.ToolCalls,
			NetRequests:       st.NetRequests,
			LastEventSeq:      lastSeq,
			Reward:            st.Reward,
			LiveMilestones:    st.LiveMilestones,
			TerminationReason: st.TerminationReason,
			Error:             st.Error,
			StartedAt:         st.StartedAt,
			FinishedAt:        finAt,
			Slices:            st.Slices,
			Deliverables:      st.Deliverables,
			Observations:      observations,
		}
		_, err := r.cfg.Store.FinalizeAttempt(ctx, att.ID, fin)
		if err == nil {
			r.afterAttemptFinalized(ctx, att, st)
			r.forgetExecutorAttempt(jobMode, att)
			r.cleanupAttemptTracking(att.ID, att.TrialID)
		} else if errors.Is(err, store.ErrInvalidTransition) {
			r.forgetExecutorAttempt(jobMode, att)
			r.cleanupAttemptTracking(att.ID, att.TrialID)
		} else {
			log.Printf("[reconciler] FinalizeAttempt(%s) failed (retaining tracking for retry): %v", att.ID, err)
		}
		return
	}

	// Non-terminal progress commit.
	prog := store.AttemptProgress{
		State:           st.State,
		SwapMode:        st.SwapMode,
		PausedReason:    st.PausedReason,
		FrozenMemoryMB:  st.FrozenMemoryMB,
		CheckpointImage: st.CheckpointImage,
		Turns:           st.Turns,
		InputTokens:     st.InputTokens,
		OutputTokens:    st.OutputTokens,
		CachedTokens:    st.CachedTokens,
		CostNative:      st.CostNative,
		Currency:        st.Currency,
		CostUSD:         st.CostUSD,
		AvgTTFTMS:       st.AvgTTFTMS,
		TPS:             st.TPS,
		ToolCalls:       st.ToolCalls,
		NetRequests:     st.NetRequests,
		LastEventSeq:    lastSeq,
		LiveMilestones:  st.LiveMilestones,
		StartedAt:       st.StartedAt,
		Slices:          st.Slices,
	}
	progErr := r.cfg.Store.UpdateAttemptProgress(ctx, att.ID, prog)

	// If executor reports SliceStartedAt without explicit Slices, ensure slice row exists.
	if len(st.Slices) == 0 && st.State == domain.AttemptStateRunning && st.SliceStartedAt != nil {
		sliceNo := st.SliceNo
		if sliceNo <= 0 {
			sliceNo = max(att.SliceNo, 1)
		}
		_, _ = r.cfg.Store.OpenAttemptSlice(ctx, att.ID, sliceNo, *st.SliceStartedAt)
	}
	if len(st.Slices) == 0 && st.State == domain.AttemptStatePaused {
		endAt := time.Now().UTC()
		if st.SliceEndedAt != nil && !st.SliceEndedAt.IsZero() {
			endAt = *st.SliceEndedAt
		}
		_ = r.cfg.Store.CloseAttemptSlice(ctx, att.ID, 0, endAt, st.PausedReason, st.SwapMode)
	}

	if progErr == nil && st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeColdSwap {
		r.forgetExecutorAttempt(jobMode, att)
		r.callTrialCleanup(att.TrialID)
	}
}

func (r *Reconciler) afterAttemptFinalized(ctx context.Context, att domain.Attempt, st shim.AttemptStatus) {
	if st.State != domain.AttemptStateCompleted {
		if r.cfg.Artifacts != nil && st.Reward != nil {
			_ = r.cfg.Artifacts.WriteReward(att.JobID, att.ID, st.Reward)
		}
		return
	}

	trial, err := r.cfg.Store.GetTrial(ctx, att.TrialID)
	if err != nil || trial == nil {
		if r.cfg.Artifacts != nil && st.Reward != nil {
			_ = r.cfg.Artifacts.WriteReward(att.JobID, att.ID, st.Reward)
		}
		return
	}

	var evalSpec *domain.EvaluationSpec
	if benchID := trial.Axes[domain.AssetKindBenchmark]; benchID != "" {
		if bench, bErr := r.cfg.Store.GetAsset(ctx, domain.AssetKindBenchmark, benchID); bErr == nil && bench != nil {
			evalSpec = domain.BenchmarkEvaluationSpec(bench)
		}
	}

	obs, _ := r.cfg.Store.ListObservationsByTrial(ctx, att.TrialID, att.ID)
	arenaMatches, _ := r.cfg.Store.CountComparisonsForTrial(ctx, att.JobID, att.TrialID)
	materialized := domain.MaterializeReward(evalSpec, obs, arenaMatches, st.Reward)
	if materialized != nil {
		_ = r.cfg.Store.SetAttemptReward(ctx, att.ID, materialized)
		if r.cfg.Artifacts != nil {
			_ = r.cfg.Artifacts.WriteReward(att.JobID, att.ID, materialized)
		}
		trial.Reward = materialized
	} else if r.cfg.Artifacts != nil && st.Reward != nil {
		_ = r.cfg.Artifacts.WriteReward(att.JobID, att.ID, st.Reward)
	}

	// Dispatch asynchronous auto-triggered LLM judge evaluators if configured.
	if evalSpec != nil && hasAutoLLMJudge(evalSpec) {
		r.mu.RLock()
		hook := r.autoJudgeHook
		r.mu.RUnlock()
		if hook != nil {
			if job, jErr := r.cfg.Store.GetJob(ctx, att.JobID); jErr == nil && job != nil {
				jobCopy := *job
				trialCopy := *trial
				specCopy := *evalSpec
				go hook(&jobCopy, &trialCopy, &specCopy)
			}
		}
	}
}

func (r *Reconciler) reconcileJob(ctx context.Context, jobID string, observedDesiredMode map[string]shim.DesiredMode) (hasActiveWork bool, minSliceWait time.Duration) {
	job, err := r.cfg.Store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return false, 0
	}

	// 1. Enforce job-level budget cap.
	if job.DesiredState == domain.JobDesiredActive && job.Manifest != nil {
		if reason := checkJobBudgetExceeded(job); reason != "" {
			if updated, aErr := r.cfg.Store.SetJobAbortReason(ctx, job.ID, reason); aErr == nil && updated != nil {
				job = updated
			}
		}
	}

	trials, err := r.cfg.Store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return false, 0
	}
	attempts, err := r.cfg.Store.ListActiveAttemptsByJob(ctx, jobID)
	if err != nil {
		return false, 0
	}

	attByTrial := make(map[string]domain.Attempt, len(attempts))
	for _, att := range attempts {
		attByTrial[att.TrialID] = att
	}

	// Compute live resource counters strictly from SQLite + authoritative observed DesiredMode.
	now := time.Now().UTC()
	activeCount := 0
	hotFrozenMemMB := 0
	runnableWaiting := 0
	allTerminal := true

	maxPausedMemMB := 0
	var timeSlice time.Duration
	if job.Manifest != nil {
		maxPausedMemMB = job.Manifest.Preemption.MaxPausedMemoryMB
		if job.Manifest.Preemption.TimeSliceSec > 0 {
			timeSlice = time.Duration(job.Manifest.Preemption.TimeSliceSec) * time.Second
		}
	}

	var pausingAttemptID string
	for _, tr := range trials {
		att, ok := attByTrial[tr.ID]
		if !ok {
			continue
		}
		if !att.State.IsTerminal() {
			allTerminal = false
		}
		if maxPausedMemMB > 0 && pausingAttemptID == "" &&
			(att.State == domain.AttemptStateStarting || att.State == domain.AttemptStateRunning) &&
			observedDesiredMode[att.ID] == shim.ModePause {
			pausingAttemptID = att.ID
		}
		unfreezing := att.State == domain.AttemptStatePaused &&
			att.SwapMode == shim.SwapModeHotFreeze &&
			observedDesiredMode[att.ID] == shim.ModeRun
		if att.State.IsActive() {
			activeCount++
		} else if att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeHotFreeze {
			if unfreezing {
				activeCount++
			} else {
				hotFrozenMemMB += att.FrozenMemoryMB
			}
		}
		eff := effectiveDesiredMode(job.DesiredState, tr.DesiredState)
		if eff == shim.ModeRun && (att.State == domain.AttemptStatePending || att.State == domain.AttemptStatePaused) {
			if !unfreezing {
				runnableWaiting++
			}
		}
	}

	exec := r.executorFor(job.Mode)

	// 2. Reconcile active & paused attempts against effective desired mode + time-slicing.
	timeSliceBudget := runnableWaiting
	for _, tr := range trials {
		att, ok := attByTrial[tr.ID]
		if !ok || att.State.IsTerminal() || r.isReaping(att.ID) {
			continue
		}
		eff := effectiveDesiredMode(job.DesiredState, tr.DesiredState)

		switch eff {
		case shim.ModeCancel:
			hasActiveWork = true
			if att.State == domain.AttemptStatePending {
				_, finErr := r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
					State:             domain.AttemptStateCancelled,
					TerminationReason: domain.TerminationCancelled,
					Error:             "cancelled",
					FinishedAt:        now,
				})
				if finErr == nil || errors.Is(finErr, store.ErrInvalidTransition) {
					r.cleanupAttemptTracking(att.ID, att.TrialID)
				} else {
					log.Printf("[reconciler] FinalizeAttempt(%s, pending->cancelled) failed: %v", att.ID, finErr)
				}
				continue
			}
			if att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeColdSwap {
				_, finErr := r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
					State:             domain.AttemptStateCancelled,
					Turns:             att.Turns,
					InputTokens:       att.InputTokens,
					OutputTokens:      att.OutputTokens,
					CachedTokens:      att.CachedTokens,
					CostNative:        att.CostNative,
					Currency:          att.Currency,
					CostUSD:           att.CostUSD,
					AvgTTFTMS:         att.AvgTTFTMS,
					TPS:               att.TPS,
					ToolCalls:         att.ToolCalls,
					NetRequests:       att.NetRequests,
					LastEventSeq:      max(att.LastEventSeq, r.getEventLastSeq(att.ID)),
					TerminationReason: domain.TerminationCancelled,
					Error:             "cancelled",
					StartedAt:         att.StartedAt,
					FinishedAt:        now,
				})
				if finErr == nil {
					if att.ArtifactDir != "" {
						r.launchAsyncPrune(att.ArtifactDir, runtime.ResolveWorkspaceRetentionPolicy(job))
					}
					r.forgetExecutorAttempt(job.Mode, att)
					r.cleanupAttemptTracking(att.ID, att.TrialID)
				} else if errors.Is(finErr, store.ErrInvalidTransition) {
					r.forgetExecutorAttempt(job.Mode, att)
					r.cleanupAttemptTracking(att.ID, att.TrialID)
				} else {
					log.Printf("[reconciler] FinalizeAttempt(%s, cold-paused->cancelled) failed: %v", att.ID, finErr)
				}
				continue
			}
			if exec != nil {
				if _, sent := r.cancelSentAt[att.ID]; !sent {
					r.cancelSentAt[att.ID] = now
				}
				handle := attemptHandleFromRow(att)
				if cErr := exec.Control(ctx, handle, shim.ControlCmd{Mode: shim.ModeCancel}); errors.Is(cErr, shim.ErrShimDead) {
					r.launchAsyncReap(exec, handle, domain.AttemptStateCancelled, domain.TerminationCancelled, "cancelled")
				} else if time.Since(r.cancelSentAt[att.ID]) >= r.cfg.CancelGraceTimeout {
					r.launchAsyncReap(exec, handle, domain.AttemptStateCancelled, domain.TerminationCancelled, "cancelled (reaped after grace timeout)")
				}
			}

		case shim.ModePause:
			isUnfreezing := att.State == domain.AttemptStatePaused &&
				att.SwapMode == shim.SwapModeHotFreeze &&
				observedDesiredMode[att.ID] == shim.ModeRun
			if att.State == domain.AttemptStateStarting || att.State == domain.AttemptStateRunning || isUnfreezing {
				hasActiveWork = true
				reason := shim.PauseReasonUserTrial
				if job.DesiredState == domain.JobDesiredPaused {
					reason = shim.PauseReasonUserJob
				}
				r.issuePauseControl(ctx, exec, att, reason, maxPausedMemMB, hotFrozenMemMB, &pausingAttemptID, observedDesiredMode)
			}

		case shim.ModeRun:
			if att.State.IsActive() {
				hasActiveWork = true
			}
			if timeSlice > 0 && timeSliceBudget > 0 && att.State == domain.AttemptStateRunning {
				if openStart := openSliceStartedAt(att); !openStart.IsZero() {
					elapsed := now.Sub(openStart)
					if elapsed >= timeSlice {
						if r.issuePauseControl(ctx, exec, att, shim.PauseReasonTimeSlice, maxPausedMemMB, hotFrozenMemMB, &pausingAttemptID, observedDesiredMode) {
							timeSliceBudget--
						}
					} else {
						rem := timeSlice - elapsed
						if minSliceWait == 0 || rem < minSliceWait {
							minSliceWait = rem
						}
					}
				}
			}
		}
	}

	// 3. Auto-retry failed trials once all trials in the job have reached terminal state.
	if allTerminal && job.DesiredState == domain.JobDesiredActive && job.Manifest != nil && job.Manifest.Preemption.AutoRetryErrors {
		maxRetries := job.Manifest.Preemption.MaxErrorRetries
		if maxRetries <= 0 {
			maxRetries = 1
		}
		var failedIDs []string
		for _, tr := range trials {
			if tr.Status != domain.StatusFailed {
				continue
			}
			cnt := 0
			if tr.Runtime != nil {
				cnt = tr.Runtime.AutoRetryCount
			}
			if cnt < maxRetries {
				failedIDs = append(failedIDs, tr.ID)
			}
		}
		if len(failedIDs) > 0 {
			if created, bErr := r.cfg.Store.BatchCreateRetryAttempts(ctx, job.ID, domain.AttemptTriggerAutoRetry, failedIDs); bErr == nil && len(created) > 0 {
				hasActiveWork = true
				if freshTrials, tErr := r.cfg.Store.ListTrialsByJob(ctx, jobID); tErr == nil {
					trials = freshTrials
				}
				if freshAttempts, aErr := r.cfg.Store.ListActiveAttemptsByJob(ctx, jobID); aErr == nil {
					attempts = freshAttempts
					attByTrial = make(map[string]domain.Attempt, len(attempts))
					for _, att := range attempts {
						attByTrial[att.TrialID] = att
					}
				}
			}
		}
	}

	// 4. Dispatch / unfreeze eligible runnable trials up to job.Concurrency (0 = unlimited).
	type runnableCandidate struct {
		trial     domain.Trial
		attempt   domain.Attempt
		lastEnded time.Time
		neverRan  bool
	}
	var eligible []runnableCandidate
	for _, tr := range trials {
		att, ok := attByTrial[tr.ID]
		if !ok || r.isReaping(att.ID) {
			continue
		}
		if effectiveDesiredMode(job.DesiredState, tr.DesiredState) != shim.ModeRun {
			continue
		}
		if att.State != domain.AttemptStatePending && att.State != domain.AttemptStatePaused {
			continue
		}
		if att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeHotFreeze && observedDesiredMode[att.ID] == shim.ModeRun {
			continue
		}
		lastEnd, hasEnd := lastClosedSliceEndedAt(att)
		eligible = append(eligible, runnableCandidate{
			trial:     tr,
			attempt:   att,
			lastEnded: lastEnd,
			neverRan:  !hasEnd,
		})
	}

	// Fair round-robin ordering: lastSliceEndedAt ASC NULLS FIRST, trial.ID ASC.
	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].neverRan != eligible[j].neverRan {
			return eligible[i].neverRan
		}
		if !eligible[i].neverRan && !eligible[i].lastEnded.Equal(eligible[j].lastEnded) {
			return eligible[i].lastEnded.Before(eligible[j].lastEnded)
		}
		return eligible[i].trial.ID < eligible[j].trial.ID
	})

	limit := job.Concurrency
	for _, cand := range eligible {
		if limit > 0 && activeCount >= limit {
			break
		}
		if exec == nil {
			_, finErr := r.cfg.Store.FinalizeAttempt(ctx, cand.attempt.ID, store.AttemptFinalization{
				State:             domain.AttemptStateFailed,
				TerminationReason: domain.TerminationSetupError,
				Error:             fmt.Sprintf("no attempt executor registered for mode %q", job.Mode),
				FinishedAt:        time.Now().UTC(),
			})
			if finErr != nil && !errors.Is(finErr, store.ErrInvalidTransition) {
				log.Printf("[reconciler] FinalizeAttempt(%s, no-executor) failed: %v", cand.attempt.ID, finErr)
			}
			continue
		}

		// Case A: Hot-frozen attempt -> Control(ModeRun) to unfreeze in place.
		if cand.attempt.State == domain.AttemptStatePaused && cand.attempt.SwapMode == shim.SwapModeHotFreeze {
			handle := attemptHandleFromRow(cand.attempt)
			if cErr := exec.Control(ctx, handle, shim.ControlCmd{Mode: shim.ModeRun}); cErr != nil {
				if errors.Is(cErr, shim.ErrShimDead) {
					r.launchAsyncReap(exec, handle, domain.AttemptStateFailed, domain.TerminationShimCrash, "hot-frozen worker died before resume")
				}
				continue
			}
			observedDesiredMode[cand.attempt.ID] = shim.ModeRun
			activeCount++
			hasActiveWork = true
			continue
		}

		// Case B: Pending or cold-swapped attempt -> ClaimAttemptStarting + Start(AttemptSpec).
		attemptDir := cand.attempt.ArtifactDir
		if attemptDir == "" && r.cfg.Artifacts != nil {
			attemptDir = r.cfg.Artifacts.AttemptDir(job.ID, cand.attempt.ID)
		}
		claimed, cErr := r.cfg.Store.ClaimAttemptStarting(ctx, cand.attempt.ID, attemptDir, "")
		if cErr != nil {
			continue
		}
		isResume := cand.attempt.State == domain.AttemptStatePaused
		spec := r.buildAttemptSpec(job, &cand.trial, claimed, isResume)
		r.registerAttemptJob(claimed.ID, job.ID, claimed.LastEventSeq)

		if _, sErr := exec.Start(ctx, spec); sErr != nil {
			r.cleanupAttemptTracking(claimed.ID, claimed.TrialID)
			_, finErr := r.cfg.Store.FinalizeAttempt(ctx, claimed.ID, store.AttemptFinalization{
				State:             domain.AttemptStateFailed,
				Turns:             claimed.Turns,
				InputTokens:       claimed.InputTokens,
				OutputTokens:      claimed.OutputTokens,
				CachedTokens:      claimed.CachedTokens,
				CostNative:        claimed.CostNative,
				Currency:          claimed.Currency,
				CostUSD:           claimed.CostUSD,
				AvgTTFTMS:         claimed.AvgTTFTMS,
				TPS:               claimed.TPS,
				ToolCalls:         claimed.ToolCalls,
				NetRequests:       claimed.NetRequests,
				LastEventSeq:      claimed.LastEventSeq,
				TerminationReason: domain.TerminationSetupError,
				Error:             sErr.Error(),
				StartedAt:         claimed.StartedAt,
				FinishedAt:        time.Now().UTC(),
			})
			if finErr != nil && !errors.Is(finErr, store.ErrInvalidTransition) {
				log.Printf("[reconciler] FinalizeAttempt(%s, start-failed) failed: %v", claimed.ID, finErr)
			}
			continue
		}
		activeCount++
		hasActiveWork = true
	}

	// 5. Publish trial.updated / job.updated diffs whenever projections changed.
	r.publishJobDiffs(ctx, jobID)

	if activeCount > 0 {
		hasActiveWork = true
	}
	return hasActiveWork, minSliceWait
}

func (r *Reconciler) issuePauseControl(
	ctx context.Context,
	exec shim.AttemptExecutor,
	att domain.Attempt,
	reason string,
	maxPausedMemMB int,
	hotFrozenMemMB int,
	pausingAttemptID *string,
	observedDesiredMode map[string]shim.DesiredMode,
) bool {
	if exec == nil {
		return false
	}
	remBudget := 0
	if maxPausedMemMB > 0 {
		if *pausingAttemptID != "" && *pausingAttemptID != att.ID {
			// Strict per-job hot-freeze serialization: wait for in-flight pause to report frozen_memory_mb.
			return false
		}
		remBudget = maxPausedMemMB - hotFrozenMemMB
		if remBudget <= 0 {
			remBudget = -1 // Disallow hot-freeze (fail-closed OOM); cold-swap ignores this.
		}
		if att.State == domain.AttemptStateStarting || att.State == domain.AttemptStateRunning {
			*pausingAttemptID = att.ID
		}
	}

	handle := attemptHandleFromRow(att)
	err := exec.Control(ctx, handle, shim.ControlCmd{
		Mode:              shim.ModePause,
		PauseReason:       reason,
		MaxFreezeBudgetMB: remBudget,
	})
	if errors.Is(err, shim.ErrShimDead) {
		r.launchAsyncReap(exec, handle, domain.AttemptStateFailed, domain.TerminationShimCrash, "attempt worker died during pause")
		return false
	}
	if err == nil {
		observedDesiredMode[att.ID] = shim.ModePause
		return true
	}
	return false
}

func (r *Reconciler) buildAttemptSpec(
	job *domain.Job,
	trial *domain.Trial,
	claimed *domain.Attempt,
	resume bool,
) shim.AttemptSpec {
	jobCopy := *job
	trialCopy := *trial
	trialCopy.ActiveAttemptID = claimed.ID
	trialCopy.AttemptNo = claimed.AttemptNo
	trialCopy.ArtifactDir = claimed.ArtifactDir

	resumeCount := 0
	for _, sl := range claimed.Slices {
		if sl.SwapMode == shim.SwapModeColdSwap {
			resumeCount++
		}
	}

	resumeGrace := r.cfg.ResumeGraceSec
	if job.Manifest != nil && job.Manifest.Preemption.ResumeGraceSec > 0 {
		resumeGrace = job.Manifest.Preemption.ResumeGraceSec
	}

	spec := shim.AttemptSpec{
		AttemptID:              claimed.ID,
		TrialID:                trial.ID,
		JobID:                  job.ID,
		AttemptNo:              claimed.AttemptNo,
		SliceNo:                claimed.SliceNo,
		Resume:                 resume,
		ResumeCount:            resumeCount,
		PriorLastSeq:           claimed.LastEventSeq,
		PriorDurationMS:        store.ComputeAttemptDurationMS(domain.AttemptStatePaused, claimed.Slices, time.Time{}),
		PriorSlices:            append([]domain.AttemptSlice(nil), claimed.Slices...),
		AttemptDir:             claimed.ArtifactDir,
		Mode:                   job.Mode,
		Job:                    &jobCopy,
		Trial:                  &trialCopy,
		CheckpointImage:        claimed.CheckpointImage,
		WorkspaceRetention:     string(runtime.ResolveWorkspaceRetentionPolicy(job)),
		Workspace:              r.cfg.WorkspaceDir,
		GatewayImage:           r.cfg.GatewayImage,
		NetDockImage:           r.cfg.NetDockImage,
		ToolDockBin:            r.cfg.ToolDockBin,
		ToolDockStack:          r.cfg.ToolDockStack,
		ToolBusMCPBin:          r.cfg.ToolBusMCPBin,
		HostGatewayBaseURL:     r.cfg.HostGatewayBaseURL,
		ResumeGraceSec:         resumeGrace,
		DefaultWallTimeoutSec:  r.cfg.DefaultWallTimeoutSec,
		SidecarReadyTimeoutSec: r.cfg.SidecarReadyTimeoutSec,
		OnEvent:                r.HandleTraceEvent,
	}
	if len(trial.Extra) > 0 || len(job.Extra) > 0 {
		extra := make(map[string]any, len(job.Extra)+len(trial.Extra))
		for k, v := range job.Extra {
			extra[k] = v
		}
		for k, v := range trial.Extra {
			extra[k] = v
		}
		spec.Extra = extra
	}
	spec.ResolvePaths()
	if r.cfg.SpecMutator != nil {
		r.cfg.SpecMutator(&spec)
	}
	return spec
}

func (r *Reconciler) pruneJobSigs(jobID string) {
	delete(r.lastJobSig, jobID)
	for _, tid := range r.jobTrialIDs[jobID] {
		delete(r.lastTrialSig, tid)
	}
	delete(r.jobTrialIDs, jobID)
}

// --- Async Reap Coordination ---

func (r *Reconciler) launchAsyncReap(
	exec shim.AttemptExecutor,
	handle shim.AttemptHandle,
	finalState domain.AttemptState,
	termReason string,
	errMsg string,
) {
	r.reapMu.Lock()
	if _, active := r.reaping[handle.AttemptID]; active {
		r.reapMu.Unlock()
		return
	}
	r.reaping[handle.AttemptID] = handle.JobID
	r.reapMu.Unlock()

	r.reapWG.Add(1)
	go func() {
		defer r.reapWG.Done()
		if exec != nil {
			reapCtx, cancel := context.WithTimeout(context.Background(), defaultReapTimeout)
			_ = exec.Reap(reapCtx, handle)
			cancel()
		}
		r.reapMu.Lock()
		r.reapResults = append(r.reapResults, reapOutcome{
			attemptID:  handle.AttemptID,
			trialID:    handle.TrialID,
			jobID:      handle.JobID,
			finalState: finalState,
			termReason: termReason,
			errMsg:     errMsg,
		})
		r.reapMu.Unlock()
		r.Poke()
	}()
}

func (r *Reconciler) drainReapResults(ctx context.Context, dirtyJobs map[string]bool) {
	r.reapMu.Lock()
	if len(r.reapResults) == 0 {
		r.reapMu.Unlock()
		return
	}
	batch := r.reapResults
	r.reapResults = nil
	r.reapMu.Unlock()

	now := time.Now().UTC()
	var retryLater []reapOutcome
	for _, out := range batch {
		att, err := r.cfg.Store.GetAttempt(ctx, out.attemptID)
		if err != nil {
			log.Printf("[reconciler] drainReapResults GetAttempt(%s) failed (re-queueing): %v", out.attemptID, err)
			retryLater = append(retryLater, out)
			continue
		}
		if att != nil && !att.State.IsTerminal() {
			_, finErr := r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
				State:             out.finalState,
				Turns:             att.Turns,
				InputTokens:       att.InputTokens,
				OutputTokens:      att.OutputTokens,
				CachedTokens:      att.CachedTokens,
				CostNative:        att.CostNative,
				Currency:          att.Currency,
				CostUSD:           att.CostUSD,
				AvgTTFTMS:         att.AvgTTFTMS,
				TPS:               att.TPS,
				ToolCalls:         att.ToolCalls,
				NetRequests:       att.NetRequests,
				LastEventSeq:      max(att.LastEventSeq, r.getEventLastSeq(att.ID)),
				Reward:            att.Reward,
				TerminationReason: out.termReason,
				Error:             out.errMsg,
				StartedAt:         att.StartedAt,
				FinishedAt:        now,
			})
			if finErr != nil && !errors.Is(finErr, store.ErrInvalidTransition) {
				log.Printf("[reconciler] drainReapResults FinalizeAttempt(%s) failed (re-queueing): %v", att.ID, finErr)
				retryLater = append(retryLater, out)
				continue
			}
		}
		r.cleanupAttemptTracking(out.attemptID, out.trialID)
		if out.jobID != "" {
			dirtyJobs[out.jobID] = true
		}

		r.reapMu.Lock()
		delete(r.reaping, out.attemptID)
		r.reapMu.Unlock()
	}
	if len(retryLater) > 0 {
		r.reapMu.Lock()
		r.reapResults = append(retryLater, r.reapResults...)
		r.reapMu.Unlock()
	}
}

func (r *Reconciler) isReaping(attemptID string) bool {
	r.reapMu.Lock()
	_, v := r.reaping[attemptID]
	r.reapMu.Unlock()
	return v
}

func (r *Reconciler) hasAnyReaping() bool {
	r.reapMu.Lock()
	n := len(r.reaping) + len(r.reapResults)
	r.reapMu.Unlock()
	return n > 0
}

func (r *Reconciler) hasReapingForJob(jobID string) bool {
	r.reapMu.Lock()
	defer r.reapMu.Unlock()
	for _, out := range r.reapResults {
		if out.jobID == jobID {
			return true
		}
	}
	for _, jid := range r.reaping {
		if jid == jobID {
			return true
		}
	}
	return false
}

func (r *Reconciler) cleanupAttemptTracking(attemptID, trialID string) {
	r.eventMu.Lock()
	delete(r.attemptJobs, attemptID)
	delete(r.eventLastSeq, attemptID)
	r.eventMu.Unlock()
	delete(r.cancelSentAt, attemptID)
	r.callTrialCleanup(trialID)
}

func (r *Reconciler) callTrialCleanup(trialID string) {
	if trialID == "" {
		return
	}
	r.mu.RLock()
	fn := r.onTrialCleanup
	r.mu.RUnlock()
	if fn != nil {
		fn(trialID)
	}
}

// --- Event Diffing & Helpers ---

func (r *Reconciler) publishJobDiffs(ctx context.Context, jobID string) {
	if r.cfg.Bus == nil {
		return
	}
	job, err := r.cfg.Store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return
	}
	trials, err := r.cfg.Store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return
	}
	tids := make([]string, 0, len(trials))
	for _, tr := range trials {
		tids = append(tids, tr.ID)
		sig := trialSignature(tr)
		if r.lastTrialSig[tr.ID] != sig {
			r.lastTrialSig[tr.ID] = sig
			r.cfg.Bus.Publish(jobID, "trial.updated", tr)
		}
	}
	r.jobTrialIDs[jobID] = tids
	jSig := jobSignature(*job)
	if r.lastJobSig[jobID] != jSig {
		r.lastJobSig[jobID] = jSig
		r.cfg.Bus.Publish(jobID, "job.updated", *job)
	}
}

func trialSignature(tr domain.Trial) string {
	var rwStatus string
	var rwScore float64
	if tr.Reward != nil {
		rwStatus = tr.Reward.Status
		rwScore = tr.Reward.Score
	}
	var pauseCnt, coldCnt, frozenMem, autoRetry int
	var swapMode, pausedReason, termReason string
	if tr.Runtime != nil {
		pauseCnt = tr.Runtime.PauseCount
		coldCnt = tr.Runtime.ColdSwapCount
		frozenMem = tr.Runtime.FrozenMemoryMB
		autoRetry = tr.Runtime.AutoRetryCount
		swapMode = tr.Runtime.SwapMode
		pausedReason = tr.Runtime.PausedReason
		termReason = tr.Runtime.TerminationReason
	}
	var msSig string
	if len(tr.LiveMilestones) > 0 {
		var achievedIDs []string
		for _, m := range tr.LiveMilestones {
			if m.Achieved {
				achievedIDs = append(achievedIDs, m.ID)
			}
		}
		msSig = fmt.Sprintf("%d:%d:%s", len(tr.LiveMilestones), len(achievedIDs), strings.Join(achievedIDs, ","))
	}
	return fmt.Sprintf("%s|%s|%s|%d|%d|%d|%d|%.4f|%s|%d|%d|%s|%s|%d|%d|%s|%s|%.4f|%s|%s",
		tr.ActiveAttemptID, tr.Status, tr.DesiredState, tr.AttemptNo,
		tr.Turns, tr.InputTokens, tr.OutputTokens, tr.CostNative, tr.Currency,
		pauseCnt, coldCnt, swapMode, pausedReason, frozenMem, autoRetry, termReason,
		rwStatus, rwScore, tr.Error, msSig)
}

func jobSignature(j domain.Job) string {
	return fmt.Sprintf("%s|%s|%d|%d|%d|%d|%d|%d|%.4f|%s|%d|%d|%s",
		j.Status, j.DesiredState, j.Concurrency, j.TotalTrials, j.CompletedTrials,
		j.PassedTrials, j.FailedTrials, j.EvaluatedTrials, j.TotalCostNative, j.Currency,
		j.TotalInputTokens, j.TotalOutputTokens, j.AbortReason)
}

func attemptHandleFromRow(att domain.Attempt) shim.AttemptHandle {
	return shim.AttemptHandle{
		AttemptID:  att.ID,
		TrialID:    att.TrialID,
		JobID:      att.JobID,
		SliceNo:    att.SliceNo,
		AttemptDir: att.ArtifactDir,
	}
}

func effectiveDesiredMode(jobState domain.JobDesiredState, trialState domain.TrialDesiredState) shim.DesiredMode {
	if jobState == domain.JobDesiredCancelled || trialState == domain.TrialDesiredCancel {
		return shim.ModeCancel
	}
	if jobState == domain.JobDesiredPaused || trialState == domain.TrialDesiredPause {
		return shim.ModePause
	}
	return shim.ModeRun
}

func openSliceStartedAt(att domain.Attempt) time.Time {
	for i := len(att.Slices) - 1; i >= 0; i-- {
		if att.Slices[i].EndedAt == nil && !att.Slices[i].StartedAt.IsZero() {
			return att.Slices[i].StartedAt
		}
	}
	return time.Time{}
}

func lastClosedSliceEndedAt(att domain.Attempt) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, sl := range att.Slices {
		if sl.EndedAt != nil && !sl.EndedAt.IsZero() {
			if !found || sl.EndedAt.After(latest) {
				latest = *sl.EndedAt
				found = true
			}
		}
	}
	return latest, found
}

func checkJobBudgetExceeded(job *domain.Job) string {
	if job == nil || job.Manifest == nil {
		return ""
	}
	jb := job.Manifest.JobBudget
	if jb.TotalMaxTokens <= 0 && jb.TotalMaxCost <= 0 {
		return ""
	}
	totalTokens := job.TotalInputTokens + job.TotalOutputTokens
	if jb.TotalMaxTokens > 0 && totalTokens >= jb.TotalMaxTokens {
		return fmt.Sprintf("job_budget_exceeded: total_tokens %d >= %d", totalTokens, jb.TotalMaxTokens)
	}
	if jb.TotalMaxCost > 0 && job.TotalCostNative >= jb.TotalMaxCost {
		cur := job.Currency
		if cur == "" {
			cur = jb.Currency
		}
		return fmt.Sprintf("job_budget_exceeded: total_cost %.4f >= %.4f %s", job.TotalCostNative, jb.TotalMaxCost, strings.TrimSpace(cur))
	}
	return ""
}

func hasScriptObservation(obs []domain.Observation) bool {
	for _, o := range obs {
		if strings.EqualFold(strings.TrimSpace(o.Source), "script") {
			return true
		}
	}
	return false
}

func synthesizeScriptObservation(att domain.Attempt, rw *domain.Reward) *domain.Observation {
	if rw == nil || rw.Status == "pending_evaluation" {
		return nil
	}
	grader := ""
	mode := ""
	if rw.Extra != nil {
		grader, _ = rw.Extra["grader"].(string)
		mode, _ = rw.Extra["mode"].(string)
	}
	if !(grader == "harbor_isolated" || grader == "dry_run" || mode == "dry_run" || len(rw.Metrics) > 0 || len(rw.Milestones) > 0 || rw.HasPassFail()) {
		return nil
	}
	judgeID := "harbor-test-sh"
	if grader == "dry_run" || mode == "dry_run" {
		judgeID = "dry-run"
	} else if grader == "" {
		judgeID = "runtime-check"
	}
	var obsMetrics map[string]domain.MetricValue
	if len(rw.Metrics) > 0 {
		obsMetrics = make(map[string]domain.MetricValue, len(rw.Metrics))
		for k, mv := range rw.Metrics {
			obsMetrics[k] = mv
		}
	} else if len(rw.Breakdown) > 0 {
		obsMetrics = make(map[string]domain.MetricValue, len(rw.Breakdown))
		for k, v := range rw.Breakdown {
			obsMetrics[k] = domain.NumberMetric(v)
		}
	}
	score := rw.Score
	return &domain.Observation{
		TrialID:     att.TrialID,
		AttemptID:   att.ID,
		JobID:       att.JobID,
		Source:      "script",
		JudgeID:     judgeID,
		EvaluatorID: "harbor_script",
		InputScope:  "environment",
		Passed:      rw.PassedState(),
		Score:       &score,
		Metrics:     obsMetrics,
		Milestones:  rw.Milestones,
		Rationale:   rw.VerifierOutput,
	}
}

func hasAutoLLMJudge(evalSpec *domain.EvaluationSpec) bool {
	if evalSpec == nil {
		return false
	}
	for _, ev := range evalSpec.Evaluators {
		if strings.EqualFold(ev.Type, "llm_judge") && strings.EqualFold(ev.Trigger, "auto") {
			return true
		}
	}
	return false
}
