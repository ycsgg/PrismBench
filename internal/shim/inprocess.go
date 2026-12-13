package shim

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

// InProcessRunFunc executes one attempt slice inside InProcessExecutor.
// Implementations update lifecycle state in memory via updateStatus and
// append flat TraceEvents via events.Append.
type InProcessRunFunc func(
	ctx context.Context,
	spec AttemptSpec,
	ctrl ControlWatcher,
	events *EventLogWriter,
	updateStatus func(fn func(*AttemptStatus)),
) error

// InProcessExecutorConfig configures InProcessExecutor.
type InProcessExecutorConfig struct {
	RunFunc  InProcessRunFunc
	ReapFunc func(ctx context.Context, handle AttemptHandle) error
	OnEvent  func(domain.TraceEvent)
	OnNotify func(attemptID string)
}

type inProcessRun struct {
	mu       sync.RWMutex
	sliceNo  int
	status   AttemptStatus
	ctrl     *ControlState
	cancel   context.CancelFunc
	done     chan struct{}
	finished bool
	killed   bool
}

// InProcessExecutor implements AttemptExecutor purely in-memory inside prismd
// for Docker, dry_run, and test runners with zero state.<slice_no>.json files.
type InProcessExecutor struct {
	runFunc  InProcessRunFunc
	reapFunc func(ctx context.Context, handle AttemptHandle) error
	onEvent  func(domain.TraceEvent)
	onNotify func(attemptID string)

	mu   sync.Mutex
	runs map[string]*inProcessRun
}

// NewInProcessExecutor constructs an InProcessExecutor. When cfg.RunFunc is nil,
// it defaults to RunSimulatedAttempt (supporting run, pause/cold-swap, hot-freeze,
// hot-freeze OOM, cancel, grading, cancel-during-grading, and reward emission).
func NewInProcessExecutor(cfg InProcessExecutorConfig) *InProcessExecutor {
	fn := cfg.RunFunc
	if fn == nil {
		fn = RunSimulatedAttempt
	}
	return &InProcessExecutor{
		runFunc:  fn,
		reapFunc: cfg.ReapFunc,
		onEvent:  cfg.OnEvent,
		onNotify: cfg.OnNotify,
		runs:     make(map[string]*inProcessRun),
	}
}

