package execution

import (
	"errors"
	"fmt"
	"sync"
)

// ErrTrialPreempted is returned by TrialRunner.RunTrial when a running trial was
// cleanly cold-swapped out AFTER the Harness container started (containers destroyed,
// /workspace & harness-state preserved) either by a time-slice rotation or user pause.
var ErrTrialPreempted = errors.New("trial preempted for cold-swap")

// ErrTrialPreemptedPreLaunch is returned when pause/preemption fired during trial startup
// BEFORE the Harness container was ever launched (so cold_swap_count must NOT increment
// and the next slice should execute a normal initial launch rather than resume_cmd).
var ErrTrialPreemptedPreLaunch = errors.New("trial preempted before harness launch")

// ErrHotFreezeMemoryExceeded is returned when a non-resumable harness attempts to
// hot-freeze (`docker pause`) but doing so would exceed `preemption.max_paused_memory_mb`.
var ErrHotFreezeMemoryExceeded = errors.New("hot_freeze_memory_limit_exceeded")

// ErrTrialDetachedForReload is returned by TrialRunner.RunTrial when prismd is performing
// a zero-downtime hot-reload (SIGUSR2 / reload-exit): running Docker containers are left
// completely untouched so the newly started prismd process can adopt and resume watching them.
var ErrTrialDetachedForReload = errors.New("trial detached for prismd reload")

// Preemption reasons and swap modes recorded on paused trials.
const (
	PauseReasonTimeSlice = "time_slice"
	PauseReasonUserJob   = "user_pause_job"
	PauseReasonUserTrial = "user_pause_trial"

	SwapModeColdSwap  = "cold_swap"
	SwapModeHotFreeze = "hot_freeze"
)

// TrialControl coordinates cooperative pause/preemption and hot-freeze/unfreeze
// between the Scheduler and an executing TrialRunner.
type TrialControl struct {
	mu                 sync.Mutex
	resumeCount        int
	graceSec           int
	pauseRequested     bool
	pauseReason        string
	pauseCh            chan struct{}
	pendingPauseReason string // captures a RequestPause arriving during unpause transition

	// Zero-downtime reload detach/adopt coordination
	detachRequested bool
	detachCh        chan struct{}
	adopt           bool

	// Hot-freeze state (fallback when a Harness does not declare `resume_cmd`)
	memReserved    bool
	hotFrozen      bool
	frozenMemoryMB int
	unpauseCh      chan struct{}
	tryReserveMem  func(memMB int) (currentMB int, limitMB int, ok bool)
	releaseMem     func(memMB int)
	onHarnessStart func()
	onHotFrozen    func(reason string, memMB int)
	onHotUnfrozen  func()
}

// NewTrialControl constructs a TrialControl for one execution attempt of a Trial.
func NewTrialControl(
	resumeCount int,
	graceSec int,
	tryReserveMem func(memMB int) (currentMB int, limitMB int, ok bool),
	releaseMem func(memMB int),
	onHotFrozen func(reason string, memMB int),
	onHotUnfrozen func(),
) *TrialControl {
	if graceSec <= 0 {
		graceSec = 10
	}
	return &TrialControl{
		resumeCount:   resumeCount,
		graceSec:      graceSec,
		pauseCh:       make(chan struct{}),
		detachCh:      make(chan struct{}),
		unpauseCh:     make(chan struct{}),
		tryReserveMem: tryReserveMem,
		releaseMem:    releaseMem,
		onHotFrozen:   onHotFrozen,
		onHotUnfrozen: onHotUnfrozen,
	}
}

// SetOnHarnessStart registers a callback invoked once the Harness container starts
// so the time-slice clock measures actual Harness execution rather than image build/compose startup.
func (c *TrialControl) SetOnHarnessStart(fn func()) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onHarnessStart = fn
	c.mu.Unlock()
}

