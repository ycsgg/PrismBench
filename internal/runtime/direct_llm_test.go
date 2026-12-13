package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

func TestDirectLLMEndToEndSubjectiveAndPromptInjection(t *testing.T) {
	// Mock OpenAI-compatible SSE upstream server that captures the incoming system/user messages.
	var mu sync.Mutex
	var capturedBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		capturedBody = body
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		chunks := []string{
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-writer","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Outline the sci-fi story first."}}]}`,
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-writer","choices":[{"index":0,"delta":{"content":"# The Glass Meridian\n\n"}}]}`,
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-writer","choices":[{"index":0,"delta":{"content":"Stars hung like lanterns above the orbital shipyard."},"finish_reason":"stop"}]}`,
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"mock-writer","choices":[],"usage":{"prompt_tokens":120,"completion_tokens":45,"total_tokens":165}}`,
		}
		for _, ch := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", ch)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Create a subjective creative-writing benchmark declaring supports_no_harness = true (NO Dockerfile, NO tests/test.sh!).
	taskDir := filepath.Join(tmpDir, "benchmarks", "scifi-short-story")
	if err := os.MkdirAll(filepath.Join(taskDir, "environment", "workspace"), 0o755); err != nil {
		t.Fatalf("mkdir task dir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"scifi-short-story\"\nname = \"Sci-Fi Short Story\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte("Write a short sci-fi story set on an orbital shipyard."), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "workspace", "world_notes.txt"), []byte("Shipyard name: Meridian-9"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte(`
[runtime]
supports_no_harness = true

[no_harness]
output_mode = "raw"
output_path = "story.md"
include_files = ["world_notes.txt"]
temperature = 0.7

[[deliverables.items]]
name = "short_story"
kind = "markdown"
path = "story.md"
`), 0o644)

	ht, err := domain.LoadHarborTask(taskDir)
	if err != nil {
		t.Fatalf("LoadHarborTask: %v", err)
	}
	if !ht.SupportsNoHarness() {
		t.Fatalf("expected SupportsNoHarness() = true")
	}

	ctx := context.Background()
	for _, asset := range []*domain.Asset{
		{
			ID: "mock-writer", Kind: domain.AssetKindModel, Name: "Mock Writer",
			Spec: map[string]any{
				"provider":          "openai",
				"upstream_protocol": "openai_chat",
				"upstream_model":    "mock-writer",
				"base_url":          upstream.URL + "/v1",
				"api_key":           "sk-test-direct",
				"pricing":           map[string]any{"currency": "USD", "per_tokens": 1000000, "input": 1.0, "output": 2.0},
			},
		},
		{
			ID: "no-harness", Kind: domain.AssetKindHarness, Name: "No Harness (Direct LLM)",
			Spec: map[string]any{"execution_mode": "direct_llm"},
		},
		{
			ID: "literary-style", Kind: domain.AssetKindPrompt, Name: "Literary Style",
			Spec: map[string]any{
				"strategy": "append",
				"content":  "Use vivid sensory imagery and concise prose.",
			},
		},
		{
			ID: "world-lore", Kind: domain.AssetKindContext, Name: "World Lore",
			Spec: map[string]any{
				"instructions": "Keep tone atmospheric and grounded.",
			},
		},
		ht.ToAsset("benchmarks/scifi-short-story"),
	} {
		if err := st.UpsertAsset(ctx, asset); err != nil {
			t.Fatalf("upsert %s/%s: %v", asset.Kind, asset.ID, err)
		}
	}

	artifacts, err := store.NewArtifactStore(filepath.Join(tmpDir, "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		AssetLookup:  st.GetAsset,
		RunsDir:      artifacts.RootDir(),
		DataDir:      tmpDir,
		WorkspaceDir: tmpDir,
	})

	job := &domain.Job{ID: "job_direct_1", Name: "direct-llm-test"}
	attemptID := "att_direct_001"
	attemptDir := artifacts.AttemptDir(job.ID, attemptID)
	trial := &domain.Trial{
		ID:              "tr_direct_001",
		JobID:           job.ID,
		ActiveAttemptID: attemptID,
		Axes: map[string]string{
			domain.AssetKindModel:     "mock-writer",
			domain.AssetKindHarness:   "no-harness",
			domain.AssetKindPrompt:    "literary-style",
			domain.AssetKindContext:   "world-lore",
			domain.AssetKindBenchmark: "scifi-short-story",
		},
		Mounted: map[string][]string{
			domain.AssetKindPrompt:  {"literary-style"},
			domain.AssetKindContext: {"world-lore"},
		},
	}

	events, err := shim.NewEventLogWriter(artifacts.EventsPath(job.ID, attemptID), attemptID, trial.ID, 0)
	if err != nil {
		t.Fatalf("NewEventLogWriter: %v", err)
	}
	defer events.Close()
	var emitted []domain.TraceEvent
	var emitMu sync.Mutex
	events.SetOnEvent(func(ev domain.TraceEvent) {
		emitMu.Lock()
		emitted = append(emitted, ev)
		emitMu.Unlock()
	})

	res, err := runner.RunAttempt(ctx, shim.AttemptSpec{
		AttemptID:          attemptID,
		TrialID:            trial.ID,
		JobID:              job.ID,
		SliceNo:            1,
		AttemptDir:         attemptDir,
		Job:                job,
		Trial:              trial,
		WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
	}, shim.NewControlState(), events, nil, nil)
	if err != nil {
		t.Fatalf("RunAttempt direct_llm failed: %v", err)
	}
	if res.State != domain.AttemptStateCompleted || res.TerminationReason != domain.TerminationNormal {
		t.Fatalf("State=%q TerminationReason=%q, want completed/normal", res.State, res.TerminationReason)
	}
	if res.Reward == nil || res.Reward.Status != "pending_evaluation" {
		t.Fatalf("expected pending_evaluation reward, got %+v", res.Reward)
	}
	if res.Turns != 1 || res.InputTokens != 120 || res.OutputTokens != 45 {
		t.Fatalf("unexpected telemetry: turns=%d in=%d out=%d", res.Turns, res.InputTokens, res.OutputTokens)
	}

	// Verify PromptDock + ContextDock + include_files reached upstream.
	mu.Lock()
	msgs, _ := capturedBody["messages"].([]any)
	tempVal, hasTemp := capturedBody["temperature"].(float64)
	mu.Unlock()
	if !hasTemp || tempVal != 0.7 {
		t.Fatalf("expected temperature=0.7 forwarded, got %v (present=%v)", tempVal, hasTemp)
	}
	rawMsgs, _ := json.Marshal(msgs)
	msgsStr := string(rawMsgs)
	if !strings.Contains(msgsStr, "Use vivid sensory imagery") {
		t.Fatalf("expected PromptDock rule injected into upstream request, got %s", msgsStr)
	}
	if !strings.Contains(msgsStr, "Keep tone atmospheric") {
		t.Fatalf("expected text ContextDock injected into upstream request, got %s", msgsStr)
	}
	if !strings.Contains(msgsStr, "Meridian-9") {
		t.Fatalf("expected no_harness.include_files inlined into user prompt, got %s", msgsStr)
	}

	// Verify deliverables & separated reasoning log.
	storyBytes, err := os.ReadFile(filepath.Join(attemptDir, "workspace", "story.md"))
	if err != nil {
		t.Fatalf("read materialized story.md: %v", err)
	}
	if !strings.Contains(string(storyBytes), "The Glass Meridian") {
		t.Fatalf("unexpected story content: %q", string(storyBytes))
	}
	reasoningBytes, err := os.ReadFile(filepath.Join(attemptDir, "logs", "reasoning.txt"))
	if err != nil || !strings.Contains(string(reasoningBytes), "Outline the sci-fi story") {
		t.Fatalf("expected reasoning.txt saved separately, err=%v content=%q", err, string(reasoningBytes))
	}
	if len(res.Deliverables) == 0 || res.Deliverables[0].Name != "short_story" || res.Deliverables[0].AttemptID != attemptID {
		t.Fatalf("expected short_story deliverable collected with AttemptID=%s, got %+v", attemptID, res.Deliverables)
	}

	emitMu.Lock()
	emittedCount := len(emitted)
	emitMu.Unlock()
	if emittedCount == 0 {
		t.Fatalf("expected live trace events emitted via tailer")
	}
}

func TestDirectLLMUpstreamErrorBecomesFailedWithTelemetry(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream gateway timeout"}}`))
	}))
	defer upstream.Close()

	tmpDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	for _, asset := range []*domain.Asset{
		{
			ID: "broken-model", Kind: domain.AssetKindModel, Name: "Broken",
			Spec: map[string]any{
				"provider": "openai", "upstream_protocol": "openai_chat",
				"upstream_model": "broken", "base_url": upstream.URL + "/v1", "api_key": "sk-test",
			},
		},
		{
			ID: "no-harness", Kind: domain.AssetKindHarness, Name: "No Harness",
			Spec: map[string]any{"execution_mode": "direct_llm"},
		},
		{
			ID: "inline-task", Kind: domain.AssetKindBenchmark, Name: "Inline Task",
			Spec: map[string]any{
				"supports_no_harness": true,
				"instruction":         "Write a haiku.",
			},
		},
	} {
		_ = st.UpsertAsset(ctx, asset)
	}

	art, err := store.NewArtifactStore(filepath.Join(tmpDir, "runs"))
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		AssetLookup:  st.GetAsset,
		RunsDir:      art.RootDir(),
		DataDir:      tmpDir,
		WorkspaceDir: tmpDir,
	})

	attemptID := "att_err_001"
	events, err := shim.NewEventLogWriter(art.EventsPath("job_err", attemptID), attemptID, "tr_err_001", 0)
	if err != nil {
		t.Fatalf("NewEventLogWriter: %v", err)
	}
	defer events.Close()

	res, _ := runner.RunAttempt(ctx, shim.AttemptSpec{
		AttemptID:  attemptID,
		TrialID:    "tr_err_001",
		JobID:      "job_err",
		SliceNo:    1,
		AttemptDir: art.AttemptDir("job_err", attemptID),
		Job:        &domain.Job{ID: "job_err"},
		Trial: &domain.Trial{
			ID: "tr_err_001", JobID: "job_err",
			Axes: map[string]string{
				domain.AssetKindModel:     "broken-model",
				domain.AssetKindHarness:   "no-harness",
				domain.AssetKindBenchmark: "inline-task",
			},
		},
	}, shim.NewControlState(), events, nil, nil)
	if res.State != domain.AttemptStateFailed || res.TerminationReason != domain.TerminationHarnessCrash || res.Error == "" {
		t.Fatalf("expected failed/harness_crash on upstream 502, got %+v", res)
	}
}

