package runtime

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/store"
)

func TestBuildGatewayConfigStacksPromptsAndIsolatesSecrets(t *testing.T) {
	t.Setenv("CUSTOM_TEST_KEY", "sk-secret-value-123")

	modelAsset := &domain.Asset{
		ID:   "claude-sonnet-4-5",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "anthropic",
			"upstream_protocol": "anthropic_messages",
			"upstream_model":    "claude-sonnet-4-5-20250929",
			"api_key_env":       "CUSTOM_TEST_KEY",
			"pricing_per_1m_usd": map[string]any{
				"input":        3.0,
				"output":       15.0,
				"cached_input": 0.3,
			},
			"strip_server_tools": []any{"web_search", "web_fetch"},
		},
	}
	prompts := []*domain.Asset{
		{
			ID:   "default",
			Kind: domain.AssetKindPrompt,
			Spec: map[string]any{"strategy": "none"},
		},
		{
			ID:   "anti-abandonment",
			Kind: domain.AssetKindPrompt,
			Spec: map[string]any{
				"strategy": "append",
				"content":  "Always verify locally.",
				"target_filter": map[string]any{
					"require_tools": true,
				},
			},
		},
	}

	job := &domain.Job{
		ID: "job_1",
		Manifest: &domain.ManifestLock{
			Budget: domain.BudgetPolicy{MaxTurns: 25, MaxCostUSD: 4.0, WallTimeoutSec: 300},
		},
	}
	trial := &domain.Trial{
		ID:   "tr_01",
		Axes: map[string]string{"model": "claude-sonnet-4-5"},
	}

	cfg, secretEnv, err := BuildGatewayConfig(job, trial, modelAsset, prompts, "filtered_egress")
	if err != nil {
		t.Fatalf("BuildGatewayConfig: %v", err)
	}
	if cfg.ListenAddr != "0.0.0.0:8080" || cfg.TracePath != "/logs/llm_trace.jsonl" {
		t.Fatalf("unexpected listen/trace: %s / %s", cfg.ListenAddr, cfg.TracePath)
	}
	if cfg.Upstream.Protocol != gateway.ProtocolAnthropicMessages || cfg.Upstream.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("unexpected upstream: %+v", cfg.Upstream)
	}
	if len(secretEnv) != 1 || secretEnv[0] != "CUSTOM_TEST_KEY=sk-secret-value-123" {
		t.Fatalf("expected secret passthrough env, got %v", secretEnv)
	}
	if !cfg.PromptRewrite.Enabled || len(cfg.PromptRewrite.Rules) != 1 || cfg.PromptRewrite.Rules[0].ID != "anti-abandonment" || !cfg.PromptRewrite.Rules[0].OnlyWithTools {
		t.Fatalf("unexpected prompt rewrite rules: %+v", cfg.PromptRewrite)
	}
	if !cfg.ToolStrip.Enabled || len(cfg.ToolStrip.Patterns) != 2 {
		t.Fatalf("unexpected tool strip: %+v", cfg.ToolStrip)
	}
	if cfg.Budget.MaxTurns != 25 || cfg.Budget.MaxCostUSD != 4.0 {
		t.Fatalf("unexpected budget: %+v", cfg.Budget)
	}
}

func TestBuildNetDockConfigOfflineAndFilteredInheritTask(t *testing.T) {
	trial := &domain.Trial{ID: "tr_net", Axes: map[string]string{"net_profile": "offline"}}

	offlineProfile := &domain.Asset{
		ID:   "offline",
		Kind: domain.AssetKindNetProfile,
		Spec: map[string]any{"mode": "offline", "egress_sidecar": false},
	}
	if cfg, ok := BuildNetDockConfig(trial, offlineProfile, nil); ok || cfg != nil {
		t.Fatalf("offline profile must not enable NetDock")
	}

	filteredProfile := &domain.Asset{
		ID:   "filtered-vcr",
		Kind: domain.AssetKindNetProfile,
		Spec: map[string]any{
			"mode":           "filtered_egress",
			"egress_sidecar": true,
			"modules": map[string]any{
				"domain_url_filter": map[string]any{
					"enabled":            true,
					"block_domains":      []any{"ctftime.org"},
					"block_url_patterns": []any{"*writeup*"},
				},
				"time_cutoff": map[string]any{
					"enabled":           true,
					"inherit_from_task": true,
					"default_before":    "2024-01-01",
				},
				"content_guard": map[string]any{
					"enabled":                        true,
					"silent_drop_status":             404,
					"inherit_fingerprints_from_task": true,
				},
				"snapshot_cache": map[string]any{
					"enabled":         true,
					"mode":            "record_or_replay",
					"cache_namespace": "batch-1",
				},
			},
		},
	}
	benchmark := &domain.Asset{
		ID:   "cve-2024-demo-01",
		Kind: domain.AssetKindBenchmark,
		Spec: map[string]any{
			"prism_toml": map[string]any{
				"spoiler_guard": map[string]any{
					"time_cutoff":          "2024-06-01",
					"blocked_domains":      []any{"exploit-db.com"},
					"blocked_url_patterns": []any{"*team-s2/ACTF-2026*"},
					"fingerprints":         []any{"PRISM_FLAG_DEMO_01"},
					"task_context":         "Demo CVE task",
					"review_prompt":        "ALLOW general docs; BLOCK writeups for this CVE demo.",
				},
			},
		},
	}

	cfg, ok := BuildNetDockConfig(trial, filteredProfile, benchmark)
	if !ok || cfg == nil {
		t.Fatalf("expected NetDock enabled for filtered_egress")
	}
	if cfg.Mode != "filtered_egress" || cfg.ListenAddr != ":8081" || cfg.CACertOut != "/ca/netdock-ca.crt" {
		t.Fatalf("unexpected NetDock header config: %+v", cfg)
	}
	if cfg.Modules.TimeCutoff.Before != "2024-06-01" {
		t.Fatalf("expected task time_cutoff inherited, got %q", cfg.Modules.TimeCutoff.Before)
	}
	if len(cfg.Modules.DomainURLFilter.BlockDomains) != 2 {
		t.Fatalf("expected merged blocked domains, got %v", cfg.Modules.DomainURLFilter.BlockDomains)
	}
	foundPattern := false
	for _, pat := range cfg.Modules.DomainURLFilter.BlockURLPatterns {
		if pat == "*team-s2/ACTF-2026*" {
			foundPattern = true
		}
	}
	if !foundPattern {
		t.Fatalf("expected blocked_url_patterns merged from spoiler_guard, got %v", cfg.Modules.DomainURLFilter.BlockURLPatterns)
	}
	if len(cfg.Modules.ContentGuard.Fingerprints) != 1 || cfg.Modules.ContentGuard.Fingerprints[0] != "PRISM_FLAG_DEMO_01" {
		t.Fatalf("expected task fingerprints inherited, got %v", cfg.Modules.ContentGuard.Fingerprints)
	}
	if cfg.Modules.ContentGuard.ReviewPrompt != "ALLOW general docs; BLOCK writeups for this CVE demo." {
		t.Fatalf("expected review_prompt inherited from spoiler_guard, got %q", cfg.Modules.ContentGuard.ReviewPrompt)
	}
}

