package domain

import (
	"strings"
	"time"
)

// InferClientProtocol infers the canonical wire protocol ("anthropic_messages",
// "openai_responses", or "openai_chat") from a model ID, provider name, or harness hint.
func InferClientProtocol(hint string) string {
	lower := strings.ToLower(strings.TrimSpace(hint))
	switch {
	case lower == "anthropic" || strings.Contains(lower, "anthropic") || strings.Contains(lower, "claude"):
		return "anthropic_messages"
	case strings.Contains(lower, "codex") || lower == "responses" || lower == "openai_responses":
		return "openai_responses"
	default:
		return "openai_chat"
	}
}

// Well-known initial asset kinds representing the 7 orthogonal PrismBench docks.
// Asset.Kind is intentionally an open string so future dimensions can be introduced
// without schema migrations or breaking existing manifests.
const (
	AssetKindModel         = "model"
	AssetKindHarness       = "harness"
	AssetKindHarnessPreset = "harness_preset"
	AssetKindPrompt        = "prompt"
	AssetKindContext       = "context"
	AssetKindToolset       = "toolset"
	AssetKindMCP           = "mcp"
	AssetKindNetProfile    = "net_profile"
	AssetKindBenchmark     = "benchmark"
)

// CanonicalAxisOrder defines the preferred ordering for the 7 core docks when
// expanding experiment matrices. Any additional custom axes are appended in
// alphabetical order.
var CanonicalAxisOrder = []string{
	AssetKindModel,
	AssetKindHarness,
	AssetKindPrompt,
	AssetKindContext,
	AssetKindToolset,
	AssetKindNetProfile,
	AssetKindBenchmark,
}

