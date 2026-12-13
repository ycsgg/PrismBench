package reconciler

import (
	"context"
	"errors"
	"fmt"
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
	defaultActivePollInterval  = 200 * time.Millisecond
	defaultIdlePollInterval    = 2 * time.Second
	defaultCancelGraceTimeout  = 30 * time.Second
	defaultMaxProbeConcurrency = 16
	minDynamicPollInterval     = 20 * time.Millisecond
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

// Config configures a single-actor level-triggered Reconciler.
type Config struct {
	Store               *store.Store
	Artifacts           *store.ArtifactStore
	Bus                 EventPublisher
	DataDir             string
	WorkspaceDir        string
	DefaultMode         string
	DefaultExecutor     shim.AttemptExecutor
	Executors           map[string]shim.AttemptExecutor
	ActivePollInterval  time.Duration
	IdlePollInterval    time.Duration
	CancelGraceTimeout  time.Duration
	MaxProbeConcurrency int

	// Runtime config copied onto self-contained AttemptSpecs for prism-shim.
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

type probeTarget struct {
	jobMode    string
	attempt    domain.Attempt
	handle     shim.AttemptHandle
	eventsPath string
	prevOffset int64
}

type probeResult struct {
	target     probeTarget
	status     shim.AttemptStatus
	err        error
	newEvents  []domain.TraceEvent
	nextOffset int64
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
// for PrismBench v2. It observes live attempts via AttemptExecutor.Status + incremental
// events.jsonl tailing, commits progress & finalizations serially to SQLite, pushes
// non-blocking Control commands, and spawns/unfreezes attempts up to job.Concurrency.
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

	// Single-actor-owned state (accessed ONLY inside run() / reconcileOnce()).
	eventOffsets map[string]int64
	eventLastSeq map[string]int64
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
	if cfg.MaxProbeConcurrency <= 0 {
		cfg.MaxProbeConcurrency = defaultMaxProbeConcurrency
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
		eventOffsets:   make(map[string]int64),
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

// SetDockerReaper registers a job-level Docker cleanup hook used by ReapJobNow.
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

// Stop stops the Reconciler loop cleanly WITHOUT touching live detached prism-shim processes.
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
		// Even if jobs exist, check if all remaining jobs are purely paused (no active/runnable work).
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
	var firstErr error
	job, err := r.cfg.Store.GetJob(ctx, jobID)
	if err == nil && job != nil {
		exec := r.executorFor(job.Mode)
		attempts, aErr := r.cfg.Store.ListActiveAttemptsByJob(ctx, jobID)
		if aErr == nil && exec != nil {
			for _, att := range attempts {
				if att.State.IsTerminal() {
					continue
				}
				handle := attemptHandleFromRow(att)
				if rErr := exec.Reap(ctx, handle); rErr != nil && firstErr == nil {
					firstErr = rErr
				}
				now := time.Now().UTC()
				_, _ = r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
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
					LastEventSeq:      att.LastEventSeq,
					Reward:            att.Reward,
					TerminationReason: domain.TerminationCancelled,
					Error:             "cancelled",
					StartedAt:         att.StartedAt,
					FinishedAt:        now,
				})
				r.callTrialCleanup(att.TrialID)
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

// reconcileOnce performs one non-blocking desired/actual reconciliation pass:
//  1. Drain completed async Reap results.
//  2. Parallel bounded fan-out (cap 16) for Status() + incremental events.jsonl tail.
//  3. Serial SQLite commits (progress, slices, finalizations, rewards, auto-judge hooks).
//  4. Per-job reconciliation: job_budget, cancel/pause/time-slice controls, auto-retry, round-robin dispatch.
//  5. Publish changed trial.updated / job.updated diffs to EventBus.
func (r *Reconciler) reconcileOnce(ctx context.Context) time.Duration {
	if r.cfg.Store == nil {
		return r.cfg.IdlePollInterval
	}

	// Phase 0: Commit completed async Reap outcomes serially.
	dirtyJobs := make(map[string]bool)
	r.drainReapResults(ctx, dirtyJobs)

	// Load jobs needing reconciliation.
	jobs, err := r.cfg.Store.ListJobsNeedingReconcile(ctx)
	if err != nil {
		return r.cfg.ActivePollInterval
	}

	// Track active job set for IsJobActive.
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

	// Phase 1: Collect live probe targets across all jobs.
	type jobSnapshot struct {
		job      domain.Job
		attempts []domain.Attempt
	}
	snaps := make([]jobSnapshot, 0, len(jobs))
	var targets []probeTarget
	for _, job := range jobs {
		attempts, aErr := r.cfg.Store.ListActiveAttemptsByJob(ctx, job.ID)
		if aErr != nil {
			continue
		}
		snaps = append(snaps, jobSnapshot{job: job, attempts: attempts})
		for _, att := range attempts {
			needsProbe := att.State.IsActive() || (att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeHotFreeze)
			if !needsProbe || r.isReaping(att.ID) {
				continue
			}
			// Seed eventLastSeq from SQLite on first observation (e.g. after prismd restart).
			if _, seen := r.eventLastSeq[att.ID]; !seen {
				r.eventLastSeq[att.ID] = att.LastEventSeq
			}
			targets = append(targets, probeTarget{
				jobMode:    job.Mode,
				attempt:    att,
				handle:     attemptHandleFromRow(att),
				eventsPath: r.attemptEventsPath(att),
				prevOffset: r.eventOffsets[att.ID],
			})
		}
	}

	// Bounded parallel fan-out (cap 16) for Status() probes & events.jsonl tailing.
	probeResults := r.runProbesParallel(ctx, targets)

	// Phase 2: Serial SQLite commit phase for all probe results.
	// Record authoritative shim-reported DesiredMode per attempt for this pass (zero cross-tick shadow caches).
	observedDesiredMode := make(map[string]shim.DesiredMode, len(probeResults))
	for _, pr := range probeResults {
		att := pr.target.attempt
		dirtyJobs[att.JobID] = true
		r.publishIncrementalEvents(att, pr.newEvents, pr.nextOffset)

		if pr.err != nil {
			if errors.Is(pr.err, shim.ErrShimDead) {
				r.handleDeadShim(ctx, att, pr.target)
			}
			continue
		}
		observedDesiredMode[att.ID] = pr.status.DesiredMode
		r.commitProbeStatus(ctx, att, pr.status)
	}

	// Phase 3: Per-job desired/actual reconciliation.
	hasActiveWork := r.hasAnyReaping()
	minNextWait := r.cfg.IdlePollInterval

	for _, snap := range snaps {
		jobActive, sliceWait := r.reconcileJob(ctx, snap.job.ID, observedDesiredMode)
		if jobActive {
			hasActiveWork = true
		}
		if sliceWait > 0 && sliceWait < minNextWait {
			minNextWait = sliceWait
		}
		delete(dirtyJobs, snap.job.ID)
	}

	// Publish final diffs for any jobs that finished during Phase 0/2 and left ListJobsNeedingReconcile,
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

func (r *Reconciler) runProbesParallel(ctx context.Context, targets []probeTarget) []probeResult {
	if len(targets) == 0 {
		return nil
	}
	results := make([]probeResult, len(targets))
	workers := r.cfg.MaxProbeConcurrency
	if len(targets) < workers {
		workers = len(targets)
	}

	idxCh := make(chan int, len(targets))
	for i := range targets {
		idxCh <- i
	}
	close(idxCh)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range idxCh {
				t := targets[idx]
				res := probeResult{target: t, nextOffset: t.prevOffset}
				if t.eventsPath != "" {
					if evs, nextOff, err := store.ReadAttemptEventsFromOffset(t.eventsPath, t.prevOffset); err == nil {
						res.newEvents = evs
						res.nextOffset = nextOff
					}
				}
				exec := r.executorFor(t.jobMode)
				if exec == nil {
					res.err = fmt.Errorf("no executor registered for mode %q", t.jobMode)
				} else {
					st, err := exec.Status(ctx, t.handle)
					res.status = st
					res.err = err
				}
				results[idx] = res
			}
		}()
	}
	wg.Wait()
	return results
}

func (r *Reconciler) publishIncrementalEvents(att domain.Attempt, events []domain.TraceEvent, nextOffset int64) {
	if nextOffset > r.eventOffsets[att.ID] {
		r.eventOffsets[att.ID] = nextOffset
	}
	if len(events) == 0 {
		return
	}
	lastSeq := r.eventLastSeq[att.ID]
	for _, ev := range events {
		if ev.Seq > 0 && ev.Seq <= lastSeq {
			continue
		}
		if ev.Seq > lastSeq {
			lastSeq = ev.Seq
		}
		if ev.AttemptID == "" {
			ev.AttemptID = att.ID
		}
		if ev.TrialID == "" {
			ev.TrialID = att.TrialID
		}
		if r.cfg.Bus != nil {
			// Strip heavy raw Request/Response blobs from live SSE payloads.
			pub := ev
			pub.Request = nil
			pub.Response = nil
			r.cfg.Bus.Publish(att.JobID, "trace.event", pub)
		}
	}
	r.eventLastSeq[att.ID] = lastSeq
}

func (r *Reconciler) handleDeadShim(ctx context.Context, att domain.Attempt, target probeTarget) {
	finalState := domain.AttemptStateFailed
	termReason := domain.TerminationShimCrash
	errMsg := "prism-shim exited unexpectedly"

	// If cancel was already requested on this attempt, classify death as cancelled.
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

	exec := r.executorFor(target.jobMode)
	r.launchAsyncReap(exec, target.handle, finalState, termReason, errMsg)
}

func (r *Reconciler) commitProbeStatus(ctx context.Context, att domain.Attempt, st shim.AttemptStatus) {
	if st.PID > 0 && st.PID != att.ShimPID {
		_ = r.cfg.Store.SetAttemptShimPID(ctx, att.ID, st.PID)
	}

	lastSeq := st.LastEventSeq
	if seen := r.eventLastSeq[att.ID]; seen > lastSeq {
		lastSeq = seen
	}

	if st.State.IsTerminal() {
		// Final tail pass so events flushed right before state.<slice_no>.json exit are never missed.
		if eventsPath := r.attemptEventsPath(att); eventsPath != "" {
			if evs, nextOff, err := store.ReadAttemptEventsFromOffset(eventsPath, r.eventOffsets[att.ID]); err == nil && len(evs) > 0 {
				r.publishIncrementalEvents(att, evs, nextOff)
				if seen := r.eventLastSeq[att.ID]; seen > lastSeq {
					lastSeq = seen
				}
			}
		}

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
		}
		r.cleanupAttemptTracking(att.ID, att.TrialID)
		return
	}

	// Non-terminal progress commit.
	prog := store.AttemptProgress{
		State:           st.State,
		ShimPID:         st.PID,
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
		StartedAt:       st.StartedAt,
		Slices:          st.Slices,
	}
	_ = r.cfg.Store.UpdateAttemptProgress(ctx, att.ID, prog)

	// If shim reports SliceStartedAt without explicit Slices, ensure slice row exists.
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

	if st.State == domain.AttemptStatePaused && st.SwapMode == shim.SwapModeColdSwap {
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

	// Compute live resource counters strictly from SQLite + authoritative shim DesiredMode.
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

	// Derive any currently pausing attempt directly from shim-reported DesiredMode (zero shadow cache).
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
				_, _ = r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
					State:             domain.AttemptStateCancelled,
					TerminationReason: domain.TerminationCancelled,
					Error:             "cancelled",
					FinishedAt:        now,
				})
				r.cleanupAttemptTracking(att.ID, att.TrialID)
				continue
			}
			if att.State == domain.AttemptStatePaused && att.SwapMode == shim.SwapModeColdSwap {
				_, _ = r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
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
					LastEventSeq:      att.LastEventSeq,
					TerminationReason: domain.TerminationCancelled,
					Error:             "cancelled",
					StartedAt:         att.StartedAt,
					FinishedAt:        now,
				})
				if att.ArtifactDir != "" {
					_, _ = runtime.PruneTrialArtifacts(att.ArtifactDir, runtime.ResolveWorkspaceRetentionPolicy(job))
				}
				r.cleanupAttemptTracking(att.ID, att.TrialID)
				continue
			}
			if exec != nil {
				handle := attemptHandleFromRow(att)
				if _, sent := r.cancelSentAt[att.ID]; !sent {
					r.cancelSentAt[att.ID] = now
				}
				if err := exec.Control(ctx, handle, shim.ControlCmd{Mode: shim.ModeCancel}); errors.Is(err, shim.ErrShimDead) {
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
				if r.maybeInitiatePause(ctx, exec, att, reason, maxPausedMemMB, hotFrozenMemMB, &pausingAttemptID) {
					observedDesiredMode[att.ID] = shim.ModePause
				}
			}

		case shim.ModeRun:
			if att.State.IsActive() {
				hasActiveWork = true
			}
			if timeSlice > 0 && timeSliceBudget > 0 && att.State == domain.AttemptStateRunning {
				if openStart := openSliceStartedAt(att); !openStart.IsZero() {
					elapsed := now.Sub(openStart)
					if elapsed >= timeSlice {
						if r.maybeInitiatePause(ctx, exec, att, shim.PauseReasonTimeSlice, maxPausedMemMB, hotFrozenMemMB, &pausingAttemptID) {
							observedDesiredMode[att.ID] = shim.ModePause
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
			_, _ = r.cfg.Store.FinalizeAttempt(ctx, cand.attempt.ID, store.AttemptFinalization{
				State:             domain.AttemptStateFailed,
				TerminationReason: domain.TerminationSetupError,
				Error:             fmt.Sprintf("no attempt executor registered for mode %q", job.Mode),
				FinishedAt:        time.Now().UTC(),
			})
			continue
		}

		// Case A: Hot-frozen attempt -> non-blocking Control(ModeRun) to unfreeze in place.
		if cand.attempt.State == domain.AttemptStatePaused && cand.attempt.SwapMode == shim.SwapModeHotFreeze {
			handle := attemptHandleFromRow(cand.attempt)
			if err := exec.Control(ctx, handle, shim.ControlCmd{Mode: shim.ModeRun}); err != nil {
				if errors.Is(err, shim.ErrShimDead) {
					r.launchAsyncReap(exec, handle, domain.AttemptStateFailed, domain.TerminationShimCrash, "hot-frozen prism-shim died before resume")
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
		sockPath := shim.SocketPath(r.cfg.DataDir, cand.attempt.ID)

		claimed, cErr := r.cfg.Store.ClaimAttemptStarting(ctx, cand.attempt.ID, attemptDir, sockPath)
		if cErr != nil {
			continue
		}
		isResume := cand.attempt.State == domain.AttemptStatePaused
		spec := r.buildAttemptSpec(ctx, job, &cand.trial, claimed, isResume)

		handle, sErr := exec.Start(ctx, spec)
		if sErr != nil {
			_, _ = r.cfg.Store.FinalizeAttempt(ctx, claimed.ID, store.AttemptFinalization{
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
			continue
		}
		if handle.PID > 0 {
			_ = r.cfg.Store.SetAttemptShimPID(ctx, claimed.ID, handle.PID)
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

func (r *Reconciler) maybeInitiatePause(
	ctx context.Context,
	exec shim.AttemptExecutor,
	att domain.Attempt,
	reason string,
	maxPausedMemMB int,
	hotFrozenMemMB int,
	pausingAttemptID *string,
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
	}

	handle := attemptHandleFromRow(att)
	err := exec.Control(ctx, handle, shim.ControlCmd{
		Mode:              shim.ModePause,
		PauseReason:       reason,
		MaxFreezeBudgetMB: remBudget,
	})
	if errors.Is(err, shim.ErrShimDead) {
		r.launchAsyncReap(exec, handle, domain.AttemptStateFailed, domain.TerminationShimCrash, "prism-shim died during pause")
		return false
	}
	if err != nil {
		return false
	}
	if maxPausedMemMB > 0 && (att.State == domain.AttemptStateStarting || att.State == domain.AttemptStateRunning) {
		*pausingAttemptID = att.ID
	}
	return true
}

func (r *Reconciler) buildAttemptSpec(
	ctx context.Context,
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
		SockPath:               claimed.ShimSock,
		Mode:                   job.Mode,
		Job:                    &jobCopy,
		Trial:                  &trialCopy,
		Assets:                 r.resolveSpecAssets(ctx, job, trial),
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
	}
	// Copy optional trial/job Extra keys for test_shim / custom executors.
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

// resolveSpecAssets pre-resolves all referenced SQLite assets onto AttemptSpec.Assets
// (including model strategy slots, mounted assets, and any NetDock reviewer LLM model)
// so detached prism-shim processes NEVER open SQLite.
func (r *Reconciler) resolveSpecAssets(ctx context.Context, job *domain.Job, trial *domain.Trial) map[string]domain.Asset {
	if r.cfg.Store == nil || trial == nil {
		return nil
	}
	assets := make(map[string]domain.Asset)
	addAsset := func(kind, id string) *domain.Asset {
		kind = strings.TrimSpace(kind)
		id = strings.TrimSpace(id)
		if kind == "" || id == "" {
			return nil
		}
		key := shim.AssetKey(kind, id)
		if existing, ok := assets[key]; ok {
			return &existing
		}
		a, err := r.cfg.Store.GetAsset(ctx, kind, id)
		if err != nil || a == nil {
			return nil
		}
		assets[key] = *a
		return a
	}

	for _, mid := range trial.ModelSlots {
		addAsset(domain.AssetKindModel, mid)
	}
	var netAsset *domain.Asset
	for kind, id := range trial.Axes {
		a := addAsset(kind, id)
		if kind == domain.AssetKindModel && a != nil {
			for _, slotModelID := range a.ModelSlotsSpec() {
				addAsset(domain.AssetKindModel, slotModelID)
			}
		}
		if kind == domain.AssetKindNetProfile && a != nil {
			netAsset = a
		}
	}
	for rawKey, ids := range trial.Mounted {
		kind := rawKey
		switch rawKey {
		case "skills":
			kind = domain.AssetKindContext
		case "tools":
			kind = domain.AssetKindToolset
		case "mcp_servers":
			kind = domain.AssetKindMCP
		}
		for _, id := range ids {
			addAsset(kind, id)
		}
	}
	// Pre-resolve NetDock LLM reviewer model asset if configured on net_profile or manifest extra.
	var manifestExtra map[string]any
	if job != nil && job.Manifest != nil {
		manifestExtra = job.Manifest.Extra
	}
	if reviewerModelID := runtime.ResolveReviewerModelAssetID(netAsset, manifestExtra); reviewerModelID != "" {
		addAsset(domain.AssetKindModel, reviewerModelID)
	}
	return assets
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
			reapCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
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
	for _, out := range batch {
		att, err := r.cfg.Store.GetAttempt(ctx, out.attemptID)
		if err == nil && att != nil && !att.State.IsTerminal() {
			_, _ = r.cfg.Store.FinalizeAttempt(ctx, att.ID, store.AttemptFinalization{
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
				LastEventSeq:      max(att.LastEventSeq, r.eventLastSeq[att.ID]),
				Reward:            att.Reward,
				TerminationReason: out.termReason,
				Error:             out.errMsg,
				StartedAt:         att.StartedAt,
				FinishedAt:        now,
			})
		}
		r.cleanupAttemptTracking(out.attemptID, out.trialID)
		if out.jobID != "" {
			dirtyJobs[out.jobID] = true
		}

		r.reapMu.Lock()
		delete(r.reaping, out.attemptID)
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
	delete(r.eventOffsets, attemptID)
	delete(r.eventLastSeq, attemptID)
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
	return fmt.Sprintf("%s|%s|%s|%d|%d|%d|%d|%.4f|%s|%d|%d|%s|%s|%d|%d|%s|%s|%.4f|%s",
		tr.ActiveAttemptID, tr.Status, tr.DesiredState, tr.AttemptNo,
		tr.Turns, tr.InputTokens, tr.OutputTokens, tr.CostNative, tr.Currency,
		pauseCnt, coldCnt, swapMode, pausedReason, frozenMem, autoRetry, termReason,
		rwStatus, rwScore, tr.Error)
}

func jobSignature(j domain.Job) string {
	return fmt.Sprintf("%s|%s|%d|%d|%d|%d|%d|%d|%.4f|%s|%d|%d|%s",
		j.Status, j.DesiredState, j.Concurrency, j.TotalTrials, j.CompletedTrials,
		j.PassedTrials, j.FailedTrials, j.EvaluatedTrials, j.TotalCostNative, j.Currency,
		j.TotalInputTokens, j.TotalOutputTokens, j.AbortReason)
}

func (r *Reconciler) attemptEventsPath(att domain.Attempt) string {
	if r.cfg.Artifacts != nil {
		return r.cfg.Artifacts.EventsPath(att.JobID, att.ID)
	}
	if att.ArtifactDir != "" {
		return att.ArtifactDir + "/events.jsonl"
	}
	return ""
}

func attemptHandleFromRow(att domain.Attempt) shim.AttemptHandle {
	var startingSince time.Time
	if att.StartingSince != nil {
		startingSince = *att.StartingSince
	}
	return shim.AttemptHandle{
		AttemptID:     att.ID,
		TrialID:       att.TrialID,
		JobID:         att.JobID,
		SliceNo:       att.SliceNo,
		PID:           att.ShimPID,
		SockPath:      att.ShimSock,
		AttemptDir:    att.ArtifactDir,
		StartingSince: startingSince,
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
