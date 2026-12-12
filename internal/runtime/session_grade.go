package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/telemetry"
)

func (s *trialSession) collectGradeAndFinalize(ctx context.Context, outcome sessionWaitResult) (*execution.TrialRunResult, error) {
	if outcome.detachedForReload {
		if s.stopTailer != nil {
			s.stopTailer()
			s.stopTailer = nil
		}
		if s.tailer != nil {
			_ = s.tailer.FlushFinal()
		}
		allEvents := readAllTraceEventsFromLogs(s.logsDir, s.trial.ID)
		res := &execution.TrialRunResult{
			DurationMS:        outcome.activeDuration.Milliseconds(),
			ActiveSlices:      outcome.activeSlices,
			DetachedForReload: true,
		}
		applyTelemetrySummary(res, telemetry.AnalyzeTrial(allEvents))
		return res, execution.ErrTrialDetachedForReload
	}

	// Capture Harness logs (appending slice divider on cold-resume). In Mode A, remove Harness immediately BEFORE grading;
	// in Mode B, CommitAndGrade commits the stopped container first, then removes it BEFORE grading!
	logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
	harnessLogs, _ := s.runner.docker.Logs(logCtx, s.harnessName)
	appendOrWriteHarnessLog(filepath.Join(s.logsDir, "harness.log"), harnessLogs, s.isColdResume, s.resumeCount)
	if !s.useModeB || outcome.preemptedColdSwap || outcome.hotFreezeErr != nil {
		_ = s.runner.docker.RemoveContainer(logCtx, s.harnessName, true)
	}

	// Gracefully stop sidecars so they flush JSONL trace buffers cleanly
	_ = s.runner.docker.StopContainer(logCtx, s.gwName, 2)
	if s.netEnabled {
		_ = s.runner.docker.StopContainer(logCtx, s.ndName, 2)
	}
	logCancel()

	// Halt background live trace tailer cleanly and flush any remaining unread JSONL lines (zero duplicates).
	if s.stopTailer != nil {
		s.stopTailer()
		s.stopTailer = nil
	}
	if s.tailer != nil {
		_ = s.tailer.FlushFinal()
	}
	allEvents := readAllTraceEventsFromLogs(s.logsDir, s.trial.ID)

	// Return ONLY this slice's active duration (starting from the first LLM request);
	// runSingleTrial accumulates priorDurationMS + res.DurationMS once.
	sliceDurationMS := outcome.activeDuration.Milliseconds()
	runSlices := append([]domain.TimeInterval(nil), outcome.activeSlices...)
	if sliceDurationMS <= 0 {
		// Fast single-turn trials may exit before liveTraceTailer ticks; derive from flushed LLM trace events.
		var firstLLMStart, lastLLMEnd time.Time
		for _, ev := range allEvents {
			if ev.Stream != domain.StreamLLM || ev.TS.IsZero() {
				continue
			}
			st := ev.TS
			if ev.DurationMS > 0 {
				st = st.Add(-time.Duration(ev.DurationMS) * time.Millisecond)
			}
			if firstLLMStart.IsZero() || st.Before(firstLLMStart) {
				firstLLMStart = st
			}
			if lastLLMEnd.IsZero() || ev.TS.After(lastLLMEnd) {
				lastLLMEnd = ev.TS
			}
		}
		if !firstLLMStart.IsZero() && !lastLLMEnd.IsZero() {
			if d := lastLLMEnd.Sub(firstLLMStart).Milliseconds(); d > 0 {
				sliceDurationMS = d
			}
			if len(runSlices) == 0 {
				endUTC := lastLLMEnd.UTC()
				runSlices = append(runSlices, domain.TimeInterval{Start: firstLLMStart.UTC(), End: &endUTC})
			}
		}
	}
	res := &execution.TrialRunResult{
		DurationMS:           sliceDurationMS,
		ModeBCheckpointImage: s.keepCheckpointImg,
		ActiveSlices:         runSlices,
	}

	// Build combined active slices across prior cold-swaps + this run for milestone timestamp projection.
	var combinedSlices []domain.TimeInterval
	if s.trial != nil && s.trial.Runtime != nil && len(s.trial.Runtime.ActiveSlices) > 0 {
		combinedSlices = append(combinedSlices, s.trial.Runtime.ActiveSlices...)
	}
	combinedSlices = append(combinedSlices, runSlices...)

	if outcome.preemptedColdSwap {
		applyTelemetrySummary(res, telemetry.AnalyzeTrial(allEvents))
		return res, execution.ErrTrialPreempted
	}
	if outcome.hotFreezeErr != nil {
		res.TerminationReason = domain.TerminationHotFreezeOOM
		applyTelemetrySummary(res, telemetry.AnalyzeTrial(allEvents))
		return res, outcome.hotFreezeErr
	}

	// Collect declared or fallback deliverables into <trialDir>/deliverables/ BEFORE teardown!
	deliverables, _ := CollectDeliverables(s.absTrialDir, s.workspaceDir, s.logsDir, s.job.ID, s.trial.ID, s.benchAsset)
	res.Deliverables = deliverables

	if ctx.Err() != nil {
		res.TerminationReason = domain.TerminationCancelled
		applyTelemetrySummary(res, telemetry.AnalyzeTrial(allEvents))
		return res, ctx.Err()
	}

	// Post-trial Isolated Grader (Harbor tests/test.sh), subjective pending_evaluation, or Stage 1 exit-code check.
	reward, gradeErr := s.gradeObjective(ctx, outcome, combinedSlices)
	res.Reward = reward

	// Align three-stream telemetry into TrialRunResult metrics.
	applyTelemetrySummary(res, telemetry.AnalyzeTrial(allEvents))

	// Classify execution validity independently from grading outcome (zero vendor/harness special cases).
	reason, runErr := classifyOutcome(outcome, allEvents, reward, gradeErr)
	res.TerminationReason = reason
	return res, runErr
}

