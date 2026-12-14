package shim

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// DesiredMode is the level-triggered control intent pushed down from the Reconciler to an attempt slice.
// Priority order is strict: ModeCancel > ModePause <-> ModeRun.
type DesiredMode string

const (
	ModeRun    DesiredMode = "run"
	ModePause  DesiredMode = "pause"
	ModeCancel DesiredMode = "cancel"
)

// Canonical pause reasons and swap modes recorded on paused attempts and slices.
const (
	PauseReasonTimeSlice = "time_slice"
	PauseReasonUserJob   = "user_pause_job"
	PauseReasonUserTrial = "user_pause_trial"

	SwapModeColdSwap  = "cold_swap"
	SwapModeHotFreeze = "hot_freeze"
)

// Execution modes supported by AttemptSpec.Mode.
const (
	ExecModeDocker = "docker"
	ExecModeDryRun = "dry_run"
)

// Sentinel errors returned by AttemptExecutor and internal/runtime.
var (
	// ErrShimDead indicates an in-process attempt worker is missing or crashed
	// without reaching a terminal or cold-paused state for the requested slice.
	ErrShimDead = errors.New("attempt executor worker not active")

	// ErrPreemptedColdSwap indicates an attempt slice exited cleanly for cold-swap preemption.
	ErrPreemptedColdSwap = errors.New("attempt preempted for cold-swap")

	// ErrPreemptedPreLaunch indicates pause arrived before the harness container launched.
	ErrPreemptedPreLaunch = errors.New("attempt preempted before harness launch")

	// ErrHotFreezeOOM indicates hot-freezing a non-resumable harness would exceed MaxFreezeBudgetMB.
	ErrHotFreezeOOM = errors.New("hot_freeze_memory_limit_exceeded")
)

// ControlCmd is the unidirectional payload pushed to a running attempt slice.
type ControlCmd struct {
	Mode              DesiredMode `json:"mode"`
	PauseReason       string      `json:"pause_reason,omitempty"`
	MaxFreezeBudgetMB int         `json:"max_freeze_budget_mb,omitempty"` // 0 = unlimited, >0 = remaining MiB budget, <0 = disallow hot-freeze
}

// AttemptSpec carries the execution parameters for one attempt slice.
type AttemptSpec struct {
	AttemptID              string                  `json:"attempt_id"`
	TrialID                string                  `json:"trial_id"`
	JobID                  string                  `json:"job_id"`
	AttemptNo              int                     `json:"attempt_no,omitempty"`
	SliceNo                int                     `json:"slice_no"`
	Resume                 bool                    `json:"resume,omitempty"`
	ResumeCount            int                     `json:"resume_count,omitempty"`
	PriorLastSeq           int64                   `json:"prior_last_seq,omitempty"`
	PriorDurationMS        int64                   `json:"prior_duration_ms,omitempty"`
	PriorSlices            []domain.AttemptSlice   `json:"prior_slices,omitempty"`
	AttemptDir             string                  `json:"attempt_dir"`
	WorkspaceDir           string                  `json:"workspace_dir,omitempty"`
	DeliverablesDir        string                  `json:"deliverables_dir,omitempty"`
	EventsPath             string                  `json:"events_path,omitempty"`
	Mode                   string                  `json:"mode"`
	Job                    *domain.Job             `json:"job,omitempty"`
	Trial                  *domain.Trial           `json:"trial,omitempty"`
	Assets                 map[string]domain.Asset `json:"assets,omitempty"`
	CheckpointImage        string                  `json:"checkpoint_image,omitempty"`
	WorkspaceRetention     string                  `json:"workspace_retention,omitempty"`
	Workspace              string                  `json:"workspace,omitempty"`
	GatewayImage           string                  `json:"gateway_image,omitempty"`
	NetDockImage           string                  `json:"netdock_image,omitempty"`
	ToolDockBin            string                  `json:"tooldock_bin,omitempty"`
	ToolDockStack          string                  `json:"tooldock_stack,omitempty"`
	ToolBusMCPBin          string                  `json:"toolbus_mcp_bin,omitempty"`
	HostGatewayBaseURL     string                  `json:"host_gateway_base_url,omitempty"`
	ResumeGraceSec         int                     `json:"resume_grace_sec,omitempty"`
	DefaultWallTimeoutSec  int                     `json:"default_wall_timeout_sec,omitempty"`
	SidecarReadyTimeoutSec int                     `json:"sidecar_ready_timeout_sec,omitempty"`
	Extra                  map[string]any          `json:"extra,omitempty"`

	// OnEvent is an optional in-process trace observer used when the executor has no global OnEvent configured.
	OnEvent func(domain.TraceEvent) `json:"-"`
}