// Asset is the flexible envelope for any declarative building block registered
// in PrismBench (model, harness adapter, prompt, context, toolset, net_profile,
// benchmark task, or future custom kinds).
type Asset struct {
	ID          string         `json:"id" yaml:"id"`
	Kind        string         `json:"kind" yaml:"kind"`
	Name        string         `json:"name" yaml:"name"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Tags        []string       `json:"tags,omitempty" yaml:"tags,omitempty"`
	Spec        map[string]any `json:"spec,omitempty" yaml:"spec,omitempty"`
	SourcePath  string         `json:"source_path,omitempty" yaml:"source_path,omitempty"`
	SHA256      string         `json:"sha256,omitempty" yaml:"sha256,omitempty"`
	UpdatedAt   time.Time      `json:"updated_at,omitempty" yaml:"updated_at,omitempty"`
	Extra       map[string]any `json:"extra,omitempty" yaml:",inline"`
}

// ComputeDigest calculates a deterministic content digest for the asset.
func (a *Asset) ComputeDigest() (string, error) {
	payload := struct {
		ID          string         `json:"id"`
		Kind        string         `json:"kind"`
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Tags        []string       `json:"tags,omitempty"`
		Spec        map[string]any `json:"spec,omitempty"`
		Extra       map[string]any `json:"extra,omitempty"`
	}{
		ID:          a.ID,
		Kind:        a.Kind,
		Name:        a.Name,
		Description: a.Description,
		Tags:        a.Tags,
		Spec:        a.Spec,
		Extra:       a.Extra,
	}
	return SHA256Canonical(payload)
}

// ModelSlotsSpec extracts `spec.slots` as a map[string]string if this asset is a
// Named Model Strategy (e.g. primary -> deepseek-flash-cyber, subagent -> deepseek-flash).
func (a *Asset) ModelSlotsSpec() map[string]string {
	if a == nil || a.Spec == nil {
		return nil
	}
	raw, ok := a.Spec["slots"]
	if !ok || raw == nil {
		return nil
	}
	out := map[string]string{}
	switch m := raw.(type) {
	case map[string]string:
		for k, v := range m {
			if k != "" && v != "" {
				out[k] = v
			}
		}
	case map[string]any:
		for k, v := range m {
			if s, ok := v.(string); ok && k != "" && s != "" {
				out[k] = s
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// BudgetPolicy defines per-trial hard execution guardrails enforced by the
// Model Gateway and Trial Scheduler.
type BudgetPolicy struct {
	MaxTurns        int            `json:"max_turns,omitempty" yaml:"max_turns,omitempty"`
	MaxTokens       int            `json:"max_tokens,omitempty" yaml:"max_tokens,omitempty"`
	TokenAccounting string         `json:"token_accounting,omitempty" yaml:"token_accounting,omitempty"` // "total" (default) | "billable"
	MaxCost         float64        `json:"max_cost,omitempty" yaml:"max_cost,omitempty"`
	MaxCostUSD      float64        `json:"max_cost_usd,omitempty" yaml:"max_cost_usd,omitempty"`
	WallTimeoutSec  int            `json:"wall_timeout_sec,omitempty" yaml:"wall_timeout_sec,omitempty"`
	Extra           map[string]any `json:"extra,omitempty" yaml:",inline"`
}

// JobBudgetPolicy defines cumulative job-wide hard limits enforced by the Scheduler.
type JobBudgetPolicy struct {
	TotalMaxTokens int     `json:"total_max_tokens,omitempty" yaml:"total_max_tokens,omitempty"`
	TotalMaxCost   float64 `json:"total_max_cost,omitempty" yaml:"total_max_cost,omitempty"`
	Currency       string  `json:"currency,omitempty" yaml:"currency,omitempty"`
}

// ComposeVariant defines an explicit named bundle of items mounted together
// on a composable dimension (e.g. a named tool/skill stack).
type ComposeVariant struct {
	Name  string         `json:"name" yaml:"name"`
	Items []string       `json:"items" yaml:"items"`
	Extra map[string]any `json:"extra,omitempty" yaml:",inline"`
}

// ComposeAxis configures a composable/stackable dimension (such as toolset/tools,
// context, prompt, or mcp) where multiple items can be mounted simultaneously
// inside a single trial without causing a Cartesian explosion:
//   - Mount: always mounted together in every trial (×1)
//   - Ablate: independently toggled off/on on top of Mount (×2^k)
//   - Variants: explicit named bundles swept across trials (×len(Variants))
type ComposeAxis struct {
	Mount    []string         `json:"mount,omitempty" yaml:"mount,omitempty"`
	Ablate   []string         `json:"ablate,omitempty" yaml:"ablate,omitempty"`
	Variants []ComposeVariant `json:"variants,omitempty" yaml:"variants,omitempty"`
	Extra    map[string]any   `json:"extra,omitempty" yaml:",inline"`
}

// Formula mode constants describing how each dimension contributes to trial count.
const (
	FormulaModeExclusive       = "exclusive"
	FormulaModeComposeMount    = "compose_mount"
	FormulaModeComposeAblate   = "compose_ablate"
	FormulaModeComposeVariants = "compose_variants"
	FormulaModeRepeats         = "repeats"
)

// FormulaFactor represents one multiplicative term in the compiled trial count formula.
type FormulaFactor struct {
	Axis         string `json:"axis"`
	Mode         string `json:"mode"`
	Label        string `json:"label"`
	Factor       int    `json:"factor"`
	MountedCount int    `json:"mounted_count,omitempty"`
	AblateCount  int    `json:"ablate_count,omitempty"`
}

// ResourceLimits bounds per-container compute resources (0 = unlimited).
type ResourceLimits struct {
	MemoryMB  int     `json:"memory_mb,omitempty" yaml:"memory_mb,omitempty"`
	CPUs      float64 `json:"cpus,omitempty" yaml:"cpus,omitempty"`
	PidsLimit int     `json:"pids_limit,omitempty" yaml:"pids_limit,omitempty"`
}

// PreemptionPolicy configures round-robin time-slicing and pause/swap behavior for a Job.
type PreemptionPolicy struct {
	// TimeSliceSec rotates a running trial out after N seconds whenever sibling trials
	// are waiting for a worker slot (0 = disabled).
	TimeSliceSec int `json:"time_slice_sec,omitempty" yaml:"time_slice_sec,omitempty"`
	// MaxPausedMemoryMB caps total RAM (MiB) held by hot-frozen (`docker pause`) trials
	// when a Harness does not declare `resume_cmd`. If freezing a trial would exceed this cap,
	// that trial is aborted and marked `failed` so the user can retry it later (0 = unlimited).
	MaxPausedMemoryMB int `json:"max_paused_memory_mb,omitempty" yaml:"max_paused_memory_mb,omitempty"`
	// ResumeGraceSec is the SIGTERM grace window (seconds) before force-stopping a container
	// during cold-swap preemption (defaults to 10s when <= 0).
	ResumeGraceSec int `json:"resume_grace_sec,omitempty" yaml:"resume_grace_sec,omitempty"`
	// AutoRetryErrors, when true, waits until all other non-error trials in the job finish,
	// then automatically resets and re-runs failed (error) trials up to MaxErrorRetries times.
	AutoRetryErrors bool `json:"auto_retry_errors,omitempty" yaml:"auto_retry_errors,omitempty"`
	// MaxErrorRetries caps how many automatic retry passes each failed trial gets when
	// AutoRetryErrors is enabled (defaults to 1 when <= 0).
	MaxErrorRetries int `json:"max_error_retries,omitempty" yaml:"max_error_retries,omitempty"`
}

// IsZero reports whether preemption / time-slicing / auto-retry is disabled.
func (p PreemptionPolicy) IsZero() bool {
	return p.TimeSliceSec <= 0 && p.MaxPausedMemoryMB <= 0 && p.ResumeGraceSec <= 0 && !p.AutoRetryErrors && p.MaxErrorRetries <= 0
}

// IsZero reports whether all resource limits are unset/unlimited.
func (r ResourceLimits) IsZero() bool {
	return r.MemoryMB <= 0 && r.CPUs <= 0 && r.PidsLimit <= 0
}

// Workspace retention policy constants controlling post-terminal cleanup of trial
// workspace/ and harness-state/ directories.
const (
	WorkspaceRetentionCompact          = "compact"
	WorkspaceRetentionDeliverablesOnly = "deliverables_only"
	WorkspaceRetentionKeepAll          = "keep_all"
)

// ExperimentSpec represents a declarative experiment.yaml ablation matrix.
// Supports both v0.1 (`matrix`) and v0.2 (`sweep` + `compose`) schemas.
// Axes are open maps so new orthogonal dimensions require zero code changes.
type ExperimentSpec struct {
	Version            string                 `json:"version,omitempty" yaml:"version,omitempty"`
	Name               string                 `json:"name" yaml:"name"`
	Description        string                 `json:"description,omitempty" yaml:"description,omitempty"`
	Repeats            int                    `json:"repeats,omitempty" yaml:"repeats,omitempty"`
	Concurrency        *int                   `json:"concurrency,omitempty" yaml:"concurrency,omitempty"`
	Budget             BudgetPolicy           `json:"budget,omitempty" yaml:"budget,omitempty"`
	TrialBudget        *BudgetPolicy          `json:"trial_budget,omitempty" yaml:"trial_budget,omitempty"`
	JobBudget          JobBudgetPolicy        `json:"job_budget,omitempty" yaml:"job_budget,omitempty"`
	Resources          ResourceLimits         `json:"resources,omitempty" yaml:"resources,omitempty"`
	Preemption         PreemptionPolicy       `json:"preemption,omitempty" yaml:"preemption,omitempty"`
	WorkspaceRetention string                 `json:"workspace_retention,omitempty" yaml:"workspace_retention,omitempty"`
	Matrix             map[string][]string           `json:"matrix,omitempty" yaml:"matrix,omitempty"`
	Sweep              map[string][]string           `json:"sweep,omitempty" yaml:"sweep,omitempty"`
	Compose            map[string]ComposeAxis        `json:"compose,omitempty" yaml:"compose,omitempty"`
	ModelSlots         map[string][]string           `json:"model_slots,omitempty" yaml:"model_slots,omitempty"`
	HarnessParams      map[string]map[string][]any   `json:"harness_params,omitempty" yaml:"harness_params,omitempty"`
	Exclude            []map[string]string           `json:"exclude,omitempty" yaml:"exclude,omitempty"`
	Extra              map[string]any                `json:"extra,omitempty" yaml:",inline"`
}

// HasAxes reports whether the experiment defines at least one matrix, sweep, compose, or model_slots axis.
func (s *ExperimentSpec) HasAxes() bool {
	if s == nil {
		return false
	}
	return len(s.Matrix) > 0 || len(s.Sweep) > 0 || len(s.Compose) > 0 || len(s.ModelSlots) > 0
}

// AssetDigest captures the pinned identity and content hash of an asset used in a lockfile.
type AssetDigest struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"name,omitempty"`
	SHA256     string `json:"sha256"`
	SourcePath string `json:"source_path,omitempty"`
	Resolved   bool   `json:"resolved"`
}

