package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/shim"
)

type containerWaitOutcome struct {
	code int
	err  error
}

type sessionWaitResult struct {
	exitCode          int
	waitErr           error
	timedOut          bool
	cancelled         bool
	preemptedColdSwap bool
	pauseReason       string
	hotFreezeErr      error
}

func (s *trialSession) startContainerWait(ctx context.Context, rem time.Duration) (context.CancelFunc, <-chan containerWaitOutcome) {
	var wCtx context.Context
	var wCancel context.CancelFunc
	if rem > 0 {
		wCtx, wCancel = context.WithTimeout(ctx, rem)
	} else {
		wCtx, wCancel = context.WithCancel(ctx)
	}
	ch := make(chan containerWaitOutcome, 1)
	go func() {
		c, e := s.runner.docker.WaitContainer(wCtx, s.harnessName)
		ch <- containerWaitOutcome{code: c, err: e}
	}()
	return wCancel, ch
}

// waitWithPreemption waits for the Harness container to exit while cooperatively handling
// wall timeouts (armed once the first LLM request starts billing), unidirectional ModeCancel,
// Path A cold-swap preemption, and Path B hot-freeze fallback.
func (s *trialSession) waitWithPreemption(ctx context.Context) sessionWaitResult {
	wallRemaining := s.wallTimeout
	waitStart := time.Now()
	var segmentStart time.Time
	clockStarted := s.firstLLMCh == nil
	if clockStarted {
		segmentStart = waitStart
	}

	waitCancel, waitDone := s.startContainerWait(ctx, 0)
	defer func() {
		if waitCancel != nil {
			waitCancel()
		}
	}()

	var hotFreezeRetryAfter time.Time
	for {
		// Level-triggered unidirectional control evaluation.
		if s.ctrl != nil {
			cmd := s.ctrl.Current()
			switch cmd.Mode {
			case shim.ModeCancel:
				if waitCancel != nil {
					waitCancel()
					waitCancel = nil
				}
				s.closeSlice(time.Now().UTC(), "", "")
				return sessionWaitResult{
					exitCode:  -1,
					waitErr:   context.Canceled,
					cancelled: true,
				}

			case shim.ModePause:
				if !s.adapter.SupportsColdResume(s.useModeB) && !hotFreezeRetryAfter.IsZero() && time.Now().Before(hotFreezeRetryAfter) {
					break
				}
				// Non-blocking check: if the harness exited simultaneously with ModePause, treat as natural completion.
				select {
				case out := <-waitDone:
					s.closeSlice(time.Now().UTC(), "", "")
					return sessionWaitResult{
						exitCode: out.code,
						waitErr:  out.err,
					}
				default:
				}

				if clockStarted {
					segElapsed := time.Since(segmentStart)
					if wallRemaining > 0 {
						wallRemaining -= segElapsed
						if wallRemaining < time.Second {
							wallRemaining = time.Second
						}
					}
				}

				// Path A: Declarative Cold-Swap when Harness supports resume_cmd / layer_resume_cmd.
				if s.adapter.SupportsColdResume(s.useModeB) {
					exitCode, waitErr := s.handleColdSwap(waitCancel, waitDone)
					waitCancel = nil
					s.closeSlice(time.Now().UTC(), cmd.PauseReason, shim.SwapModeColdSwap)
					return sessionWaitResult{
						exitCode:          exitCode,
						waitErr:           waitErr,
						preemptedColdSwap: true,
						pauseReason:       cmd.PauseReason,
					}
				}

				// Path B: Hot-Freeze Fallback (`docker pause`) when Harness does not support cold resume.
				if waitCancel != nil {
					waitCancel()
					waitCancel = nil
				}
				hf := s.handleHotFreeze(ctx, cmd)
				if hf.cancelled {
					return sessionWaitResult{
						exitCode:  -1,
						waitErr:   hf.waitErr,
						cancelled: true,
					}
				}
				if hf.aborted {
					// Transient daemon error before pause (NOT confirmed over budget): keep the trial
					// running cleanly and back off briefly before retrying if ModePause remains set.
					hotFreezeRetryAfter = time.Now().Add(5 * time.Second)
					if clockStarted {
						segmentStart = time.Now()
					}
					waitCancel, waitDone = s.startContainerWait(ctx, 0)
					break
				}
				hotFreezeRetryAfter = time.Time{}
				if !hf.unfrozen {
					return sessionWaitResult{
						exitCode:     -1,
						waitErr:      hf.waitErr,
						hotFreezeErr: hf.err,
					}
				}
				if clockStarted {
					segmentStart = time.Now()
				}
				waitCancel, waitDone = s.startContainerWait(ctx, 0)
				continue

			default:
				hotFreezeRetryAfter = time.Time{}
			}
		}

		var wallTimer *time.Timer
		var wallCh <-chan time.Time
		if clockStarted && wallRemaining > 0 {
			rem := wallRemaining - time.Since(segmentStart)
			if rem < time.Millisecond {
				rem = time.Millisecond
			}
			wallTimer = time.NewTimer(rem)
			wallCh = wallTimer.C
		}
		var freezeRetryTimer *time.Timer
		var freezeRetryCh <-chan time.Time
		if !hotFreezeRetryAfter.IsZero() {
			rem := time.Until(hotFreezeRetryAfter)
			if rem < time.Millisecond {
				rem = time.Millisecond
			}
			freezeRetryTimer = time.NewTimer(rem)
			freezeRetryCh = freezeRetryTimer.C
		}
		stopTimers := func() {
			if wallTimer != nil {
				wallTimer.Stop()
			}
			if freezeRetryTimer != nil {
				freezeRetryTimer.Stop()
			}
		}
		var firstLLMCh <-chan time.Time
		if !clockStarted {
			firstLLMCh = s.firstLLMCh
		}
		var ctrlChanged <-chan struct{}
		if s.ctrl != nil {
			ctrlChanged = s.ctrl.Changed()
		}

		select {
		case <-ctrlChanged:
			stopTimers()

		case <-freezeRetryCh:
			stopTimers()
			hotFreezeRetryAfter = time.Time{}

		case reqStart := <-firstLLMCh:
			stopTimers()
			clockStarted = true
			if reqStart.IsZero() || reqStart.Before(waitStart) {
				segmentStart = waitStart
			} else if reqStart.After(time.Now()) {
				segmentStart = time.Now()
			} else {
				segmentStart = reqStart
			}

		case out := <-waitDone:
			stopTimers()
			s.closeSlice(time.Now().UTC(), "", "")
			timedOut := false
			if clockStarted && wallRemaining > 0 && errors.Is(out.err, context.DeadlineExceeded) && ctx.Err() == nil {
				timedOut = true
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
				stopCancel()
			}
			return sessionWaitResult{
				exitCode: out.code,
				waitErr:  out.err,
				timedOut: timedOut,
			}

		case <-wallCh:
			stopTimers()
			s.closeSlice(time.Now().UTC(), "", "")
			if waitCancel != nil {
				waitCancel()
				waitCancel = nil
			}
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
			stopCancel()
			exitCode := -1
			var waitErr error
			select {
			case out := <-waitDone:
				exitCode, waitErr = out.code, out.err
			case <-time.After(3 * time.Second):
			}
			return sessionWaitResult{
				exitCode: exitCode,
				waitErr:  waitErr,
				timedOut: true,
			}

		case <-ctx.Done():
			stopTimers()
			if waitCancel != nil {
				waitCancel()
				waitCancel = nil
			}
			s.closeSlice(time.Now().UTC(), "", "")
			return sessionWaitResult{
				exitCode:  -1,
				waitErr:   ctx.Err(),
				cancelled: true,
			}
		}
	}
}

