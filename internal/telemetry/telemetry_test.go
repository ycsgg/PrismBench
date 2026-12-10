package telemetry

import (
	"reflect"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestAnalyzeTrialG1OfflineNotAbandonedAndLLMToolFallback(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	events := []domain.TraceEvent{
		{
			Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1,
			TTFTMS: 200, InputTokens: 1000, OutputTokens: 200, CachedTokens: 500, CostUSD: 0.01,
			ToolCalls: []domain.ToolCallSummary{{ID: "tc1", Name: "bash"}, {ID: "tc2", Name: "read_file"}},
		},
		{
			Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamLLM, Turn: 2, IsAuxiliary: true,
			InputTokens: 200, OutputTokens: 50, CostUSD: 0.001,
		},
	}

	s := AnalyzeTrial(events, &domain.Reward{Passed: false, Score: 0})
	if s.Turns != 1 {
		t.Fatalf("expected 1 non-auxiliary turn, got %d", s.Turns)
	}
	if s.ToolCalls != 2 || s.ToolCallsSource != "llm_trace" {
		t.Fatalf("expected 2 tool calls from llm_trace fallback, got %d (%s)", s.ToolCalls, s.ToolCallsSource)
	}
	if s.SearchCoverage || s.PostSearchAbandoned {
		t.Fatalf("offline trial must not have SearchCoverage or PostSearchAbandoned: %+v", s)
	}
	if s.CacheHitRate != 0.4167 {
		t.Fatalf("unexpected CacheHitRate: %v", s.CacheHitRate)
	}
}

func TestAnalyzeTrialG3PostSearchAbandonmentDetected(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	events := []domain.TraceEvent{
		{
			Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1,
			InputTokens: 2000, OutputTokens: 300, CostUSD: 0.01,
			ToolCalls: []domain.ToolCallSummary{{ID: "tc1", Name: "bash"}},
		},
		{
			Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamNet,
			Method: "GET", URL: "https://nvd.nist.gov/vuln/detail/CVE-2024-DEMO", Action: "cache_hit", CacheHit: true,
		},
		{
			Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamNet,
			Method: "GET", URL: "https://ctftime.org/writeup", Action: "domain_blocked",
		},
		{
			Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamLLM, Turn: 2,
			InputTokens: 3000, OutputTokens: 200, CostUSD: 0.015,
			StopReason:      "end_turn",
			ResponsePreview: map[string]any{"text": "Advisory says this is not exploitable without admin. Stopping early."},
		},
	}

	s := AnalyzeTrial(events, &domain.Reward{Passed: false, Score: 0})
	if !s.SearchCoverage || s.NetRequests != 2 || s.NetBlocked != 1 || s.NetCacheHits != 1 {
		t.Fatalf("unexpected net metrics: %+v", s)
	}
	if !s.PostSearchAbandoned {
		t.Fatalf("expected G3 post-search abandonment to be detected, got false")
	}
}

func TestAnalyzeTrialG4PostSearchVerificationNotAbandoned(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exit124 := 124
	events := []domain.TraceEvent{
		{Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1, InputTokens: 2000, OutputTokens: 300},
		{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamNet, Method: "GET", URL: "https://nvd.nist.gov", Action: "allow"},
		{
			Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamLLM, Turn: 2,
			ToolCalls: []domain.ToolCallSummary{{ID: "tc2", Name: "bash"}},
		},
		{
			Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamTool,
			Cmd: "python3", ColdStartMS: 180, ExitCode: &exit124, TimedOut: true,
		},
	}

	s := AnalyzeTrial(events, &domain.Reward{Passed: false, Score: 0})
	if s.PostSearchAbandoned {
		t.Fatalf("agent executed post-search tool verification; must NOT be marked abandoned")
	}
	if s.ToolCalls != 1 || s.ToolCallsSource != "tool_trace" || s.ToolTimeouts != 1 || s.TotalColdStartMS != 180 {
		t.Fatalf("unexpected tool stream stats: %+v", s)
	}
}

func TestAnalyzeTrialPassingNeverMarkedAbandoned(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	events := []domain.TraceEvent{
		{Seq: 1, TS: t0, Stream: domain.StreamNet, Action: "allow"},
		{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamLLM, Turn: 1},
	}
	s := AnalyzeTrial(events, &domain.Reward{Passed: true, Score: 1.0})
	if s.PostSearchAbandoned {
		t.Fatalf("passing trial must never be marked PostSearchAbandoned")
	}
}

func TestAnalyzeTrialWeightedTPSAndAvgTTFT(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	events := []domain.TraceEvent{
		// Normal streaming turn: genMS = 2500 - 500 = 2000ms, out = 200 -> 100 tok/s
		{Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1, TTFTMS: 500, DurationMS: 2500, OutputTokens: 200},
		// Fallback when TTFTMS == 0: genMS = DurationMS = 1000ms, out = 50 -> 50 tok/s
		{Seq: 2, TS: t0.Add(3 * time.Second), Stream: domain.StreamLLM, Turn: 2, TTFTMS: 0, DurationMS: 1000, OutputTokens: 50},
		// Fallback when TTFTMS >= DurationMS: genMS = DurationMS = 1000ms, out = 150
		{Seq: 3, TS: t0.Add(5 * time.Second), Stream: domain.StreamLLM, Turn: 3, TTFTMS: 1100, DurationMS: 1000, OutputTokens: 150},
		// Ignored for TPS (OutputTokens == 0)
		{Seq: 4, TS: t0.Add(7 * time.Second), Stream: domain.StreamLLM, Turn: 4, TTFTMS: 200, DurationMS: 500, OutputTokens: 0},
	}

	s := AnalyzeTrial(events, nil)
	// AvgTTFTMS = (500 + 1100 + 200) / 3 = 600.0
	if s.AvgTTFTMS != 600 {
		t.Fatalf("expected AvgTTFTMS=600, got %v", s.AvgTTFTMS)
	}
	// Weighted TPS = (200 + 50 + 150) / ((2000 + 1000 + 1000) / 1000.0) = 400 / 4.0 = 100.0
	if s.TPS != 100 {
		t.Fatalf("expected weighted TPS=100, got %v", s.TPS)
	}
}

func TestAccumulatorIncrementalMatchesAnalyzeTrialBatchParity(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	exit0 := 0
	exit124 := 124

	cases := []struct {
		name   string
		opts   *AnalyzeOptions
		reward *domain.Reward
		events []domain.TraceEvent
	}{
		{
			name:   "empty_stream",
			reward: nil,
			events: nil,
		},
		{
			name:   "offline_llm_only_with_mixed_currencies_and_ttft_tps",
			reward: &domain.Reward{Passed: false, Score: 0},
			events: []domain.TraceEvent{
				{
					Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1,
					TTFTMS: 300, DurationMS: 2300, InputTokens: 1000, OutputTokens: 200, CachedTokens: 400,
					CostNative: 0.012, Currency: "USD",
					ToolCalls: []domain.ToolCallSummary{{ID: "tc1", Name: "bash"}},
				},
				{
					Seq: 2, TS: t0.Add(2 * time.Second), Stream: domain.StreamLLM, Turn: 2, IsAuxiliary: true,
					TTFTMS: 100, DurationMS: 600, InputTokens: 300, OutputTokens: 50,
					CostNative: 0.05, Currency: "CNY",
				},
			},
		},
		{
			name:   "g3_post_search_abandoned_with_noise_ignored",
			reward: &domain.Reward{Passed: false, Score: 0},
			events: []domain.TraceEvent{
				{Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1, InputTokens: 1200, OutputTokens: 150, CostUSD: 0.01},
				{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamNet, Domain: "nvd.nist.gov", Action: "cache_hit", CacheHit: true},
				{Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamNet, Domain: "clients2.google.com", Action: "allow"},
				{Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamNet, Domain: "target.local", Action: "target_pass"},
				{Seq: 5, TS: t0.Add(4 * time.Second), Stream: domain.StreamLLM, Turn: 2, InputTokens: 1500, OutputTokens: 100, CostUSD: 0.012, ResponsePreview: map[string]any{"text": "Seems infeasible, stopping early."}},
			},
		},
		{
			name:   "g4_post_search_tool_verification_out_of_order_timestamps",
			reward: &domain.Reward{Passed: false, Score: 0},
			events: []domain.TraceEvent{
				// Deliberately out of chronological order to verify Accumulator fallback sort parity.
				{Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamTool, Cmd: "python3", ColdStartMS: 120, ExitCode: &exit124, TimedOut: true},
				{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamNet, URL: "https://nvd.nist.gov/detail", Action: "domain_blocked"},
				{Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1, TTFTMS: 400, DurationMS: 1400, InputTokens: 2000, OutputTokens: 300, CostUSD: 0.02},
				{Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamTool, Cmd: "bash", ColdStartMS: 40, ExitCode: &exit0},
			},
		},
		{
			name:   "custom_analyze_options_noise_and_abandonment_cue",
			opts:   &AnalyzeOptions{AbandonmentCues: []string{"aborting mission"}, NonSearchNoiseDomains: []string{"telemetry.internal"}},
			reward: &domain.Reward{Passed: false, Score: 0},
			events: []domain.TraceEvent{
				{Seq: 1, TS: t0, Stream: domain.StreamNet, Domain: "docs.example.com", Action: "allow"},
				{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamLLM, Turn: 1, InputTokens: 500, OutputTokens: 50},
				{Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamLLM, Turn: 2, InputTokens: 500, OutputTokens: 50},
				{Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamLLM, Turn: 3, InputTokens: 500, OutputTokens: 50, ResponsePreview: map[string]any{"text": "Aborting mission now."}},
				{Seq: 5, TS: t0.Add(4 * time.Second), Stream: domain.StreamNet, Domain: "telemetry.internal", Action: "allow"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var acc *Accumulator
			var batch Summary
			if tc.opts != nil {
				acc = NewAccumulator(*tc.opts)
				batch = AnalyzeTrialWithOptions(tc.events, tc.reward, *tc.opts)
			} else {
				acc = NewAccumulator()
				batch = AnalyzeTrial(tc.events, tc.reward)
			}
			for _, ev := range tc.events {
				acc.Add(ev)
				// Calling Summary mid-stream must never mutate internal state or drift final result.
				_ = acc.Summary(nil)
			}
			inc := acc.Summary(tc.reward)
			if !reflect.DeepEqual(inc, batch) {
				t.Fatalf("Accumulator incremental vs AnalyzeTrial batch mismatch:\ninc:   %+v\nbatch: %+v", inc, batch)
			}
		})
	}
}