// Start launches an attempt slice asynchronously in a goroutine, maintaining live
// lifecycle status purely in memory and streaming TraceEvents both to events.jsonl
// and to OnEvent directly in-process.
func (e *InProcessExecutor) Start(_ context.Context, spec AttemptSpec) (AttemptHandle, error) {
	if strings.TrimSpace(spec.AttemptID) == "" {
		return AttemptHandle{}, fmt.Errorf("attempt_id is required")
	}
	if strings.TrimSpace(spec.AttemptDir) == "" {
		return AttemptHandle{}, fmt.Errorf("attempt_dir is required")
	}
	spec.ResolvePaths()
	if err := os.MkdirAll(spec.AttemptDir, 0o755); err != nil {
		return AttemptHandle{}, fmt.Errorf("mkdir attempt dir: %w", err)
	}

	events, err := NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, spec.PriorLastSeq)
	if err != nil {
		return AttemptHandle{}, fmt.Errorf("open events.jsonl: %w", err)
	}

	ctrl := NewControlState()
	now := time.Now().UTC()
	initial := AttemptStatus{
		AttemptID:       spec.AttemptID,
		SliceNo:         spec.SliceNo,
		PID:             os.Getpid(),
		State:           domain.AttemptStateStarting,
		DesiredMode:     ctrl.Mode(),
		CheckpointImage: spec.CheckpointImage,
		LastEventSeq:    events.LastSeq(),
		Slices:          cloneAttemptSlices(spec.PriorSlices),
		UpdatedAt:       now,
	}
	initial.ApplyTelemetry(events.Summary())
	if len(initial.Slices) > 0 {
		t := initial.Slices[0].StartedAt
		initial.StartedAt = &t
	}

	runCtx, cancel := context.WithCancel(context.Background())
	run := &inProcessRun{
		sliceNo: spec.SliceNo,
		status:  initial,
		ctrl:    ctrl,
		cancel:  cancel,
		done:    make(chan struct{}),
	}

	e.mu.Lock()
	e.runs[spec.AttemptID] = run
	e.mu.Unlock()

	updateStatus := func(fn func(*AttemptStatus)) {
		lastSeq := events.LastSeq()
		sum := events.Summary()
		run.mu.Lock()
		if run.killed {
			run.mu.Unlock()
			return
		}
		if fn != nil {
			fn(&run.status)
		}
		run.status.DesiredMode = run.ctrl.Mode()
		run.status.LastEventSeq = lastSeq
		run.status.ApplyTelemetry(sum)
		run.status.UpdatedAt = time.Now().UTC()
		run.mu.Unlock()

		if e.onNotify != nil {
			e.onNotify(spec.AttemptID)
		}
	}

	events.SetOnEvent(func(ev domain.TraceEvent) {
		lastSeq := events.LastSeq()
		sum := events.Summary()
		run.mu.Lock()
		if !run.killed {
			run.status.DesiredMode = run.ctrl.Mode()
			run.status.LastEventSeq = lastSeq
			run.status.ApplyTelemetry(sum)
			run.status.UpdatedAt = time.Now().UTC()
		}
		run.mu.Unlock()
		if e.onEvent != nil {
			e.onEvent(ev)
		} else if spec.OnEvent != nil {
			spec.OnEvent(ev)
		}
		if e.onNotify != nil {
			e.onNotify(spec.AttemptID)
		}
	})

	go func() {
		defer close(run.done)
		defer cancel()
		defer func() { _ = events.Close() }()

		runErr := e.runFunc(runCtx, spec, run.ctrl, events, updateStatus)

		run.mu.Lock()
		if run.killed {
			run.mu.Unlock()
			return
		}
		// Ensure attempt ends in a valid terminal or cold-paused state if RunFunc returned early.
		if !run.status.State.IsTerminal() && !(run.status.State == domain.AttemptStatePaused && run.status.SwapMode == SwapModeColdSwap) {
			nowEnd := time.Now().UTC()
			if runErr != nil {
				run.status.State = domain.AttemptStateFailed
				if run.status.TerminationReason == "" {
					run.status.TerminationReason = domain.TerminationHarnessCrash
				}
				run.status.Error = runErr.Error()
			} else if run.ctrl.Mode() == ModeCancel || runCtx.Err() != nil {
				run.status.State = domain.AttemptStateCancelled
				run.status.TerminationReason = domain.TerminationCancelled
			} else {
				run.status.State = domain.AttemptStateCompleted
				if run.status.TerminationReason == "" {
					run.status.TerminationReason = domain.TerminationNormal
				}
			}
			run.status.FinishedAt = &nowEnd
		}
		run.status.DesiredMode = run.ctrl.Mode()
		run.status.LastEventSeq = events.LastSeq()
		run.status.ApplyTelemetry(events.Summary())
		run.status.UpdatedAt = time.Now().UTC()
		run.finished = true
		run.mu.Unlock()

		// Retain finished/cold-paused snapshot in e.runs until Reconciler observes & commits it
		// and calls Forget(handle) (or Start replaces it on the next slice).
		if e.onNotify != nil {
			e.onNotify(spec.AttemptID)
		}
	}()

	return AttemptHandle{
		AttemptID:  spec.AttemptID,
		TrialID:    spec.TrialID,
		JobID:      spec.JobID,
		SliceNo:    spec.SliceNo,
		AttemptDir: spec.AttemptDir,
	}, nil
}

// Status returns the current slice-fenced AttemptStatus directly from memory.
func (e *InProcessExecutor) Status(_ context.Context, handle AttemptHandle) (AttemptStatus, error) {
	e.mu.Lock()
	run := e.runs[handle.AttemptID]
	e.mu.Unlock()

	if run == nil {
		return AttemptStatus{}, ErrShimDead
	}

	run.mu.RLock()
	killed := run.killed
	sliceNo := run.sliceNo
	snap := run.status.Clone()
	run.mu.RUnlock()

	if killed || sliceNo != handle.SliceNo {
		return AttemptStatus{}, ErrShimDead
	}
	snap.DesiredMode = run.ctrl.Mode()
	return snap, nil
}

