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
				unfrozen, cancelled, waitErr, hotFreezeErr := s.handleHotFreeze(ctx, cmd)
				if cancelled {
					return sessionWaitResult{
						exitCode:  -1,
						waitErr:   waitErr,
						cancelled: true,
					}
				}
				if !unfrozen {
					return sessionWaitResult{
						exitCode:     -1,
						waitErr:      waitErr,
						hotFreezeErr: hotFreezeErr,
					}
				}
				if clockStarted {
					segmentStart = time.Now()
				}
				waitCancel, waitDone = s.startContainerWait(ctx, 0)
				continue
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
			if wallTimer != nil {
				wallTimer.Stop()
			}

		case reqStart := <-firstLLMCh:
			if wallTimer != nil {
				wallTimer.Stop()
			}
			clockStarted = true
			if reqStart.IsZero() || reqStart.Before(waitStart) {
				segmentStart = waitStart
			} else if reqStart.After(time.Now()) {
				segmentStart = time.Now()
			} else {
				segmentStart = reqStart
			}

		case out := <-waitDone:
			if wallTimer != nil {
				wallTimer.Stop()
			}
			s.closeSlice(time.Now().UTC(), "", "")
			timedOut := false
			if clockStarted && wallRemaining > 0 && errors.Is(out.err, context.DeadlineExceeded) && ctx.Err() == nil {
				timedOut = true
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
				stopCancel()
			}
			return sessionWaitResult{
				exitCode: out.code,
				waitErr:  out.err,
				timedOut: timedOut,
			}

		case <-wallCh:
			s.closeSlice(time.Now().UTC(), "", "")
			if waitCancel != nil {
				waitCancel()
				waitCancel = nil
			}
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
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
			if wallTimer != nil {
				wallTimer.Stop()
			}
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

// handleHotFreeze pauses all attempt containers via cgroup freezer while enforcing cmd.MaxFreezeBudgetMB
// fail-closed, reports state=paused with frozen_memory_mb via onStatus, and waits in a level-triggered
// loop until ModeRun (unfreeze) or ModeCancel / ctx.Done (unpause before teardown).
func (s *trialSession) handleHotFreeze(ctx context.Context, cmd shim.ControlCmd) (unfrozen bool, cancelled bool, waitErr error, hotFreezeErr error) {
	freezeTargets := s.runner.collectAttemptFreezeContainers(ctx, s.attemptID, s.createdContainers, s.gwName, s.ndName)
	memCtx, memCancel := context.WithTimeout(context.Background(), 5*time.Second)
	memMB, memErr := s.runner.docker.ContainersMemoryMB(memCtx, freezeTargets)
	memCancel()

	budgetEnforced := cmd.MaxFreezeBudgetMB != 0
	if !budgetEnforced && s.job != nil && s.job.Manifest != nil && s.job.Manifest.Preemption.MaxPausedMemoryMB > 0 {
		// Fall back to static manifest cap if caller left budget unset while manifest sets a cap.
		cmd.MaxFreezeBudgetMB = s.job.Manifest.Preemption.MaxPausedMemoryMB
		budgetEnforced = true
	}

	if memErr != nil && budgetEnforced {
		if s.effectiveResources.MemoryMB > 0 {
			memMB = s.effectiveResources.MemoryMB
		} else {
			s.closeSlice(time.Now().UTC(), cmd.PauseReason, "")
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
			stopCancel()
			return false, false, nil, fmt.Errorf("%w: failed to measure container memory for hot-freeze: %v", shim.ErrHotFreezeOOM, memErr)
		}
	}

	if cmd.MaxFreezeBudgetMB < 0 || (cmd.MaxFreezeBudgetMB > 0 && memMB > cmd.MaxFreezeBudgetMB) {
		s.closeSlice(time.Now().UTC(), cmd.PauseReason, "")
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
		stopCancel()
		return false, false, nil, fmt.Errorf("%w: freezing attempt requires ~%d MB (remaining budget %d MB)",
			shim.ErrHotFreezeOOM, memMB, cmd.MaxFreezeBudgetMB)
	}

	var pausedContainers []string
	var pauseErr error
	pCtx, pCancel := context.WithTimeout(context.Background(), 10*time.Second)
	for _, cname := range freezeTargets {
		if err := s.runner.docker.PauseContainer(pCtx, cname); err != nil {
			pauseErr = err
			break
		}
		pausedContainers = append(pausedContainers, cname)
	}
	pCancel()
	if pauseErr != nil {
		_ = s.unpauseContainers(pausedContainers, 5*time.Second)
		s.closeSlice(time.Now().UTC(), cmd.PauseReason, "")
		return false, false, nil, fmt.Errorf("hot-freeze docker pause failed: %w", pauseErr)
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
			_ = s.unpauseContainers(pausedContainers, 5*time.Second)
			return false, true, ctx.Err(), nil
		}
		switch s.ctrl.Mode() {
		case shim.ModeCancel:
			_ = s.unpauseContainers(pausedContainers, 5*time.Second)
			return false, true, context.Canceled, nil

		case shim.ModeRun:
			unpauseErr := s.unpauseContainers(pausedContainers, 10*time.Second)
			if unpauseErr != nil {
				return false, false, nil, fmt.Errorf("hot-freeze docker unpause failed: %w", unpauseErr)
			}
			// Open a new execution slice and publish state=running with frozen_memory_mb=0.
			s.openSlice(time.Now().UTC())
			return true, false, nil, nil
		}

		select {
		case <-ctx.Done():
		case <-s.ctrl.Changed():
		}
	}
}

func (s *trialSession) unpauseContainers(names []string, timeout time.Duration) error {
	uCtx, uCancel := context.WithTimeout(context.Background(), timeout)
	defer uCancel()
	var firstErr error
	for _, cname := range names {
		if err := s.runner.docker.UnpauseContainer(uCtx, cname); err != nil && firstErr == nil {
			firstErr = err
		}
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
		lCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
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