// classifyOutcome cleanly separates execution validity (trial.Status + TerminationReason)
// from grading outcome (trial.Reward) using only process exit semantics, gateway telemetry,
// and isolated grader status—with zero vendor or harness special cases.
func classifyOutcome(outcome sessionWaitResult, events []domain.TraceEvent, reward *domain.Reward, gradeErr error) (string, error) {
	if gradeErr != nil {
		return domain.TerminationGraderError, fmt.Errorf("isolated grader error: %w", gradeErr)
	}
	if outcome.timedOut {
		return domain.TerminationWallTimeout, nil
	}
	if hasBudgetTrippedEvent(events) {
		return domain.TerminationBudgetTripped, nil
	}
	if outcome.waitErr != nil {
		if isBinaryGoalAchieved(reward) {
			return domain.TerminationNormal, nil
		}
		return domain.TerminationHarnessCrash, outcome.waitErr
	}
	if outcome.exitCode == 0 {
		return domain.TerminationNormal, nil
	}
	if isBinaryGoalAchieved(reward) {
		return domain.TerminationNormal, nil
	}
	msg := fmt.Sprintf("harness exited with code %d", outcome.exitCode)
	if lastErr := lastLLMError(events); lastErr != "" {
		msg += fmt.Sprintf(" (last LLM error: %s)", lastErr)
	}
	return domain.TerminationHarnessCrash, errors.New(msg)
}

// isBinaryGoalAchieved returns true only when a non-zero harness exit can safely be
// treated as complete—namely a binary pass/fail task that passed, or an evaluated
// non-primary-metric legacy reward. For continuous optimization tasks (primary_metric
// set to a score/metric other than "passed"), a non-zero harness exit indicates a
// premature crash (e.g. upstream 429 or max_output_tokens) even if the untouched
// baseline passes all hard gates.
func isBinaryGoalAchieved(reward *domain.Reward) bool {
	if reward == nil {
		return false
	}
	pm := strings.TrimSpace(reward.PrimaryMetric)
	if pm != "" && pm != "passed" {
		return false
	}
	return reward.Passed || reward.Status == "evaluated"
}

func hasBudgetTrippedEvent(events []domain.TraceEvent) bool {
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Stream == domain.StreamLLM && strings.TrimSpace(ev.BudgetTripped) != "" {
			return true
		}
	}
	return false
}

// lastLLMError returns the error from the final LLM trace event, if any.
// Earlier recovered errors followed by a clean LLM turn are intentionally ignored.
func lastLLMError(events []domain.TraceEvent) string {
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Stream != domain.StreamLLM {
			continue
		}
		errMsg := strings.TrimSpace(ev.Error)
		if errMsg == "" {
			return ""
		}
		errMsg = strings.Join(strings.Fields(errMsg), " ")
		if len(errMsg) > 240 {
			errMsg = errMsg[:240] + "..."
		}
		return errMsg
	}
	return ""
}

