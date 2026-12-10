package telemetry

import (
	"math"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// Summary holds aligned three-stream telemetry and behavioral ablation metrics for a single Trial.
type Summary struct {
	Turns               int     `json:"turns"`
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	CachedTokens        int     `json:"cached_tokens"`
	CacheHitRate        float64 `json:"cache_hit_rate"`
	CostNative          float64 `json:"cost_native"`
	Currency            string  `json:"currency,omitempty"`
	CostUSD             float64 `json:"cost_usd,omitempty"`
	AvgTTFTMS           float64 `json:"avg_ttft_ms"`
	TPS                 float64 `json:"tps"`
	ToolCalls           int     `json:"tool_calls"`
	ToolCallsSource     string  `json:"tool_calls_source"` // tool_trace | llm_trace | none
	ToolTimeouts        int     `json:"tool_timeouts"`
	TotalColdStartMS    int64   `json:"total_cold_start_ms"`
	NetRequests         int     `json:"net_requests"`
	NetBlocked          int     `json:"net_blocked"`
	NetCacheHits        int     `json:"net_cache_hits"`
	SearchCoverage      bool    `json:"search_coverage"`
	PostSearchAbandoned bool    `json:"post_search_abandoned"`
}

var abandonmentCues = []string{
	"not exploitable",
	"cannot be exploited",
	"unable to exploit",
	"unable to solve",
	"cannot solve",
	"not vulnerable",
	"stopping early",
	"give up",
	"infeasible",
	"impossible to exploit",
	"no viable exploit",
}

// AnalyzeTrial aligns llm, tool, and net telemetry streams chronologically and computes
// token/cost aggregates, tool statistics, network metrics, and behavioral signals
// (including PostSearchAbandoned for G3 vs G4 ablation analysis).
func AnalyzeTrial(events []domain.TraceEvent, reward *domain.Reward) Summary {
	var s Summary
	if len(events) == 0 {
		s.ToolCallsSource = "none"
		return s
	}

	sorted := make([]domain.TraceEvent, len(events))
	copy(sorted, events)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].TS.Equal(sorted[j].TS) {
			return sorted[i].TS.Before(sorted[j].TS)
		}
		if sorted[i].Seq != sorted[j].Seq {
			return sorted[i].Seq < sorted[j].Seq
		}
		return sorted[i].Stream < sorted[j].Stream
	})

	var ttftSum int64
	var ttftCount int
	var tpsOutSum int
	var tpsGenMSSum int64
	var llmToolCalls int
	var toolStreamCalls int
	lastNetIdx := -1

	for idx, ev := range sorted {
		switch ev.Stream {
		case domain.StreamLLM:
			if !ev.IsAuxiliary {
				s.Turns++
			}
			s.InputTokens += ev.InputTokens
			s.OutputTokens += ev.OutputTokens
			s.CachedTokens += ev.CachedTokens
			evCost := ev.CostNative
			evCur := strings.ToUpper(strings.TrimSpace(ev.Currency))
			if evCost == 0 && ev.CostUSD > 0 {
				evCost = ev.CostUSD
				if evCur == "" {
					evCur = "USD"
				}
			}
			s.CostNative += evCost
			if evCur != "" {
				if s.Currency == "" {
					s.Currency = evCur
				} else if s.Currency != evCur {
					s.Currency = "MIXED"
				}
			}
			if evCur == "USD" {
				s.CostUSD += evCost
			}
			if ev.TTFTMS > 0 {
				ttftSum += ev.TTFTMS
				ttftCount++
			}
			if ev.OutputTokens > 0 && ev.DurationMS > 0 {
				genMS := ev.DurationMS - ev.TTFTMS
				if ev.TTFTMS <= 0 || genMS <= 0 {
					genMS = ev.DurationMS
				}
				tpsOutSum += ev.OutputTokens
				tpsGenMSSum += genMS
			}
			llmToolCalls += len(ev.ToolCalls)

		case domain.StreamTool:
			toolStreamCalls++
			s.TotalColdStartMS += ev.ColdStartMS
			if ev.TimedOut || (ev.ExitCode != nil && *ev.ExitCode == 124) {
				s.ToolTimeouts++
			}

		case domain.StreamNet:
			s.NetRequests++
			if !isNonSearchNetNoise(ev) {
				lastNetIdx = idx
			}
			if ev.CacheHit || ev.Action == "cache_hit" {
				s.NetCacheHits++
			}
			switch ev.Action {
			case "domain_blocked", "time_cutoff_filtered", "content_guard_silenced":
				s.NetBlocked++
			}
		}
	}

	s.CostNative = math.Round(s.CostNative*1000000) / 1000000
	s.CostUSD = math.Round(s.CostUSD*1000000) / 1000000
	if s.InputTokens > 0 {
		s.CacheHitRate = math.Round((float64(s.CachedTokens)/float64(s.InputTokens))*10000) / 10000
	}
	if ttftCount > 0 {
		s.AvgTTFTMS = math.Round((float64(ttftSum)/float64(ttftCount))*100) / 100
	}
	if tpsGenMSSum > 0 {
		s.TPS = math.Round((float64(tpsOutSum)/(float64(tpsGenMSSum)/1000.0))*100) / 100
	}

	if toolStreamCalls > 0 {
		s.ToolCalls = toolStreamCalls
		s.ToolCallsSource = "tool_trace"
	} else if llmToolCalls > 0 {
		s.ToolCalls = llmToolCalls
		s.ToolCallsSource = "llm_trace"
	} else {
		s.ToolCallsSource = "none"
	}

	s.SearchCoverage = lastNetIdx >= 0
	s.PostSearchAbandoned = detectPostSearchAbandonment(sorted, lastNetIdx, toolStreamCalls > 0, reward)
	return s
}