// TrialLock is a single immutable, expanded cell in manifest.lock.json.
type TrialLock struct {
	TrialID         string              `json:"trial_id"`
	GroupKey        string              `json:"group_key"`
	RepeatIndex     int                 `json:"repeat_index"`
	Axes            map[string]string   `json:"axes"`
	Mounted         map[string][]string `json:"mounted,omitempty"`
	ModelSlots      map[string]string   `json:"model_slots,omitempty"`
	HarnessParams   map[string]any      `json:"harness_params,omitempty" yaml:"harness_params,omitempty"`
	ResolvedDigests map[string]string   `json:"resolved_digests"`
	Budget          BudgetPolicy        `json:"budget"`
	Resources       ResourceLimits      `json:"resources,omitempty"`
	Extra           map[string]any      `json:"extra,omitempty"`
}

// ManifestLock is the compiled, immutable lockfile (manifest.lock.json) produced
// by compiling an ExperimentSpec against the asset registry.
type ManifestLock struct {
	SchemaVersion       string                            `json:"schema_version"`
	LockDigest          string                            `json:"lock_digest"`
	CompiledAt          time.Time                         `json:"compiled_at"`
	ExperimentName      string                            `json:"experiment_name"`
	Description         string                            `json:"description,omitempty"`
	Repeats             int                               `json:"repeats"`
	Concurrency         int                               `json:"concurrency"`
	Budget              BudgetPolicy                      `json:"budget"`
	JobBudget           JobBudgetPolicy                   `json:"job_budget,omitempty"`
	Resources           ResourceLimits                    `json:"resources,omitempty"`
	Preemption          PreemptionPolicy                  `json:"preemption,omitempty"`
	WorkspaceRetention  string                            `json:"workspace_retention,omitempty"`
	AxesOrder           []string                          `json:"axes_order"`
	Matrix              map[string][]string               `json:"matrix,omitempty"`
	Sweep               map[string][]string               `json:"sweep,omitempty"`
	Compose             map[string]ComposeAxis            `json:"compose,omitempty"`
	ModelSlots          map[string][]string               `json:"model_slots,omitempty"`
	HarnessParams       map[string]map[string][]any       `json:"harness_params,omitempty" yaml:"harness_params,omitempty"`
	Exclude             []map[string]string               `json:"exclude,omitempty"`
	Formula             []FormulaFactor                   `json:"formula,omitempty"`
	ResolvedAssets      map[string]map[string]AssetDigest `json:"resolved_assets"`
	Trials              []TrialLock                       `json:"trials"`
	EstimatedMaxCostUSD float64                           `json:"estimated_max_cost_usd"`
	Warnings            []string                          `json:"warnings,omitempty"`
	Extra               map[string]any                    `json:"extra,omitempty"`
}