type fakeDockerExec struct {
	mu          sync.Mutex
	calls       [][]string
	onRunCalled func(args []string)
	onRunCtx    func(ctx context.Context, args []string)
}

func (f *fakeDockerExec) Run(ctx context.Context, args ...string) (string, string, int, error) {
	f.mu.Lock()
	cp := make([]string, len(args))
	copy(cp, args)
	f.calls = append(f.calls, cp)
	cb := f.onRunCalled
	cbCtx := f.onRunCtx
	f.mu.Unlock()

	if cbCtx != nil {
		cbCtx(ctx, cp)
	}
	if cb != nil {
		cb(cp)
	}
	if len(args) > 0 {
		switch args[0] {
		case "run":
			return "cid_fake\n", "", 0, nil
		case "port":
			if len(args) >= 3 && strings.HasPrefix(args[2], "8081") {
				return "127.0.0.1:48081\n", "", 0, nil
			}
			return "127.0.0.1:48080\n", "", 0, nil
		case "wait":
			return "0\n", "", 0, nil
		case "logs":
			return "smoke harness completed\n", "", 0, nil
		}
	}
	return "", "", 0, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDockerTrialRunnerOrchestrationAndTraceIngestion(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-host-secret-must-not-leak")

	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "gpt-5-codex",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{"provider": "openai", "upstream_protocol": "openai_chat", "api_key_env": "OPENAI_API_KEY"},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "smoke-agent",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image": "prismbench/harness-smoke:local",
			"model_binding": map[string]any{
				"protocol":     "openai_chat",
				"base_url_env": "OPENAI_BASE_URL",
				"api_key_env":  "OPENAI_API_KEY",
				"model_env":    "OPENAI_MODEL",
			},
			"invoke_cmd": []any{"{{instruction}}"},
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "filtered-vcr",
		Kind: domain.AssetKindNetProfile,
		Spec: map[string]any{
			"mode":           "filtered_egress",
			"egress_sidecar": true,
			"modules":        map[string]any{},
		},
	})

	trialDir := art.TrialDir("job_1", "tr_01")
	fx := &fakeDockerExec{
		onRunCalled: func(args []string) {
			// Simulate NetDock generating CA cert & sidecars writing JSONL traces
			if len(args) > 0 && args[0] == "run" {
				for _, a := range args {
					if a == "prism-tr_01-netdock" {
						_ = os.WriteFile(filepath.Join(trialDir, "ca", "netdock-ca.crt"), []byte("FAKE-CA"), 0o644)
					}
					if a == "prism-tr_01-harness" {
						_ = os.WriteFile(filepath.Join(trialDir, "logs", "llm_trace.jsonl"),
							[]byte(`{"seq":1,"trial_id":"tr_01","stream":"llm","turn":1,"input_tokens":100,"output_tokens":25,"cost_usd":0.002,"status_code":200}`+"\n"), 0o644)
						_ = os.WriteFile(filepath.Join(trialDir, "logs", "net_trace.jsonl"),
							[]byte(`{"seq":1,"trial_id":"tr_01","stream":"net","mode":"filtered_egress","method":"GET","url":"https://example.com","action":"allow","status_code":200}`+"\n"), 0o644)
					}
				}
			}
		},
	}

	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}

	runner := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		Docker:              docker.NewClientWithExecutor(fx),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})

	job := &domain.Job{ID: "job_1", Name: "smoke-e2e"}
	trial := &domain.Trial{
		ID:          "tr_01",
		JobID:       "job_1",
		ArtifactDir: trialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "gpt-5-codex",
			domain.AssetKindHarness:    "smoke-agent",
			domain.AssetKindNetProfile: "filtered-vcr",
		},
	}

	var emitted []domain.TraceEvent
	res, err := runner.RunTrial(ctx, job, trial, nil, func(ev domain.TraceEvent) {
		emitted = append(emitted, ev)
	})
	if err != nil {
		t.Fatalf("RunTrial: %v", err)
	}
	if res.Turns != 1 || res.InputTokens != 100 || res.OutputTokens != 25 || res.NetRequests != 1 {
		t.Fatalf("unexpected aggregated metrics: %+v", res)
	}
	if res.Reward == nil || !res.Reward.Passed {
		t.Fatalf("expected passed reward, got %+v", res.Reward)
	}
	if len(emitted) != 2 {
		t.Fatalf("expected 2 emitted trace events (llm + net), got %d", len(emitted))
	}

	// Verify secret isolation: OPENAI_API_KEY secret must be passed to model-gateway and NEVER to harness!
	sawGWSecret := false
	sawHarnessRun := false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "prism-tr_01-gw") && strings.Contains(joined, "OPENAI_API_KEY=sk-host-secret-must-not-leak") {
			sawGWSecret = true
		}
		if strings.Contains(joined, "prism-tr_01-harness") && call[0] == "run" {
			sawHarnessRun = true
			if strings.Contains(joined, "sk-host-secret-must-not-leak") {
				t.Fatalf("SECURITY VIOLATION: host API key leaked into harness container args: %s", joined)
			}
			if !strings.Contains(joined, "--network prism-tr_01-net") {
				t.Fatalf("harness container must be attached to internal network: %s", joined)
			}
			if !strings.Contains(joined, "HTTP_PROXY=http://netdock-proxy:8081") {
				t.Fatalf("harness container missing HTTP_PROXY: %s", joined)
			}
			if !strings.Contains(joined, "SSL_CERT_FILE=/etc/prismbench/netdock-ca.crt") {
				t.Fatalf("harness container missing SSL_CERT_FILE: %s", joined)
			}
		}
	}
	if !sawGWSecret || !sawHarnessRun {
		t.Fatalf("missing expected docker calls: sawGWSecret=%v sawHarnessRun=%v", sawGWSecret, sawHarnessRun)
	}
}

