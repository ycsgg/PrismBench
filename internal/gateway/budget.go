package gateway

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// DefaultModelPricing provides reasonable fallback USD/1M token rates for common benchmark models.
// Users can override or add any model in config.Pricing.
var DefaultModelPricing = map[string]ModelPricing{
	"claude-sonnet-4":  {InputPerMillion: 3.0, OutputPerMillion: 15.0, CachedInputPerMillion: 0.30, CacheWritePerMillion: 3.75},
	"claude-opus-4":    {InputPerMillion: 15.0, OutputPerMillion: 75.0, CachedInputPerMillion: 1.50, CacheWritePerMillion: 18.75},
	"claude-haiku-4":   {InputPerMillion: 0.80, OutputPerMillion: 4.0, CachedInputPerMillion: 0.08, CacheWritePerMillion: 1.0},
	"claude-3-5-sonnet": {InputPerMillion: 3.0, OutputPerMillion: 15.0, CachedInputPerMillion: 0.30, CacheWritePerMillion: 3.75},
	"claude-3-5-haiku":  {InputPerMillion: 0.80, OutputPerMillion: 4.0, CachedInputPerMillion: 0.08, CacheWritePerMillion: 1.0},
	"gpt-5":            {InputPerMillion: 2.0, OutputPerMillion: 10.0, CachedInputPerMillion: 0.50},
	"gpt-4.1":          {InputPerMillion: 2.0, OutputPerMillion: 8.0, CachedInputPerMillion: 0.50},
	"gpt-4o":           {InputPerMillion: 2.5, OutputPerMillion: 10.0, CachedInputPerMillion: 1.25},
	"gpt-4o-mini":      {InputPerMillion: 0.15, OutputPerMillion: 0.60, CachedInputPerMillion: 0.075},
	"o3":               {InputPerMillion: 2.0, OutputPerMillion: 8.0, CachedInputPerMillion: 0.50},
	"o4-mini":          {InputPerMillion: 1.1, OutputPerMillion: 4.4, CachedInputPerMillion: 0.275},
	"deepseek-chat":    {InputPerMillion: 0.27, OutputPerMillion: 1.10, CachedInputPerMillion: 0.07},
	"deepseek-reasoner": {InputPerMillion: 0.55, OutputPerMillion: 2.19, CachedInputPerMillion: 0.14},
}

// EstimateCostUSD computes request cost in USD from normalized token usage.
func EstimateCostUSD(model, upstreamModel string, u Usage, custom map[string]ModelPricing) float64 {
	p, ok := lookupPricing(upstreamModel, custom)
	if !ok {
		p, ok = lookupPricing(model, custom)
	}
	if !ok {
		p, ok = custom["default"]
	}
	if !ok {
		return 0
	}
	cachedRate := p.CachedInputPerMillion
	if cachedRate == 0 && p.InputPerMillion > 0 {
		cachedRate = p.InputPerMillion * 0.1
	}
	cacheWriteRate := p.CacheWritePerMillion
	if cacheWriteRate == 0 && p.InputPerMillion > 0 {
		cacheWriteRate = p.InputPerMillion * 1.25
	}
	cost := (float64(u.UncachedInput)*p.InputPerMillion +
		float64(u.CacheRead)*cachedRate +
		float64(u.CacheWrite)*cacheWriteRate +
		float64(u.Output)*p.OutputPerMillion) / 1_000_000.0
	return math.Round(cost*1e6) / 1e6
}

func lookupPricing(model string, custom map[string]ModelPricing) (ModelPricing, bool) {
	if model == "" {
		return ModelPricing{}, false
	}
	norm := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(norm, "/"); idx >= 0 {
		norm = norm[idx+1:]
	}
	if custom != nil {
		if p, ok := custom[model]; ok {
			return p, true
		}
		if p, ok := custom[norm]; ok {
			return p, true
		}
		for k, p := range custom {
			if k == "default" {
				continue
			}
			lk := strings.ToLower(k)
			if matchGlob(lk, norm) || strings.HasPrefix(norm, lk) {
				return p, true
			}
		}
	}
	// Check built-in table (longest prefix match first).
	bestLen := 0
	var best ModelPricing
	for k, p := range DefaultModelPricing {
		if strings.HasPrefix(norm, k) && len(k) > bestLen {
			bestLen = len(k)
			best = p
		}
	}
	if bestLen > 0 {
		return best, true
	}
	return ModelPricing{}, false
}

