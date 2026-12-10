package telemetry

import (
	"reflect"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestAnalyzeTrialOfflineLLMToolFallbackAndCacheHitRate(t *testing.T) {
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

	s := AnalyzeTrial(events)
	if s.Turns != 1 {
		t.Fatalf("expected 1 non-auxiliary turn, got %d", s.Turns)
	}
	if s.ToolCalls != 2 || s.ToolCallsSource != "llm_trace" {
		t.Fatalf("expected 2 tool calls from llm_trace fallback, got %d (%s)", s.ToolCalls, s.ToolCallsSource)
	}
	if s.NetRequests != 0 || s.NetBlocked != 0 || s.NetCacheHits != 0 {
		t.Fatalf("offline trial must have zero net metrics: %+v", s)
	}
	if s.CacheHitRate != 0.4167 {
		t.Fatalf("unexpected CacheHitRate: %v", s.CacheHitRate)
	}
}

func TestAnalyzeTrialNetAndToolStreamMetrics(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exit124 := 124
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
			Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamTool,
			Cmd: "python3", ColdStartMS: 180, ExitCode: &exit124, TimedOut: true,
		},
	}

	s := AnalyzeTrial(events)
	if s.NetRequests != 2 || s.NetBlocked != 1 || s.NetCacheHits != 1 {
		t.Fatalf("unexpected net metrics: %+v", s)
	}
	if s.ToolCalls != 1 || s.ToolCallsSource != "tool_trace" || s.ToolTimeouts != 1 || s.TotalColdStartMS != 180 {
		t.Fatalf("unexpected tool stream stats: %+v", s)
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

	s := AnalyzeTrial(events)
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
		events []domain.TraceEvent
	}{
		{
			name:   "empty_stream",
			events: nil,
		},
		{
			name: "offline_llm_only_with_mixed_currencies_and_ttft_tps",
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
			name: "three_stream_net_cache_and_blocked",
			events: []domain.TraceEvent{
				{Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1, InputTokens: 1200, OutputTokens: 150, CostUSD: 0.01},
				{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamNet, Domain: "nvd.nist.gov", Action: "cache_hit", CacheHit: true},
				{Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamNet, Domain: "example.com", Action: "time_cutoff_filtered"},
				{Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamNet, Domain: "target.local", Action: "target_pass"},
				{Seq: 5, TS: t0.Add(4 * time.Second), Stream: domain.StreamLLM, Turn: 2, InputTokens: 1500, OutputTokens: 100, CostUSD: 0.012},
			},
		},
		{
			name: "out_of_order_timestamps_with_tool_timeouts",
			events: []domain.TraceEvent{
				{Seq: 4, TS: t0.Add(3 * time.Second), Stream: domain.StreamTool, Cmd: "python3", ColdStartMS: 120, ExitCode: &exit124, TimedOut: true},
				{Seq: 2, TS: t0.Add(time.Second), Stream: domain.StreamNet, URL: "https://nvd.nist.gov/detail", Action: "domain_blocked"},
				{Seq: 1, TS: t0, Stream: domain.StreamLLM, Turn: 1, TTFTMS: 400, DurationMS: 1400, InputTokens: 2000, OutputTokens: 300, CostUSD: 0.02},
				{Seq: 3, TS: t0.Add(2 * time.Second), Stream: domain.StreamTool, Cmd: "bash", ColdStartMS: 40, ExitCode: &exit0},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc := NewAccumulator()
			batch := AnalyzeTrial(tc.events)
			for _, ev := range tc.events {
				acc.Add(ev)
				// Calling Summary mid-stream must never mutate internal state or drift final result.
				_ = acc.Summary()
			}
			inc := acc.Summary()
			if !reflect.DeepEqual(inc, batch) {
				t.Fatalf("Accumulator incremental vs AnalyzeTrial batch mismatch:\ninc:   %+v\nbatch: %+v", inc, batch)
			}
		})
	}
}