func TestBuildMultiSlotGatewayConfigDistinctRoutesAndSecrets(t *testing.T) {
	t.Setenv("ANTHROPIC_TEST_KEY", "sk-anth-secret")
	t.Setenv("OPENAI_TEST_KEY", "sk-openai-secret")

	primaryAsset := &domain.Asset{
		ID:   "claude-sonnet-4-5",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "anthropic",
			"upstream_protocol": "anthropic_messages",
			"upstream_model":    "claude-sonnet-4-5-20250929",
			"api_key_env":       "ANTHROPIC_TEST_KEY",
			"pricing_per_1m_usd": map[string]any{
				"input":  3.0,
				"output": 15.0,
			},
		},
	}
	subAsset := &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "magpie",
			"upstream_protocol": "openai_chat",
			"base_url":          "http://host.docker.internal:3425/v1",
			"api_key":           "magpie",
			"api_key_env":       "OPENAI_TEST_KEY",
			"upstream_model":    "dpsk-modelhub/deepseek-flash",
			"pricing_per_1m_usd": map[string]any{
				"input":  0.15,
				"output": 0.60,
			},
		},
	}

	slotModels := map[string]*domain.Asset{
		"primary":  primaryAsset,
		"subagent": subAsset,
	}
	slotIDs := map[string]string{
		"primary":  "claude-sonnet-4-5",
		"subagent": "deepseek-flash",
	}

	cfg, secretEnv, err := BuildMultiSlotGatewayConfig(
		&domain.Job{ID: "job_multi"},
		&domain.Trial{ID: "tr_multi"},
		slotModels,
		slotIDs,
		nil,
		"offline",
	)
	if err != nil {
		t.Fatalf("BuildMultiSlotGatewayConfig: %v", err)
	}

	// Primary upstream is default fallback
	if cfg.Upstream.Protocol != gateway.ProtocolAnthropicMessages || cfg.Upstream.Model != "claude-sonnet-4-5-20250929" {
		t.Fatalf("unexpected default upstream: %+v", cfg.Upstream)
	}

	// Distinct slot routes
	rPrimary, ok1 := cfg.Routes["slot/primary"]
	rSub, ok2 := cfg.Routes["slot/subagent"]
	if !ok1 || !ok2 {
		t.Fatalf("expected slot/primary and slot/subagent in Routes, got %+v", cfg.Routes)
	}
	if rPrimary.Protocol != gateway.ProtocolAnthropicMessages || rPrimary.Model != "claude-sonnet-4-5-20250929" {
		t.Fatalf("unexpected slot/primary route: %+v", rPrimary)
	}
	if rSub.Protocol != gateway.ProtocolOpenAIChat || rSub.BaseURL != "http://host.docker.internal:3425/v1" || rSub.APIKey != "magpie" || rSub.Model != "dpsk-modelhub/deepseek-flash" {
		t.Fatalf("unexpected slot/subagent route: %+v", rSub)
	}

	// Pricing registered for both slot aliases and upstream models
	if cfg.Pricing["slot/primary"].InputPerMillion != 3.0 || cfg.Pricing["slot/subagent"].InputPerMillion != 0.15 {
		t.Fatalf("unexpected slot pricing: %+v", cfg.Pricing)
	}

	// Both host secrets collected for gateway container
	joinedSecrets := strings.Join(secretEnv, ";")
	if !strings.Contains(joinedSecrets, "ANTHROPIC_TEST_KEY=sk-anth-secret") || !strings.Contains(joinedSecrets, "OPENAI_TEST_KEY=sk-openai-secret") {
		t.Fatalf("expected both slot secrets collected, got %v", secretEnv)
	}
}

func TestDockerTrialRunnerMultiSlotAndConfigFileMount(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash-cyber",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "magpie",
			"upstream_protocol": "openai_chat",
			"base_url":          "http://host.docker.internal:3425/v1",
			"api_key":           "magpie",
			"upstream_model":    "dpsk-modelhub/deepseek-flash-cyber",
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "magpie",
			"upstream_protocol": "openai_chat",
			"base_url":          "http://host.docker.internal:3425/v1",
			"api_key":           "magpie",
			"upstream_model":    "dpsk-modelhub/deepseek-flash",
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "smoke-multi",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image": "prismbench/harness-smoke:local",
			"model_binding": map[string]any{
				"protocol":        "openai_chat",
				"base_url_env":    "OPENAI_BASE_URL",
				"api_key_env":     "OPENAI_API_KEY",
				"config_path":     "/etc/prismbench/slots.json",
				"config_template": `{"primary":"{{slot.primary}}","subagent":"{{slot.subagent}}"}`,
				"model_slots": map[string]any{
					"primary":  map[string]any{"env": "OPENAI_MODEL", "required": true},
					"subagent": map[string]any{"env": "PRISM_SUBAGENT_MODEL", "fallback_slot": "primary"},
				},
			},
			"invoke_cmd": []any{"{{instruction}}"},
		},
	})

	fx := &fakeDockerExec{}
	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		Docker:              docker.NewClientWithExecutor(fx),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})

	trialDir := art.TrialDir("job_ms", "tr_ms")
	trial := &domain.Trial{
		ID:          "tr_ms",
		JobID:       "job_ms",
		ArtifactDir: trialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "primary=deepseek-flash-cyber+subagent=deepseek-flash",
			domain.AssetKindHarness:    "smoke-multi",
			domain.AssetKindNetProfile: "offline",
		},
		ModelSlots: map[string]string{
			"primary":  "deepseek-flash-cyber",
			"subagent": "deepseek-flash",
		},
	}

	if _, err := runner.RunTrial(ctx, &domain.Job{ID: "job_ms"}, trial, nil, nil); err != nil {
		t.Fatalf("RunTrial: %v", err)
	}

	// Verify rendered config file was created & mounted read-only, and both slot env vars were passed
	cfgBytes, err := os.ReadFile(filepath.Join(trialDir, "configs", "harness-model.conf"))
	if err != nil {
		t.Fatalf("expected harness-model.conf written: %v", err)
	}
	if string(cfgBytes) != `{"primary":"slot/primary","subagent":"slot/subagent"}` {
		t.Fatalf("unexpected harness-model.conf content: %s", string(cfgBytes))
	}

	sawSlotEnvs := false
	sawCfgMount := false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "prism-tr_ms-harness") && call[0] == "run" {
			if strings.Contains(joined, "OPENAI_MODEL=slot/primary") && strings.Contains(joined, "PRISM_SUBAGENT_MODEL=slot/subagent") {
				sawSlotEnvs = true
			}
			if strings.Contains(joined, "harness-model.conf:/etc/prismbench/slots.json:ro") {
				sawCfgMount = true
			}
		}
	}
	if !sawSlotEnvs || !sawCfgMount {
		t.Fatalf("expected multi-slot envs (%v) and config file mount (%v) on harness run", sawSlotEnvs, sawCfgMount)
	}
}

