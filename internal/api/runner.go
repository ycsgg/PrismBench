package api

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// TrialRunResult summarizes the outcome of executing and grading a single Trial.
type TrialRunResult struct {
	Reward              *domain.Reward
	Turns               int
	InputTokens         int
	OutputTokens        int
	CachedTokens        int
	CostNative          float64
	Currency            string
	CostUSD             float64
	DurationMS          int64
	AvgTTFTMS           float64
	TPS                 float64
	ToolCalls           int
	NetRequests         int
	PostSearchAbandoned bool
	Deliverables        []domain.Deliverable
}

// TrialRunner is the minimal pluggable execution seam for PrismBench.
// Phase 0 ships with DryRunRunner; Phase 1+ swaps in a Docker + ToolDock + ModelGateway runner
// without modifying the Scheduler, Store, or HTTP API.
type TrialRunner interface {
	RunTrial(ctx context.Context, job *domain.Job, trial *domain.Trial, emit func(domain.TraceEvent)) (*TrialRunResult, error)
}

// Scheduler coordinates concurrent Trial execution, cancellation, persistence, and SSE broadcasting.
type Scheduler struct {
	store     *store.Store
	artifacts *store.ArtifactStore
	bus       *EventBus
	runners   map[string]TrialRunner
	defaultOp string

	mu           sync.Mutex
	cancels      map[string]context.CancelFunc
	trialCancels map[string]context.CancelFunc
	pauseCh      map[string]chan struct{}
	jobDone      map[string]chan struct{}
	wg           sync.WaitGroup
}

// NewScheduler constructs a Scheduler with a default TrialRunner (typically DryRunRunner in Phase 0).
func NewScheduler(st *store.Store, art *store.ArtifactStore, bus *EventBus, defaultRunner TrialRunner) *Scheduler {
	runners := map[string]TrialRunner{}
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
		pauseCh:      make(map[string]chan struct{}),
		jobDone:      make(map[string]chan struct{}),
	}
}

// RegisterRunner registers a named runner mode (e.g. "dry_run", "docker", "tooldock").
func (s *Scheduler) RegisterRunner(mode string, runner TrialRunner) {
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

	s.mu.Lock()
	s.cancels[jobCopy.ID] = cancel
	s.jobDone[jobCopy.ID] = doneCh
	for _, tr := range trialsCopy {
		tCtx, tCancel := context.WithCancel(ctx)
		trialCtxs[tr.ID] = tCtx
		trialCancelsLocal[tr.ID] = tCancel
		s.trialCancels[tr.ID] = tCancel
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
				s.mu.Unlock()
			}
			cancel()
			s.mu.Lock()
			delete(s.cancels, jobCopy.ID)
			if ch, ok := s.pauseCh[jobCopy.ID]; ok {
				close(ch)
				delete(s.pauseCh, jobCopy.ID)
			}
			if s.jobDone[jobCopy.ID] == doneCh {
				delete(s.jobDone, jobCopy.ID)
			}
			s.mu.Unlock()
			close(doneCh)
		}()
		s.executeJob(ctx, cancel, &jobCopy, trialsCopy, trialCtxs, trialCancelsLocal, runner)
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

