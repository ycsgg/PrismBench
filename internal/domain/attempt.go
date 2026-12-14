package domain

import "time"

// JobDesiredState represents the user/system desired lifecycle intent for a Job.
type JobDesiredState string

const (
	JobDesiredActive    JobDesiredState = "active"
	JobDesiredPaused    JobDesiredState = "paused"
	JobDesiredCancelled JobDesiredState = "cancelled"
)

// TrialDesiredState represents the per-trial desired execution intent.
type TrialDesiredState string

const (
	TrialDesiredRun    TrialDesiredState = "run"
	TrialDesiredPause  TrialDesiredState = "pause"
	TrialDesiredCancel TrialDesiredState = "cancel"
)

// AttemptState represents the actual observed lifecycle state of a single immutable Attempt.
type AttemptState string

const (
	AttemptStatePending   AttemptState = "pending"
	AttemptStateStarting  AttemptState = "starting"
	AttemptStateRunning   AttemptState = "running"
	AttemptStatePaused    AttemptState = "paused"
	AttemptStateGrading   AttemptState = "grading"
	AttemptStateCompleted AttemptState = "completed"
	AttemptStateFailed    AttemptState = "failed"
	AttemptStateCancelled AttemptState = "cancelled"
)

// IsTerminal reports whether the attempt has reached a final state.
func (s AttemptState) IsTerminal() bool {
	return s == AttemptStateCompleted || s == AttemptStateFailed || s == AttemptStateCancelled
}

// IsActive reports whether the attempt is actively occupying an execution slot.
func (s AttemptState) IsActive() bool {
	return s == AttemptStateStarting || s == AttemptStateRunning || s == AttemptStateGrading
}

// TrialStatus projects an AttemptState to the external Trial.Status wire value,
// mapping internal "starting" to "running" for API/WebUI compatibility.
func (s AttemptState) TrialStatus() string {
	switch s {
	case AttemptStateStarting:
		return StatusRunning
	case "":
		return StatusPending
	default:
		return string(s)
	}
}

// Attempt trigger constants describing why an Attempt was created.
const (
	AttemptTriggerInitial     = "initial"
	AttemptTriggerManualRetry = "manual_retry"
	AttemptTriggerAutoRetry   = "auto_retry"
	AttemptTriggerImport      = "import"
)

// Attempt is a first-class, immutable execution run of a Trial.
// Each retry inserts a brand-new Attempt row and per-attempt artifact directory
// (<runsDir>/<job_id>/attempts/<attempt_id>/) without overwriting prior attempts.
type Attempt struct {
	ID                string            `json:"id"`
	TrialID           string            `json:"trial_id"`
	JobID             string            `json:"job_id"`
	AttemptNo         int               `json:"attempt_no"`
	Trigger           string            `json:"trigger"`
	State             AttemptState      `json:"state"`
	SliceNo           int               `json:"slice_no"`
	ShimPID           int               `json:"shim_pid,omitempty"`
	ShimSock          string            `json:"shim_sock,omitempty"`
	StartingSince     *time.Time        `json:"starting_since,omitempty"`
	SwapMode          string            `json:"swap_mode,omitempty"`
	PausedReason      string            `json:"paused_reason,omitempty"`
	FrozenMemoryMB    int               `json:"frozen_memory_mb,omitempty"`
	CheckpointImage   string            `json:"checkpoint_image,omitempty"`
	Turns             int               `json:"turns"`
	InputTokens       int               `json:"input_tokens"`
	OutputTokens      int               `json:"output_tokens"`
	CachedTokens      int               `json:"cached_tokens"`
	CostNative        float64           `json:"cost_native"`
	Currency          string            `json:"currency,omitempty"`
	CostUSD           float64           `json:"cost_usd,omitempty"`
	DurationMS        int64             `json:"duration_ms"`
	AvgTTFTMS         float64           `json:"avg_ttft_ms,omitempty"`
	TPS               float64           `json:"tps,omitempty"`
	ToolCalls         int               `json:"tool_calls"`
	NetRequests       int               `json:"net_requests"`
	LastEventSeq      int64             `json:"last_event_seq"`
	Reward            *Reward           `json:"reward,omitempty"`
	LiveMilestones    []MilestoneResult `json:"live_milestones,omitempty"`
	TerminationReason string            `json:"termination_reason,omitempty"`
	Error             string            `json:"error,omitempty"`
	ArtifactDir       string            `json:"artifact_dir,omitempty"`
	Slices            []AttemptSlice    `json:"slices,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
	StartedAt         *time.Time        `json:"started_at,omitempty"`
	FinishedAt        *time.Time        `json:"finished_at,omitempty"`
}

// AttemptSlice records one explicit billable execution interval for an Attempt.
// Slices are the single source of truth for duration_ms, pause counts, and cold-swap counts.
type AttemptSlice struct {
	SliceID     string     `json:"slice_id"`
	AttemptID   string     `json:"attempt_id"`
	SliceNo     int        `json:"slice_no"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	PauseReason string     `json:"pause_reason,omitempty"`
	SwapMode    string     `json:"swap_mode,omitempty"`
}

// DurationMS returns the slice duration in milliseconds. For an open slice (EndedAt == nil),
// it returns 0 unless now is non-zero.
func (s AttemptSlice) DurationMS(now time.Time) int64 {
	if s.StartedAt.IsZero() {
		return 0
	}
	var end time.Time
	if s.EndedAt != nil && !s.EndedAt.IsZero() {
		end = *s.EndedAt
	} else if !now.IsZero() {
		end = now
	} else {
		return 0
	}
	ms := end.Sub(s.StartedAt).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}