// Lifecycle status constants for Jobs and Trials.
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusPaused    = "paused"
	StatusGrading   = "grading"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Job represents an executable instance of a compiled ManifestLock.
type Job struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Description       string         `json:"description,omitempty"`
	Status            string         `json:"status"`
	Mode              string         `json:"mode"`
	ManifestDigest    string         `json:"manifest_digest"`
	ExperimentYAML    string         `json:"experiment_yaml,omitempty"`
	Manifest          *ManifestLock  `json:"manifest,omitempty"`
	TotalTrials       int            `json:"total_trials"`
	CompletedTrials   int            `json:"completed_trials"`
	PassedTrials      int            `json:"passed_trials"`
	FailedTrials      int            `json:"failed_trials"`
	TotalCostNative   float64        `json:"total_cost_native"`
	Currency          string         `json:"currency,omitempty"`
	TotalCostUSD      float64        `json:"total_cost_usd,omitempty"`
	TotalInputTokens  int            `json:"total_input_tokens"`
	TotalOutputTokens int            `json:"total_output_tokens"`
	CreatedAt         time.Time      `json:"created_at"`
	StartedAt         *time.Time     `json:"started_at,omitempty"`
	FinishedAt        *time.Time     `json:"finished_at,omitempty"`
	Error             string         `json:"error,omitempty"`
	Extra             map[string]any `json:"extra,omitempty"`
}

// Reward is the grading result written by an Isolated Grader to reward.json.
type Reward struct {
	Passed         bool               `json:"passed"`
	Score          float64            `json:"score"`
	Status         string             `json:"status,omitempty"`
	Breakdown      map[string]float64 `json:"breakdown,omitempty"`
	VerifierOutput string             `json:"verifier_output,omitempty"`
	GradedAt       time.Time          `json:"graded_at,omitempty"`
	Extra          map[string]any     `json:"extra,omitempty"`
}

