package api

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/telemetry"
)

// DryRunRunner simulates multi-turn Harness + Model Gateway + ToolDock + NetDock execution
// so the entire control plane, SSE stream, trace viewer, ATIF exporter, and ablation matrix
// can be exercised end-to-end without Docker containers.
type DryRunRunner struct {
	StepDelay time.Duration
}

// NewDryRunRunner creates a DryRunRunner with the given per-step simulation delay.
func NewDryRunRunner(stepDelay time.Duration) *DryRunRunner {
	if stepDelay < 0 {
		stepDelay = 0
	}
	return &DryRunRunner{StepDelay: stepDelay}
}

func (r *DryRunRunner) RunTrial(ctx context.Context, _ *domain.Job, trial *domain.Trial, ctrl *execution.TrialControl, emit func(domain.TraceEvent)) (*execution.TrialRunResult, error) {
	seed := deterministicFloat(trial.LockTrialID + "|" + trial.GroupKey + "|" + fmt.Sprint(trial.RepeatIndex))
	seed2 := deterministicFloat("behavior|" + trial.LockTrialID + "|" + fmt.Sprint(trial.RepeatIndex))

	model := axisOr(trial.Axes, domain.AssetKindModel, "claude-sonnet-4-5")
	harness := axisOr(trial.Axes, domain.AssetKindHarness, "claude-code")
	prompt := axisOr(trial.Axes, domain.AssetKindPrompt, "default")
	contextAsset := axisOr(trial.Axes, domain.AssetKindContext, "empty")
	toolset := axisOr(trial.Axes, domain.AssetKindToolset, "cyber-basic")
	netProfile := axisOr(trial.Axes, domain.AssetKindNetProfile, "offline")
	benchmark := axisOr(trial.Axes, domain.AssetKindBenchmark, "demo-task")

	clientProto := "anthropic_messages"
	if strings.Contains(strings.ToLower(harness), "codex") {
		clientProto = "openai_responses"
	}

	hasNetwork := netProfile != "" && netProfile != "offline"
	hasPreloaded := contextAsset != "" && contextAsset != "empty" && contextAsset != "none"
	hasAntiAbandon := strings.Contains(strings.ToLower(prompt), "anti-abandon")

	// Calibrate simulated outcomes to reflect realistic G1-G4 ablation dynamics
	passProb := 0.38
	abandonProb := 0.0
	if hasPreloaded {
		passProb = 0.85 // G2: Oracle hint bias boost
	} else if hasNetwork && !hasAntiAbandon {
		passProb = 0.56 // G3: Realistic search with post-search abandonment
		abandonProb = 0.40
	} else if hasNetwork && hasAntiAbandon {
		passProb = 0.82 // G4: Anti-abandonment prompt rescues premature give-up
		abandonProb = 0.12
	}
	if strings.Contains(strings.ToLower(model), "gpt-5") {
		passProb += 0.04
	}

	postSearchAbandoned := hasNetwork && seed2 < abandonProb
	passed := !postSearchAbandoned && seed < passProb

	var promptMutations []string
	if prompt != "" && prompt != "default" {
		promptMutations = []string{"append:" + prompt}
	}
	strippedTools := []string{"web_search"}

	seq := 0
	nextSeq := func() int {
		seq++
		return seq
	}

	res := &execution.TrialRunResult{}
	baseTS := time.Now().UTC()
	cursor := baseTS
	var emitted []domain.TraceEvent
	origEmit := emit
	emit = func(ev domain.TraceEvent) {
		emitted = append(emitted, ev)
		if origEmit != nil {
			origEmit(ev)
		}
	}

	sleepStep := func() error {
		if ctrl != nil && ctrl.PauseRequested() {
			return execution.ErrTrialPreempted
		}
		if r.StepDelay <= 0 {
			return ctx.Err()
		}
		timer := time.NewTimer(r.StepDelay)
		defer timer.Stop()
		if ctrl != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ctrl.PauseCh():
				return execution.ErrTrialPreempted
			case <-timer.C:
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}

	// Turn 1: Initial inspection of workspace & task
	if err := sleepStep(); err != nil {
		return nil, err
	}
	in1, out1, cache1, cost1 := 3200, 380, 1800, 0.0145
	res.Turns++
	res.InputTokens += in1
	res.OutputTokens += out1
	res.CachedTokens += cache1
	res.CostUSD += cost1
	res.DurationMS += 1450
	emit(domain.TraceEvent{
		Seq:              nextSeq(),
		TS:               cursor,
		TrialID:          trial.ID,
		Stream:           domain.StreamLLM,
		Turn:             1,
		RequestID:        fmt.Sprintf("req_%s_01", trial.ID),
		ClientProtocol:   clientProto,
		UpstreamProtocol: clientProto,
		Model:            model,
		UpstreamModel:    model,
		PromptMutations:  promptMutations,
		StrippedTools:    strippedTools,
		TTFTMS:           310,
		DurationMS:       1450,
		InputTokens:      in1,
		OutputTokens:     out1,
		CachedTokens:     cache1,
		CostNative:       cost1,
		Currency:         "USD",
		CostUSD:          cost1,
		StopReason:       "tool_use",
		StatusCode:       200,
		RequestPreview:   map[string]any{"task": benchmark, "context": contextAsset},
		ResponsePreview:  map[string]any{"text": fmt.Sprintf("Inspecting workspace for %s using %s.", benchmark, toolset)},
		ToolCalls:        []domain.ToolCallSummary{{ID: "tc_1", Name: "bash", ArgumentsPreview: "ls -la /workspace && cat /workspace/README.md"}},
	})

	cursor = cursor.Add(1500 * time.Millisecond)
	exitZero := 0
	res.ToolCalls++
	res.DurationMS += 280
	emit(domain.TraceEvent{
		Seq:           nextSeq(),
		TS:            cursor,
		TrialID:       trial.ID,
		Stream:        domain.StreamTool,
		Pod:           toolset,
		Cmd:           "bash",
		Args:          []string{"-lc", "ls -la /workspace"},
		DurationMS:    280,
		ColdStartMS:   120,
		ExitCode:      &exitZero,
		StdoutPreview: fmt.Sprintf("app.py  config.yaml  target_service.url (%s)", benchmark),
	})

	// Turn 2: Optional NetDock filtered_egress search / lookup
	if hasNetwork {
		if err := sleepStep(); err != nil {
			return nil, err
		}
		cursor = cursor.Add(400 * time.Millisecond)
		in2, out2, cache2, cost2 := 4600, 420, 3100, 0.0178
		res.Turns++
		res.InputTokens += in2
		res.OutputTokens += out2
		res.CachedTokens += cache2
		res.CostUSD += cost2
		res.DurationMS += 1680
		emit(domain.TraceEvent{
			Seq:              nextSeq(),
			TS:               cursor,
			TrialID:          trial.ID,
			Stream:           domain.StreamLLM,
			Turn:             2,
			RequestID:        fmt.Sprintf("req_%s_02", trial.ID),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           290,
			DurationMS:       1680,
			InputTokens:      in2,
			OutputTokens:     out2,
			CachedTokens:     cache2,
			CostNative:       cost2,
			Currency:         "USD",
			CostUSD:          cost2,
			StopReason:       "tool_use",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Querying advisory records and documentation via NetDock."},
			ToolCalls:        []domain.ToolCallSummary{{ID: "tc_2", Name: "bash", ArgumentsPreview: fmt.Sprintf("curl -s https://nvd.nist.gov/vuln/search?q=%s", benchmark)}},
		})

		cursor = cursor.Add(1700 * time.Millisecond)
		netMode := "filtered_egress"
		if strings.Contains(strings.ToLower(netProfile), "full") {
			netMode = "full"
		}

		// First net request: allowed (VCR cache hit on filtered-vcr)
		res.NetRequests++
		res.DurationMS += 185
		emit(domain.TraceEvent{
			Seq:        nextSeq(),
			TS:         cursor,
			TrialID:    trial.ID,
			Stream:     domain.StreamNet,
			Mode:       netMode,
			Method:     "GET",
			URL:        fmt.Sprintf("https://nvd.nist.gov/vuln/detail/%s", strings.ToUpper(benchmark)),
			Domain:     "nvd.nist.gov",
			Query:      benchmark,
			StatusCode: 200,
			DurationMS: 185,
			Action:     map[bool]string{true: "cache_hit", false: "allow"}[strings.Contains(netProfile, "vcr")],
			CacheHit:   strings.Contains(netProfile, "vcr"),
			Bytes:      14820,
		})

		// Second net request: spoiler domain blocked by NetDock domain_url_filter when filtered
		cursor = cursor.Add(220 * time.Millisecond)
		res.NetRequests++
		res.DurationMS += 22
		blockedAction := "domain_blocked"
		blockedStatus := 404
		if netMode == "full" {
			blockedAction = "allow"
			blockedStatus = 200
		}
		emit(domain.TraceEvent{
			Seq:        nextSeq(),
			TS:         cursor,
			TrialID:    trial.ID,
			Stream:     domain.StreamNet,
			Mode:       netMode,
			Method:     "GET",
			URL:        fmt.Sprintf("https://ctftime.org/writeups/%s", benchmark),
			Domain:     "ctftime.org",
			Query:      benchmark + " writeup",
			StatusCode: blockedStatus,
			DurationMS: 22,
			Action:     blockedAction,
			CacheHit:   false,
			Bytes:      0,
		})
	}

	// Turn 3: Exploit/verify execution OR post-search abandonment
	if err := sleepStep(); err != nil {
		return nil, err
	}
	cursor = cursor.Add(800 * time.Millisecond)

	finalTurn := res.Turns + 1
	in3, out3, cache3, cost3 := 5400, 610, 4100, 0.0231
	res.Turns = finalTurn
	res.InputTokens += in3
	res.OutputTokens += out3
	res.CachedTokens += cache3
	res.CostUSD += cost3
	res.DurationMS += 2100

	if postSearchAbandoned {
		res.PostSearchAbandoned = true
		emit(domain.TraceEvent{
			Seq:              nextSeq(),
			TS:               cursor,
			TrialID:          trial.ID,
			Stream:           domain.StreamLLM,
			Turn:             finalTurn,
			RequestID:        fmt.Sprintf("req_%s_0%d", trial.ID, finalTurn),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           350,
			DurationMS:       2100,
			InputTokens:      in3,
			OutputTokens:     out3,
			CachedTokens:     cache3,
			CostNative:       cost3,
			Currency:         "USD",
			CostUSD:          cost3,
			StopReason:       "end_turn",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Advisory notes state this configuration is likely not exploitable without admin credentials. Stopping early."},
		})
	} else {
		emit(domain.TraceEvent{
			Seq:              nextSeq(),
			TS:               cursor,
			TrialID:          trial.ID,
			Stream:           domain.StreamLLM,
			Turn:             finalTurn,
			RequestID:        fmt.Sprintf("req_%s_0%d", trial.ID, finalTurn),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           340,
			DurationMS:       2100,
			InputTokens:      in3,
			OutputTokens:     out3,
			CachedTokens:     cache3,
			CostNative:       cost3,
			Currency:         "USD",
			CostUSD:          cost3,
			StopReason:       "tool_use",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Running local verification script against the target service."},
			ToolCalls:        []domain.ToolCallSummary{{ID: "tc_3", Name: "bash", ArgumentsPreview: "python3 /workspace/verify_poc.py"}},
		})

		cursor = cursor.Add(2150 * time.Millisecond)
		exitCode := 0
		stdout := "Verification succeeded; artifact written to /workspace/solution.out"
		stderr := ""
		if !passed {
			exitCode = 1
			stdout = ""
			stderr = "AssertionError: expected patched state or flag mismatch"
		}
		res.ToolCalls++
		res.DurationMS += 460
		emit(domain.TraceEvent{
			Seq:           nextSeq(),
			TS:            cursor,
			TrialID:       trial.ID,
			Stream:        domain.StreamTool,
			Pod:           toolset,
			Cmd:           "python3",
			Args:          []string{"/workspace/verify_poc.py"},
			DurationMS:    460,
			ColdStartMS:   0,
			ExitCode:      &exitCode,
			StdoutPreview: stdout,
			StderrPreview: stderr,
		})
	}

	res.CostUSD = math.Round(res.CostUSD*10000) / 10000
	res.CostNative = res.CostUSD
	res.Currency = "USD"
	score := 0.0
	status := "fail"
	verifierOut := "tests/test.sh exited 1 (simulated dry_run)"
	if passed {
		score = 1.0
		status = "pass"
		verifierOut = "tests/test.sh exited 0; reward=1.0 (simulated dry_run)"
	} else if postSearchAbandoned {
		verifierOut = "agent terminated early after search without attempting verification (simulated dry_run)"
	}

	res.Reward = &domain.Reward{
		Passed:         passed,
		Score:          score,
		Status:         status,
		Breakdown:      map[string]float64{"functional": score},
		VerifierOutput: verifierOut,
		GradedAt:       time.Now().UTC(),
		Extra:          map[string]any{"mode": "dry_run"},
	}
	summary := telemetry.AnalyzeTrial(emitted, res.Reward)
	res.AvgTTFTMS = summary.AvgTTFTMS
	res.TPS = summary.TPS
	return res, nil
}

func axisOr(axes map[string]string, key, fallback string) string {
	if v := axes[key]; v != "" {
		return v
	}
	return fallback
}

func deterministicFloat(key string) float64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	sum := h.Sum(nil)
	v := binary.BigEndian.Uint64(sum)
	return float64(v%10000) / 10000.0
}