// NotifyHarnessStarted signals that the Harness container is now running.
func (c *TrialControl) NotifyHarnessStarted() {
	if c == nil {
		return
	}
	c.mu.Lock()
	fn := c.onHarnessStart
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// ResumeCount returns how many times this trial has already been cold-swapped out (0 on initial launch).
func (c *TrialControl) ResumeCount() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resumeCount
}

// IsColdResume reports whether this RunTrial invocation is resuming from a prior cold-swap.
func (c *TrialControl) IsColdResume() bool {
	return c.ResumeCount() > 0
}

// SetAdopt marks this RunTrial invocation as adopting already-running Docker containers
// left alive across a zero-downtime prismd reload.
func (c *TrialControl) SetAdopt(v bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.adopt = v
	c.mu.Unlock()
}

// IsAdopt reports whether this RunTrial invocation is adopting existing containers.
func (c *TrialControl) IsAdopt() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.adopt
}

// DetachCh returns a channel closed when prismd requests a zero-downtime reload detach.
func (c *TrialControl) DetachCh() <-chan struct{} {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.detachCh
}

// DetachRequested reports whether a zero-downtime reload detach has been requested.
func (c *TrialControl) DetachRequested() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.detachRequested
}

// RequestDetach signals the running TrialRunner to stop observing without disturbing containers.
func (c *TrialControl) RequestDetach() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.detachRequested {
		return false
	}
	c.detachRequested = true
	if c.detachCh != nil {
		close(c.detachCh)
	}
	return true
}

// GraceSec returns the SIGTERM grace period (seconds) before force-stopping containers on cold-swap.
func (c *TrialControl) GraceSec() int {
	if c == nil {
		return 10
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.graceSec
}

// PauseCh returns a channel that is closed when the Scheduler requests this trial to pause/swap out.
func (c *TrialControl) PauseCh() <-chan struct{} {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pauseCh
}

// PauseRequested reports whether a pause/preemption has been requested for the current slice.
func (c *TrialControl) PauseRequested() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pauseRequested
}

// PauseReason returns why this trial was asked to pause ("time_slice", "user_pause_job", "user_pause_trial").
func (c *TrialControl) PauseReason() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pauseReason
}

// RequestPause asks the running TrialRunner to either cold-swap out or hot-freeze cleanly.
func (c *TrialControl) RequestPause(reason string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hotFrozen {
		// Unpause is in progress or queued: remember pause request so CompleteHotUnfreeze
		// immediately re-arms PauseCh instead of dropping the operator's PauseJob request.
		c.pendingPauseReason = reason
		return true
	}
	if c.pauseRequested {
		if c.pauseReason == PauseReasonTimeSlice && reason != PauseReasonTimeSlice && reason != "" {
			c.pauseReason = reason
		}
		return false
	}
	c.pauseRequested = true
	c.pauseReason = reason
	close(c.pauseCh)
	return true
}

// TryReserveHotFreeze checks whether freezing memMB fits within the job's `max_paused_memory_mb`
// and reserves that memory. Call MarkHotFrozen() AFTER `docker pause` succeeds (or ReleaseHotFreeze() on error).
func (c *TrialControl) TryReserveHotFreeze(memMB int) error {
	if c == nil {
		return nil
	}
	if memMB < 0 {
		memMB = 0
	}
	c.mu.Lock()
	tryFn := c.tryReserveMem
	c.mu.Unlock()

	if tryFn != nil {
		curMB, limitMB, ok := tryFn(memMB)
		if !ok {
			return fmt.Errorf("%w: freezing trial requires ~%d MB (already frozen %d MB, max_paused_memory_mb=%d MB); aborting trial so it can be retried later",
				ErrHotFreezeMemoryExceeded, memMB, curMB, limitMB)
		}
	}

	c.mu.Lock()
	c.memReserved = true
	c.hotFrozen = true
	c.frozenMemoryMB = memMB
	c.unpauseCh = make(chan struct{})
	c.mu.Unlock()
	return nil
}