// AssetKey returns the canonical map key ("<kind>/<id>") for AttemptSpec.Assets.
func AssetKey(kind, id string) string {
	return strings.TrimSpace(kind) + "/" + strings.TrimSpace(id)
}

// LookupAsset returns a copy of a pre-resolved Asset from spec.Assets, matching either
// "<kind>/<id>" or bare "<id>". Returns nil if not present.
func (s *AttemptSpec) LookupAsset(kind, id string) *domain.Asset {
	if s == nil || len(s.Assets) == 0 || strings.TrimSpace(id) == "" {
		return nil
	}
	if a, ok := s.Assets[AssetKey(kind, id)]; ok {
		cp := a
		return &cp
	}
	if a, ok := s.Assets[strings.TrimSpace(id)]; ok && (a.Kind == "" || a.Kind == kind) {
		cp := a
		return &cp
	}
	return nil
}

// ResolvePaths fills default AttemptDir-relative paths when left empty.
func (s *AttemptSpec) ResolvePaths() {
	if s == nil || strings.TrimSpace(s.AttemptDir) == "" {
		return
	}
	if abs, err := filepath.Abs(s.AttemptDir); err == nil {
		s.AttemptDir = abs
	}
	if s.SliceNo <= 0 {
		s.SliceNo = 1
	}
	if s.WorkspaceDir == "" {
		s.WorkspaceDir = filepath.Join(s.AttemptDir, "workspace")
	}
	if s.DeliverablesDir == "" {
		s.DeliverablesDir = filepath.Join(s.AttemptDir, "deliverables")
	}
	if s.EventsPath == "" {
		s.EventsPath = filepath.Join(s.AttemptDir, "events.jsonl")
	}
}

// AttemptHandle identifies one execution slice of an Attempt for Status/Control/Reap.
type AttemptHandle struct {
	AttemptID  string `json:"attempt_id"`
	TrialID    string `json:"trial_id"`
	JobID      string `json:"job_id"`
	SliceNo    int    `json:"slice_no"`
	AttemptDir string `json:"attempt_dir"`
}

