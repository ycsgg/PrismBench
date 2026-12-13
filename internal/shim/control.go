package shim

import "sync"

// ControlWatcher is the read-only, unidirectional control view passed downward to
// attempt runners. Runners NEVER call back into prismd or the reconciler.
type ControlWatcher interface {
	Current() ControlCmd
	Mode() DesiredMode
	Changed() <-chan struct{}
	// Done returns a broadcast channel that is closed once when ModeCancel is applied.
	// Multiple goroutines may select on Done() concurrently without stealing ModePause/ModeRun
	// notifications from Changed().
	Done() <-chan struct{}
}

// ControlState holds level-triggered desired control state for one running attempt slice.
// Priority is strict: ModeCancel is monotonic terminal; ModePause <-> ModeRun may toggle.
type ControlState struct {
	mu      sync.Mutex
	cmd     ControlCmd
	changed chan struct{}
	done    chan struct{}
}

// NewControlState initializes a ControlState starting in ModeRun.
func NewControlState() *ControlState {
	return &ControlState{
		cmd:     ControlCmd{Mode: ModeRun},
		changed: make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
}

func (c *ControlState) notifyLocked() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

// Changed returns a coalescing notification channel signaled whenever control intent changes.
func (c *ControlState) Changed() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.changed
}

// Done returns a broadcast channel closed once when ModeCancel is applied.
func (c *ControlState) Done() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.done
}

// Current returns the latest desired ControlCmd snapshot.
func (c *ControlState) Current() ControlCmd {
	if c == nil {
		return ControlCmd{Mode: ModeRun}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cmd
}

// Mode returns the current DesiredMode.
func (c *ControlState) Mode() DesiredMode {
	return c.Current().Mode
}

// Apply updates desired control state honoring strict priority:
// ModeCancel > ModePause <-> ModeRun. Returns true if anything changed.
func (c *ControlState) Apply(cmd ControlCmd) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	switch cmd.Mode {
	case ModeCancel:
		if c.cmd.Mode == ModeCancel {
			return false
		}
		c.cmd = ControlCmd{Mode: ModeCancel}
		close(c.done)
		c.notifyLocked()
		return true

	case ModePause:
		if c.cmd.Mode == ModeCancel {
			return false
		}
		if c.cmd.Mode == ModePause {
			updated := false
			// Upgrade time_slice pause reason to an explicit user pause reason if one arrives.
			if (c.cmd.PauseReason == "" || c.cmd.PauseReason == PauseReasonTimeSlice) &&
				cmd.PauseReason != "" && cmd.PauseReason != PauseReasonTimeSlice {
				c.cmd.PauseReason = cmd.PauseReason
				updated = true
			}
			if cmd.MaxFreezeBudgetMB != c.cmd.MaxFreezeBudgetMB {
				c.cmd.MaxFreezeBudgetMB = cmd.MaxFreezeBudgetMB
				updated = true
			}
			if updated {
				c.notifyLocked()
			}
			return updated
		}
		c.cmd = ControlCmd{
			Mode:              ModePause,
			PauseReason:       cmd.PauseReason,
			MaxFreezeBudgetMB: cmd.MaxFreezeBudgetMB,
		}
		c.notifyLocked()
		return true

	case ModeRun:
		if c.cmd.Mode != ModePause {
			return false
		}
		c.cmd = ControlCmd{Mode: ModeRun}
		c.notifyLocked()
		return true

	default:
		return false
	}
}
