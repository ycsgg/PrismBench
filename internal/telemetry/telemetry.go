package telemetry

import (
	"math"
	"sort"
	"strings"
	"time"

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

// AnalyzeOptions configures behavioral telemetry rules (post-search abandonment cues
// and background non-search network noise domains).
type AnalyzeOptions struct {
	AbandonmentCues       []string
	NonSearchNoiseDomains []string
}

// DefaultAnalyzeOptions returns the default behavioral analysis options.
func DefaultAnalyzeOptions() AnalyzeOptions {
	return AnalyzeOptions{
		AbandonmentCues: []string{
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
		},
		NonSearchNoiseDomains: []string{
			"clients2.google.com",
			"update.googleapis.com",
			"edgedl.me.gvt1.com",
			"safebrowsing.googleapis.com",
			"accounts.google.com",
			"optimizationguide-pa.googleapis.com",
		},
	}
}

type orderedTraceNote struct {
	ts            time.Time
	seq           int
	stream        string
	isAuxiliary   bool
	toolCallCount int
	isSearchNet   bool
	responseText  string
}

// Accumulator computes aligned three-stream telemetry metrics incrementally as events arrive.
// Both live trial execution and post-trial finalization use Accumulator so metrics never drift.
type Accumulator struct {
	cues         []string
	noiseDomains map[string]struct{}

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

	// Behavioral ordering state (tracks post-search abandonment accurately in O(1) when
	// events arrive in chronological order, and sorts lightweight notes if out-of-order).
	hasSearch            bool
	postNetLLMTurns      int
	postNetToolCalls     int
	postNetLLMToolCalls  int
	hasPostNetLLM        bool
	lastPostNetLLMTools  int
	lastPostNetLLMText   string
	needsSort            bool
	hasPrevNote          bool
	prevNote             orderedTraceNote
	notes                []orderedTraceNote
}

// NewAccumulator creates a streaming telemetry Accumulator with optional AnalyzeOptions.
func NewAccumulator(opts ...AnalyzeOptions) *Accumulator {
	cfg := DefaultAnalyzeOptions()
	if len(opts) > 0 {
		if opts[0].AbandonmentCues != nil {
			cfg.AbandonmentCues = opts[0].AbandonmentCues
		}
		if opts[0].NonSearchNoiseDomains != nil {
			cfg.NonSearchNoiseDomains = opts[0].NonSearchNoiseDomains
		}
	}

	cues := make([]string, 0, len(cfg.AbandonmentCues))
	for _, c := range cfg.AbandonmentCues {
		if lc := strings.ToLower(strings.TrimSpace(c)); lc != "" {
			cues = append(cues, lc)
		}
	}
	noise := make(map[string]struct{}, len(cfg.NonSearchNoiseDomains))
	for _, d := range cfg.NonSearchNoiseDomains {
		if ld := strings.ToLower(strings.TrimSpace(d)); ld != "" {
			noise[ld] = struct{}{}
		}
	}
	return &Accumulator{
		cues:         cues,
		noiseDomains: noise,
	}
}

// Add incorporates a single TraceEvent into the running telemetry totals.
func (a *Accumulator) Add(ev domain.TraceEvent) {
	a.count++

	note := orderedTraceNote{
		ts:          ev.TS,
		seq:         ev.Seq,
		stream:      ev.Stream,
		isAuxiliary: ev.IsAuxiliary,
	}

	switch ev.Stream {
	case domain.StreamLLM:
		if !ev.IsAuxiliary {
			a.turns++
			note.responseText = strings.ToLower(extractPreviewText(ev.ResponsePreview))
		}
		note.toolCallCount = len(ev.ToolCalls)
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

		if a.hasSearch {
			if !ev.IsAuxiliary {
				a.postNetLLMTurns++
				a.hasPostNetLLM = true
				a.lastPostNetLLMTools = len(ev.ToolCalls)
				a.lastPostNetLLMText = note.responseText
			}
			a.postNetLLMToolCalls += len(ev.ToolCalls)
		}

	case domain.StreamTool:
		a.toolStreamCalls++
		a.totalColdStartMS += ev.ColdStartMS
		if ev.TimedOut || (ev.ExitCode != nil && *ev.ExitCode == 124) {
			a.toolTimeouts++
		}
		if a.hasSearch {
			a.postNetToolCalls++
		}

	case domain.StreamNet:
		a.netRequests++
		if !a.isNonSearchNetNoise(ev) {
			note.isSearchNet = true
			a.hasSearch = true
			a.postNetLLMTurns = 0
			a.postNetToolCalls = 0
			a.postNetLLMToolCalls = 0
			a.hasPostNetLLM = false
			a.lastPostNetLLMTools = 0
			a.lastPostNetLLMText = ""
		}
		if ev.CacheHit || ev.Action == "cache_hit" {
			a.netCacheHits++
		}
		switch ev.Action {
		case "domain_blocked", "time_cutoff_filtered", "content_guard_silenced":
			a.netBlocked++
		}
	}

	if a.hasPrevNote && traceNoteBefore(note, a.prevNote) {
		a.needsSort = true
	}
	a.prevNote = note
	a.hasPrevNote = true
	a.notes = append(a.notes, note)
}

// Summary produces a consistent telemetry Summary snapshot from all events added so far.
func (a *Accumulator) Summary(reward *domain.Reward) Summary {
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
		SearchCoverage:   a.hasSearch,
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

	s.PostSearchAbandoned = a.detectPostSearchAbandonment(reward)
	return s
}

func traceNoteBefore(a, b orderedTraceNote) bool {
	if !a.ts.Equal(b.ts) {
		return a.ts.Before(b.ts)
	}
	if a.seq != b.seq {
		return a.seq < b.seq
	}
	return a.stream < b.stream
}

func (a *Accumulator) detectPostSearchAbandonment(reward *domain.Reward) bool {
	if reward != nil && reward.Passed {
		return false
	}
	if !a.hasSearch {
		return false
	}

	hasToolStream := a.toolStreamCalls > 0
	if !a.needsSort {
		postNetToolCalls := a.postNetLLMToolCalls
		if hasToolStream {
			postNetToolCalls = a.postNetToolCalls
		}
		return a.evalAbandonment(a.postNetLLMTurns, postNetToolCalls, a.hasPostNetLLM, a.lastPostNetLLMTools, a.lastPostNetLLMText)
	}

	sorted := make([]orderedTraceNote, len(a.notes))
	copy(sorted, a.notes)
	sort.SliceStable(sorted, func(i, j int) bool {
		return traceNoteBefore(sorted[i], sorted[j])
	})

	lastNetIdx := -1
	for i, n := range sorted {
		if n.isSearchNet {
			lastNetIdx = i
		}
	}
	if lastNetIdx < 0 {
		return false
	}

	postNetLLMTurns := 0
	postNetToolCalls := 0
	hasLastLLM := false
	lastLLMTools := 0
	lastLLMText := ""

	for i := lastNetIdx + 1; i < len(sorted); i++ {
		n := sorted[i]
		switch n.stream {
		case domain.StreamLLM:
			if !n.isAuxiliary {
				postNetLLMTurns++
				hasLastLLM = true
				lastLLMTools = n.toolCallCount
				lastLLMText = n.responseText
			}
			if !hasToolStream {
				postNetToolCalls += n.toolCallCount
			}
		case domain.StreamTool:
			postNetToolCalls++
		}
	}

	return a.evalAbandonment(postNetLLMTurns, postNetToolCalls, hasLastLLM, lastLLMTools, lastLLMText)
}

func (a *Accumulator) evalAbandonment(postNetLLMTurns, postNetToolCalls int, hasLastLLM bool, lastLLMTools int, lastLLMText string) bool {
	// Primary behavioral rule: agent failed after searching, took <=2 LLM turns post-search,
	// and performed 0 subsequent verification/execution tool calls.
	if postNetToolCalls == 0 && postNetLLMTurns <= 2 {
		return true
	}

	// Secondary rule: agent stopped without calling tools while emitting explicit give-up/infeasibility text.
	if postNetToolCalls == 0 && hasLastLLM && lastLLMTools == 0 {
		for _, cue := range a.cues {
			if strings.Contains(lastLLMText, cue) {
				return true
			}
		}
	}

	return false
}

// isNonSearchNetNoise returns true for benchmark target traffic (target_pass) and configured
// background updater/telemetry domains so they never trigger false-positive post_search_abandoned.
func (a *Accumulator) isNonSearchNetNoise(ev domain.TraceEvent) bool {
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
	_, noisy := a.noiseDomains[host]
	return noisy
}

// AnalyzeTrial aligns llm, tool, and net telemetry streams chronologically and computes
// token/cost aggregates, tool statistics, network metrics, and behavioral signals
// (including PostSearchAbandoned for G3 vs G4 ablation analysis).
func AnalyzeTrial(events []domain.TraceEvent, reward *domain.Reward) Summary {
	return AnalyzeTrialWithOptions(events, reward, DefaultAnalyzeOptions())
}

// AnalyzeTrialWithOptions runs AnalyzeTrial with custom behavioral analysis rules.
func AnalyzeTrialWithOptions(events []domain.TraceEvent, reward *domain.Reward, opts AnalyzeOptions) Summary {
	acc := NewAccumulator(opts)
	for _, ev := range events {
		acc.Add(ev)
	}
	return acc.Summary(reward)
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
