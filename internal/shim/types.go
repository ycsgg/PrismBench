package shim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// DesiredMode is the level-triggered control intent pushed down from prismd to prism-shim.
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
	ExecModeDocker   = "docker"
	ExecModeDryRun   = "dry_run"
	ExecModeTestShim = "test_shim"
)

// Sentinel errors returned by AttemptExecutor and internal/runtime.
var (
	// ErrShimDead indicates the detached prism-shim process is dead or unreachable
	// without having written a terminal or cold-paused state.<slice_no>.json for the current slice.
	ErrShimDead = errors.New("shim process dead or unreachable")

	// ErrShimStarting indicates the detached prism-shim process is still booting within
	// its startup grace window (alive or PID==0 pre-SetPID) and has not yet bound its UDS socket.
	ErrShimStarting = errors.New("shim process starting")

	// ErrShimUnreachable indicates the prism-shim OS process is confirmed alive and its UDS
	// socket exists on disk, but the probe/control RPC timed out (e.g. host CPU/swap contention).
	// Callers MUST treat this as transient and MUST NOT kill or fail the attempt.
	ErrShimUnreachable = errors.New("shim uds temporarily unreachable")

	// ErrShimBinaryNotFound indicates the prism-shim executable could not be located.
	ErrShimBinaryNotFound = errors.New("prism-shim binary not found")

	// ErrPreemptedColdSwap indicates an attempt slice exited cleanly for cold-swap preemption.
	ErrPreemptedColdSwap = errors.New("attempt preempted for cold-swap")

	// ErrPreemptedPreLaunch indicates pause arrived before the harness container launched.
	ErrPreemptedPreLaunch = errors.New("attempt preempted before harness launch")

	// ErrHotFreezeOOM indicates hot-freezing a non-resumable harness would exceed MaxFreezeBudgetMB.
	ErrHotFreezeOOM = errors.New("hot_freeze_memory_limit_exceeded")
)

// ControlCmd is the unidirectional payload sent via POST /control to a running prism-shim.
type ControlCmd struct {
	Mode              DesiredMode `json:"mode"`
	PauseReason       string      `json:"pause_reason,omitempty"`
	MaxFreezeBudgetMB int         `json:"max_freeze_budget_mb,omitempty"` // 0 = unlimited, >0 = remaining MiB budget, <0 = disallow hot-freeze
}

// AttemptSpec is the complete, self-contained specification serialized to <attemptDir>/spec.json
// before spawning prism-shim. prism-shim NEVER opens SQLite; all metadata and assets are pre-resolved here.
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
	StatePath              string                  `json:"state_path,omitempty"`
	SockPath               string                  `json:"sock_path,omitempty"`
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

// SliceStatePath returns the per-slice immutable state file path: <attemptDir>/state.<sliceNo>.json.
func SliceStatePath(attemptDir string, sliceNo int) string {
	if sliceNo <= 0 {
		sliceNo = 1
	}
	return filepath.Join(attemptDir, fmt.Sprintf("state.%d.json", sliceNo))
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
	if s.StatePath == "" {
		s.StatePath = SliceStatePath(s.AttemptDir, s.SliceNo)
	}
}

// AttemptHandle identifies one spawned execution slice of an Attempt for Status/Control/Reap.
type AttemptHandle struct {
	AttemptID     string    `json:"attempt_id"`
	TrialID       string    `json:"trial_id"`
	JobID         string    `json:"job_id"`
	SliceNo       int       `json:"slice_no"`
	PID           int       `json:"pid"`
	SockPath      string    `json:"sock_path"`
	AttemptDir    string    `json:"attempt_dir"`
	StartingSince time.Time `json:"starting_since"`
}