func (s *trialSession) handleColdSwap(waitCancel context.CancelFunc, waitDone <-chan containerWaitOutcome) (int, error) {
	graceSec := s.spec.ResumeGraceSec
	if graceSec <= 0 && s.job != nil && s.job.Manifest != nil {
		graceSec = s.job.Manifest.Preemption.ResumeGraceSec
	}
	if graceSec <= 0 {
		graceSec = 10
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Duration(graceSec+5)*time.Second)
	_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, graceSec)
	stopCancel()
	if waitCancel != nil {
		waitCancel()
	}
	var exitCode int
	var waitErr error
	select {
	case out := <-waitDone:
		exitCode, waitErr = out.code, out.err
	case <-time.After(3 * time.Second):
	}
	// In Mode B (inject_harness), commit the stopped container's writable rootfs into a
	// per-attempt checkpoint image so edits outside /workspace survive across cold-swap slices.
	if s.useModeB {
		ckptTag := fmt.Sprintf("prismbench/trial-ckpt-%s:slice-%d", s.slug, s.sliceNo)
		cCtx, cCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if cErr := s.runner.docker.CommitContainer(cCtx, s.harnessName, ckptTag); cErr == nil {
			s.keepCheckpointImg = ckptTag
		}
		cCancel()
	}
	return exitCode, waitErr
}