// TrialRuntimeState holds typed execution-control metadata for a Trial
// (preemption, cold-swap/hot-freeze, time-slicing, Mode B checkpoints, auto-retry).
type TrialRuntimeState struct {
	PauseCount           int    `json:"pause_count,omitempty"`
	ColdSwapCount        int    `json:"cold_swap_count,omitempty"`
	SwapMode             string `json:"swap_mode,omitempty"`              // "cold_swap" | "hot_freeze"
	PausedReason         string `json:"paused_reason,omitempty"`          // "time_slice" | "user_pause_job" | "user_pause_trial"
	FrozenMemoryMB       int    `json:"frozen_memory_mb,omitempty"`
	SliceStartedAt       string `json:"slice_started_at,omitempty"`       // RFC3339Nano
	ModeBCheckpointImage string `json:"mode_b_checkpoint_image,omitempty"`
	AutoRetryCount       int    `json:"auto_retry_count,omitempty"`
	TerminationReason    string `json:"termination_reason,omitempty"`
}

// Structured trial termination reasons distinguishing valid evaluable conclusions
// from infrastructure/runtime failures (zero vendor/harness special cases).
const (
	TerminationNormal        = "normal"
	TerminationWallTimeout   = "wall_timeout"
	TerminationBudgetTripped = "budget_tripped"
	TerminationHarnessCrash  = "harness_crash"
	TerminationGraderError   = "grader_error"
	TerminationSetupError    = "setup_error"
	TerminationHotFreezeOOM  = "hot_freeze_oom"
	TerminationCancelled     = "cancelled"
	TerminationJobBudget     = "job_budget"
)

// IsZero reports whether all runtime state fields are unset/zero.
func (s *TrialRuntimeState) IsZero() bool {
	if s == nil {
		return true
	}
	return s.PauseCount == 0 &&
		s.ColdSwapCount == 0 &&
		s.SwapMode == "" &&
		s.PausedReason == "" &&
		s.FrozenMemoryMB == 0 &&
		s.SliceStartedAt == "" &&
		s.ModeBCheckpointImage == "" &&
		s.AutoRetryCount == 0 &&
		s.TerminationReason == ""
}

// Trial is the runtime state and aggregated telemetry of a single matrix cell execution.
type Trial struct {
	ID                  string              `json:"id"`
	JobID               string              `json:"job_id"`
	LockTrialID         string              `json:"lock_trial_id,omitempty"`
	GroupKey            string              `json:"group_key"`
	RepeatIndex         int                 `json:"repeat_index"`
	Status              string              `json:"status"`
	Axes                map[string]string   `json:"axes"`
	Mounted             map[string][]string `json:"mounted,omitempty"`
	ModelSlots          map[string]string   `json:"model_slots,omitempty"`
	ResolvedDigests     map[string]string   `json:"resolved_digests,omitempty"`
	Budget              BudgetPolicy        `json:"budget,omitempty"`
	Resources           ResourceLimits      `json:"resources,omitempty"`
	Reward              *Reward             `json:"reward,omitempty"`
	Turns               int                 `json:"turns"`
	InputTokens         int                 `json:"input_tokens"`
	OutputTokens        int                 `json:"output_tokens"`
	CachedTokens        int                 `json:"cached_tokens"`
	CostNative          float64             `json:"cost_native"`
	Currency            string              `json:"currency,omitempty"`
	CostUSD             float64             `json:"cost_usd,omitempty"`
	DurationMS          int64               `json:"duration_ms"`
	AvgTTFTMS           float64             `json:"avg_ttft_ms,omitempty"`
	TPS                 float64             `json:"tps,omitempty"`
	ToolCalls       int                `json:"tool_calls"`
	NetRequests     int                `json:"net_requests"`
	ArtifactDir     string             `json:"artifact_dir,omitempty"`
	StartedAt           *time.Time          `json:"started_at,omitempty"`
	FinishedAt          *time.Time          `json:"finished_at,omitempty"`
	Error               string              `json:"error,omitempty"`
	Runtime             *TrialRuntimeState  `json:"runtime,omitempty"`
	Extra               map[string]any      `json:"extra,omitempty"`
}

// EnsureRuntime lazily allocates and returns t.Runtime.
func (t *Trial) EnsureRuntime() *TrialRuntimeState {
	if t == nil {
		return nil
	}
	if t.Runtime == nil {
		t.Runtime = &TrialRuntimeState{}
	}
	return t.Runtime
}

