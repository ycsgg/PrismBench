package api

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// runSingleTrial executes one trial attempt (either fresh or cold-resumed).
// Returns true iff the trial was cleanly preempted (StatusPaused) and should be re-queued.
func (s *Scheduler) runSingleTrial(
	ctx context.Context,
	job *domain.Job,
	trial *domain.Trial,
	liveMu *sync.Mutex,
	totalHotFrozenDur *time.Duration,
	ctrl *execution.TrialControl,
	runner execution.TrialRunner,
	onSummary func(*domain.Job),
) bool {
	bg := context.Background()
	var billableSliceStart time.Time

	isAdopt := ctrl != nil && ctrl.IsAdopt()
	liveMu.Lock()
	priorDurationMS := trial.DurationMS
	priorSnap := cloneTrialSnapshot(trial)
	trial.Status = domain.StatusRunning
	trial.FinishedAt = nil
	trial.Error = ""
	clearTrialPauseActiveMeta(trial)
	rt := trial.EnsureRuntime()
	rt.DetachedForReload = false
	rt.DetachedAt = ""
	if isAdopt && trial.StartedAt != nil {
		// Adopting an already-billing trial: continue wall clock immediately.
		billableSliceStart = time.Now()
		if rt.SliceStartedAt == "" {
			rt.SliceStartedAt = billableSliceStart.UTC().Format(time.RFC3339Nano)
		}
	} else {
		// Leave StartedAt / SliceStartedAt unset until the first LLM request starts billing so
		// benchmark image builds, compose startup, and ToolDock setup never eat into wall clock.
		rt.SliceStartedAt = ""
	}
	trial.ArtifactDir = s.artifacts.TrialDir(job.ID, trial.ID)
	startSnap := cloneTrialSnapshot(trial)
	liveMu.Unlock()

	_ = s.store.UpdateTrial(bg, &startSnap)
	s.bus.Publish(job.ID, "trial.updated", startSnap)

	// Unified streaming telemetry Accumulator guarantees live MonitorView metrics never drift
	// from final AnalyzeTrial metrics. On cold-resume or adopt, seed with prior persisted trace events.
	acc := telemetry.NewAccumulator()
	usePriorBaseOffset := false
	if ctrl != nil && (ctrl.IsColdResume() || ctrl.IsAdopt()) {
		var priorTraces []domain.TraceEvent
		if s.artifacts != nil {
			priorTraces, _ = s.artifacts.ReadMergedTraces(job.ID, trial.ID)
		}
		if len(priorTraces) > 0 {
			for _, ev := range priorTraces {
				acc.Add(ev)
			}
		} else {
			usePriorBaseOffset = true
		}
	}

	var lastPersist time.Time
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

		// Maintain live running trial telemetry counters via unified telemetry.Accumulator.
		liveMu.Lock()
		isLLMTurn := ev.Stream == domain.StreamLLM && !ev.IsAuxiliary
		acc.Add(ev)
		sum := acc.Summary()
		if usePriorBaseOffset {
			trial.Turns = priorSnap.Turns + sum.Turns
			trial.InputTokens = priorSnap.InputTokens + sum.InputTokens
			trial.OutputTokens = priorSnap.OutputTokens + sum.OutputTokens
			trial.CachedTokens = priorSnap.CachedTokens + sum.CachedTokens
			trial.CostNative = math.Round((priorSnap.CostNative+sum.CostNative)*1e6) / 1e6
			trial.CostUSD = math.Round((priorSnap.CostUSD+sum.CostUSD)*1e6) / 1e6
			trial.Currency = mergeLiveCurrency(priorSnap.Currency, sum.Currency)
			trial.ToolCalls = priorSnap.ToolCalls + sum.ToolCalls
			trial.NetRequests = priorSnap.NetRequests + sum.NetRequests
		} else {
			trial.Turns = sum.Turns
			trial.InputTokens = sum.InputTokens
			trial.OutputTokens = sum.OutputTokens
			trial.CachedTokens = sum.CachedTokens
			trial.CostNative = sum.CostNative
			trial.CostUSD = sum.CostUSD
			trial.Currency = sum.Currency
			trial.ToolCalls = sum.ToolCalls
			trial.NetRequests = sum.NetRequests
		}
		trial.AvgTTFTMS = sum.AvgTTFTMS
		trial.TPS = sum.TPS

		// Start the billable wall clock on the first LLM request (not during environment setup).
		firstLLMJustStarted := false
		if ev.Stream == domain.StreamLLM && billableSliceStart.IsZero() {
			reqStart := ev.TS.UTC()
			if ev.DurationMS > 0 {
				reqStart = reqStart.Add(-time.Duration(ev.DurationMS) * time.Millisecond)
			}
			billableSliceStart = reqStart
			firstLLMJustStarted = true
			if trial.StartedAt == nil {
				startedCopy := reqStart
				trial.StartedAt = &startedCopy
			}
			trial.EnsureRuntime().SliceStartedAt = reqStart.Format(time.RFC3339Nano)
		}

		if !billableSliceStart.IsZero() {
			activeSliceMS := time.Since(billableSliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
			if activeSliceMS < 0 {
				activeSliceMS = 0
			}
			trial.DurationMS = priorDurationMS + activeSliceMS
		} else {
			trial.DurationMS = priorDurationMS
		}

		now := time.Now()
		shouldPersist := isLLMTurn || firstLLMJustStarted || now.Sub(lastPersist) >= 800*time.Millisecond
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

	// Propagate any Mode B checkpoint image returned explicitly by RunTrial into typed TrialRuntimeState.
	if res != nil && res.ModeBCheckpointImage != "" {
		liveMu.Lock()
		trial.EnsureRuntime().ModeBCheckpointImage = res.ModeBCheckpointImage
		liveMu.Unlock()
	} else if !errors.Is(err, execution.ErrTrialPreempted) && !errors.Is(err, execution.ErrTrialPreemptedPreLaunch) {
		liveMu.Lock()
		if trial.Runtime != nil {
			trial.Runtime.ModeBCheckpointImage = ""
		}
		liveMu.Unlock()
	}

	// Handle Zero-Downtime Reload Detach: keep containers running untouched and keep
	// trial.Status = StatusRunning with DetachedForReload = true so the new prismd adopts it.
	if errors.Is(err, execution.ErrTrialDetachedForReload) {
		liveMu.Lock()
		trial.Status = domain.StatusRunning
		trial.FinishedAt = nil
		trial.Error = ""
		if res != nil && res.DurationMS > 0 {
			trial.DurationMS = priorDurationMS + res.DurationMS
		} else if !billableSliceStart.IsZero() {
			activeSliceMS := time.Since(billableSliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
			if activeSliceMS < 0 {
				activeSliceMS = 0
			}
			trial.DurationMS = priorDurationMS + activeSliceMS
		} else {
			trial.DurationMS = priorDurationMS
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
			if len(res.ActiveSlices) > 0 {
				rt := trial.EnsureRuntime()
				rt.ActiveSlices = append(rt.ActiveSlices, res.ActiveSlices...)
			}
		}
		rt := trial.EnsureRuntime()
		rt.DetachedForReload = true
		rt.DetachedAt = time.Now().UTC().Format(time.RFC3339Nano)
		snap := cloneTrialSnapshot(trial)
		liveMu.Unlock()

		_ = s.store.UpdateTrial(bg, &snap)
		return false
	}

	// Handle clean Pre-Launch Preemption (paused during image/compose startup before Harness ran:
	// do NOT increment cold_swap_count so next slice does a normal initial launch!).
	if errors.Is(err, execution.ErrTrialPreemptedPreLaunch) && ctx.Err() == nil {
		liveMu.Lock()
		trial.Status = domain.StatusPaused
		trial.FinishedAt = nil
		trial.Error = ""
		trial.EnsureRuntime().SliceStartedAt = ""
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

	// Handle clean Cold-Swap Preemption (containers torn down, /workspace & harness-state preserved).
	if errors.Is(err, execution.ErrTrialPreempted) && ctx.Err() == nil {
		liveMu.Lock()
		trial.Status = domain.StatusPaused
		trial.FinishedAt = nil
		trial.Error = ""
		trial.EnsureRuntime().SliceStartedAt = ""
		if res != nil && res.DurationMS > 0 {
			trial.DurationMS = priorDurationMS + res.DurationMS
		} else if !billableSliceStart.IsZero() {
			activeSliceMS := time.Since(billableSliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
			if activeSliceMS < 0 {
				activeSliceMS = 0
			}
			trial.DurationMS = priorDurationMS + activeSliceMS
		} else {
			trial.DurationMS = priorDurationMS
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
			if len(res.ActiveSlices) > 0 {
				rt := trial.EnsureRuntime()
				rt.ActiveSlices = append(rt.ActiveSlices, res.ActiveSlices...)
			}
		}
		reason := execution.PauseReasonTimeSlice
		if ctrl != nil && ctrl.PauseReason() != "" {
			reason = ctrl.PauseReason()
		}
		setTrialPauseMeta(trial, reason, execution.SwapModeColdSwap, 0, true)
		trial.EnsureRuntime().ColdSwapCount++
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
	if trial.Runtime != nil {
		trial.Runtime.SliceStartedAt = ""
	}

	applyFinalMetrics := func() {
		if res == nil {
			return
		}
		if res.Reward != nil {
			trial.Reward = res.Reward
		}
		if res.TerminationReason != "" {
			trial.EnsureRuntime().TerminationReason = res.TerminationReason
		}
		if len(res.ActiveSlices) > 0 {
			rt := trial.EnsureRuntime()
			rt.ActiveSlices = append(rt.ActiveSlices, res.ActiveSlices...)
		}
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
		} else if !billableSliceStart.IsZero() {
			activeSliceMS := time.Since(billableSliceStart).Milliseconds() - totalHotFrozenDur.Milliseconds()
			if activeSliceMS < 0 {
				activeSliceMS = 0
			}
			trial.DurationMS = priorDurationMS + activeSliceMS
		} else {
			trial.DurationMS = priorDurationMS
		}
		trial.AvgTTFTMS = res.AvgTTFTMS
		trial.TPS = res.TPS
		if res.ToolCalls > 0 || trial.ToolCalls == 0 {
			trial.ToolCalls = res.ToolCalls
		}
		if res.NetRequests > 0 || trial.NetRequests == 0 {
			trial.NetRequests = res.NetRequests
		}
	}

	if ctx.Err() != nil {
		applyFinalMetrics()
		trial.Status = domain.StatusCancelled
		trial.Error = "cancelled"
		if trial.EnsureRuntime().TerminationReason == "" {
			trial.EnsureRuntime().TerminationReason = domain.TerminationCancelled
		}
	} else if err != nil {
		applyFinalMetrics()
		trial.Status = domain.StatusFailed
		trial.Error = err.Error()
		if trial.EnsureRuntime().TerminationReason == "" {
			if errors.Is(err, execution.ErrHotFreezeMemoryExceeded) {
				trial.EnsureRuntime().TerminationReason = domain.TerminationHotFreezeOOM
			} else {
				trial.EnsureRuntime().TerminationReason = domain.TerminationSetupError
			}
		}
	} else {
		trial.Status = domain.StatusCompleted
		clearTrialPauseActiveMeta(trial)
		applyFinalMetrics()
		if trial.EnsureRuntime().TerminationReason == "" {
			trial.EnsureRuntime().TerminationReason = domain.TerminationNormal
		}
	}
	finalSnap := cloneTrialSnapshot(trial)
	liveMu.Unlock()

	if finalSnap.Status == domain.StatusCompleted && res != nil {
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
		if res.Reward != nil && res.Reward.Status != "pending_evaluation" {
			grader := ""
			mode := ""
			if res.Reward.Extra != nil {
				grader, _ = res.Reward.Extra["grader"].(string)
				mode, _ = res.Reward.Extra["mode"].(string)
			}
			if grader == "harbor_isolated" || grader == "dry_run" || mode == "dry_run" || len(res.Reward.Metrics) > 0 || len(res.Reward.Milestones) > 0 || res.Reward.HasPassFail() {
				judgeID := "harbor-test-sh"
				if grader == "dry_run" || mode == "dry_run" {
					judgeID = "dry-run"
				} else if grader == "" {
					judgeID = "runtime-check"
				}
				var obsMetrics map[string]domain.MetricValue
				if len(res.Reward.Metrics) > 0 {
					obsMetrics = make(map[string]domain.MetricValue, len(res.Reward.Metrics))
					for k, mv := range res.Reward.Metrics {
						obsMetrics[k] = mv
					}
				} else if len(res.Reward.Breakdown) > 0 {
					obsMetrics = make(map[string]domain.MetricValue, len(res.Reward.Breakdown))
					for k, v := range res.Reward.Breakdown {
						obsMetrics[k] = domain.NumberMetric(v)
					}
				}
				score := res.Reward.Score
				_ = s.store.CreateObservation(bg, &domain.Observation{
					TrialID:     finalSnap.ID,
					JobID:       job.ID,
					Source:      "script",
					JudgeID:     judgeID,
					EvaluatorID: "harbor_script",
					InputScope:  "environment",
					Passed:      res.Reward.PassedState(),
					Score:       &score,
					Metrics:     obsMetrics,
					Milestones:  res.Reward.Milestones,
					Rationale:   res.Reward.VerifierOutput,
				})
			}
		}
	}

	// Post-terminal workspace/ & harness-state/ retention cleanup.
	// Runs ONLY for terminal states (completed, failed, cancelled) AFTER grading & deliverable
	// extraction have completed — NEVER on paused / cold-swapped trials (which returned early above).
	if s.artifacts != nil && (finalSnap.Status == domain.StatusCompleted || finalSnap.Status == domain.StatusFailed || finalSnap.Status == domain.StatusCancelled) {
		trialDir := finalSnap.ArtifactDir
		if trialDir == "" {
			trialDir = s.artifacts.TrialDir(job.ID, finalSnap.ID)
		}
		if trialDir != "" {
			_, _ = runtime.PruneTrialArtifacts(trialDir, runtime.ResolveWorkspaceRetentionPolicy(job))
		}
	}

	_ = s.store.UpdateTrial(bg, &finalSnap)

	if finalSnap.Status == domain.StatusCompleted {
		recomputed, updatedJob, rErr := s.recomputeTrialReward(bg, job.ID, finalSnap.ID)
		if rErr == nil && recomputed != nil {
			finalSnap = *recomputed
			if updatedJob != nil && onSummary != nil {
				onSummary(updatedJob)
			}
		} else {
			if res != nil && s.artifacts != nil {
				_ = s.artifacts.WriteReward(job.ID, finalSnap.ID, res.Reward)
			}
			s.bus.Publish(job.ID, "trial.updated", finalSnap)
			if updatedJob, err := s.store.RecalculateJobSummary(bg, job.ID); err == nil && updatedJob != nil {
				s.bus.Publish(job.ID, "job.updated", *updatedJob)
				if onSummary != nil {
					onSummary(updatedJob)
				}
			}
		}
		var evalSpec *domain.EvaluationSpec
		if benchID := finalSnap.Axes[domain.AssetKindBenchmark]; benchID != "" {
			if bench, bErr := s.store.GetAsset(bg, domain.AssetKindBenchmark, benchID); bErr == nil && bench != nil {
				evalSpec = domain.BenchmarkEvaluationSpec(bench)
			}
		}
		s.dispatchAutoJudges(job, &finalSnap, evalSpec)
		return false
	}

	s.bus.Publish(job.ID, "trial.updated", finalSnap)

	if updatedJob, err := s.store.RecalculateJobSummary(bg, job.ID); err == nil && updatedJob != nil {
		s.bus.Publish(job.ID, "job.updated", *updatedJob)
		if onSummary != nil {
			onSummary(updatedJob)
		}
	}
	return false
}

// dispatchAutoJudges asynchronously triggers any auto-configured llm_judge evaluators
// declared in evalSpec when an AutoJudgeHook is registered on the Scheduler.
func (s *Scheduler) dispatchAutoJudges(job *domain.Job, trial *domain.Trial, evalSpec *domain.EvaluationSpec) {
	if s == nil || job == nil || trial == nil || evalSpec == nil || len(evalSpec.Evaluators) == 0 {
		return
	}
	hasAutoLLM := false
	for _, ev := range evalSpec.Evaluators {
		if strings.EqualFold(ev.Type, "llm_judge") && strings.EqualFold(ev.Trigger, "auto") {
			hasAutoLLM = true
			break
		}
	}
	if !hasAutoLLM {
		return
	}
	s.mu.Lock()
	hook := s.autoJudgeHook
	s.mu.Unlock()
	if hook == nil {
		return
	}
	jobCopy := *job
	trialCopy := cloneTrialSnapshot(trial)
	specCopy := *evalSpec
	go hook(&jobCopy, &trialCopy, &specCopy)
}

func mergeLiveCurrency(existing, next string) string {
	if next == "" {
		return existing
	}
	if existing == "" {
		return next
	}
	if existing != next {
		return "MIXED"
	}
	return existing
}