func TestDockerTrialRunnerModeBInjectHarnessAndCommitGrade(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}

	// Create a Mode B Harbor task directory on disk
	taskDir := filepath.Join(dir, "tasks", "py-env-demo")
	for _, sub := range []string{"environment", "tests"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"py-env-demo\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[benchpod]\nmode = \"inject_harness\"\nworkdir = \"/app/service\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM python:3.12-slim\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\necho 1.0 > /logs/verifier/reward.txt\n"), 0o755)

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "magpie",
			"upstream_protocol": "openai_chat",
			"base_url":          "http://host.docker.internal:3425/v1",
			"api_key":           "magpie",
			"upstream_model":    "dpsk-modelhub/deepseek-flash",
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "codex-cli",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image":         "prismbench/harness-codex-cli:v0",
			"layer_image":   "prismbench/harness-layer-codex:local",
			"layer_mount":   "/opt/prism-harness",
			"layer_bin_dir": "/opt/prism-harness/bin",
			"model_binding": map[string]any{
				"protocol":     "openai_responses",
				"base_url_env": "OPENAI_BASE_URL",
				"api_key_env":  "OPENAI_API_KEY",
				"model_env":    "OPENAI_MODEL",
			},
			"invoke_cmd": []any{"codex", "exec", "{{instruction}}"},
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "shared-tools",
		Kind: domain.AssetKindToolset,
		Spec: map[string]any{
			"project": "shared-td",
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:         "py-env-demo",
		Kind:       domain.AssetKindBenchmark,
		SourcePath: taskDir,
		Spec:       map[string]any{"instruction": "Fix the service"},
	})

	trialDir := art.TrialDir("job_mb", "tr_mb")
	fx := &fakeDockerExec{}
	// Intercept image inspect & grader reward writing
	customExec := &modeBFakeExec{
		inner:       fx,
		verifierDir: filepath.Join(trialDir, "verifier"),
	}

	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		WorkspaceDir:        dir,
		Docker:              docker.NewClientWithExecutor(customExec),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})

	trial := &domain.Trial{
		ID:          "tr_mb",
		JobID:       "job_mb",
		ArtifactDir: trialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "codex-cli",
			domain.AssetKindToolset:    "shared-tools",
			domain.AssetKindNetProfile: "offline",
			domain.AssetKindBenchmark:  "py-env-demo",
		},
	}

	res, err := runner.RunTrial(ctx, &domain.Job{ID: "job_mb"}, trial, nil, nil)
	if err != nil {
		t.Fatalf("RunTrial Mode B: %v", err)
	}
	if res.Reward == nil || !res.Reward.Passed {
		t.Fatalf("expected passed Mode B reward, got %+v", res.Reward)
	}

	// Verify suffix profile script written
	suffixBytes, err := os.ReadFile(filepath.Join(trialDir, "configs", "tooldock-suffix.sh"))
	if err != nil {
		t.Fatalf("expected tooldock-suffix.sh written: %v", err)
	}
	if !strings.Contains(string(suffixBytes), `export PATH="$PATH:/opt/prism-harness/bin:/opt/tool-shims/bin"`) {
		t.Fatalf("unexpected tooldock-suffix.sh content: %s", string(suffixBytes))
	}

	sawLayerMount, sawSuffixPATH, sawIsolatedHome, sawCommit, sawRmi := false, false, false, false, false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if call[0] == "run" && strings.Contains(joined, "prism-tr_mb-harness") {
			if strings.Contains(joined, "--mount type=image,source=prismbench/harness-layer-codex:local,destination=/opt/prism-harness,readonly") {
				sawLayerMount = true
			}
			if strings.Contains(joined, "PATH=/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin:/opt/prism-harness/bin:/opt/tool-shims/bin") {
				sawSuffixPATH = true
			}
			if strings.Contains(joined, "HOME=/run/prism-harness-home") && strings.Contains(joined, "CODEX_HOME=/run/prism-harness-home/.codex") {
				sawIsolatedHome = true
			}
			if !strings.Contains(joined, "-w /app/service") {
				t.Fatalf("expected Mode B workdir /app/service: %s", joined)
			}
			if !strings.Contains(joined, "--entrypoint /opt/prism-harness/bin/codex") {
				t.Fatalf("expected Mode B entrypoint override to /opt/prism-harness/bin/codex: %s", joined)
			}
		}
		if call[0] == "commit" && strings.Contains(joined, "prismbench/trial-state-tr_mb:tmp") {
			sawCommit = true
		}
		if call[0] == "rmi" && strings.Contains(joined, "prismbench/trial-state-tr_mb:tmp") {
			sawRmi = true
		}
	}
	if !sawLayerMount || !sawSuffixPATH || !sawIsolatedHome || !sawCommit || !sawRmi {
		t.Fatalf("Mode B invariants missing: layerMount=%v suffixPATH=%v home=%v commit=%v rmi=%v",
			sawLayerMount, sawSuffixPATH, sawIsolatedHome, sawCommit, sawRmi)
	}
}

type modeBFakeExec struct {
	inner       *fakeDockerExec
	verifierDir string
}

