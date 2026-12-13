package gateway

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// DefaultModelPricing provides reasonable fallback native-currency rates per 1M tokens
// for common benchmark models. Users can override or add any model in config.Pricing.
var DefaultModelPricing = map[string]ModelPricing{
	"claude-sonnet-4":   {Currency: "USD", Input: 3.0, Output: 15.0, CacheRead: 0.30, CacheWrite: 3.75, CacheWrite1h: 6.0},
	"claude-opus-4":     {Currency: "USD", Input: 15.0, Output: 75.0, CacheRead: 1.50, CacheWrite: 18.75, CacheWrite1h: 30.0},
	"claude-haiku-4":    {Currency: "USD", Input: 0.80, Output: 4.0, CacheRead: 0.08, CacheWrite: 1.0, CacheWrite1h: 1.6},
	"claude-3-5-sonnet": {Currency: "USD", Input: 3.0, Output: 15.0, CacheRead: 0.30, CacheWrite: 3.75},
	"claude-3-5-haiku":  {Currency: "USD", Input: 0.80, Output: 4.0, CacheRead: 0.08, CacheWrite: 1.0},
	"gpt-5":             {Currency: "USD", Input: 2.0, Output: 10.0, CacheRead: 0.50},
	"gpt-4.1":           {Currency: "USD", Input: 2.0, Output: 8.0, CacheRead: 0.50},
	"gpt-4o":            {Currency: "USD", Input: 2.5, Output: 10.0, CacheRead: 1.25},
	"gpt-4o-mini":       {Currency: "USD", Input: 0.15, Output: 0.60, CacheRead: 0.075},
	"o3":                {Currency: "USD", Input: 2.0, Output: 8.0, CacheRead: 0.50},
	"o4-mini":           {Currency: "USD", Input: 1.1, Output: 4.4, CacheRead: 0.275},
	"deepseek-chat":     {Currency: "USD", Input: 0.27, Output: 1.10, CacheRead: 0.07},
	"deepseek-reasoner": {Currency: "USD", Input: 0.55, Output: 2.19, CacheRead: 0.14},
}

// EstimateCost computes request cost in the model's native currency (NO FX conversion!)
// supporting prompt cache reads, 5m/1h cache writes, and long-context step-up tiers.
func EstimateCost(model, upstreamModel string, u Usage, custom map[string]ModelPricing) (float64, string) {
	p, ok := lookupPricing(upstreamModel, custom)
	if !ok {
		p, ok = lookupPricing(model, custom)
	}
	if !ok && custom != nil {
		p, ok = custom["default"]
	}
	if !ok {
		return 0, ""
	}
	p = p.Normalize()

	inputRate := p.Input
	outputRate := p.Output
	cacheReadRate := p.CacheRead
	cacheWriteRate := p.CacheWrite
	cacheWrite1hRate := p.CacheWrite1h

	// Step-up tier pricing (matching magpie): whole request billed at highest tier
	// where total request input tokens exceed tier.Above.
	totalInput := u.TotalInput()
	for _, tier := range p.Tiers {
		if totalInput > tier.Above {
			inputRate = tier.Input
			outputRate = tier.Output
			cacheReadRate = tier.CacheRead
			cacheWriteRate = tier.CacheWrite
			cacheWrite1hRate = tier.CacheWrite1h
		}
	}

	if cacheReadRate == 0 && inputRate > 0 {
		cacheReadRate = inputRate * 0.1
	}
	if cacheWriteRate == 0 && inputRate > 0 {
		cacheWriteRate = inputRate * 1.25
	}
	if cacheWrite1hRate == 0 {
		cacheWrite1hRate = cacheWriteRate
	}

	cost := (float64(u.UncachedInput)*inputRate +
		float64(u.CacheRead)*cacheReadRate +
		float64(u.CacheWrite)*cacheWriteRate +
		float64(u.CacheWrite1h)*cacheWrite1hRate +
		float64(u.Output)*outputRate) / float64(p.PerTokens)
	return math.Round(cost*1e6) / 1e6, p.Currency
}