// CancelTrial cancels a single running or pending trial without affecting sibling trials in the same job.
func (s *Scheduler) CancelTrial(ctx context.Context, trialID string) (*domain.Trial, error) {
	trial, err := s.store.GetTrial(ctx, trialID)
	if err != nil || trial == nil {
		return trial, err
	}

	s.mu.Lock()
	tCancel, active := s.trialCancels[trialID]
	s.mu.Unlock()
	if active && tCancel != nil {
		tCancel()
	}

	if trial.Status == domain.StatusPending || trial.Status == domain.StatusRunning {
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

// PauseJob gracefully pauses dispatching new pending trials for jobID while letting
// already in-flight trials finish cleanly.
func (s *Scheduler) PauseJob(ctx context.Context, jobID string) (*domain.Job, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if job.Status == domain.StatusPaused {
		return job, nil
	}
	if job.Status != domain.StatusRunning && job.Status != domain.StatusPending {
		return nil, fmt.Errorf("job %q is %s and cannot be paused", jobID, job.Status)
	}

	s.mu.Lock()
	if s.pauseCh[jobID] == nil {
		s.pauseCh[jobID] = make(chan struct{})
	}
	s.mu.Unlock()

	job.Status = domain.StatusPaused
	if err := s.store.UpdateJob(ctx, job); err != nil {
		return nil, err
	}
	s.bus.Publish(jobID, "job.updated", *job)
	return job, nil
}

// ResumeJob resumes dispatching pending trials for a paused job. If the server restarted
// while the job was paused, ResumeJob automatically re-enqueues all remaining pending trials.
func (s *Scheduler) ResumeJob(ctx context.Context, jobID string) (*domain.Job, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if job.Status == domain.StatusRunning {
		return job, nil
	}
	if job.Status != domain.StatusPaused {
		return nil, fmt.Errorf("job %q is %s and cannot be resumed", jobID, job.Status)
	}

	s.mu.Lock()
	if ch, ok := s.pauseCh[jobID]; ok {
		close(ch)
		delete(s.pauseCh, jobID)
	}
	_, active := s.cancels[jobID]
	s.mu.Unlock()

	if active {
		job.Status = domain.StatusRunning
		job.FinishedAt = nil
		if err := s.store.UpdateJob(ctx, job); err != nil {
			return nil, err
		}
		s.bus.Publish(jobID, "job.updated", *job)
		return job, nil
	}

	// Job was paused across a prismd restart: re-enqueue remaining pending trials.
	allTrials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	var pending []domain.Trial
	for _, tr := range allTrials {
		if tr.Status == domain.StatusPending {
			pending = append(pending, tr)
		}
	}
	if len(pending) == 0 {
		refreshed, _ := s.store.RecalculateJobSummary(ctx, jobID)
		if refreshed != nil {
			job = refreshed
		}
		now := time.Now().UTC()
		job.Status = domain.StatusCompleted
		job.FinishedAt = &now
		_ = s.store.UpdateJob(ctx, job)
		s.bus.Publish(jobID, "job.updated", *job)
		return job, nil
	}

	job.Status = domain.StatusRunning
	job.FinishedAt = nil
	if err := s.store.UpdateJob(ctx, job); err != nil {
		return nil, err
	}
	s.bus.Publish(jobID, "job.updated", *job)
	s.Enqueue(job, pending)
	return job, nil
}

func (s *Scheduler) isJobPaused(jobID string) bool {
	s.mu.Lock()
	_, paused := s.pauseCh[jobID]
	s.mu.Unlock()
	return paused
}

func (s *Scheduler) waitIfPaused(ctx context.Context, jobID string) bool {
	for {
		s.mu.Lock()
		ch := s.pauseCh[jobID]
		s.mu.Unlock()
		if ch == nil {
			return ctx.Err() == nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
	}
}

// CancelJob cancels an in-flight or paused job.
func (s *Scheduler) CancelJob(ctx context.Context, jobID string) (*domain.Job, error) {
	s.mu.Lock()
	cancel, active := s.cancels[jobID]
	if ch, ok := s.pauseCh[jobID]; ok {
		close(ch)
		delete(s.pauseCh, jobID)
	}
	s.mu.Unlock()
	if active {
		cancel()
	}

	job, err := s.store.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return job, err
	}
	if job.Status == domain.StatusPending || job.Status == domain.StatusRunning || job.Status == domain.StatusPaused {
		if !active {
			if allTrials, lErr := s.store.ListTrialsByJob(ctx, jobID); lErr == nil {
				for i := range allTrials {
					if allTrials[i].Status == domain.StatusPending || allTrials[i].Status == domain.StatusRunning {
						s.markTrialCancelled(ctx, jobID, &allTrials[i])
					}
				}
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

func (s *Scheduler) executeJob(
	ctx context.Context,
	jobCancel context.CancelFunc,
	job *domain.Job,
	trials []domain.Trial,
	trialCtxs map[string]context.Context,
	trialCancels map[string]context.CancelFunc,
	runner TrialRunner,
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

	concurrency := 4
	if job.Manifest != nil {
		if job.Manifest.Concurrency == 0 {
			concurrency = len(trials)
		} else if job.Manifest.Concurrency > 0 {
			concurrency = job.Manifest.Concurrency
		}
	}
	if concurrency > len(trials) && len(trials) > 0 {
		concurrency = len(trials)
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

	sem := make(chan struct{}, concurrency)
	var trialWG sync.WaitGroup

	for i := range trials {
		tr := trials[i]
		tCtx := trialCtxs[tr.ID]
		if tCtx == nil {
			tCtx = ctx
		}
		tCancel := trialCancels[tr.ID]
		trialWG.Add(1)
		go func(trial domain.Trial, trialCtx context.Context, trialCancel context.CancelFunc) {
			defer trialWG.Done()
			defer func() {
				if trialCancel != nil {
					trialCancel()
				}
				s.mu.Lock()
				delete(s.trialCancels, trial.ID)
				s.mu.Unlock()
			}()
			for {
				if !s.waitIfPaused(trialCtx, job.ID) {
					s.markTrialCancelled(bg, job.ID, &trial)
					return
				}
				select {
				case sem <- struct{}{}:
					if s.isJobPaused(job.ID) {
						<-sem
						continue
					}
					defer func() { <-sem }()
					goto runTrial
				case <-trialCtx.Done():
					s.markTrialCancelled(bg, job.ID, &trial)
					return
				}
			}

		runTrial:
			if trialCtx.Err() != nil {
				s.markTrialCancelled(bg, job.ID, &trial)
				return
			}

			s.runSingleTrial(trialCtx, job, &trial, runner, checkJobBudget)
		}(tr, tCtx, tCancel)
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

func (s *Scheduler) runSingleTrial(ctx context.Context, job *domain.Job, trial *domain.Trial, runner TrialRunner, onSummary func(*domain.Job)) {
	bg := context.Background()
	start := time.Now().UTC()
	trial.Status = domain.StatusRunning
	trial.StartedAt = &start
	trial.ArtifactDir = s.artifacts.TrialDir(job.ID, trial.ID)
	_ = s.store.UpdateTrial(bg, trial)
	s.bus.Publish(job.ID, "trial.updated", *trial)

	var (
		liveMu          sync.Mutex
		lastPersist     time.Time
		ttftSum         int64
		ttftCount       int
		tpsOutSum       int
		tpsGenMSSum     int64
		toolStreamCalls int
		llmToolCalls    int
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
			if toolStreamCalls == 0 {
				trial.ToolCalls = llmToolCalls
			}
		case domain.StreamTool:
			toolStreamCalls++
			trial.ToolCalls = toolStreamCalls
		case domain.StreamNet:
			trial.NetRequests++
		}
		trial.DurationMS = time.Since(start).Milliseconds()

		now := time.Now()
		shouldPersist := isLLMTurn || now.Sub(lastPersist) >= 800*time.Millisecond
		var snapshot domain.Trial
		if shouldPersist {
			lastPersist = now
			snapshot = *trial
		}
		liveMu.Unlock()

		if shouldPersist && ctx.Err() == nil {
			_ = s.store.UpdateTrial(bg, &snapshot)
			s.bus.Publish(job.ID, "trial.updated", snapshot)
		}
	}

	res, err := runner.RunTrial(ctx, job, trial, emit)
	liveMu.Lock()
	fin := time.Now().UTC()
	trial.FinishedAt = &fin
	liveMu.Unlock()

	if ctx.Err() != nil {
		trial.Status = domain.StatusCancelled
		trial.Error = "cancelled"
	} else if err != nil {
		trial.Status = domain.StatusFailed
		trial.Error = err.Error()
	} else {
		trial.Status = domain.StatusCompleted
		if res != nil {
			trial.Reward = res.Reward
			trial.Turns = res.Turns
			trial.InputTokens = res.InputTokens
			trial.OutputTokens = res.OutputTokens
			trial.CachedTokens = res.CachedTokens
			trial.CostNative = res.CostNative
			trial.Currency = res.Currency
			trial.CostUSD = res.CostUSD
			trial.DurationMS = res.DurationMS
			trial.AvgTTFTMS = res.AvgTTFTMS
			trial.TPS = res.TPS
			trial.ToolCalls = res.ToolCalls
			trial.NetRequests = res.NetRequests
			trial.PostSearchAbandoned = res.PostSearchAbandoned
			_ = s.artifacts.WriteReward(job.ID, trial.ID, res.Reward)

			// Persist collected deliverables to SQLite
			for i := range res.Deliverables {
				dlv := res.Deliverables[i]
				if dlv.TrialID == "" {
					dlv.TrialID = trial.ID
				}
				if dlv.JobID == "" {
					dlv.JobID = job.ID
				}
				_ = s.store.CreateDeliverable(bg, &dlv)
			}

			// Automatic script observation whenever Harbor tests/test.sh produces a Reward
			if res.Reward != nil && res.Reward.Status != "pending_evaluation" && res.Reward.Extra != nil {
				if grader, _ := res.Reward.Extra["grader"].(string); grader == "harbor_isolated" {
					passed := res.Reward.Passed
					score := res.Reward.Score
					_ = s.store.CreateObservation(bg, &domain.Observation{
						TrialID:   trial.ID,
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
	}

	_ = s.store.UpdateTrial(bg, trial)
	s.bus.Publish(job.ID, "trial.updated", *trial)

	if updatedJob, err := s.store.RecalculateJobSummary(bg, job.ID); err == nil && updatedJob != nil {
		s.bus.Publish(job.ID, "job.updated", *updatedJob)
		if onSummary != nil {
			onSummary(updatedJob)
		}
	}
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

func (r *DryRunRunner) RunTrial(ctx context.Context, _ *domain.Job, trial *domain.Trial, emit func(domain.TraceEvent)) (*TrialRunResult, error) {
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

	res := &TrialRunResult{}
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
		if r.StepDelay <= 0 {
			return ctx.Err()
		}
		timer := time.NewTimer(r.StepDelay)
		defer timer.Stop()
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