// Control pushes a level-triggered ControlCmd to an active in-process attempt slice.
func (e *InProcessExecutor) Control(_ context.Context, handle AttemptHandle, cmd ControlCmd) error {
	e.mu.Lock()
	run := e.runs[handle.AttemptID]
	e.mu.Unlock()

	if run == nil {
		return fmt.Errorf("%w: attempt %q not active", ErrShimDead, handle.AttemptID)
	}
	run.mu.RLock()
	killed := run.killed
	finished := run.finished
	sliceNo := run.sliceNo
	run.mu.RUnlock()

	if killed || sliceNo != handle.SliceNo {
		return fmt.Errorf("%w: slice %d not active", ErrShimDead, handle.SliceNo)
	}
	if finished {
		// Slice already exited cleanly into terminal or cold-paused state; next Status() observes it.
		return nil
	}
	run.ctrl.Apply(cmd)
	mode := run.ctrl.Mode()
	run.mu.Lock()
	run.status.DesiredMode = mode
	run.mu.Unlock()
	return nil
}

// Forget evicts a finished or cold-paused slice snapshot from memory after the caller
// has durably committed it (slice-fenced so a stale Forget never removes a newer slice).
func (e *InProcessExecutor) Forget(handle AttemptHandle) {
	e.mu.Lock()
	run := e.runs[handle.AttemptID]
	if run != nil && (handle.SliceNo <= 0 || run.sliceNo == handle.SliceNo) {
		delete(e.runs, handle.AttemptID)
	}
	e.mu.Unlock()
}

// Reap forcefully terminates an in-process attempt slice, waits briefly for goroutine cleanup,
// and invokes the optional ReapFunc (e.g. Docker container/network cleanup).
func (e *InProcessExecutor) Reap(ctx context.Context, handle AttemptHandle) error {
	e.mu.Lock()
	run := e.runs[handle.AttemptID]
	if run != nil && (handle.SliceNo <= 0 || run.sliceNo == handle.SliceNo) {
		delete(e.runs, handle.AttemptID)
	}
	e.mu.Unlock()

	if run != nil {
		run.mu.Lock()
		run.killed = true
		run.mu.Unlock()
		run.ctrl.Apply(ControlCmd{Mode: ModeCancel})
		run.cancel()

		waitCtx, cancel := withBoundedTimeout(ctx, 5*time.Second)
		defer cancel()
		select {
		case <-run.done:
		case <-waitCtx.Done():
		}
	}
	if e.reapFunc != nil {
		return e.reapFunc(ctx, handle)
	}
	return nil
}

// ActiveCount returns the number of runs currently tracked in memory (active or awaiting Forget).
func (e *InProcessExecutor) ActiveCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.runs)
}

// SimulateCrash kills an active in-process attempt without preserving a terminal status,
// allowing tests to exercise the ErrShimDead crash recovery path.
func (e *InProcessExecutor) SimulateCrash(attemptID string) {
	e.mu.Lock()
	run := e.runs[attemptID]
	e.mu.Unlock()
	if run == nil {
		return
	}
	run.mu.Lock()
	run.killed = true
	run.mu.Unlock()
	run.cancel()
	<-run.done
}

func cloneAttemptSlices(in []domain.AttemptSlice) []domain.AttemptSlice {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.AttemptSlice, len(in))
	for i, sl := range in {
		if sl.EndedAt != nil {
			et := *sl.EndedAt
			sl.EndedAt = &et
		}
		out[i] = sl
	}
	return out
}

func withBoundedTimeout(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), limit)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < limit {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, limit)
}

