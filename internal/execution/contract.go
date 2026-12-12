package execution

import (
	"context"

	"github.com/prismbench/prismbench/internal/domain"
)

// TrialRunResult summarizes the outcome of executing and grading a single Trial.
type TrialRunResult struct {
	Reward               *domain.Reward
	Turns                int
	InputTokens          int
	OutputTokens         int
	CachedTokens         int
	CostNative           float64
	Currency             string
	CostUSD              float64
	DurationMS           int64
	AvgTTFTMS            float64
	TPS                  float64
	ToolCalls            int
	NetRequests          int
	Deliverables         []domain.Deliverable
	ModeBCheckpointImage string
	TerminationReason    string
	ActiveSlices         []domain.TimeInterval
	DetachedForReload    bool
}

// TrialRunner is the pluggable execution seam between the Control Plane (internal/api)
// and Execution Plane (internal/runtime or DryRunRunner).
type TrialRunner interface {
	RunTrial(ctx context.Context, job *domain.Job, trial *domain.Trial, ctrl *TrialControl, emit func(domain.TraceEvent)) (*TrialRunResult, error)
}