func (m *modeBFakeExec) Run(ctx context.Context, args ...string) (string, string, int, error) {
	if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
		if len(args) >= 4 && args[2] == "--format" {
			return `["PATH=/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin"]` + "\n", "", 0, nil
		}
		// Treat task image as already cached
		return "{}", "", 0, nil
	}
	if len(args) > 0 && args[0] == "run" && strings.Contains(strings.Join(args, " "), "isolated-grader") {
		_ = os.MkdirAll(m.verifierDir, 0o755)
		_ = os.WriteFile(filepath.Join(m.verifierDir, "reward.json"), []byte(`{"passed":true,"score":1.0}`), 0o644)
	}
	return m.inner.Run(ctx, args...)
}

func TestCollectDeliverablesWebPreviewAndFallback(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	logsDir := filepath.Join(trialDir, "logs")
	_ = os.MkdirAll(filepath.Join(wsDir, "assets"), 0o755)
	_ = os.MkdirAll(logsDir, 0o755)

	_ = os.WriteFile(filepath.Join(wsDir, "index.html"), []byte("<html><link rel='stylesheet' href='assets/style.css'><h1>Pricing</h1></html>"), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, "assets", "style.css"), []byte("body { font-family: sans-serif; }"), 0o644)
	_ = os.WriteFile(filepath.Join(logsDir, "harness.log"), []byte("Finished building pricing page.\n"), 0o644)

	bench := &domain.Asset{
		ID:   "saas-pricing-ui",
		Kind: domain.AssetKindBenchmark,
		Spec: map[string]any{
			"prism_toml": map[string]any{
				"deliverables": map[string]any{
					"items": []any{
						map[string]any{"name": "pricing_page", "kind": "web_preview", "path": "index.html", "root": "."},
					},
				},
			},
		},
	}

	dlvs, err := CollectDeliverables(trialDir, wsDir, logsDir, "job_ui", "tr_ui_01", bench)
	if err != nil {
		t.Fatalf("CollectDeliverables: %v", err)
	}
	if len(dlvs) != 2 {
		t.Fatalf("expected 2 deliverables (pricing_page + agent_output.txt), got %+v", dlvs)
	}
	if dlvs[0].Kind != "web_preview" || dlvs[0].PreviewURL != "/previews/tr_ui_01/index.html" {
		t.Fatalf("unexpected web_preview deliverable: %+v", dlvs[0])
	}
	// Verify sibling CSS asset was copied for iframe relative links
	if _, err := os.Stat(filepath.Join(trialDir, "deliverables", "assets", "style.css")); err != nil {
		t.Fatalf("expected sibling assets/style.css copied into deliverables: %v", err)
	}
	if dlvs[1].Kind != "text" || !strings.Contains(dlvs[1].InlineText, "Finished building pricing page.") {
		t.Fatalf("unexpected agent_output deliverable: %+v", dlvs[1])
	}
}

func TestResolveReviewerLLMAsset(t *testing.T) {
	t.Setenv("REVIEWER_SECRET_KEY", "sk-rev-123")
	ndCfg := &NetDockConfig{
		ReviewerLLM: &ReviewerLLMConfig{
			ModelAssetID: "deepseek-flash",
		},
	}
	env := ResolveReviewerLLMAsset(context.Background(), ndCfg, func(_ context.Context, kind, id string) (*domain.Asset, error) {
		if kind == domain.AssetKindModel && id == "deepseek-flash" {
			return &domain.Asset{
				ID: id,
				Spec: map[string]any{
					"base_url":       "http://host.docker.internal:3425/v1",
					"api_key_env":    "REVIEWER_SECRET_KEY",
					"upstream_model": "dpsk-modelhub/deepseek-flash",
				},
			}, nil
		}
		return nil, nil
	})
	if ndCfg.ReviewerLLM.BaseURL != "http://host.docker.internal:3425/v1" || ndCfg.ReviewerLLM.Model != "dpsk-modelhub/deepseek-flash" {
		t.Fatalf("expected reviewer_llm resolved from model asset, got %+v", ndCfg.ReviewerLLM)
	}
	if len(env) != 1 || env[0] != "REVIEWER_SECRET_KEY=sk-rev-123" {
		t.Fatalf("expected secret env for netdock reviewer, got %v", env)
	}
}

func TestDockerTrialRunnerSingleModeLayerOnlyAndSubjectiveTask(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}

	// Subjective task directory (NO tests/test.sh, NO environment/Dockerfile)
	taskDir := filepath.Join(dir, "tasks", "saas-pricing-ui")
	_ = os.MkdirAll(taskDir, 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"saas-pricing-ui\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[[deliverables.items]]\nname = \"pricing_page\"\nkind = \"web_preview\"\npath = \"index.html\"\nroot = \".\"\n"), 0o644)

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{"provider": "magpie", "upstream_protocol": "openai_chat", "base_url": "http://host.docker.internal:3425/v1", "api_key": "magpie"},
	})
	// Single-mode layer-only harness (NO spec.image!)
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "layer-only-codex",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"layer_image":   "prismbench/harness-layer-codex:local",
			"layer_mount":   "/opt/prism-harness",
			"layer_bin_dir": "/opt/prism-harness/bin",
			"model_binding": map[string]any{
				"protocol":     "openai_responses",
				"base_url_env": "OPENAI_BASE_URL",
				"api_key_env":  "OPENAI_API_KEY",
				"model_env":    "OPENAI_MODEL",
			},
			"invoke_cmd": []any{"codex", "exec", "{{instruction}}"},
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:         "saas-pricing-ui",
		Kind:       domain.AssetKindBenchmark,
		SourcePath: taskDir,
		Spec: map[string]any{
			"instruction": "Build pricing page",
			"prism_toml": map[string]any{
				"deliverables": map[string]any{
					"items": []any{map[string]any{"name": "pricing_page", "kind": "web_preview", "path": "index.html", "root": "."}},
				},
			},
		},
	})

	trialDir := art.TrialDir("job_subj", "tr_subj")
	fx := &fakeDockerExec{
		onRunCalled: func(args []string) {
			if len(args) > 0 && args[0] == "run" && strings.Contains(strings.Join(args, " "), "prism-tr_subj-harness") {
				_ = os.WriteFile(filepath.Join(trialDir, "workspace", "index.html"), []byte("<html><body>Pricing UI</body></html>"), 0o644)
			}
		},
	}
	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}
	runner := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		WorkspaceDir:        dir,
		Docker:              docker.NewClientWithExecutor(fx),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})

	trial := &domain.Trial{
		ID:          "tr_subj",
		JobID:       "job_subj",
		ArtifactDir: trialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "layer-only-codex",
			domain.AssetKindNetProfile: "offline",
			domain.AssetKindBenchmark:  "saas-pricing-ui",
		},
	}

	res, err := runner.RunTrial(ctx, &domain.Job{ID: "job_subj"}, trial, nil, nil)
	if err != nil {
		t.Fatalf("RunTrial subjective: %v", err)
	}
	if res.Reward == nil || res.Reward.Status != "pending_evaluation" {
		t.Fatalf("expected pending_evaluation reward for subjective task without test.sh, got %+v", res.Reward)
	}
	if len(res.Deliverables) == 0 || res.Deliverables[0].Kind != "web_preview" {
		t.Fatalf("expected web_preview deliverable collected, got %+v", res.Deliverables)
	}

	// Verify writable harness-state mount + default debian:bookworm-slim base image
	sawStateMount, sawDefaultBase := false, false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if call[0] == "run" && strings.Contains(joined, "prism-tr_subj-harness") {
			if strings.Contains(joined, "harness-state:/run/prism-harness-home:rw") {
				sawStateMount = true
			}
			if strings.Contains(joined, "debian:bookworm-slim") {
				sawDefaultBase = true
			}
		}
	}
	if !sawStateMount || !sawDefaultBase {
		t.Fatalf("expected writable harness-state mount (%v) and debian:bookworm-slim base (%v)", sawStateMount, sawDefaultBase)
	}
}