// RunSimulatedAttempt is the reusable pure-Go execution state machine used for
// dry_run jobs and deterministic unit/chaos tests.
//
// Supported spec.Extra options:
//   - duration_ms (int, default 30): total run time split across events
//   - num_events (int, default 3): number of LLM trace events emitted
//   - event_interval_ms (int): explicit per-event sleep interval
//   - grade_ms (int, default 0): simulated grading duration (honors ModeCancel)
//   - swap_mode (string, default "cold_swap"): "cold_swap" or "hot_freeze"
//   - frozen_memory_mb (int, default 128): simulated memory reported on hot-freeze
//   - fail_error (string): if non-empty, fail attempt with this error
//   - passed (bool, default true): simulated reward passed flag
//   - score (float64): simulated reward score (defaults to 1.0 if passed else 0.0)
//   - block_until_control (bool): stay running until ModePause or ModeCancel arrives
//   - emit_dedupe_refs (bool): emit LLM events with system_ref_seq / messages_prefix_ref + interleaved tool/net events
func RunSimulatedAttempt(
	ctx context.Context,
	spec AttemptSpec,
	ctrl ControlWatcher,
	events *EventLogWriter,
	updateStatus func(fn func(*AttemptStatus)),
) error {
	numEvents := extraInt(spec.Extra, "num_events", 3)
	durationMS := extraInt(spec.Extra, "duration_ms", 30)
	intervalMS := extraInt(spec.Extra, "event_interval_ms", -1)
	if intervalMS < 0 {
		if numEvents > 0 && durationMS > 0 {
			intervalMS = durationMS / numEvents
		} else {
			intervalMS = 0
		}
	}
	gradeMS := extraInt(spec.Extra, "grade_ms", 0)
	swapMode := extraString(spec.Extra, "swap_mode", SwapModeColdSwap)
	if swapMode == "" {
		swapMode = SwapModeColdSwap
	}
	frozenMemMB := extraInt(spec.Extra, "frozen_memory_mb", 128)
	failError := extraString(spec.Extra, "fail_error", "")
	passed := extraBool(spec.Extra, "passed", true)
	defaultScore := 0.0
	if passed {
		defaultScore = 1.0
	}
	score := extraFloat(spec.Extra, "score", defaultScore)
	blockUntilControl := extraBool(spec.Extra, "block_until_control", false)
	emitDedupeRefs := extraBool(spec.Extra, "emit_dedupe_refs", false)

	// Reset per-slice raw LLM seq map so simulated dedupe refs remap cleanly across slices.
	if events != nil {
		events.ResetSliceSeqMap()
	}

	// Honor early cancel/pause before entering running state.
	if ctrl != nil {
		switch ctrl.Mode() {
		case ModeCancel:
			now := time.Now().UTC()
			updateStatus(func(st *AttemptStatus) {
				st.State = domain.AttemptStateCancelled
				st.TerminationReason = domain.TerminationCancelled
				st.FinishedAt = &now
			})
			return nil
		case ModePause:
			cmd := ctrl.Current()
			updateStatus(func(st *AttemptStatus) {
				st.State = domain.AttemptStatePaused
				st.SwapMode = SwapModeColdSwap
				st.PausedReason = cmd.PauseReason
			})
			return nil
		}
	}

	sliceCounter := len(spec.PriorSlices)
	var currentSliceStart time.Time

	openSlice := func() {
		sliceCounter++
		now := time.Now().UTC()
		currentSliceStart = now
		sl := domain.AttemptSlice{
			SliceID:   fmt.Sprintf("slc_%s_%d", spec.AttemptID, sliceCounter),
			AttemptID: spec.AttemptID,
			SliceNo:   sliceCounter,
			StartedAt: now,
		}
		updateStatus(func(st *AttemptStatus) {
			st.State = domain.AttemptStateRunning
			st.SwapMode = ""
			st.PausedReason = ""
			st.FrozenMemoryMB = 0
			st.SliceStartedAt = &now
			st.SliceEndedAt = nil
			if st.StartedAt == nil {
				t := now
				st.StartedAt = &t
			}
			st.Slices = append(st.Slices, sl)
		})
	}

	closeSliceInto := func(st *AttemptStatus, pauseReason, mode string) {
		if currentSliceStart.IsZero() {
			return
		}
		end := time.Now().UTC()
		if end.Before(currentSliceStart) {
			end = currentSliceStart
		}
		currentSliceStart = time.Time{}
		st.SliceEndedAt = &end
		if n := len(st.Slices); n > 0 && st.Slices[n-1].EndedAt == nil {
			et := end
			st.Slices[n-1].EndedAt = &et
			st.Slices[n-1].PauseReason = pauseReason
			st.Slices[n-1].SwapMode = mode
		}
	}

	handlePause := func() (shouldExit bool) {
		cmd := ctrl.Current()
		if swapMode != SwapModeHotFreeze {
			updateStatus(func(st *AttemptStatus) {
				closeSliceInto(st, cmd.PauseReason, SwapModeColdSwap)
				st.State = domain.AttemptStatePaused
				st.SwapMode = SwapModeColdSwap
				st.PausedReason = cmd.PauseReason
			})
			return true
		}

		// Hot-freeze path: enforce MaxFreezeBudgetMB fail-closed.
		if cmd.MaxFreezeBudgetMB < 0 || (cmd.MaxFreezeBudgetMB > 0 && frozenMemMB > cmd.MaxFreezeBudgetMB) {
			now := time.Now().UTC()
			updateStatus(func(st *AttemptStatus) {
				closeSliceInto(st, cmd.PauseReason, "")
				st.State = domain.AttemptStateFailed
				st.TerminationReason = domain.TerminationHotFreezeOOM
				st.Error = fmt.Sprintf("%s: requires %d MB (remaining budget %d MB)", ErrHotFreezeOOM.Error(), frozenMemMB, cmd.MaxFreezeBudgetMB)
				st.FinishedAt = &now
			})
			return true
		}

		updateStatus(func(st *AttemptStatus) {
			closeSliceInto(st, cmd.PauseReason, SwapModeHotFreeze)
			st.State = domain.AttemptStatePaused
			st.SwapMode = SwapModeHotFreeze
			st.PausedReason = cmd.PauseReason
			st.FrozenMemoryMB = frozenMemMB
		})

		// Wait in level-triggered loop until ModeRun (unfreeze) or ModeCancel / ctx.Done.
		for {
			if ctx.Err() != nil || ctrl.Mode() == ModeCancel {
				now := time.Now().UTC()
				updateStatus(func(st *AttemptStatus) {
					st.State = domain.AttemptStateCancelled
					st.SwapMode = ""
					st.PausedReason = ""
					st.FrozenMemoryMB = 0
					st.TerminationReason = domain.TerminationCancelled
					st.FinishedAt = &now
				})
				return true
			}
			if ctrl.Mode() == ModeRun {
				openSlice()
				return false
			}
			select {
			case <-ctx.Done():
			case <-ctrl.Changed():
			}
		}
	}

	waitInterval := func(d time.Duration) (stopped bool) {
		if d <= 0 {
			return false
		}
		remaining := d
		for remaining > 0 {
			if ctx.Err() != nil || (ctrl != nil && ctrl.Mode() == ModeCancel) {
				now := time.Now().UTC()
				updateStatus(func(st *AttemptStatus) {
					closeSliceInto(st, "", "")
					st.State = domain.AttemptStateCancelled
					st.TerminationReason = domain.TerminationCancelled
					st.FinishedAt = &now
				})
				return true
			}
			if ctrl != nil && ctrl.Mode() == ModePause {
				if handlePause() {
					return true
				}
				continue
			}

			start := time.Now()
			timer := time.NewTimer(remaining)
			var ch <-chan struct{}
			if ctrl != nil {
				ch = ctrl.Changed()
			}
			select {
			case <-timer.C:
				remaining = 0
			case <-ctx.Done():
				timer.Stop()
				remaining -= time.Since(start)
			case <-ch:
				timer.Stop()
				remaining -= time.Since(start)
			}
		}
		return false
	}

	openSlice()

	modelID := "mock-model"
	if spec.Trial != nil && spec.Trial.Axes[domain.AssetKindModel] != "" {
		modelID = spec.Trial.Axes[domain.AssetKindModel]
	}

	var rawLLMSeq int64
	for i := 1; i <= numEvents; i++ {
		if waitInterval(time.Duration(intervalMS) * time.Millisecond) {
			return nil
		}
		if ctx.Err() != nil || (ctrl != nil && ctrl.Mode() == ModeCancel) {
			now := time.Now().UTC()
			updateStatus(func(st *AttemptStatus) {
				closeSliceInto(st, "", "")
				st.State = domain.AttemptStateCancelled
				st.TerminationReason = domain.TerminationCancelled
				st.FinishedAt = &now
			})
			return nil
		}
		if ctrl != nil && ctrl.Mode() == ModePause {
			if handlePause() {
				return nil
			}
		}

		rawLLMSeq++
		ev := domain.TraceEvent{
			Seq:          rawLLMSeq,
			TrialID:      spec.TrialID,
			AttemptID:    spec.AttemptID,
			Stream:       domain.StreamLLM,
			Turn:         i,
			Model:        modelID,
			InputTokens:  100,
			OutputTokens: 40,
			CachedTokens: 20,
			CostNative:   0.001,
			Currency:     "USD",
			CostUSD:      0.001,
			DurationMS:   int64(max(intervalMS, 5)),
			TTFTMS:       10,
			StatusCode:   200,
		}
		if emitDedupeRefs {
			if rawLLMSeq == 1 {
				ev.Request = map[string]any{
					"system":   "You are a test agent.",
					"tools":    []any{map[string]any{"name": "bash"}},
					"messages": []any{map[string]any{"role": "user", "content": fmt.Sprintf("slice-%d-msg-1", spec.SliceNo)}},
				}
			} else {
				ev.Request = map[string]any{
					"system_ref_seq":      int64(1),
					"tools_ref_seq":       int64(1),
					"messages_prefix_ref": map[string]any{"seq": rawLLMSeq - 1, "count": int(rawLLMSeq - 1)},
					"messages_delta":      []any{map[string]any{"role": "user", "content": fmt.Sprintf("slice-%d-msg-%d", spec.SliceNo, rawLLMSeq)}},
				}
			}
		}
		if events != nil {
			_, _ = events.Append(ev)
			if emitDedupeRefs {
				exitZero := 0
				_, _ = events.Append(domain.TraceEvent{
					TrialID:   spec.TrialID,
					AttemptID: spec.AttemptID,
					Stream:    domain.StreamTool,
					Cmd:       "echo",
					Args:      []string{"ok"},
					ExitCode:  &exitZero,
				})
			}
		}
	}

	// Optional wait-for-control mode for deterministic pause/cancel tests.
	for blockUntilControl {
		if ctx.Err() != nil || (ctrl != nil && ctrl.Mode() == ModeCancel) {
			now := time.Now().UTC()
			updateStatus(func(st *AttemptStatus) {
				closeSliceInto(st, "", "")
				st.State = domain.AttemptStateCancelled
				st.TerminationReason = domain.TerminationCancelled
				st.FinishedAt = &now
			})
			return nil
		}
		if ctrl != nil && ctrl.Mode() == ModePause {
			if handlePause() {
				return nil
			}
			// After hot-unfreeze, exit wait loop so the attempt can proceed to completion.
			break
		}
		var ch <-chan struct{}
		if ctrl != nil {
			ch = ctrl.Changed()
		}
		select {
		case <-ctx.Done():
		case <-ch:
		}
	}

	if failError != "" {
		now := time.Now().UTC()
		updateStatus(func(st *AttemptStatus) {
			closeSliceInto(st, "", "")
			st.State = domain.AttemptStateFailed
			st.TerminationReason = domain.TerminationHarnessCrash
			st.Error = failError
			st.FinishedAt = &now
		})
		return nil
	}

	// Transition to grading phase (honoring ModeCancel during grading).
	updateStatus(func(st *AttemptStatus) {
		closeSliceInto(st, "", "")
		st.State = domain.AttemptStateGrading
	})

	if gradeMS > 0 {
		timer := time.NewTimer(time.Duration(gradeMS) * time.Millisecond)
		var ch <-chan struct{}
		if ctrl != nil {
			ch = ctrl.Changed()
		}
		cancelled := false
	gradeLoop:
		for {
			if ctx.Err() != nil || (ctrl != nil && ctrl.Mode() == ModeCancel) {
				cancelled = true
				break gradeLoop
			}
			select {
			case <-timer.C:
				break gradeLoop
			case <-ctx.Done():
				cancelled = true
				break gradeLoop
			case <-ch:
			}
		}
		timer.Stop()
		if cancelled {
			now := time.Now().UTC()
			updateStatus(func(st *AttemptStatus) {
				st.State = domain.AttemptStateCancelled
				st.TerminationReason = domain.TerminationCancelled
				st.FinishedAt = &now
			})
			return nil
		}
	}

	now := time.Now().UTC()
	statusStr := "fail"
	if passed {
		statusStr = "pass"
	}
	reward := &domain.Reward{
		Passed:         passed,
		Score:          score,
		Status:         statusStr,
		VerifierOutput: "simulated attempt completed",
		GradedAt:       now,
		Extra:          map[string]any{"mode": spec.Mode},
	}
	updateStatus(func(st *AttemptStatus) {
		st.State = domain.AttemptStateCompleted
		st.TerminationReason = domain.TerminationNormal
		st.Reward = reward
		st.FinishedAt = &now
	})
	return nil
}

func extraInt(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return def
	}
}

func extraFloat(m map[string]any, key string, def float64) float64 {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return def
	}
}

func extraBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func extraString(m map[string]any, key string, def string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if s, ok := v.(string); ok {
		return s
	}
	return def
}
