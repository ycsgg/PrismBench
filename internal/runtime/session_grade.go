package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/shim"
)

func (s *trialSession) collectGradeAndFinalize(ctx context.Context, outcome sessionWaitResult) (shim.AttemptStatus, error) {
	// Capture Harness logs (appending slice divider on cold-resume). In Mode A, remove Harness immediately BEFORE grading;
	// in Mode B, CommitAndGrade commits the stopped container first, then removes it BEFORE grading.
	// Each Docker teardown call gets its own independent 15s timeout, and sidecars stop concurrently so
	// JSONL trace buffers flush cleanly before removal.
	logCtx, logCancel := context.WithTimeout(context.Background(), 15*time.Second)
	harnessLogs, _ := s.runner.docker.Logs(logCtx, s.harnessName)
	logCancel()
	appendOrWriteHarnessLog(filepath.Join(s.logsDir, "harness.log"), harnessLogs, s.isColdResume, s.resumeCount)
	if !s.useModeB || outcome.preemptedColdSwap || outcome.hotFreezeErr != nil || outcome.cancelled {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = s.runner.docker.RemoveContainer(rmCtx, s.harnessName, true)
		rmCancel()
	}

	var stopWG sync.WaitGroup
	stopSidecar := func(name string) {
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer stopCancel()
			_ = s.runner.docker.StopContainer(stopCtx, name, 2)
		}()
	}
	stopSidecar(s.gwName)
	if s.netEnabled {
		stopSidecar(s.ndName)
	}
	stopWG.Wait()

	// Halt background raw trace ingester cleanly, flush remaining lines into events.jsonl, and prune ephemeral raw dir.
	if s.stopIngester != nil {
		s.stopIngester()
		s.stopIngester = nil
	}
	if s.ingester != nil {
		_ = s.ingester.FlushFinal()
	}
	s.cleanupRawLogsDir()

	var allEvents []domain.TraceEvent
	if s.events != nil {
		allEvents, _ = s.events.ReadAllEvents()
	}

	// Cold-swap pause: preserve workspace & harness-state, publish state=paused, exit cleanly.
	if outcome.preemptedColdSwap {
		st := s.buildStatus(domain.AttemptStatePaused, func(out *shim.AttemptStatus) {
			out.SwapMode = shim.SwapModeColdSwap
			out.PausedReason = outcome.pauseReason
			out.CheckpointImage = s.keepCheckpointImg
		})
		s.emitStatus(st)
		return st, nil
	}

	// Hot-freeze failure: only classify as TerminationHotFreezeOOM when budget was confirmed exceeded.
	if outcome.hotFreezeErr != nil {
		now := time.Now().UTC()
		reason := domain.TerminationHarnessCrash
		if errors.Is(outcome.hotFreezeErr, shim.ErrHotFreezeOOM) {
			reason = domain.TerminationHotFreezeOOM
		}
		st := s.buildStatus(domain.AttemptStateFailed, func(out *shim.AttemptStatus) {
			out.TerminationReason = reason
			out.Error = outcome.hotFreezeErr.Error()
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}

	// Collect declared or fallback deliverables into <attemptDir>/deliverables/ BEFORE teardown.
	deliverables, _ := CollectDeliverables(s.absAttemptDir, s.workspaceDir, s.logsDir, s.job.ID, s.trial.ID, s.benchAsset)
	for i := range deliverables {
		deliverables[i].AttemptID = s.attemptID
	}

	// Check cancellation before entering grading.
	if outcome.cancelled || ctx.Err() != nil || (s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel) {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCancelled, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationCancelled
			out.Deliverables = deliverables
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}

	// Transition to grading state and run Isolated Grader with a dedicated cancel-watching gradeCtx.
	s.emitStatus(s.buildStatus(domain.AttemptStateGrading, func(out *shim.AttemptStatus) {
		out.Deliverables = deliverables
	}))

	reward, gradeErr, gradeCancelled := s.runGradingWithCancel(ctx, outcome, s.toTimeIntervals())
	if gradeCancelled || ctx.Err() != nil || (s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel) {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCancelled, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationCancelled
			out.Deliverables = deliverables
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}

	// Classify execution validity independently from grading outcome.
	reason, runErr := classifyOutcome(outcome, allEvents, reward, gradeErr)
	now := time.Now().UTC()
	finalState := domain.AttemptStateCompleted
	errMsg := ""
	if runErr != nil {
		finalState = domain.AttemptStateFailed
		errMsg = runErr.Error()
	}

	st := s.buildStatus(finalState, func(out *shim.AttemptStatus) {
		out.TerminationReason = reason
		out.Error = errMsg
		out.Reward = reward
		out.Deliverables = deliverables
		out.FinishedAt = &now
	})
	s.pruneIfTerminal()
	s.emitStatus(st)
	return st, nil
}

// runGradingWithCancel runs gradeObjective under a dedicated gradeCtx that is immediately
// cancelled if ModeCancel arrives via s.ctrl, ensuring the isolated grader container tears down cleanly.
func (s *trialSession) runGradingWithCancel(
	ctx context.Context,
	outcome sessionWaitResult,
	activeSlices []domain.TimeInterval,
) (reward *domain.Reward, gradeErr error, cancelled bool) {
	gradeCtx, gradeCancel := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		if s.ctrl == nil {
			return
		}
		select {
		case <-s.ctrl.Done():
			gradeCancel()
		case <-gradeCtx.Done():
		}
	}()

	reward, gradeErr = s.gradeObjective(gradeCtx, outcome, activeSlices)
	gradeCancel()
	<-watchDone

	if (s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel) || (errors.Is(gradeErr, context.Canceled) && ctx.Err() != nil) {
		return nil, nil, true
	}
	return reward, gradeErr, false
}

// classifyOutcome cleanly separates execution validity (attempt.State + TerminationReason)
// from grading outcome (attempt.Reward) using only process exit semantics, gateway telemetry,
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
			AttemptID:     s.attemptID,
			NetworkName:   s.netName,
			ExtraNetworks: graderExtraNets,
			WorkspaceDir:  s.workspaceDir,
			VerifierDir:   s.verifierDir,
			Labels:        s.labels,
			Resources:     s.effectiveResources,
			EvalSpec:      evalSpec,
			ActiveSlices:  activeSlices,
			Secrets:       s.attemptSecrets,
			SecretsFile:   s.secretsFile,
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