// AttemptStatus is the slice-fenced actual state reported by AttemptExecutor.Status.
type AttemptStatus struct {
	AttemptID         string                   `json:"attempt_id"`
	SliceNo           int                      `json:"slice_no"`
	PID               int                      `json:"pid,omitempty"`
	State             domain.AttemptState      `json:"state"`
	DesiredMode       DesiredMode              `json:"desired_mode,omitempty"`
	SwapMode          string                   `json:"swap_mode,omitempty"`
	PausedReason      string                   `json:"paused_reason,omitempty"`
	FrozenMemoryMB    int                      `json:"frozen_memory_mb,omitempty"`
	CheckpointImage   string                   `json:"checkpoint_image,omitempty"`
	TerminationReason string                   `json:"termination_reason,omitempty"`
	Error             string                   `json:"error,omitempty"`
	LastEventSeq      int64                    `json:"last_event_seq"`
	SliceStartedAt    *time.Time               `json:"slice_started_at,omitempty"`
	SliceEndedAt      *time.Time               `json:"slice_ended_at,omitempty"`
	Slices            []domain.AttemptSlice    `json:"slices,omitempty"`
	StartedAt         *time.Time               `json:"started_at,omitempty"`
	FinishedAt        *time.Time               `json:"finished_at,omitempty"`
	Turns             int                      `json:"turns"`
	InputTokens       int                      `json:"input_tokens"`
	OutputTokens      int                      `json:"output_tokens"`
	CachedTokens      int                      `json:"cached_tokens"`
	CostNative        float64                  `json:"cost_native"`
	Currency          string                   `json:"currency,omitempty"`
	CostUSD           float64                  `json:"cost_usd,omitempty"`
	AvgTTFTMS         float64                  `json:"avg_ttft_ms,omitempty"`
	TPS               float64                  `json:"tps,omitempty"`
	ToolCalls         int                      `json:"tool_calls"`
	NetRequests       int                      `json:"net_requests"`
	Reward            *domain.Reward           `json:"reward,omitempty"`
	LiveMilestones    []domain.MilestoneResult `json:"live_milestones,omitempty"`
	Deliverables      []domain.Deliverable     `json:"deliverables,omitempty"`
	Observations      []domain.Observation     `json:"observations,omitempty"`
	UpdatedAt         time.Time                `json:"updated_at"`
}

// ApplyTelemetry copies aligned three-stream telemetry totals onto AttemptStatus.
func (s *AttemptStatus) ApplyTelemetry(sum telemetry.Summary) {
	if s == nil {
		return
	}
	s.Turns = sum.Turns
	s.InputTokens = sum.InputTokens
	s.OutputTokens = sum.OutputTokens
	s.CachedTokens = sum.CachedTokens
	s.CostNative = sum.CostNative
	s.Currency = sum.Currency
	s.CostUSD = sum.CostUSD
	s.AvgTTFTMS = sum.AvgTTFTMS
	s.TPS = sum.TPS
	s.ToolCalls = sum.ToolCalls
	s.NetRequests = sum.NetRequests
}

// Clone returns a deep copy of AttemptStatus safe for concurrent inspection.
func (s AttemptStatus) Clone() AttemptStatus {
	cp := s
	if s.SliceStartedAt != nil {
		t := *s.SliceStartedAt
		cp.SliceStartedAt = &t
	}
	if s.SliceEndedAt != nil {
		t := *s.SliceEndedAt
		cp.SliceEndedAt = &t
	}
	if s.StartedAt != nil {
		t := *s.StartedAt
		cp.StartedAt = &t
	}
	if s.FinishedAt != nil {
		t := *s.FinishedAt
		cp.FinishedAt = &t
	}
	if len(s.Slices) > 0 {
		cp.Slices = make([]domain.AttemptSlice, len(s.Slices))
		for i, sl := range s.Slices {
			if sl.EndedAt != nil {
				et := *sl.EndedAt
				sl.EndedAt = &et
			}
			cp.Slices[i] = sl
		}
	}
	if len(s.LiveMilestones) > 0 {
		cp.LiveMilestones = domain.CloneMilestones(s.LiveMilestones)
	}
	if len(s.Deliverables) > 0 {
		cp.Deliverables = append([]domain.Deliverable(nil), s.Deliverables...)
	}
	if len(s.Observations) > 0 {
		cp.Observations = append([]domain.Observation(nil), s.Observations...)
	}
	return cp
}

// AttemptExecutor is the unidirectional execution contract implemented by InProcessExecutor.
type AttemptExecutor interface {
	Start(ctx context.Context, spec AttemptSpec) (AttemptHandle, error)
	Status(ctx context.Context, handle AttemptHandle) (AttemptStatus, error)
	Control(ctx context.Context, handle AttemptHandle, cmd ControlCmd) error
	Reap(ctx context.Context, handle AttemptHandle) error
}