// Telemetry stream identifiers.
const (
	StreamLLM  = "llm"
	StreamTool = "tool"
	StreamNet  = "net"
)

// ToolCallSummary is a compact preview (plus lossless full arguments) of a model-emitted tool call in llm_trace.jsonl.
type ToolCallSummary struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Arguments        string `json:"arguments,omitempty"`
	ArgumentsPreview string `json:"arguments_preview,omitempty"`
}

// TraceEvent is the unified, extensible telemetry event shared across llm_trace.jsonl,
// tool_trace.jsonl, net_trace.jsonl, and any future trace streams.
type TraceEvent struct {
	// Common envelope across all streams
	Seq        int       `json:"seq"`
	TS         time.Time `json:"ts"`
	TrialID    string    `json:"trial_id"`
	Stream     string    `json:"stream"`
	DurationMS int64     `json:"duration_ms"`

	// LLM stream fields (llm_trace.jsonl)
	Turn             int               `json:"turn,omitempty"`
	RequestID        string            `json:"request_id,omitempty"`
	ClientProtocol   string            `json:"client_protocol,omitempty"`
	UpstreamProtocol string            `json:"upstream_protocol,omitempty"`
	Model            string            `json:"model,omitempty"`
	UpstreamModel    string            `json:"upstream_model,omitempty"`
	IsAuxiliary      bool              `json:"is_auxiliary,omitempty"`
	PromptMutations  []string          `json:"prompt_mutations,omitempty"`
	StrippedTools    []string          `json:"stripped_tools,omitempty"`
	QueuedMS         int64             `json:"queued_ms,omitempty"`
	TTFTMS             int64             `json:"ttft_ms,omitempty"`
	TPS                float64           `json:"tps,omitempty"`
	InputTokens        int               `json:"input_tokens,omitempty"`
	OutputTokens       int               `json:"output_tokens,omitempty"`
	CachedTokens       int               `json:"cached_tokens,omitempty"`
	CacheWriteTokens   int               `json:"cache_write_tokens,omitempty"`
	CacheWrite1hTokens int               `json:"cache_write_1h_tokens,omitempty"`
	ReasoningTokens    int               `json:"reasoning_tokens,omitempty"`
	CostNative         float64           `json:"cost_native,omitempty"`
	Currency         string            `json:"currency,omitempty"`
	CostUSD          float64           `json:"cost_usd,omitempty"`
	StopReason       string            `json:"stop_reason,omitempty"`
	StatusCode       int               `json:"status_code,omitempty"`
	BudgetTripped    string            `json:"budget_tripped,omitempty"`
	RequestPreview   map[string]any    `json:"request_preview,omitempty"`
	ResponsePreview  map[string]any    `json:"response_preview,omitempty"`
	Request          map[string]any    `json:"request,omitempty"`
	Response         map[string]any    `json:"response,omitempty"`
	ToolCalls        []ToolCallSummary `json:"tool_calls,omitempty"`
	Error            string            `json:"error,omitempty"`

	// Tool stream fields (tool_trace.jsonl)
	Pod           string   `json:"pod,omitempty"`
	Cmd           string   `json:"cmd,omitempty"`
	Args          []string `json:"args,omitempty"`
	ColdStartMS   int64    `json:"cold_start_ms,omitempty"`
	ExitCode      *int     `json:"exit_code,omitempty"`
	TimedOut      bool     `json:"timed_out,omitempty"`
	SelfHealed    bool     `json:"self_healed,omitempty"`
	StdoutPreview string   `json:"stdout_preview,omitempty"`
	StderrPreview string   `json:"stderr_preview,omitempty"`

	// Net stream fields (net_trace.jsonl)
	Mode          string `json:"mode,omitempty"`
	Method        string `json:"method,omitempty"`
	URL           string `json:"url,omitempty"`
	Domain        string `json:"domain,omitempty"`
	Query         string `json:"query,omitempty"`
	Action        string `json:"action,omitempty"`
	CacheHit      bool   `json:"cache_hit,omitempty"`
	Bytes         int64  `json:"bytes,omitempty"`
	ReviewerError string `json:"reviewer_error,omitempty"`

	// Open extension bag for future telemetry fields
	Extra map[string]any `json:"extra,omitempty"`
}