func TestDockerTrialRunnerWallTimeoutZeroIsUnlimited(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "prism.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID: "deepseek-flash", Kind: domain.AssetKindModel,
		Spec: map[string]any{"provider": "openai-compatible", "base_url": "https://api.example.com/v1", "upstream_model": "deepseek-chat"},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID: "smoke-agent", Kind: domain.AssetKindHarness,
		Spec: map[string]any{"image": "prismbench/smoke-harness:local", "invoke": map[string]any{"cmd": []any{"/usr/local/bin/smoke"}}},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID: "offline", Kind: domain.AssetKindNetProfile,
		Spec: map[string]any{"mode": "offline"},
	})

	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}

	checkDeadline := func(t *testing.T, trialID string, wallTimeoutSec int, expectDeadline bool) {
		t.Helper()
		var waitHadDeadline bool
		var sawWait bool
		fx := &fakeDockerExec{
			onRunCtx: func(runCtx context.Context, args []string) {
				if len(args) >= 2 && args[0] == "wait" && strings.Contains(args[1], trialID) {
					_, waitHadDeadline = runCtx.Deadline()
					sawWait = true
				}
			},
		}
		runner := NewDockerTrialRunner(DockerRunnerConfig{
			Store:               st,
			Artifacts:           art,
			DataDir:             dir,
			WorkspaceDir:        dir,
			Docker:              docker.NewClientWithExecutor(fx),
			DefaultWallTimeout:  10 * time.Minute, // must NOT be applied when WallTimeoutSec == 0!
			SidecarReadyTimeout: 2 * time.Second,
			HealthCheckClient:   healthClient,
		})
		trial := &domain.Trial{
			ID:          trialID,
			JobID:       "job_wt",
			ArtifactDir: art.TrialDir("job_wt", trialID),
			Budget:      domain.BudgetPolicy{WallTimeoutSec: wallTimeoutSec},
			Axes: map[string]string{
				domain.AssetKindModel:      "deepseek-flash",
				domain.AssetKindHarness:    "smoke-agent",
				domain.AssetKindNetProfile: "offline",
			},
		}
		if _, err := runner.RunTrial(ctx, &domain.Job{ID: "job_wt"}, trial, nil, nil); err != nil {
			t.Fatalf("RunTrial(%d): %v", wallTimeoutSec, err)
		}
		if !sawWait {
			t.Fatalf("expected docker wait call for %s", trialID)
		}
		if waitHadDeadline != expectDeadline {
			t.Fatalf("WallTimeoutSec=%d: waitHadDeadline=%v, want %v", wallTimeoutSec, waitHadDeadline, expectDeadline)
		}
	}

	checkDeadline(t, "tr_unlimited", 0, false)
	checkDeadline(t, "tr_bounded", 45, true)
}