// TrialBudgetSnapshot is a read-only summary of a trial's resource consumption for /metrics.
type TrialBudgetSnapshot struct {
	TrialID          string    `json:"trial_id"`
	StartedAt        time.Time `json:"started_at"`
	ElapsedSec       float64   `json:"elapsed_sec"`
	Turns            int       `json:"turns"`
	Requests         int       `json:"requests"`
	AuxiliaryReqs    int       `json:"auxiliary_requests"`
	InputTokens      int       `json:"input_tokens"`
	OutputTokens     int       `json:"output_tokens"`
	CachedTokens     int       `json:"cached_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	BudgetTripped    string    `json:"budget_tripped,omitempty"`
	RejectedRequests int       `json:"rejected_requests"`
}

type trialBudgetState struct {
	startedAt        time.Time
	turns            int
	requests         int
	auxiliaryReqs    int
	inputTokens      int
	outputTokens     int
	cachedTokens     int
	costUSD          float64
	lastTripped      string
	rejectedRequests int
}

// BudgetTracker enforces hard per-trial budgets (inspired by magpie's fail-closed gwbudget pattern).
type BudgetTracker struct {
	mu     sync.Mutex
	cfg    BudgetConfig
	trials map[string]*trialBudgetState
	nowFn  func() time.Time
}

// NewBudgetTracker creates a new per-trial hard budget circuit breaker.
func NewBudgetTracker(cfg BudgetConfig) *BudgetTracker {
	return &BudgetTracker{
		cfg:    cfg,
		trials: make(map[string]*trialBudgetState),
		nowFn:  time.Now,
	}
}

// CheckAndBegin evaluates all hard limits before forwarding a request upstream.
// If a limit is exceeded, it returns a non-empty trippedReason and message without incrementing turn count.
func (b *BudgetTracker) CheckAndBegin(trialID string, isAuxiliary bool) (turn int, trippedReason string, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowFn()
	st := b.trials[trialID]
	if st == nil {
		st = &trialBudgetState{startedAt: now}
		b.trials[trialID] = st
	}

	if b.cfg.WallTimeoutSec > 0 && now.Sub(st.startedAt) >= time.Duration(b.cfg.WallTimeoutSec)*time.Second {
		st.lastTripped = "wall_timeout_sec"
		st.rejectedRequests++
		return st.turns, "wall_timeout_sec", fmt.Sprintf("trial %q exceeded wall_timeout_sec limit (%ds)", trialID, b.cfg.WallTimeoutSec)
	}

	countsTurn := !isAuxiliary || b.cfg.CountAuxiliaryTurns
	if countsTurn && b.cfg.MaxTurns > 0 && st.turns >= b.cfg.MaxTurns {
		st.lastTripped = "max_turns"
		st.rejectedRequests++
		return st.turns, "max_turns", fmt.Sprintf("trial %q exceeded max_turns limit (%d)", trialID, b.cfg.MaxTurns)
	}

	totalTokens := st.inputTokens + st.outputTokens
	if b.cfg.MaxTokens > 0 && totalTokens >= b.cfg.MaxTokens {
		st.lastTripped = "max_tokens"
		st.rejectedRequests++
		return st.turns, "max_tokens", fmt.Sprintf("trial %q exceeded max_tokens limit (%d/%d)", trialID, totalTokens, b.cfg.MaxTokens)
	}

	if b.cfg.MaxCostUSD > 0 && st.costUSD >= b.cfg.MaxCostUSD {
		st.lastTripped = "max_cost_usd"
		st.rejectedRequests++
		return st.turns, "max_cost_usd", fmt.Sprintf("trial %q exceeded max_cost_usd limit ($%.4f/$%.4f)", trialID, st.costUSD, b.cfg.MaxCostUSD)
	}

	st.requests++
	if isAuxiliary {
		st.auxiliaryReqs++
	}
	if countsTurn {
		st.turns++
	}
	return st.turns, "", ""
}

// RecordUsage settles token and cost usage after a request completes.
func (b *BudgetTracker) RecordUsage(trialID string, u Usage, costUSD float64) {
	b.mu.Lock()
	defer b.mu.Unlock()

	st := b.trials[trialID]
	if st == nil {
		st = &trialBudgetState{startedAt: b.nowFn()}
		b.trials[trialID] = st
	}
	st.inputTokens += u.TotalInput()
	st.outputTokens += u.Output
	st.cachedTokens += u.CacheRead
	st.costUSD = math.Round((st.costUSD+costUSD)*1e6) / 1e6
}

// Snapshots returns current budget and usage metrics for all tracked trials.
func (b *BudgetTracker) Snapshots() map[string]TrialBudgetSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowFn()
	out := make(map[string]TrialBudgetSnapshot, len(b.trials))
	for id, st := range b.trials {
		out[id] = TrialBudgetSnapshot{
			TrialID:          id,
			StartedAt:        st.startedAt.UTC(),
			ElapsedSec:       math.Round(now.Sub(st.startedAt).Seconds()*1000) / 1000,
			Turns:            st.turns,
			Requests:         st.requests,
			AuxiliaryReqs:    st.auxiliaryReqs,
			InputTokens:      st.inputTokens,
			OutputTokens:     st.outputTokens,
			CachedTokens:     st.cachedTokens,
			TotalTokens:      st.inputTokens + st.outputTokens,
			CostUSD:          st.costUSD,
			BudgetTripped:    st.lastTripped,
			RejectedRequests: st.rejectedRequests,
		}
	}
	return out
}