// MarkHotFrozen notifies the Scheduler (freeing the worker concurrency slot & requeuing the frozen trial)
// ONLY AFTER the containers have actually been paused via `docker pause`.
func (c *TrialControl) MarkHotFrozen() {
	if c == nil {
		return
	}
	c.mu.Lock()
	reason := c.pauseReason
	memMB := c.frozenMemoryMB
	cb := c.onHotFrozen
	c.mu.Unlock()

	if cb != nil {
		cb(reason, memMB)
	}
}

// UnpauseCh returns a channel closed when the Scheduler grants a worker slot to resume a hot-frozen trial.
func (c *TrialControl) UnpauseCh() <-chan struct{} {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unpauseCh
}

// RequestUnpause wakes a hot-frozen trial so it unpauses its containers and resumes execution.
func (c *TrialControl) RequestUnpause() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hotFrozen {
		return false
	}
	select {
	case <-c.unpauseCh:
		return false
	default:
		close(c.unpauseCh)
		return true
	}
}

// CompleteHotUnfreeze releases the hot-frozen memory reservation and arms a fresh PauseCh
// (immediately firing it if a new RequestPause arrived during the unpause transition).
func (c *TrialControl) CompleteHotUnfreeze() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if !c.hotFrozen && !c.memReserved {
		c.mu.Unlock()
		return
	}
	mem := c.frozenMemoryMB
	wasReserved := c.memReserved
	pendingReason := c.pendingPauseReason
	c.pendingPauseReason = ""
	c.hotFrozen = false
	c.memReserved = false
	c.frozenMemoryMB = 0
	c.pauseCh = make(chan struct{})
	if pendingReason != "" {
		c.pauseRequested = true
		c.pauseReason = pendingReason
		close(c.pauseCh)
	} else {
		c.pauseRequested = false
		c.pauseReason = ""
	}
	relFn := c.releaseMem
	cb := c.onHotUnfrozen
	c.mu.Unlock()

	if relFn != nil && wasReserved && mem > 0 {
		relFn(mem)
	}
	if cb != nil {
		cb()
	}
}

// ReleaseHotFreeze releases any held memory reservation during trial teardown/cancellation.
func (c *TrialControl) ReleaseHotFreeze() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if !c.hotFrozen && !c.memReserved {
		c.mu.Unlock()
		return
	}
	mem := c.frozenMemoryMB
	wasReserved := c.memReserved
	c.hotFrozen = false
	c.memReserved = false
	c.frozenMemoryMB = 0
	relFn := c.releaseMem
	c.mu.Unlock()

	if relFn != nil && wasReserved && mem > 0 {
		relFn(mem)
	}
}

// FrozenMemoryTracker accounts for total RAM held by hot-frozen (`docker pause`) trials in a Job.
type FrozenMemoryTracker struct {
	mu      sync.Mutex
	limitMB int
	usedMB  int
}

// NewFrozenMemoryTracker constructs a FrozenMemoryTracker (limitMB <= 0 means unlimited).
func NewFrozenMemoryTracker(limitMB int) *FrozenMemoryTracker {
	return &FrozenMemoryTracker{limitMB: limitMB}
}

// TryReserve atomically reserves memMB if `usedMB + memMB <= limitMB` (or limitMB <= 0).
func (t *FrozenMemoryTracker) TryReserve(memMB int) (currentMB int, limitMB int, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.limitMB > 0 && t.usedMB+memMB > t.limitMB {
		return t.usedMB, t.limitMB, false
	}
	t.usedMB += memMB
	return t.usedMB, t.limitMB, true
}

// Release frees previously reserved memMB.
func (t *FrozenMemoryTracker) Release(memMB int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.usedMB -= memMB
	if t.usedMB < 0 {
		t.usedMB = 0
	}
}

// UsedMB returns the current total reserved hot-frozen memory in MiB.
func (t *FrozenMemoryTracker) UsedMB() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.usedMB
}