func TestLiveTraceTailerStreamsIncrementallyWithoutDuplicates(t *testing.T) {
	logsDir := t.TempDir()
	llmPath := filepath.Join(logsDir, "llm_trace.jsonl")
	toolPath := filepath.Join(logsDir, "tool_trace.jsonl")

	var mu sync.Mutex
	var emitted []domain.TraceEvent
	emit := func(ev domain.TraceEvent) {
		mu.Lock()
		emitted = append(emitted, ev)
		mu.Unlock()
	}
	countEmitted := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(emitted)
	}

	tailer := newLiveTraceTailer(logsDir, "tr_live", emit)
	stop := tailer.Start(context.Background(), 20*time.Millisecond)
	defer stop()

	// 1. Write 1 complete line + 1 partial (mid-write) line without '\n'
	line1 := `{"seq":1,"stream":"llm","turn":1,"output_tokens":42,"duration_ms":500,"ttft_ms":100}` + "\n"
	line2PartA := `{"seq":2,"stream":"llm","turn":2,`
	line2PartB := `"output_tokens":88,"duration_ms":800,"ttft_ms":120}` + "\n"
	if err := os.WriteFile(llmPath, []byte(line1+line2PartA), 0o644); err != nil {
		t.Fatal(err)
	}

	// Wait for live tailer to pick up line 1 while skipping partial line 2
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && countEmitted() < 1 {
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond) // allow multiple ticks to prove no duplicate & no corruption
	if got := countEmitted(); got != 1 {
		t.Fatalf("expected exactly 1 live event while line 2 is partial, got %d", got)
	}

	// 2. Finish writing line 2 and append a tool_trace.jsonl line
	f, err := os.OpenFile(llmPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(line2PartB)
	_ = f.Close()

	toolLine := `{"seq":1,"stream":"tool","cmd":"nmap","duration_ms":320}` + "\n"
	if err := os.WriteFile(toolPath, []byte(toolLine), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && countEmitted() < 3 {
		time.Sleep(15 * time.Millisecond)
	}
	if got := countEmitted(); got != 3 {
		t.Fatalf("expected 3 live events after line 2 + tool line, got %d", got)
	}

	// 3. Stop tailer, append a final line WITHOUT trailing newline (simulating abrupt flush), then FlushFinal
	stop()
	f2, err := os.OpenFile(llmPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f2.WriteString(`{"seq":3,"stream":"llm","turn":3,"output_tokens":15,"duration_ms":200,"ttft_ms":50}`)
	_ = f2.Close()

	all := tailer.FlushFinal()
	if len(all) != 4 || countEmitted() != 4 {
		t.Fatalf("expected exactly 4 unique events total (zero duplicates), all=%d emitted=%d", len(all), countEmitted())
	}

	// Verify exact sequences & no duplicates
	seen := map[string]bool{}
	for _, ev := range all {
		key := ev.Stream + "#" + string(rune('0'+ev.Seq))
		if seen[key] {
			t.Fatalf("duplicate event emitted: %+v", ev)
		}
		seen[key] = true
		if ev.TrialID != "tr_live" {
			t.Fatalf("expected TrialID=tr_live, got %q", ev.TrialID)
		}
	}
}

func TestBuildGatewayConfigMaxConcurrencyAndLoopbackRewrite(t *testing.T) {
	modelAsset := &domain.Asset{
		ID:   "local-deepseek",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "openai-compatible",
			"upstream_protocol": "openai_chat",
			"base_url":          "http://127.0.0.1:3425/v1",
			"api_key":           "magpie",
			"upstream_model":    "deepseek-flash",
			"max_concurrency":   3,
		},
	}
	cfg, _, err := BuildGatewayConfig(nil, &domain.Trial{ID: "tr_mc", Axes: map[string]string{domain.AssetKindModel: "local-deepseek"}}, modelAsset, nil, "offline")
	if err != nil {
		t.Fatalf("BuildGatewayConfig: %v", err)
	}
	if cfg.Upstream.BaseURL != "http://host.docker.internal:3425/v1" {
		t.Fatalf("expected 127.0.0.1 rewritten to host.docker.internal, got %q", cfg.Upstream.BaseURL)
	}
	if cfg.Upstream.MaxConcurrency != 3 || cfg.Routes["slot/primary"].MaxConcurrency != 3 {
		t.Fatalf("expected max_concurrency=3 propagated, got upstream=%d route=%d", cfg.Upstream.MaxConcurrency, cfg.Routes["slot/primary"].MaxConcurrency)
	}
	if got := rewriteLoopbackForDocker("http://localhost:8000/v1"); got != "http://host.docker.internal:8000/v1" {
		t.Fatalf("expected localhost rewritten, got %q", got)
	}
	if got := rewriteLoopbackForDocker("https://api.openai.com/v1"); got != "https://api.openai.com/v1" {
		t.Fatalf("expected remote URL untouched, got %q", got)
	}
}

func TestDockerTrialRunnerMCPProjectionMultiHarnessAndToolDockBridge(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}

	// Prepare fake ToolDock out_dir with catalog.json + fake toolbus-mcp binary.
	tdOutDir := filepath.Join(dir, "td-out")
	_ = os.MkdirAll(tdOutDir, 0o755)
	_ = os.WriteFile(filepath.Join(tdOutDir, "catalog.json"), []byte(`{"tools":[{"name":"jq","pod":"data","summary":"JSON tool"}]}`), 0o644)
	fakeMCPBin := filepath.Join(dir, "toolbus-mcp-linux")
	_ = os.WriteFile(fakeMCPBin, []byte("#!/bin/sh\n"), 0o755)

	ctx := context.Background()
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{
			"provider":          "magpie",
			"upstream_protocol": "openai_chat",
			"base_url":          "http://host.docker.internal:3425/v1",
			"api_key":           "magpie",
			"upstream_model":    "dpsk-modelhub/deepseek-flash",
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "shared-td",
		Kind: domain.AssetKindToolset,
		Spec: map[string]any{
			"project": "shared-pool",
			"out_dir": tdOutDir,
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "tooldock-mcp",
		Kind: "mcp",
		Spec: map[string]any{
			"transport": "tooldock_mcp",
			"socket":    "/run/toolbus",
			"catalog":   "/opt/tool-shims/catalog.json",
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "filesystem-echo-stdio",
		Kind: "mcp",
		Spec: map[string]any{
			"transport": "stdio",
			"command":   "python3",
			"args":      []any{"-u", "-c", "pass"},
			"env":       map[string]any{"PYTHONUNBUFFERED": "1"},
		},
	})

	// Register Codex, Claude Code, and Lancer harnesses.
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "codex-cli",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image": "tooldock/real-harness-codex:local",
			"model_binding": map[string]any{
				"protocol":        "openai_responses",
				"base_url_env":    "OPENAI_BASE_URL",
				"api_key_env":     "CODEX_API_KEY",
				"model_env":       "OPENAI_MODEL",
				"config_path":     "/root/.codex/config.toml",
				"config_template": "model = \"{{slot.primary}}\"\nmodel_provider = \"prism_gateway\"\n",
			},
			"context_projection": map[string]any{
				"mcp_config_path":   "/root/.codex/config.toml",
				"mcp_config_format": "codex_toml",
			},
			"invoke_cmd": []any{"codex", "exec", "{{instruction}}"},
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "claude-code",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image": "prismbench/harness-claude-code:v0",
			"model_binding": map[string]any{
				"protocol":     "anthropic_messages",
				"base_url_env": "ANTHROPIC_BASE_URL",
				"api_key_env":  "ANTHROPIC_API_KEY",
				"model_env":    "ANTHROPIC_MODEL",
			},
			"context_projection": map[string]any{
				"mcp_config_path":   "/root/.claude/mcp.json",
				"mcp_config_format": "claude_json",
			},
			"invoke_cmd": []any{"claude", "--print", "{{instruction}}"},
		},
	})
	_ = st.UpsertAsset(ctx, &domain.Asset{
		ID:   "lancer",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image": "prismbench/harness-lancer:local",
			"model_binding": map[string]any{
				"protocol":        "openai_chat",
				"base_url_env":    "OPENAI_BASE_URL",
				"api_key_env":     "OPENAI_API_KEY",
				"model_env":       "OPENAI_MODEL",
				"config_path":     "/etc/prism-lancer/config.json",
				"config_template": `{"providers":{"prism-gateway":{"base_url":"{{base_url}}"}},"lancer":{"cwd":"/workspace"},"mcp":{"servers":{}}}`,
			},
			"invoke_cmd": []any{"prism-lancer-run", "--config", "/etc/prism-lancer/config.json", "{{instruction}}"},
		},
	})

	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}

	// 1. Codex CLI with composable [tooldock-mcp, filesystem-echo-stdio] + ToolDock attached
	fxCodex := &fakeDockerExec{}
	runnerCodex := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		WorkspaceDir:        dir,
		Docker:              docker.NewClientWithExecutor(fxCodex),
		ToolBusMCPBin:       fakeMCPBin,
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})
	codexTrialDir := art.TrialDir("job_mcp", "tr_codex_mcp")
	if _, err := runnerCodex.RunTrial(ctx, &domain.Job{ID: "job_mcp"}, &domain.Trial{
		ID:          "tr_codex_mcp",
		JobID:       "job_mcp",
		ArtifactDir: codexTrialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "codex-cli",
			domain.AssetKindToolset:    "shared-td",
			domain.AssetKindNetProfile: "offline",
		},
		Mounted: map[string][]string{
			"mcp": {"tooldock-mcp", "filesystem-echo-stdio"},
		},
	}, nil, nil); err != nil {
		t.Fatalf("RunTrial codex MCP: %v", err)
	}

	codexCfgBytes, err := os.ReadFile(filepath.Join(codexTrialDir, "configs", "harness-model.conf"))
	if err != nil {
		t.Fatalf("read merged codex config.toml: %v", err)
	}
	codexCfg := string(codexCfgBytes)
	for _, want := range []string{
		`model = "slot/primary"`,
		`[mcp_servers.tooldock-mcp]`,
		`command = "/opt/prism-mcp/bin/toolbus-mcp"`,
		`[mcp_servers.filesystem-echo-stdio]`,
		`command = "python3"`,
	} {
		if !strings.Contains(codexCfg, want) {
			t.Fatalf("merged codex config.toml missing %q:\n%s", want, codexCfg)
		}
	}
	var sawToolBusBinMount, sawCatalogMount, sawCodexCfgMount bool
	for _, call := range fxCodex.calls {
		joined := strings.Join(call, " ")
		if call[0] == "run" && strings.Contains(joined, "prism-tr_codex_mcp-harness") {
			if strings.Contains(joined, fakeMCPBin+":/opt/prism-mcp/bin/toolbus-mcp:ro") {
				sawToolBusBinMount = true
			}
			if strings.Contains(joined, "catalog.json:/opt/tool-shims/catalog.json:ro") {
				sawCatalogMount = true
			}
			if strings.Contains(joined, "harness-model.conf:/run/prism-harness-home/.codex/config.toml:ro") {
				sawCodexCfgMount = true
			}
		}
	}
	if !sawToolBusBinMount || !sawCatalogMount || !sawCodexCfgMount {
		t.Fatalf("missing codex MCP mounts: bin=%v cat=%v cfg=%v", sawToolBusBinMount, sawCatalogMount, sawCodexCfgMount)
	}

	// 2. Claude Code with sweep.mcp (Axes["mcp"]) -> standalone mcp.json mount
	fxClaude := &fakeDockerExec{}
	runnerClaude := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		WorkspaceDir:        dir,
		Docker:              docker.NewClientWithExecutor(fxClaude),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})
	claudeTrialDir := art.TrialDir("job_mcp", "tr_claude_mcp")
	if _, err := runnerClaude.RunTrial(ctx, &domain.Job{ID: "job_mcp"}, &domain.Trial{
		ID:          "tr_claude_mcp",
		JobID:       "job_mcp",
		ArtifactDir: claudeTrialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "claude-code",
			domain.AssetKindNetProfile: "offline",
			"mcp":                      "filesystem-echo-stdio",
		},
	}, nil, nil); err != nil {
		t.Fatalf("RunTrial claude MCP: %v", err)
	}
	sawClaudeMCPMount := false
	for _, call := range fxClaude.calls {
		joined := strings.Join(call, " ")
		if call[0] == "run" && strings.Contains(joined, "prism-tr_claude_mcp-harness") &&
			strings.Contains(joined, "mcp.json:/run/prism-harness-home/.claude/mcp.json:ro") {
			sawClaudeMCPMount = true
		}
	}
	if !sawClaudeMCPMount {
		t.Fatalf("expected Claude standalone mcp.json mounted read-only")
	}

	// 3. Lancer with Mounted["mcp"] -> merged into /etc/prism-lancer/config.json under mcp.servers
	fxLancer := &fakeDockerExec{}
	runnerLancer := NewDockerTrialRunner(DockerRunnerConfig{
		Store:               st,
		Artifacts:           art,
		DataDir:             dir,
		WorkspaceDir:        dir,
		Docker:              docker.NewClientWithExecutor(fxLancer),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   healthClient,
	})
	lancerTrialDir := art.TrialDir("job_mcp", "tr_lancer_mcp")
	if _, err := runnerLancer.RunTrial(ctx, &domain.Job{ID: "job_mcp"}, &domain.Trial{
		ID:          "tr_lancer_mcp",
		JobID:       "job_mcp",
		ArtifactDir: lancerTrialDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "lancer",
			domain.AssetKindNetProfile: "offline",
		},
		Mounted: map[string][]string{
			"mcp": {"filesystem-echo-stdio"},
		},
	}, nil, nil); err != nil {
		t.Fatalf("RunTrial lancer MCP: %v", err)
	}
	lancerCfgBytes, err := os.ReadFile(filepath.Join(lancerTrialDir, "configs", "harness-model.conf"))
	if err != nil {
		t.Fatalf("read merged lancer config.json: %v", err)
	}
	if !strings.Contains(string(lancerCfgBytes), `"filesystem-echo-stdio"`) || !strings.Contains(string(lancerCfgBytes), `"prism-gateway"`) {
		t.Fatalf("expected Lancer config.json to preserve providers and inject mcp.servers, got:\n%s", string(lancerCfgBytes))
	}
}