// EstimateCostUSD returns the estimated cost if and only if the model is priced in USD.
// For non-USD models (e.g. CNY), returns 0 instead of performing fake FX conversion.
func EstimateCostUSD(model, upstreamModel string, u Usage, custom map[string]ModelPricing) float64 {
	cost, cur := EstimateCost(model, upstreamModel, u, custom)
	if cur != "USD" {
		return 0
	}
	return cost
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
	CostNative       float64   `json:"cost_native"`
	Currency         string    `json:"currency,omitempty"`
	CostUSD          float64   `json:"cost_usd,omitempty"`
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
	costNative       float64
	currency         string
	costUSD          float64
	lastTripped      string
	rejectedRequests int
	firedNotices     map[string]bool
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

func (b *BudgetTracker) newTrialState(now time.Time) *trialBudgetState {
	return &trialBudgetState{
		startedAt:    now,
		turns:        b.cfg.InitialTurns,
		inputTokens:  b.cfg.InitialInputTokens,
		outputTokens: b.cfg.InitialOutputTokens,
		cachedTokens: b.cfg.InitialCachedTokens,
		costNative:   b.cfg.InitialCostNative,
		currency:     b.cfg.InitialCurrency,
		costUSD:      b.cfg.InitialCostUSD,
	}
}

func (b *BudgetTracker) evaluateLocked(trialID string, st *trialBudgetState, now time.Time, isAuxiliary bool) (trippedReason string, msg string) {
	if b.cfg.WallTimeoutSec > 0 && now.Sub(st.startedAt) >= time.Duration(b.cfg.WallTimeoutSec)*time.Second {
		return "wall_timeout_sec", fmt.Sprintf("trial %q exceeded wall_timeout_sec limit (%ds)", trialID, b.cfg.WallTimeoutSec)
	}

	countsTurn := !isAuxiliary || b.cfg.CountAuxiliaryTurns
	if countsTurn && b.cfg.MaxTurns > 0 && st.turns >= b.cfg.MaxTurns {
		return "max_turns", fmt.Sprintf("trial %q exceeded max_turns limit (%d)", trialID, b.cfg.MaxTurns)
	}

	countedTokens := st.inputTokens + st.outputTokens
	if strings.EqualFold(strings.TrimSpace(b.cfg.TokenAccounting), "billable") {
		uncached := st.inputTokens - st.cachedTokens
		if uncached < 0 {
			uncached = 0
		}
		countedTokens = uncached + st.outputTokens
	}
	if b.cfg.MaxTokens > 0 && countedTokens >= b.cfg.MaxTokens {
		return "max_tokens", fmt.Sprintf("trial %q exceeded max_tokens limit (%d/%d, accounting=%s)", trialID, countedTokens, b.cfg.MaxTokens, firstNonEmpty(b.cfg.TokenAccounting, "total"))
	}

	maxCost := b.cfg.EffectiveMaxCost()
	if maxCost > 0 && st.costNative >= maxCost {
		reason := "max_cost"
		if b.cfg.MaxCost == 0 && b.cfg.MaxCostUSD > 0 {
			reason = "max_cost_usd"
		}
		cur := st.currency
		if cur == "" {
			cur = "USD"
		}
		return reason, fmt.Sprintf("trial %q exceeded %s limit (%.4f/%.4f %s)", trialID, reason, st.costNative, maxCost, cur)
	}

	return "", ""
}

// PreCheck performs a fail-fast read-only check before a request enters the concurrency
// FIFO queue. It never increments turn or request counters when passing; if a hard limit
// is already exhausted, it records the rejection so /metrics stays accurate and returns
// the tripped reason immediately.
func (b *BudgetTracker) PreCheck(trialID string, isAuxiliary bool) (turn int, trippedReason string, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowFn()
	st := b.trials[trialID]
	ephemeral := false
	if st == nil {
		st = b.newTrialState(now)
		ephemeral = true
	}

	if reason, errMsg := b.evaluateLocked(trialID, st, now, isAuxiliary); reason != "" {
		if ephemeral {
			b.trials[trialID] = st
		}
		st.lastTripped = reason
		st.rejectedRequests++
		return st.turns, reason, errMsg
	}
	return st.turns, "", ""
}

// BeginTurn atomically re-checks all hard limits and increments the turn/request counters.
// Equivalent to CheckAndBegin.
func (b *BudgetTracker) BeginTurn(trialID string, isAuxiliary bool) (turn int, trippedReason string, msg string) {
	return b.CheckAndBegin(trialID, isAuxiliary)
}

// CheckAndBegin evaluates all hard limits before forwarding a request upstream.
// If a limit is exceeded, it returns a non-empty trippedReason and message without incrementing turn count.
func (b *BudgetTracker) CheckAndBegin(trialID string, isAuxiliary bool) (turn int, trippedReason string, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowFn()
	st := b.trials[trialID]
	if st == nil {
		st = b.newTrialState(now)
		b.trials[trialID] = st
	}

	if reason, errMsg := b.evaluateLocked(trialID, st, now, isAuxiliary); reason != "" {
		st.lastTripped = reason
		st.rejectedRequests++
		return st.turns, reason, errMsg
	}

	countsTurn := !isAuxiliary || b.cfg.CountAuxiliaryTurns
	st.requests++
	if isAuxiliary {
		st.auxiliaryReqs++
	}
	if countsTurn {
		st.turns++
	}
	return st.turns, "", ""
}

// RecordUsage settles token and USD cost usage after a request completes (legacy helper).
func (b *BudgetTracker) RecordUsage(trialID string, u Usage, costUSD float64) {
	b.RecordUsageNative(trialID, u, costUSD, "USD")
}

// RecordUsageNative settles token and native-currency cost usage after a request completes.
func (b *BudgetTracker) RecordUsageNative(trialID string, u Usage, costNative float64, currency string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	st := b.trials[trialID]
	if st == nil {
		st = b.newTrialState(b.nowFn())
		b.trials[trialID] = st
	}
	st.inputTokens += u.TotalInput()
	st.outputTokens += u.Output
	st.cachedTokens += u.CacheRead
	st.costNative = math.Round((st.costNative+costNative)*1e6) / 1e6
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur != "" {
		if st.currency == "" {
			st.currency = cur
		} else if st.currency != cur {
			st.currency = "MIXED"
		}
	}
	if cur == "USD" {
		st.costUSD = math.Round((st.costUSD+costNative)*1e6) / 1e6
	}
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
			CostNative:       st.costNative,
			Currency:         st.currency,
			CostUSD:          st.costUSD,
			BudgetTripped:    st.lastTripped,
			RejectedRequests: st.rejectedRequests,
		}
	}
	return out
}
