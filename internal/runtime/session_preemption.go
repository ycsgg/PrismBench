package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
)

type containerWaitOutcome struct {
	code int
	err  error
}

type sessionWaitResult struct {
	exitCode          int
	waitErr           error
	timedOut          bool
	preemptedColdSwap bool
	detachedForReload bool
	hotFreezeErr      error
	activeDuration    time.Duration
	activeSlices      []domain.TimeInterval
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
// wall timeouts (armed once the first LLM request starts billing), context cancellation,
// Path A cold-swap preemption, and Path B hot-freeze fallback.
func (s *trialSession) waitWithPreemption(ctx context.Context) sessionWaitResult {
	wallRemaining := s.wallTimeout
	var activeDuration time.Duration
	var activeSlices []domain.TimeInterval
	waitStart := time.Now()
	var segmentStart time.Time
	var sliceStartUTC time.Time
	clockStarted := s.firstLLMCh == nil
	if clockStarted {
		segmentStart = waitStart
		sliceStartUTC = waitStart.UTC()
	}
	closeActiveSlice := func() {
		if !clockStarted || sliceStartUTC.IsZero() {
			return
		}
		endUTC := time.Now().UTC()
		if endUTC.Before(sliceStartUTC) {
			endUTC = sliceStartUTC
		}
		activeSlices = append(activeSlices, domain.TimeInterval{
			Start: sliceStartUTC,
			End:   &endUTC,
		})
		sliceStartUTC = time.Time{}
	}

	// Do not impose a premature container-wait deadline before the first LLM request begins;
	// wallCh enforces wallRemaining accurately once clockStarted becomes true.
	waitCancel, waitDone := s.startContainerWait(ctx, 0)
	defer func() {
		if waitCancel != nil {
			waitCancel()
		}
	}()

	for {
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
		var pauseCh <-chan struct{}
		var detachCh <-chan struct{}
		if s.ctrl != nil {
			pauseCh = s.ctrl.PauseCh()
			detachCh = s.ctrl.DetachCh()
		}

		select {
		case <-detachCh:
			if wallTimer != nil {
				wallTimer.Stop()
			}
			if waitCancel != nil {
				waitCancel()
				waitCancel = nil
			}
			if clockStarted {
				activeDuration += time.Since(segmentStart)
				closeActiveSlice()
			}
			s.detachedForReload = true
			return sessionWaitResult{
				detachedForReload: true,
				activeDuration:    activeDuration,
				activeSlices:      activeSlices,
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
			sliceStartUTC = segmentStart.UTC()

		case out := <-waitDone:
			if wallTimer != nil {
				wallTimer.Stop()
			}
			if clockStarted {
				activeDuration += time.Since(segmentStart)
				closeActiveSlice()
			}
			timedOut := false
			if clockStarted && wallRemaining > 0 && errors.Is(out.err, context.DeadlineExceeded) && ctx.Err() == nil {
				timedOut = true
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
				stopCancel()
			}
			return sessionWaitResult{
				exitCode:       out.code,
				waitErr:        out.err,
				timedOut:       timedOut,
				activeDuration: activeDuration,
				activeSlices:   activeSlices,
			}

		case <-wallCh:
			if clockStarted {
				activeDuration += time.Since(segmentStart)
				closeActiveSlice()
			}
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
				exitCode:       exitCode,
				waitErr:        waitErr,
				timedOut:       true,
				activeDuration: activeDuration,
				activeSlices:   activeSlices,
			}

		case <-ctx.Done():
			if wallTimer != nil {
				wallTimer.Stop()
			}
			if waitCancel != nil {
				waitCancel()
				waitCancel = nil
			}
			if clockStarted {
				activeDuration += time.Since(segmentStart)
				closeActiveSlice()
			}
			return sessionWaitResult{
				exitCode:       -1,
				waitErr:        ctx.Err(),
				activeDuration: activeDuration,
				activeSlices:   activeSlices,
			}

		case <-pauseCh:
			if wallTimer != nil {
				wallTimer.Stop()
			}
			// Non-blocking check: if the harness exited simultaneously with pauseCh, treat as natural completion!
			select {
			case out := <-waitDone:
				if clockStarted {
					activeDuration += time.Since(segmentStart)
					closeActiveSlice()
				}
				return sessionWaitResult{
					exitCode:       out.code,
					waitErr:        out.err,
					activeDuration: activeDuration,
					activeSlices:   activeSlices,
				}
			default:
			}

			if clockStarted {
				segElapsed := time.Since(segmentStart)
				activeDuration += segElapsed
				closeActiveSlice()
				if wallRemaining > 0 {
					wallRemaining -= segElapsed
					if wallRemaining < time.Second {
						wallRemaining = time.Second
					}
				}
			}

			// Path A: Declarative Cold-Swap when Harness supports `resume_cmd` / `layer_resume_cmd`.
			if s.adapter.SupportsColdResume(s.useModeB) {
				exitCode, waitErr := s.handleColdSwap(waitCancel, waitDone)
				waitCancel = nil
				return sessionWaitResult{
					exitCode:          exitCode,
					waitErr:           waitErr,
					preemptedColdSwap: true,
					activeDuration:    activeDuration,
					activeSlices:      activeSlices,
				}
			}

			// Path B: Hot-Freeze Fallback (`docker pause`) when Harness does not support cold resume.
			if waitCancel != nil {
				waitCancel()
				waitCancel = nil
			}
			unfrozen, waitErr, hotFreezeErr := s.handleHotFreeze(ctx)
			if !unfrozen {
				return sessionWaitResult{
					exitCode:       -1,
					waitErr:        waitErr,
					hotFreezeErr:   hotFreezeErr,
					activeDuration: activeDuration,
					activeSlices:   activeSlices,
				}
			}
			if clockStarted {
				segmentStart = time.Now()
				sliceStartUTC = segmentStart.UTC()
			}
			waitCancel, waitDone = s.startContainerWait(ctx, 0)
		}
	}
}

func (s *trialSession) handleColdSwap(waitCancel context.CancelFunc, waitDone <-chan containerWaitOutcome) (int, error) {
	graceSec := 10
	if s.ctrl != nil && s.ctrl.GraceSec() > 0 {
		graceSec = s.ctrl.GraceSec()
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
	// per-trial checkpoint image so edits outside /workspace survive across cold-swap slices!
	if s.useModeB {
		ckptTag := fmt.Sprintf("prismbench/trial-ckpt-%s:slice-%d", s.slug, s.resumeCount+1)
		cCtx, cCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if cErr := s.runner.docker.CommitContainer(cCtx, s.harnessName, ckptTag); cErr == nil {
			s.keepCheckpointImg = ckptTag
		}
		cCancel()
	}
	return exitCode, waitErr
}

// handleHotFreeze pauses all trial containers via cgroup freezer while respecting max_paused_memory_mb,
// waits until the Scheduler grants a slot to unpause (or ctx cancels), and resumes cleanly.
func (s *trialSession) handleHotFreeze(ctx context.Context) (unfrozen bool, waitErr error, hotFreezeErr error) {
	freezeTargets := s.runner.collectTrialFreezeContainers(ctx, s.trial.ID, s.createdContainers, s.gwName, s.ndName)
	memCtx, memCancel := context.WithTimeout(context.Background(), 5*time.Second)
	memMB, memErr := s.runner.docker.ContainersMemoryMB(memCtx, freezeTargets)
	memCancel()
	if memErr != nil {
		// Fail closed when max_paused_memory_mb is active so docker stats errors never bypass the cap.
		maxPausedCap := 0
		if s.job != nil && s.job.Manifest != nil {
			maxPausedCap = s.job.Manifest.Preemption.MaxPausedMemoryMB
		}
		if maxPausedCap > 0 {
			if s.effectiveResources.MemoryMB > 0 {
				memMB = s.effectiveResources.MemoryMB
			} else {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
				stopCancel()
				return false, nil, fmt.Errorf("%w: failed to measure container memory for hot-freeze: %v", execution.ErrHotFreezeMemoryExceeded, memErr)
			}
		}
	}

	if reserveErr := s.ctrl.TryReserveHotFreeze(memMB); reserveErr != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.runner.docker.StopContainer(stopCtx, s.harnessName, 2)
		stopCancel()
		return false, nil, reserveErr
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
		s.unpauseContainers(pausedContainers, 5*time.Second)
		s.ctrl.ReleaseHotFreeze()
		return false, nil, fmt.Errorf("hot-freeze docker pause failed: %w", pauseErr)
	}

	// Notify scheduler (releasing the concurrency slot) ONLY AFTER containers are paused!
	s.ctrl.MarkHotFrozen()

	select {
	case <-ctx.Done():
		// Unpause before teardown so docker compose down / stop never stall on frozen processes.
		s.unpauseContainers(pausedContainers, 5*time.Second)
		s.ctrl.ReleaseHotFreeze()
		return false, ctx.Err(), nil

	case <-s.ctrl.UnpauseCh():
		unpauseErr := s.unpauseContainers(pausedContainers, 10*time.Second)
		s.ctrl.CompleteHotUnfreeze()
		if unpauseErr != nil {
			return false, nil, fmt.Errorf("hot-freeze docker unpause failed: %w", unpauseErr)
		}
		return true, nil, nil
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

func (r *DockerTrialRunner) collectTrialFreezeContainers(ctx context.Context, trialID string, created []string, excludeNames ...string) []string {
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
	if r != nil && r.docker != nil && trialID != "" {
		lCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		labeled, err := r.docker.ListContainersByLabel(lCtx, map[string]string{
			"prismbench.trial": trialID,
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