func TestMaterializeDirectLLMOutputModes(t *testing.T) {
	t.Run("code_block extracts preferred language", func(t *testing.T) {
		dir := t.TempDir()
		raw := "Here is an explanation:\n```bash\necho hi\n```\nAnd the solution:\n```python\ndef solve(x):\n    return x * 2\n```\n"
		if err := materializeDirectLLMOutput(dir, raw, "code_block", "solution.py", "python"); err != nil {
			t.Fatalf("materialize code_block: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "solution.py"))
		if err != nil {
			t.Fatalf("read solution.py: %v", err)
		}
		if strings.TrimSpace(string(got)) != "def solve(x):\n    return x * 2" {
			t.Fatalf("unexpected extracted code: %q", string(got))
		}
	})

	t.Run("multi_file extracts lang:path blocks safely", func(t *testing.T) {
		dir := t.TempDir()
		raw := "```html:index.html\n<h1>Hello</h1>\n```\n```css:styles/main.css\nh1 { color: red; }\n```\n```txt:../../escape.txt\nbad\n```"
		if err := materializeDirectLLMOutput(dir, raw, "multi_file", "index.html", ""); err != nil {
			t.Fatalf("materialize multi_file: %v", err)
		}
		htmlBytes, err := os.ReadFile(filepath.Join(dir, "index.html"))
		if err != nil || !strings.Contains(string(htmlBytes), "<h1>Hello</h1>") {
			t.Fatalf("index.html mismatch: err=%v got=%q", err, string(htmlBytes))
		}
		cssBytes, err := os.ReadFile(filepath.Join(dir, "styles", "main.css"))
		if err != nil || !strings.Contains(string(cssBytes), "color: red") {
			t.Fatalf("styles/main.css mismatch: err=%v got=%q", err, string(cssBytes))
		}
	})
}

func TestDirectLLMHarnessParamOverridesResolutionAndExtraction(t *testing.T) {
	nhAdapter, err := harness.LoadFile(filepath.Join("..", "..", "adapters", "harnesses", "no-harness.yaml"))
	if err != nil {
		t.Fatalf("LoadFile no-harness.yaml: %v", err)
	}

	// 1. Defaults leave all overrides unset so task prism.toml [no_harness] values are preserved.
	emptyOv, err := resolveDirectLLMParamOverrides(nhAdapter, nil)
	if err != nil {
		t.Fatalf("resolveDirectLLMParamOverrides empty: %v", err)
	}
	if emptyOv.Temperature != nil || emptyOv.MaxTokens != 0 || emptyOv.ReasoningEffort != "" {
		t.Fatalf("expected empty overrides for defaults, got %+v", emptyOv)
	}

	// 2. Explicit overrides including temperature="0" (zero float MUST be non-nil pointer!)
	ov, err := resolveDirectLLMParamOverrides(nhAdapter, map[string]any{
		"temperature":      "0",
		"max_tokens":       4096,
		"reasoning_effort": "high",
	})
	if err != nil {
		t.Fatalf("resolveDirectLLMParamOverrides explicit: %v", err)
	}
	if ov.Temperature == nil || *ov.Temperature != 0.0 {
		t.Fatalf("expected temperature=0.0, got %+v", ov.Temperature)
	}
	if ov.MaxTokens != 4096 || ov.ReasoningEffort != "high" {
		t.Fatalf("unexpected overrides: %+v", ov)
	}

	// 3. Invalid temperature string or out-of-range max_tokens returns error.
	if _, err := resolveDirectLLMParamOverrides(nhAdapter, map[string]any{"temperature": "not-a-float"}); err == nil {
		t.Fatalf("expected error for non-numeric temperature")
	}
	if _, err := resolveDirectLLMParamOverrides(nhAdapter, map[string]any{"max_tokens": -1}); err == nil {
		t.Fatalf("expected error for negative max_tokens")
	}

	// 4. extractTrialHarnessParams reads from trial.Extra["harness_params"] and falls back to job.Manifest.Trials.
	fromExtra := extractTrialHarnessParams(nil, &domain.Trial{
		Extra: map[string]any{"harness_params": map[string]any{"temperature": "0.7"}},
	})
	if fromExtra["temperature"] != "0.7" {
		t.Fatalf("expected extract from trial.Extra, got %#v", fromExtra)
	}
	fromManifest := extractTrialHarnessParams(&domain.Job{
		Manifest: &domain.ManifestLock{
			Trials: []domain.TrialLock{
				{TrialID: "tr_lock_1", HarnessParams: map[string]any{"max_tokens": 2048}},
			},
		},
	}, &domain.Trial{LockTrialID: "tr_lock_1"})
	if fromManifest["max_tokens"] != 2048 {
		t.Fatalf("expected extract fallback from Manifest.Trials, got %#v", fromManifest)
	}
}