type hotFreezeOutcome struct {
	unfrozen  bool
	aborted   bool
	cancelled bool
	waitErr   error
	err       error
}

// handleHotFreeze pauses all attempt containers via cgroup freezer while enforcing cmd.MaxFreezeBudgetMB,
// reports state=paused with frozen_memory_mb via onStatus, and waits in a level-triggered loop until
// ModeRun (unfreeze) or ModeCancel / ctx.Done (unpause before teardown).
// If ContainersMemoryMB fails transiently (daemon slow, NOT confirmed over budget), it aborts the
// hot-freeze attempt cleanly and leaves the trial running rather than killing it.
func (s *trialSession) handleHotFreeze(ctx context.Context, cmd shim.ControlCmd) hotFreezeOutcome {
	budgetEnforced := cmd.MaxFreezeBudgetMB != 0
	if !budgetEnforced && s.job != nil && s.job.Manifest != nil && s.job.Manifest.Preemption.MaxPausedMemoryMB > 0 {
		// Fall back to static manifest cap if caller left budget unset while manifest sets a cap.
		cmd.MaxFreezeBudgetMB = s.job.Manifest.Preemption.MaxPausedMemoryMB
		budgetEnforced = true
	}

	// Explicit negative budget means hot-freeze is disallowed regardless of measured memory.
	if cmd.MaxFreezeBudgetMB < 0 {
		s.closeSlice(time.Now().UTC(), cmd.PauseReason, "")
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
		stopCancel()
		return hotFreezeOutcome{
			err: fmt.Errorf("%w: hot-freeze disallowed (remaining budget %d MB)", shim.ErrHotFreezeOOM, cmd.MaxFreezeBudgetMB),
		}
	}

	freezeCandidates := s.createdContainers
	if s.harnessCreated {
		freezeCandidates = append(append([]string(nil), s.createdContainers...), s.harnessName)
	}
	freezeTargets := s.runner.collectAttemptFreezeContainers(ctx, s.attemptID, freezeCandidates, s.gwName, s.ndName, s.netPauseName)
	memCtx, memCancel := context.WithTimeout(ctx, 30*time.Second)
	memMB, memErr := s.runner.docker.ContainersMemoryMB(memCtx, freezeTargets)
	memCancel()

	if ctx.Err() != nil {
		return hotFreezeOutcome{cancelled: true, waitErr: ctx.Err()}
	}
	if s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel {
		return hotFreezeOutcome{cancelled: true, waitErr: context.Canceled}
	}

	// If ContainersMemoryMB failed/timed out transiently, we cannot confirm the container is over budget:
	// DO NOT kill the running trial — abort this hot-freeze attempt and keep the trial running cleanly.
	if memErr != nil && budgetEnforced {
		return hotFreezeOutcome{aborted: true}
	}

	if cmd.MaxFreezeBudgetMB > 0 && memMB > cmd.MaxFreezeBudgetMB {
		s.closeSlice(time.Now().UTC(), cmd.PauseReason, "")
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
		stopCancel()
		return hotFreezeOutcome{
			err: fmt.Errorf("%w: freezing attempt requires ~%d MB (remaining budget %d MB)",
				shim.ErrHotFreezeOOM, memMB, cmd.MaxFreezeBudgetMB),
		}
	}

	var pausedContainers []string
	var pauseErr error
	for _, cname := range freezeTargets {
		pCtx, pCancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.runner.docker.PauseContainer(pCtx, cname)
		pCancel()
		if err != nil {
			pauseErr = err
			break
		}
		pausedContainers = append(pausedContainers, cname)
	}
	if pauseErr != nil {
		_ = s.unpauseContainers(pausedContainers, 30*time.Second)
		if ctx.Err() != nil {
			return hotFreezeOutcome{cancelled: true, waitErr: ctx.Err()}
		}
		if s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel {
			return hotFreezeOutcome{cancelled: true, waitErr: context.Canceled}
		}
		s.closeSlice(time.Now().UTC(), cmd.PauseReason, "")
		return hotFreezeOutcome{
			err: fmt.Errorf("hot-freeze docker pause failed: %w", pauseErr),
		}
	}

	// Close current running slice and publish state=paused with frozen_memory_mb ONLY AFTER docker pause succeeds.
	s.closeSlice(time.Now().UTC(), cmd.PauseReason, shim.SwapModeHotFreeze)
	s.emitStatus(s.buildStatus(domain.AttemptStatePaused, func(out *shim.AttemptStatus) {
		out.SwapMode = shim.SwapModeHotFreeze
		out.PausedReason = cmd.PauseReason
		out.FrozenMemoryMB = memMB
	}))

	for {
		if ctx.Err() != nil {
			_ = s.unpauseContainers(pausedContainers, 30*time.Second)
			return hotFreezeOutcome{cancelled: true, waitErr: ctx.Err()}
		}
		switch s.ctrl.Mode() {
		case shim.ModeCancel:
			_ = s.unpauseContainers(pausedContainers, 30*time.Second)
			return hotFreezeOutcome{cancelled: true, waitErr: context.Canceled}

		case shim.ModeRun:
			unpauseErr := s.unpauseContainers(pausedContainers, 30*time.Second)
			if unpauseErr != nil {
				return hotFreezeOutcome{
					err: fmt.Errorf("hot-freeze docker unpause failed: %w", unpauseErr),
				}
			}
			// Open a new execution slice and publish state=running with frozen_memory_mb=0.
			s.openSlice(time.Now().UTC())
			return hotFreezeOutcome{unfrozen: true}
		}

		select {
		case <-ctx.Done():
		case <-s.ctrl.Changed():
		}
	}
}