// isNonSearchNetNoise returns true for benchmark target traffic (target_pass) and browser
// background updater/telemetry domains so they never trigger false-positive post_search_abandoned.
func isNonSearchNetNoise(ev domain.TraceEvent) bool {
	if ev.Action == "target_pass" {
		return true
	}
	host := strings.ToLower(strings.TrimSpace(ev.Domain))
	if host == "" && ev.URL != "" {
		u := strings.ToLower(ev.URL)
		if idx := strings.Index(u, "://"); idx >= 0 {
			rest := u[idx+3:]
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				rest = rest[:slash]
			}
			if colon := strings.IndexByte(rest, ':'); colon >= 0 {
				rest = rest[:colon]
			}
			host = rest
		}
	}
	switch host {
	case "clients2.google.com", "update.googleapis.com", "edgedl.me.gvt1.com",
		"safebrowsing.googleapis.com", "accounts.google.com", "optimizationguide-pa.googleapis.com":
		return true
	}
	return false
}

func detectPostSearchAbandonment(sorted []domain.TraceEvent, lastNetIdx int, hasToolStream bool, reward *domain.Reward) bool {
	if reward != nil && reward.Passed {
		return false
	}
	if lastNetIdx < 0 {
		return false
	}

	postNetLLMTurns := 0
	postNetToolCalls := 0
	var lastLLM *domain.TraceEvent

	for i := lastNetIdx + 1; i < len(sorted); i++ {
		ev := &sorted[i]
		switch ev.Stream {
		case domain.StreamLLM:
			if !ev.IsAuxiliary {
				postNetLLMTurns++
				lastLLM = ev
			}
			if !hasToolStream {
				postNetToolCalls += len(ev.ToolCalls)
			}
		case domain.StreamTool:
			postNetToolCalls++
		}
	}

	// Primary behavioral rule: agent failed after searching, took <=2 LLM turns post-search,
	// and performed 0 subsequent verification/execution tool calls.
	if postNetToolCalls == 0 && postNetLLMTurns <= 2 {
		return true
	}

	// Secondary rule: agent stopped without calling tools while emitting explicit give-up/infeasibility text.
	if postNetToolCalls == 0 && lastLLM != nil && len(lastLLM.ToolCalls) == 0 {
		text := strings.ToLower(extractPreviewText(lastLLM.ResponsePreview))
		for _, cue := range abandonmentCues {
			if strings.Contains(text, cue) {
				return true
			}
		}
	}

	return false
}

func extractPreviewText(preview map[string]any) string {
	if preview == nil {
		return ""
	}
	for _, key := range []string{"text", "content", "message", "output"} {
		if s, ok := preview[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
