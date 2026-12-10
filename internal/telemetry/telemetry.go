package telemetry

import (
	"math"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// Summary holds aligned three-stream telemetry metrics for a single Trial.
type Summary struct {
	Turns            int     `json:"turns"`
	InputTokens      int     `json:"input_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	CostNative       float64 `json:"cost_native"`
	Currency         string  `json:"currency,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
	AvgTTFTMS        float64 `json:"avg_ttft_ms"`
	TPS              float64 `json:"tps"`
	ToolCalls        int     `json:"tool_calls"`
	ToolCallsSource  string  `json:"tool_calls_source"` // tool_trace | llm_trace | none
	ToolTimeouts     int     `json:"tool_timeouts"`
	TotalColdStartMS int64   `json:"total_cold_start_ms"`
	NetRequests      int     `json:"net_requests"`
	NetBlocked       int     `json:"net_blocked"`
	NetCacheHits     int     `json:"net_cache_hits"`
}

// Accumulator computes aligned three-stream telemetry metrics incrementally as events arrive.
// Both live trial execution and post-trial finalization use Accumulator so metrics never drift.
type Accumulator struct {
	count            int
	turns            int
	inputTokens      int
	outputTokens     int
	cachedTokens     int
	costNative       float64
	currency         string
	costUSD          float64
	ttftSum          int64
	ttftCount        int
	tpsOutSum        int
	tpsGenMSSum      int64
	llmToolCalls     int
	toolStreamCalls  int
	toolTimeouts     int
	totalColdStartMS int64
	netRequests      int
	netBlocked       int
	netCacheHits     int
}

// NewAccumulator creates a streaming telemetry Accumulator.
func NewAccumulator() *Accumulator {
	return &Accumulator{}
}

// Add incorporates a single TraceEvent into the running telemetry totals.
func (a *Accumulator) Add(ev domain.TraceEvent) {
	a.count++

	switch ev.Stream {
	case domain.StreamLLM:
		if !ev.IsAuxiliary {
			a.turns++
		}
		a.inputTokens += ev.InputTokens
		a.outputTokens += ev.OutputTokens
		a.cachedTokens += ev.CachedTokens

		evCost := ev.CostNative
		evCur := strings.ToUpper(strings.TrimSpace(ev.Currency))
		if evCost == 0 && ev.CostUSD > 0 {
			evCost = ev.CostUSD
			if evCur == "" {
				evCur = "USD"
			}
		}
		a.costNative += evCost
		if evCur != "" {
			if a.currency == "" {
				a.currency = evCur
			} else if a.currency != evCur {
				a.currency = "MIXED"
			}
		}
		if evCur == "USD" {
			a.costUSD += evCost
		}
		if ev.TTFTMS > 0 {
			a.ttftSum += ev.TTFTMS
			a.ttftCount++
		}
		if ev.OutputTokens > 0 && ev.DurationMS > 0 {
			genMS := ev.DurationMS - ev.TTFTMS
			if ev.TTFTMS <= 0 || genMS <= 0 {
				genMS = ev.DurationMS
			}
			a.tpsOutSum += ev.OutputTokens
			a.tpsGenMSSum += genMS
		}
		a.llmToolCalls += len(ev.ToolCalls)

	case domain.StreamTool:
		a.toolStreamCalls++
		a.totalColdStartMS += ev.ColdStartMS
		if ev.TimedOut || (ev.ExitCode != nil && *ev.ExitCode == 124) {
			a.toolTimeouts++
		}

	case domain.StreamNet:
		a.netRequests++
		if ev.CacheHit || ev.Action == "cache_hit" {
			a.netCacheHits++
		}
		switch ev.Action {
		case "domain_blocked", "time_cutoff_filtered", "content_guard_silenced":
			a.netBlocked++
		}
	}
}

// Summary produces a consistent telemetry Summary snapshot from all events added so far.
func (a *Accumulator) Summary() Summary {
	if a == nil || a.count == 0 {
		return Summary{ToolCallsSource: "none"}
	}

	s := Summary{
		Turns:            a.turns,
		InputTokens:      a.inputTokens,
		OutputTokens:     a.outputTokens,
		CachedTokens:     a.cachedTokens,
		CostNative:       math.Round(a.costNative*1000000) / 1000000,
		Currency:         a.currency,
		CostUSD:          math.Round(a.costUSD*1000000) / 1000000,
		ToolTimeouts:     a.toolTimeouts,
		TotalColdStartMS: a.totalColdStartMS,
		NetRequests:      a.netRequests,
		NetBlocked:       a.netBlocked,
		NetCacheHits:     a.netCacheHits,
	}

	if s.InputTokens > 0 {
		s.CacheHitRate = math.Round((float64(s.CachedTokens)/float64(s.InputTokens))*10000) / 10000
	}
	if a.ttftCount > 0 {
		s.AvgTTFTMS = math.Round((float64(a.ttftSum)/float64(a.ttftCount))*100) / 100
	}
	if a.tpsGenMSSum > 0 {
		s.TPS = math.Round((float64(a.tpsOutSum)/(float64(a.tpsGenMSSum)/1000.0))*100) / 100
	}

	if a.toolStreamCalls > 0 {
		s.ToolCalls = a.toolStreamCalls
		s.ToolCallsSource = "tool_trace"
	} else if a.llmToolCalls > 0 {
		s.ToolCalls = a.llmToolCalls
		s.ToolCallsSource = "llm_trace"
	} else {
		s.ToolCallsSource = "none"
	}

	return s
}

// AnalyzeTrial aggregates llm, tool, and net telemetry streams into token/cost
// totals, latency/throughput metrics, tool statistics, and network counters.
func AnalyzeTrial(events []domain.TraceEvent) Summary {
	acc := NewAccumulator()
	for _, ev := range events {
		acc.Add(ev)
	}
	return acc.Summary()
}