// AttemptStatus is the slice-fenced actual state reported by GET /status and <attemptDir>/state.<slice_no>.json.
type AttemptStatus struct {
	AttemptID         string                `json:"attempt_id"`
	SliceNo           int                   `json:"slice_no"`
	PID               int                   `json:"pid"`
	State             domain.AttemptState   `json:"state"`
	DesiredMode       DesiredMode           `json:"desired_mode,omitempty"`
	SwapMode          string                `json:"swap_mode,omitempty"`
	PausedReason      string                `json:"paused_reason,omitempty"`
	FrozenMemoryMB    int                   `json:"frozen_memory_mb,omitempty"`
	CheckpointImage   string                `json:"checkpoint_image,omitempty"`
	TerminationReason string                `json:"termination_reason,omitempty"`
	Error             string                `json:"error,omitempty"`
	LastEventSeq      int64                 `json:"last_event_seq"`
	SliceStartedAt    *time.Time            `json:"slice_started_at,omitempty"`
	SliceEndedAt      *time.Time            `json:"slice_ended_at,omitempty"`
	Slices            []domain.AttemptSlice `json:"slices,omitempty"`
	StartedAt         *time.Time            `json:"started_at,omitempty"`
	FinishedAt        *time.Time            `json:"finished_at,omitempty"`
	Turns             int                   `json:"turns"`
	InputTokens       int                   `json:"input_tokens"`
	OutputTokens      int                   `json:"output_tokens"`
	CachedTokens      int                   `json:"cached_tokens"`
	CostNative        float64               `json:"cost_native"`
	Currency          string                `json:"currency,omitempty"`
	CostUSD           float64               `json:"cost_usd,omitempty"`
	AvgTTFTMS         float64               `json:"avg_ttft_ms,omitempty"`
	TPS               float64               `json:"tps,omitempty"`
	ToolCalls         int                   `json:"tool_calls"`
	NetRequests       int                   `json:"net_requests"`
	Reward            *domain.Reward        `json:"reward,omitempty"`
	Deliverables      []domain.Deliverable  `json:"deliverables,omitempty"`
	Observations      []domain.Observation  `json:"observations,omitempty"`
	UpdatedAt         time.Time             `json:"updated_at"`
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
	if len(s.Deliverables) > 0 {
		cp.Deliverables = append([]domain.Deliverable(nil), s.Deliverables...)
	}
	if len(s.Observations) > 0 {
		cp.Observations = append([]domain.Observation(nil), s.Observations...)
	}
	return cp
}

// AttemptExecutor is the unidirectional execution contract implemented by both
// ShimExecutor (detached prism-shim process) and InProcessExecutor (dry_run / tests).
type AttemptExecutor interface {
	Start(ctx context.Context, spec AttemptSpec) (AttemptHandle, error)
	Status(ctx context.Context, handle AttemptHandle) (AttemptStatus, error)
	Control(ctx context.Context, handle AttemptHandle, cmd ControlCmd) error
	Reap(ctx context.Context, handle AttemptHandle) error
}

// SocketPath returns a deterministic, macOS 104-byte UDS-safe socket path (< 50 bytes)
// isolated per dataDir: /tmp/ps-<sha256(absDataDir)[:8]>/<attemptID>.sock.
func SocketPath(dataDir, attemptID string) string {
	normDir := strings.TrimSpace(dataDir)
	if normDir != "" {
		if abs, err := filepath.Abs(normDir); err == nil {
			normDir = abs
		} else {
			normDir = filepath.Clean(normDir)
		}
	}
	dirHash := sha256.Sum256([]byte(normDir))
	dirTag := hex.EncodeToString(dirHash[:4]) // 8 hex chars

	safeID := sanitizeSocketID(attemptID)
	return filepath.Join("/tmp", "ps-"+dirTag, safeID+".sock")
}

func sanitizeSocketID(attemptID string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(attemptID) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" {
		return "attempt"
	}
	// Keep filename <= 21 chars + ".sock" (5) so full path is always <= 43 bytes (< 50 bytes).
	if len(s) > 21 {
		h := sha256.Sum256([]byte(attemptID))
		s = s[:12] + "-" + hex.EncodeToString(h[:4])
	}
	return s
}

// WriteSpecFile atomically writes an AttemptSpec to path (temp file + rename).
func WriteSpecFile(path string, spec AttemptSpec) error {
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal attempt spec: %w", err)
	}
	return writeFileAtomic(path, append(data, '\n'), 0o600)
}

// ReadSpecFile reads and decodes an AttemptSpec from path.
func ReadSpecFile(path string) (AttemptSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return AttemptSpec{}, err
	}
	var spec AttemptSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return AttemptSpec{}, fmt.Errorf("decode attempt spec %q: %w", path, err)
	}
	spec.ResolvePaths()
	return spec, nil
}

// WriteStateFile atomically persists AttemptStatus to <attemptDir>/state.<slice_no>.json.
func WriteStateFile(path string, status AttemptStatus) error {
	if status.UpdatedAt.IsZero() {
		status.UpdatedAt = time.Now().UTC()
	}
	data, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal attempt status: %w", err)
	}
	return writeFileAtomic(path, append(data, '\n'), 0o644)
}

// ReadStateFile reads and decodes AttemptStatus from <attemptDir>/state.<slice_no>.json.
func ReadStateFile(path string) (AttemptStatus, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return AttemptStatus{}, err
	}
	var st AttemptStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return AttemptStatus{}, fmt.Errorf("decode attempt state %q: %w", path, err)
	}
	return st, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