func (s *trialSession) unpauseContainers(names []string, perContainerTimeout time.Duration) error {
	if perContainerTimeout <= 0 {
		perContainerTimeout = 30 * time.Second
	}
	var firstErr error
	for _, cname := range names {
		uCtx, uCancel := context.WithTimeout(context.Background(), perContainerTimeout)
		if err := s.runner.docker.UnpauseContainer(uCtx, cname); err != nil && firstErr == nil {
			firstErr = err
		}
		uCancel()
	}
	return firstErr
}

func (r *DockerTrialRunner) collectAttemptFreezeContainers(ctx context.Context, attemptID string, created []string, excludeNames ...string) []string {
	excluded := make(map[string]bool, len(excludeNames))
	for _, ex := range excludeNames {
		if ex = strings.TrimSpace(ex); ex != "" {
			excluded[ex] = true
		}
	}
	seen := make(map[string]bool, len(created)+4)
	out := make([]string, 0, len(created)+4)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || excluded[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, c := range created {
		add(c)
	}
	if r != nil && r.docker != nil && attemptID != "" {
		lCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		labeled, err := r.docker.ListContainersByLabel(lCtx, map[string]string{
			"prismbench.attempt": attemptID,
		})
		cancel()
		if err == nil {
			for _, c := range labeled {
				add(c)
			}
		}
	}
	return out
}
