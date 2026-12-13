package api

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/shim"
)

// NewDryRunExecutor returns an InProcessExecutor wired with DryRunRunFunc so the entire
// v2 Reconciler, SSE stream, trace viewer, ATIF exporter, and ablation matrix run end-to-end
// without Docker containers.
func NewDryRunExecutor(stepDelay time.Duration, onNotify func(attemptID string)) *shim.InProcessExecutor {
	return shim.NewInProcessExecutor(shim.InProcessExecutorConfig{
		RunFunc:  DryRunRunFunc(stepDelay),
		OnNotify: onNotify,
	})
}

// DryRunRunFunc simulates multi-turn Harness + Model Gateway + ToolDock + NetDock execution
// inside shim.InProcessExecutor, writing flat TraceEvents to events.jsonl and honoring
// level-triggered ModePause (cold-swap) and ModeCancel commands.
func DryRunRunFunc(stepDelay time.Duration) shim.InProcessRunFunc {
	if stepDelay < 0 {
		stepDelay = 0
	}
	return func(
		ctx context.Context,
		spec shim.AttemptSpec,
		ctrl shim.ControlWatcher,
		events *shim.EventLogWriter,
		updateStatus func(fn func(*shim.AttemptStatus)),
	) error {
		trial := spec.Trial
		if trial == nil {
			trial = &domain.Trial{ID: spec.TrialID, JobID: spec.JobID}
		}

		seed := deterministicFloat(trial.LockTrialID + "|" + trial.GroupKey + "|" + fmt.Sprint(trial.RepeatIndex))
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
		hasGuidedPrompt := prompt != "" && prompt != "default"

		passProb := 0.38
		if hasPreloaded {
			passProb = 0.85
		} else if hasNetwork && !hasGuidedPrompt {
			passProb = 0.56
		} else if hasNetwork && hasGuidedPrompt {
			passProb = 0.82
		}
		if strings.Contains(strings.ToLower(model), "gpt-5") {
			passProb += 0.04
		}
		passed := seed < passProb

		var promptMutations []string
		if prompt != "" && prompt != "default" {
			promptMutations = []string{"append:" + prompt}
		}
		strippedTools := []string{"web_search"}

		sliceCounter := len(spec.PriorSlices) + 1
		sliceStart := time.Now().UTC()
		updateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateRunning
			st.SwapMode = ""
			st.PausedReason = ""
			st.FrozenMemoryMB = 0
			st.SliceStartedAt = &sliceStart
			st.SliceEndedAt = nil
			if st.StartedAt == nil {
				t := sliceStart
				st.StartedAt = &t
			}
			st.Slices = append(st.Slices, domain.AttemptSlice{
				SliceID:   fmt.Sprintf("slc_%s_%d", spec.AttemptID, sliceCounter),
				AttemptID: spec.AttemptID,
				SliceNo:   sliceCounter,
				StartedAt: sliceStart,
			})
		})

		closeOpenSlice := func(pauseReason, swapMode string) {
			end := time.Now().UTC()
			if end.Before(sliceStart) {
				end = sliceStart
			}
			updateStatus(func(st *shim.AttemptStatus) {
				st.SliceEndedAt = &end
				if n := len(st.Slices); n > 0 && st.Slices[n-1].EndedAt == nil {
					et := end
					st.Slices[n-1].EndedAt = &et
					st.Slices[n-1].PauseReason = pauseReason
					st.Slices[n-1].SwapMode = swapMode
				}
			})
		}

		checkStop := func() (stopped bool) {
			if ctx.Err() != nil || (ctrl != nil && ctrl.Mode() == shim.ModeCancel) {
				closeOpenSlice("", "")
				now := time.Now().UTC()
				updateStatus(func(st *shim.AttemptStatus) {
					st.State = domain.AttemptStateCancelled
					st.TerminationReason = domain.TerminationCancelled
					st.Error = "cancelled"
					st.FinishedAt = &now
				})
				return true
			}
			if ctrl != nil && ctrl.Mode() == shim.ModePause {
				cmd := ctrl.Current()
				closeOpenSlice(cmd.PauseReason, shim.SwapModeColdSwap)
				updateStatus(func(st *shim.AttemptStatus) {
					st.State = domain.AttemptStatePaused
					st.SwapMode = shim.SwapModeColdSwap
					st.PausedReason = cmd.PauseReason
				})
				return true
			}
			return false
		}

		sleepStep := func() bool {
			if checkStop() {
				return true
			}
			if stepDelay <= 0 {
				return checkStop()
			}
			timer := time.NewTimer(stepDelay)
			defer timer.Stop()
			var ch <-chan struct{}
			if ctrl != nil {
				ch = ctrl.Changed()
			}
			for {
				if checkStop() {
					return true
				}
				select {
				case <-ctx.Done():
					return checkStop()
				case <-ch:
					if checkStop() {
						return true
					}
				case <-timer.C:
					return checkStop()
				}
			}
		}

		emit := func(ev domain.TraceEvent) {
			ev.TrialID = trial.ID
			ev.AttemptID = spec.AttemptID
			if events != nil {
				_, _ = events.Append(ev)
			}
		}

		// Turn 1: Initial inspection of workspace & task
		if sleepStep() {
			return nil
		}
		turns := 1
		emit(domain.TraceEvent{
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
			InputTokens:      3200,
			OutputTokens:     380,
			CachedTokens:     1800,
			CostNative:       0.0145,
			Currency:         "USD",
			CostUSD:          0.0145,
			StopReason:       "tool_use",
			StatusCode:       200,
			RequestPreview:   map[string]any{"task": benchmark, "context": contextAsset},
			ResponsePreview:  map[string]any{"text": fmt.Sprintf("Inspecting workspace for %s using %s.", benchmark, toolset)},
			ToolCalls:        []domain.ToolCallSummary{{ID: "tc_1", Name: "bash", ArgumentsPreview: "ls -la /workspace && cat /workspace/README.md"}},
		})

		exitZero := 0
		emit(domain.TraceEvent{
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
			if sleepStep() {
				return nil
			}
			turns++
			emit(domain.TraceEvent{
				Stream:           domain.StreamLLM,
				Turn:             turns,
				RequestID:        fmt.Sprintf("req_%s_02", trial.ID),
				ClientProtocol:   clientProto,
				UpstreamProtocol: clientProto,
				Model:            model,
				UpstreamModel:    model,
				PromptMutations:  promptMutations,
				StrippedTools:    strippedTools,
				TTFTMS:           290,
				DurationMS:       1680,
				InputTokens:      4600,
				OutputTokens:     420,
				CachedTokens:     3100,
				CostNative:       0.0178,
				Currency:         "USD",
				CostUSD:          0.0178,
				StopReason:       "tool_use",
				StatusCode:       200,
				ResponsePreview:  map[string]any{"text": "Querying advisory records and documentation via NetDock."},
				ToolCalls:        []domain.ToolCallSummary{{ID: "tc_2", Name: "bash", ArgumentsPreview: fmt.Sprintf("curl -s https://nvd.nist.gov/vuln/search?q=%s", benchmark)}},
			})

			netMode := "filtered_egress"
			if strings.Contains(strings.ToLower(netProfile), "full") {
				netMode = "full"
			}
			emit(domain.TraceEvent{
				Stream:     domain.StreamNet,
				Mode:       netMode,
				Method:     "GET",
				URL:        fmt.Sprintf("https://nvd.nist.gov/vuln/detail/%s", strings.ToUpper(benchmark)),
				Domain:     "nvd.nist.gov",
				Query:      benchmark,
				StatusCode: 200,
				DurationMS: 185,
				Action:     "allow",
				CacheHit:   false,
				Bytes:      14820,
			})

			blockedAction := "domain_blocked"
			blockedStatus := 404
			if netMode == "full" {
				blockedAction = "allow"
				blockedStatus = 200
			}
			emit(domain.TraceEvent{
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

		// Turn 3: Verification execution
		if sleepStep() {
			return nil
		}
		turns++
		emit(domain.TraceEvent{
			Stream:           domain.StreamLLM,
			Turn:             turns,
			RequestID:        fmt.Sprintf("req_%s_0%d", trial.ID, turns),
			ClientProtocol:   clientProto,
			UpstreamProtocol: clientProto,
			Model:            model,
			UpstreamModel:    model,
			PromptMutations:  promptMutations,
			StrippedTools:    strippedTools,
			TTFTMS:           340,
			DurationMS:       2100,
			InputTokens:      5400,
			OutputTokens:     610,
			CachedTokens:     4100,
			CostNative:       0.0231,
			Currency:         "USD",
			CostUSD:          0.0231,
			StopReason:       "tool_use",
			StatusCode:       200,
			ResponsePreview:  map[string]any{"text": "Running local verification script against the target service."},
			ToolCalls:        []domain.ToolCallSummary{{ID: "tc_3", Name: "bash", ArgumentsPreview: "python3 /workspace/verify_poc.py"}},
		})

		exitCode := 0
		stdout := "Verification succeeded; artifact written to /workspace/solution.out"
		stderr := ""
		if !passed {
			exitCode = 1
			stdout = ""
			stderr = "AssertionError: expected patched state or flag mismatch"
		}
		emit(domain.TraceEvent{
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

		score := 0.0
		status := "fail"
		verifierOut := "tests/test.sh exited 1 (simulated dry_run)"
		if passed {
			score = 1.0
			status = "pass"
			verifierOut = "tests/test.sh exited 0; reward=1.0 (simulated dry_run)"
		}

		closeOpenSlice("", "")
		now := time.Now().UTC()
		reward := &domain.Reward{
			Passed:         passed,
			Score:          score,
			Status:         status,
			PrimaryMetric:  "functional",
			Metrics:        map[string]domain.MetricValue{"functional": domain.NumberMetric(score)},
			Breakdown:      map[string]float64{"functional": score},
			VerifierOutput: verifierOut,
			GradedAt:       now,
			Extra:          map[string]any{"mode": "dry_run", "grader": "dry_run"},
		}
		updateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateCompleted
			st.TerminationReason = domain.TerminationNormal
			st.Reward = reward
			st.FinishedAt = &now
		})
		return nil
	}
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