// AblationGroup holds aggregated metrics for a single unique axis combination (group_key).
type AblationGroup struct {
	GroupKey                  string            `json:"group_key"`
	Axes                      map[string]string `json:"axes"`
	TotalTrials               int               `json:"total_trials"`
	CompletedTrials           int               `json:"completed_trials"`
	PassedTrials              int               `json:"passed_trials"`
	PassRate                  float64           `json:"pass_rate"`
	Repeats                   int               `json:"repeats,omitempty"`
	UniqueTasks               int               `json:"unique_tasks,omitempty"`
	PassAtK                   *float64          `json:"pass_at_k,omitempty"`
	PassRateStdDev            *float64          `json:"pass_rate_std_dev,omitempty"`
	AvgScore                  float64           `json:"avg_score"`
	AvgCostNative             float64           `json:"avg_cost_native"`
	CostStdDevNative          float64           `json:"cost_std_dev_native,omitempty"`
	TotalCostNative           float64           `json:"total_cost_native"`
	Currency                  string            `json:"currency,omitempty"`
	AvgCostUSD                float64           `json:"avg_cost_usd,omitempty"`
	TotalCostUSD              float64           `json:"total_cost_usd,omitempty"`
	AvgInputTokens            float64           `json:"avg_input_tokens"`
	AvgOutputTokens           float64           `json:"avg_output_tokens"`
	AvgTurns                  float64           `json:"avg_turns"`
	AvgDurationMS             float64           `json:"avg_duration_ms"`
	DurationStdDevMS          float64           `json:"duration_std_dev_ms,omitempty"`
	AvgTTFTMS                 float64           `json:"avg_ttft_ms,omitempty"`
	AvgTPS                    float64           `json:"avg_tps,omitempty"`
	AvgToolCalls     float64           `json:"avg_tool_calls"`
	AvgNetRequests   float64           `json:"avg_net_requests"`
	Elo              *float64          `json:"elo,omitempty"`
	WinRate                   *float64          `json:"win_rate,omitempty"`
	ArenaMatches              int               `json:"arena_matches,omitempty"`
	Extra                     map[string]any    `json:"extra,omitempty"`
}

// AblationReport is returned by GET /api/v1/jobs/:id/ablation.
type AblationReport struct {
	JobID     string          `json:"job_id"`
	JobName   string          `json:"job_name"`
	Status    string          `json:"status"`
	AxesOrder []string        `json:"axes_order"`
	Groups    []AblationGroup `json:"groups"`
	Overall   AblationSummary `json:"overall"`
}

// AblationSummary summarizes overall metrics across all trials in a job.
type AblationSummary struct {
	TotalTrials               int      `json:"total_trials"`
	CompletedTrials           int      `json:"completed_trials"`
	PassedTrials              int      `json:"passed_trials"`
	PassRate                  float64  `json:"pass_rate"`
	Repeats                   int      `json:"repeats,omitempty"`
	PassAtK                   *float64 `json:"pass_at_k,omitempty"`
	PassRateStdDev            *float64 `json:"pass_rate_std_dev,omitempty"`
	TotalCostNative           float64  `json:"total_cost_native"`
	Currency                  string  `json:"currency,omitempty"`
	TotalCostUSD              float64 `json:"total_cost_usd,omitempty"`
	TotalTokens     int     `json:"total_tokens"`
	AvgTurns        float64 `json:"avg_turns"`
}

// ATIFTrajectory represents a Harbor-compatible Agent Trajectory Interchange Format export.
type ATIFTrajectory struct {
	SchemaVersion string            `json:"schema_version"`
	SessionID     string            `json:"session_id"`
	Agent         map[string]any    `json:"agent"`
	Model         string            `json:"model,omitempty"`
	Axes          map[string]string `json:"axes,omitempty"`
	Metadata      map[string]any    `json:"metadata,omitempty"`
	Steps         []ATIFStep        `json:"steps"`
	FinalMetrics  map[string]any    `json:"final_metrics,omitempty"`
}

