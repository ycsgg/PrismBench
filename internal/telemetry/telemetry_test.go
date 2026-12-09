package telemetry

import (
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