func (s *trialSession) gradeObjective(ctx context.Context, outcome sessionWaitResult, activeSlices []domain.TimeInterval) (*domain.Reward, error) {
	if s.taskHandle != nil && s.taskHandle.HasTestsScript {
		var graderExtraNets []string
		if s.composeStack != nil {
			graderExtraNets = s.composeStack.GraderNetworks
		}
		var evalSpec *domain.EvaluationSpec
		if s.taskHandle.Task != nil {
			evalSpec = s.taskHandle.Task.EvaluationSpec()
		}
		if evalSpec == nil {
			evalSpec = domain.BenchmarkEvaluationSpec(s.benchAsset)
		}
		gradeOpts := benchdock.GradeOptions{
			JobID:         s.job.ID,
			TrialID:       s.trial.ID,
			NetworkName:   s.netName,
			ExtraNetworks: graderExtraNets,
			WorkspaceDir:  s.workspaceDir,
			VerifierDir:   s.verifierDir,
			Labels:        s.labels,
			Resources:     s.effectiveResources,
			EvalSpec:      evalSpec,
			ActiveSlices:  activeSlices,
		}
		var reward *domain.Reward
		var gradeErr error
		if s.useModeB {
			reward, gradeErr = s.runner.benchdock.CommitAndGrade(ctx, s.taskHandle, s.harnessName, gradeOpts)
		} else {
			reward, gradeErr = s.runner.benchdock.Grade(ctx, s.taskHandle, gradeOpts)
		}
		if gradeErr != nil {
			return nil, gradeErr
		}
		if reward.Extra == nil {
			reward.Extra = map[string]any{}
		}
		reward.Extra["mode"] = "docker"
		reward.Extra["benchpod_mode"] = s.taskHandle.BenchPodMode
		reward.Extra["harness_exit_code"] = outcome.exitCode
		reward.Extra["timed_out"] = outcome.timedOut
		return reward, nil
	}

	if s.taskHandle != nil && !s.taskHandle.HasTestsScript {
		// Subjective / open-ended task without automated test.sh: complete cleanly for Blind Arena / Observations!
		if s.useModeB {
			_ = s.runner.docker.RemoveContainer(context.Background(), s.harnessName, true)
		}
		status := "pending_evaluation"
		verifierOut := "no tests/test.sh; deliverables collected for Blind Arena or human/LLM observation"
		if outcome.timedOut {
			status = "timeout"
			verifierOut = fmt.Sprintf("harness exceeded wall_timeout (%s)", s.wallTimeout)
		}
		return &domain.Reward{
			Passed:         false,
			Score:          0.0,
			Status:         status,
			VerifierOutput: verifierOut,
			GradedAt:       time.Now().UTC(),
			Extra: map[string]any{
				"mode":              "docker",
				"benchpod_mode":     s.taskHandle.BenchPodMode,
				"harness_exit_code": outcome.exitCode,
				"timed_out":         outcome.timedOut,
				"subjective":        true,
			},
		}, nil
	}

	passed := outcome.waitErr == nil && outcome.exitCode == 0 && !outcome.timedOut
	score := 0.0
	status := "fail"
	verifierOut := fmt.Sprintf("harness exited with code %d", outcome.exitCode)
	if outcome.timedOut {
		status = "timeout"
		verifierOut = fmt.Sprintf("harness exceeded wall_timeout (%s)", s.wallTimeout)
	} else if outcome.waitErr != nil {
		verifierOut = fmt.Sprintf("harness wait error: %v", outcome.waitErr)
	} else if passed {
		score = 1.0
		status = "pass"
		verifierOut = "harness exited 0 (stage 1 runtime check)"
	}

	return &domain.Reward{
		Passed:         passed,
		Score:          score,
		Status:         status,
		Breakdown:      map[string]float64{"harness_exit_ok": score},
		VerifierOutput: verifierOut,
		GradedAt:       time.Now().UTC(),
		Extra: map[string]any{
			"mode":      "docker",
			"exit_code": outcome.exitCode,
			"timed_out": outcome.timedOut,
		},
	}, nil
}

func applyTelemetrySummary(res *execution.TrialRunResult, s telemetry.Summary) {
	res.Turns = s.Turns
	res.InputTokens = s.InputTokens
	res.OutputTokens = s.OutputTokens
	res.CachedTokens = s.CachedTokens
	res.CostNative = s.CostNative
	res.Currency = s.Currency
	res.CostUSD = s.CostUSD
	res.AvgTTFTMS = s.AvgTTFTMS
	res.TPS = s.TPS
	res.ToolCalls = s.ToolCalls
	res.NetRequests = s.NetRequests
}

func appendOrWriteHarnessLog(path, content string, isColdResume bool, resumeCount int) {
	if !isColdResume {
		_ = os.WriteFile(path, []byte(content), 0o644)
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	header := fmt.Sprintf("\n--- [PRISMBENCH COLD-SWAP RESUME SLICE #%d] ---\n", resumeCount+1)
	_, _ = f.WriteString(header)
	_, _ = f.WriteString(content)
}