// ATIFStep is a single chronological step inside an ATIF trajectory.
type ATIFStep struct {
	StepID      int            `json:"step_id"`
	Timestamp   time.Time      `json:"timestamp"`
	Source      string         `json:"source"`
	Stream      string         `json:"stream"`
	Message     string         `json:"message,omitempty"`
	ToolCalls   []any          `json:"tool_calls,omitempty"`
	Observation map[string]any `json:"observation,omitempty"`
	Metrics     map[string]any `json:"metrics,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
}

// --- Layer 7: High-Freedom Grading, Deliverables, Observations & Blind Arena ---

// Deliverable represents an inspectable artifact produced by a Trial (e.g. a web page,
// markdown report, code diff, image, or agent output log).
type Deliverable struct {
	ID         string    `json:"id"`
	TrialID    string    `json:"trial_id"`
	JobID      string    `json:"job_id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"` // web_preview | markdown | text | code | diff | image | file
	Path       string    `json:"path"`
	MIME       string    `json:"mime,omitempty"`
	SizeBytes  int64     `json:"size_bytes"`
	PreviewURL string    `json:"preview_url,omitempty"`
	InlineText string    `json:"inline_text,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// Observation records a single evaluation judgment (from an automated script, LLM judge,
// or human reviewer) attached to a Trial.
type Observation struct {
	ID        string             `json:"id"`
	TrialID   string             `json:"trial_id"`
	JobID     string             `json:"job_id"`
	Source    string             `json:"source"` // script | llm | human
	JudgeID   string             `json:"judge_id,omitempty"`
	Passed    *bool              `json:"passed,omitempty"`
	Score     *float64           `json:"score,omitempty"`
	Metrics   map[string]float64 `json:"metrics,omitempty"`
	Rationale string             `json:"rationale,omitempty"`
	CreatedAt time.Time          `json:"created_at"`
}

// Comparison records a pairwise or multi-candidate ranking judgment across Trials for the same task.
type Comparison struct {
	ID        string    `json:"id"`
	JobID     string    `json:"job_id"`
	TaskID    string    `json:"task_id"`
	Mode      string    `json:"mode"`       // pairwise | ranking
	JudgeKind string    `json:"judge_kind"` // human | llm
	JudgeID   string    `json:"judge_id,omitempty"`
	Blind     bool      `json:"blind"`
	TrialAID  string    `json:"trial_a_id,omitempty"`
	TrialBID  string    `json:"trial_b_id,omitempty"`
	Winner    string    `json:"winner,omitempty"` // a | b | tie | both_bad
	Ranking   []string  `json:"ranking,omitempty"`
	Rubric    string    `json:"rubric,omitempty"`
	Rationale string    `json:"rationale,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ArenaCandidate is a strictly single-blind candidate presented in the Blind Arena.
// Identity fields (axes, group_key, model_slots) are intentionally omitted.
type ArenaCandidate struct {
	Slot         string        `json:"slot"`
	TrialID      string        `json:"trial_id"`
	Status       string        `json:"status"`
	Deliverables []Deliverable `json:"deliverables"`
}

// ArenaNextResponse is returned by GET /api/v1/jobs/:id/arena/next.
type ArenaNextResponse struct {
	JobID            string           `json:"job_id"`
	TaskID           string           `json:"task_id"`
	TaskName         string           `json:"task_name,omitempty"`
	Instruction      string           `json:"instruction,omitempty"`
	Mode             string           `json:"mode"`
	RemainingPairs   int              `json:"remaining_pairs"`
	TotalComparisons int              `json:"total_comparisons"`
	Candidates       []ArenaCandidate `json:"candidates"`
}

// ArenaLeaderboardEntry holds Elo and win/loss/tie statistics for one treatment group.
type ArenaLeaderboardEntry struct {
	Rank     int               `json:"rank"`
	GroupKey string            `json:"group_key"`
	Axes     map[string]string `json:"axes"`
	Elo      float64           `json:"elo"`
	Wins     int               `json:"wins"`
	Losses   int               `json:"losses"`
	Ties     int               `json:"ties"`
	BothBad  int               `json:"both_bad"`
	Matches  int               `json:"matches"`
	WinRate  float64           `json:"win_rate"`
}

// ArenaLeaderboard is returned by GET /api/v1/jobs/:id/arena/leaderboard.
type ArenaLeaderboard struct {
	JobID            string                  `json:"job_id"`
	TotalComparisons int                     `json:"total_comparisons"`
	Entries          []ArenaLeaderboardEntry `json:"entries"`
}

// BenchmarkGroup is a PrismBench-managed logical grouping of benchmark task IDs stored in SQLite.
// Groups are never declared in task.toml and never hardcoded by ID prefix.
type BenchmarkGroup struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	TaskIDs     []string  `json:"task_ids"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}
