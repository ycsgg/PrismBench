package runtime

import (
	"context"
	"fmt"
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
	"github.com/prismbench/prismbench/internal/netdock"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/shim"
	"github.com/prismbench/prismbench/internal/store"
)

type runtimeTestEnv struct {
	dir          string
	st           *store.Store
	art          *store.ArtifactStore
	healthClient *http.Client
}

func newRuntimeTestEnv(t *testing.T) *runtimeTestEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	healthClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`))}, nil
		}),
	}
	return &runtimeTestEnv{dir: dir, st: st, art: art, healthClient: healthClient}
}

func (e *runtimeTestEnv) newRunner(exec docker.Executor, opts ...func(*DockerRunnerConfig)) *DockerTrialRunner {
	cfg := DockerRunnerConfig{
		AssetLookup:         e.st.GetAsset,
		RunsDir:             e.art.RootDir(),
		DataDir:             e.dir,
		WorkspaceDir:        e.dir,
		Docker:              docker.NewClientWithExecutor(exec),
		SidecarReadyTimeout: 2 * time.Second,
		HealthCheckClient:   e.healthClient,
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	return NewDockerTrialRunner(cfg)
}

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

	// Verify max_concurrency propagation and loopback base_url rewrite for Docker sidecars
	localAsset := &domain.Asset{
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
	localCfg, _, err := BuildGatewayConfig(nil, &domain.Trial{ID: "tr_mc", Axes: map[string]string{domain.AssetKindModel: "local-deepseek"}}, localAsset, nil, "offline")
	if err != nil {
		t.Fatalf("BuildGatewayConfig local: %v", err)
	}
	if localCfg.Upstream.BaseURL != "http://host.docker.internal:3425/v1" {
		t.Fatalf("expected 127.0.0.1 rewritten to host.docker.internal, got %q", localCfg.Upstream.BaseURL)
	}
	if localCfg.Upstream.MaxConcurrency != 3 || localCfg.Routes["slot/primary"].MaxConcurrency != 3 {
		t.Fatalf("expected max_concurrency=3 propagated, got upstream=%d route=%d", localCfg.Upstream.MaxConcurrency, localCfg.Routes["slot/primary"].MaxConcurrency)
	}
	if got := rewriteLoopbackForDocker("http://localhost:8000/v1"); got != "http://host.docker.internal:8000/v1" {
		t.Fatalf("expected localhost rewritten, got %q", got)
	}
	if got := rewriteLoopbackForDocker("https://api.openai.com/v1"); got != "https://api.openai.com/v1" {
		t.Fatalf("expected remote URL untouched, got %q", got)
	}
}

func TestBuildNetDockConfigOfflineAndFilteredInheritTask(t *testing.T) {
	t.Setenv("REVIEWER_SECRET_KEY", "sk-rev-123")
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
			"reviewer_llm": map[string]any{
				"model_asset_id": "deepseek-flash",
			},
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
	if cfg.Mode != netdock.ModeFilteredEgress || cfg.ListenAddr != ":8081" || cfg.CACertOut != "/ca/netdock-ca.crt" {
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

	// Verify reviewer_llm model_asset_id resolution and host secret passthrough
	modelAssetID := ResolveReviewerModelAssetID(filteredProfile, nil)
	env := ResolveReviewerLLMAsset(context.Background(), cfg, modelAssetID, func(_ context.Context, kind, id string) (*domain.Asset, error) {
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
	if cfg.ReviewerLLM.BaseURL != "http://host.docker.internal:3425/v1" || cfg.ReviewerLLM.Model != "dpsk-modelhub/deepseek-flash" {
		t.Fatalf("expected reviewer_llm resolved from model asset, got %+v", cfg.ReviewerLLM)
	}
	if len(env) != 1 || env[0] != "REVIEWER_SECRET_KEY=sk-rev-123" {
		t.Fatalf("expected secret env for netdock reviewer, got %v", env)
	}

	// Verify loopback URL rewriting in ResolveReviewerLLMAsset:
	// 1) From registered Model asset (http://127.0.0.1:3425/v1 -> http://host.docker.internal:3425/v1)
	cfgAssetLoopback := &netdock.Config{}
	ResolveReviewerLLMAsset(context.Background(), cfgAssetLoopback, "local-reviewer", func(_ context.Context, kind, id string) (*domain.Asset, error) {
		if kind == domain.AssetKindModel && id == "local-reviewer" {
			return &domain.Asset{
				ID: id,
				Spec: map[string]any{
					"base_url":       "http://127.0.0.1:3425/v1",
					"upstream_model": "deepseek-flash",
				},
			}, nil
		}
		return nil, nil
	})
	if cfgAssetLoopback.ReviewerLLM.BaseURL != "http://host.docker.internal:3425/v1" {
		t.Fatalf("expected 127.0.0.1 base_url from model asset rewritten to host.docker.internal, got %q", cfgAssetLoopback.ReviewerLLM.BaseURL)
	}

	// 2) Directly from profile/override config (http://localhost:3425/v1 -> http://host.docker.internal:3425/v1)
	cfgDirectLoopback := &netdock.Config{
		ReviewerLLM: netdock.ReviewerLLMConfig{
			BaseURL: "http://localhost:3425/v1",
			Model:   "deepseek-flash",
		},
	}
	ResolveReviewerLLMAsset(context.Background(), cfgDirectLoopback, "", nil)
	if cfgDirectLoopback.ReviewerLLM.BaseURL != "http://host.docker.internal:3425/v1" {
		t.Fatalf("expected localhost base_url from profile/override rewritten to host.docker.internal, got %q", cfgDirectLoopback.ReviewerLLM.BaseURL)
	}

	// 3) Direct 127.0.0.1 on profile/override config
	cfgDirectIP := &netdock.Config{
		ReviewerLLM: netdock.ReviewerLLMConfig{
			BaseURL: "http://127.0.0.1:3425/v1",
			Model:   "deepseek-flash",
		},
	}
	ResolveReviewerLLMAsset(context.Background(), cfgDirectIP, "", nil)
	if cfgDirectIP.ReviewerLLM.BaseURL != "http://host.docker.internal:3425/v1" {
		t.Fatalf("expected 127.0.0.1 base_url from profile/override rewritten to host.docker.internal, got %q", cfgDirectIP.ReviewerLLM.BaseURL)
	}

	// 4) Non-loopback URL preserved unchanged
	cfgRemote := &netdock.Config{
		ReviewerLLM: netdock.ReviewerLLMConfig{
			BaseURL: "https://api.openai.com/v1",
			Model:   "gpt-4o-mini",
		},
	}
	ResolveReviewerLLMAsset(context.Background(), cfgRemote, "", nil)
	if cfgRemote.ReviewerLLM.BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("expected non-loopback URL preserved, got %q", cfgRemote.ReviewerLLM.BaseURL)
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

	env := newRuntimeTestEnv(t)
	ctx := context.Background()
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID:   "gpt-5-codex",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{"provider": "openai", "upstream_protocol": "openai_chat", "api_key_env": "OPENAI_API_KEY"},
	})
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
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
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID:   "filtered-vcr",
		Kind: domain.AssetKindNetProfile,
		Spec: map[string]any{
			"mode":           "filtered_egress",
			"egress_sidecar": true,
			"modules":        map[string]any{},
		},
	})

	attemptID := "att_01"
	attemptDir := env.art.AttemptDir("job_1", attemptID)
	fx := &fakeDockerExec{
		onRunCalled: func(args []string) {
			if len(args) > 0 && args[0] == "run" {
				for _, a := range args {
					if a == "prism-att_01-netdock" {
						_ = os.WriteFile(filepath.Join(attemptDir, "ca", "netdock-ca.crt"), []byte("FAKE-CA"), 0o644)
					}
					if a == "prism-att_01-harness" {
						rawDir := filepath.Join(attemptDir, "raw", "slice_1")
						_ = os.WriteFile(filepath.Join(rawDir, "llm_trace.jsonl"),
							[]byte(`{"seq":1,"trial_id":"tr_01","stream":"llm","turn":1,"input_tokens":100,"output_tokens":25,"cost_usd":0.002,"status_code":200}`+"\n"), 0o644)
						_ = os.WriteFile(filepath.Join(rawDir, "net_trace.jsonl"),
							[]byte(`{"seq":1,"trial_id":"tr_01","stream":"net","mode":"filtered_egress","method":"GET","url":"https://example.com","action":"allow","status_code":200}`+"\n"), 0o644)
					}
				}
			}
		},
	}

	runner := env.newRunner(fx)
	job := &domain.Job{ID: "job_1", Name: "smoke-e2e"}
	trial := &domain.Trial{
		ID:              "tr_01",
		JobID:           "job_1",
		ActiveAttemptID: attemptID,
		ArtifactDir:     attemptDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "gpt-5-codex",
			domain.AssetKindHarness:    "smoke-agent",
			domain.AssetKindNetProfile: "filtered-vcr",
		},
	}

	events, err := shim.NewEventLogWriter(env.art.EventsPath("job_1", attemptID), attemptID, trial.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	var emitted []domain.TraceEvent
	events.SetOnEvent(func(ev domain.TraceEvent) {
		emitted = append(emitted, ev)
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
		t.Fatalf("RunAttempt: %v", err)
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

	sawGWSecret := false
	sawNetPauseRun := false
	netPauseIdx := -1
	harnessIdx := -1
	sawHarnessRun := false
	for idx, call := range fx.calls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "prism-att_01-gw") && strings.Contains(joined, "OPENAI_API_KEY=sk-host-secret-must-not-leak") {
			sawGWSecret = true
		}
		if strings.Contains(joined, "--name prism-att_01-netpause") && (call[0] == "run" || call[0] == "create") {
			sawNetPauseRun = true
			netPauseIdx = idx
			if !strings.Contains(joined, "--network prism-att_01-net") {
				t.Fatalf("trial-net-pause must own internal network: %s", joined)
			}
			if !strings.Contains(joined, "prismbench.role=trial-net-pause") || !strings.Contains(joined, "prismbench.attempt=att_01") || !strings.Contains(joined, "prismbench.managed=true") {
				t.Fatalf("trial-net-pause missing required labels: %s", joined)
			}
			if !strings.Contains(joined, "--pause") {
				t.Fatalf("trial-net-pause must run with --pause: %s", joined)
			}
		}
		if strings.Contains(joined, "--name prism-att_01-harness") && call[0] == "run" {
			sawHarnessRun = true
			harnessIdx = idx
			if strings.Contains(joined, "sk-host-secret-must-not-leak") {
				t.Fatalf("SECURITY VIOLATION: host API key leaked into harness container args: %s", joined)
			}
			if !strings.Contains(joined, "--network container:prism-att_01-netpause") {
				t.Fatalf("harness container must join trial-net-pause network namespace: %s", joined)
			}
			for _, forbidden := range []string{"--network-alias", "--add-host", " -p ", "--hostname"} {
				if strings.Contains(joined, forbidden) {
					t.Fatalf("harness container must not pass conflicting option %q with container netns: %s", forbidden, joined)
				}
			}
			if !strings.Contains(joined, "prismbench.attempt=att_01") {
				t.Fatalf("harness container missing prismbench.attempt label: %s", joined)
			}
			if !strings.Contains(joined, "HTTP_PROXY=http://netdock-proxy:8081") {
				t.Fatalf("harness container missing HTTP_PROXY: %s", joined)
			}
			if !strings.Contains(joined, "SSL_CERT_FILE=/etc/prismbench/netdock-ca.crt") {
				t.Fatalf("harness container missing SSL_CERT_FILE: %s", joined)
			}
		}
	}
	if !sawGWSecret || !sawNetPauseRun || !sawHarnessRun {
		t.Fatalf("missing expected docker calls: sawGWSecret=%v sawNetPauseRun=%v sawHarnessRun=%v", sawGWSecret, sawNetPauseRun, sawHarnessRun)
	}
	if netPauseIdx >= harnessIdx {
		t.Fatalf("trial-net-pause (idx=%d) must start BEFORE harness (idx=%d)", netPauseIdx, harnessIdx)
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

	if cfg.Upstream.Protocol != gateway.ProtocolAnthropicMessages || cfg.Upstream.Model != "claude-sonnet-4-5-20250929" {
		t.Fatalf("unexpected default upstream: %+v", cfg.Upstream)
	}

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
	if cfg.Pricing["slot/primary"].InputPerMillion != 3.0 || cfg.Pricing["slot/subagent"].InputPerMillion != 0.15 {
		t.Fatalf("unexpected slot pricing: %+v", cfg.Pricing)
	}

	joinedSecrets := strings.Join(secretEnv, ";")
	if !strings.Contains(joinedSecrets, "ANTHROPIC_TEST_KEY=sk-anth-secret") || !strings.Contains(joinedSecrets, "OPENAI_TEST_KEY=sk-openai-secret") {
		t.Fatalf("expected both slot secrets collected, got %v", secretEnv)
	}
}

func TestDockerTrialRunnerModeBInjectHarnessAndCommitGrade(t *testing.T) {
	env := newRuntimeTestEnv(t)

	taskDir := filepath.Join(env.dir, "tasks", "py-env-demo")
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
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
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
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID:   "codex-cli",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image":         "prismbench/harness-codex-cli:v0",
			"layer_image":   "prismbench/harness-layer-codex:local",
			"layer_mount":   "/opt/prism-harness",
			"layer_bin_dir": "/opt/prism-harness/bin",
			"env": map[string]any{
				"CODEX_HOME": "{{isolated_home}}/.codex",
			},
			"model_binding": map[string]any{
				"protocol":     "openai_responses",
				"base_url_env": "OPENAI_BASE_URL",
				"api_key_env":  "OPENAI_API_KEY",
				"model_env":    "OPENAI_MODEL",
			},
			"invoke_cmd": []any{"codex", "exec", "{{instruction}}"},
		},
	})
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID:   "shared-tools",
		Kind: domain.AssetKindToolset,
		Spec: map[string]any{"project": "shared-td"},
	})
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID:         "py-env-demo",
		Kind:       domain.AssetKindBenchmark,
		SourcePath: taskDir,
		Spec:       map[string]any{"instruction": "Fix the service"},
	})

	attemptID := "att_mb"
	attemptDir := env.art.AttemptDir("job_mb", attemptID)
	fx := &fakeDockerExec{}
	customExec := &modeBFakeExec{
		inner:       fx,
		verifierDir: filepath.Join(attemptDir, "verifier"),
	}
	runner := env.newRunner(customExec)

	trial := &domain.Trial{
		ID:              "tr_mb",
		JobID:           "job_mb",
		ActiveAttemptID: attemptID,
		ArtifactDir:     attemptDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "codex-cli",
			domain.AssetKindToolset:    "shared-tools",
			domain.AssetKindNetProfile: "offline",
			domain.AssetKindBenchmark:  "py-env-demo",
		},
	}

	events, err := shim.NewEventLogWriter(env.art.EventsPath("job_mb", attemptID), attemptID, trial.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	res, err := runner.RunAttempt(ctx, shim.AttemptSpec{
		AttemptID:          attemptID,
		TrialID:            trial.ID,
		JobID:              "job_mb",
		SliceNo:            1,
		AttemptDir:         attemptDir,
		Job:                &domain.Job{ID: "job_mb"},
		Trial:              trial,
		WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
	}, shim.NewControlState(), events, nil, nil)
	if err != nil {
		t.Fatalf("RunAttempt Mode B: %v", err)
	}
	if res.Reward == nil || !res.Reward.Passed {
		t.Fatalf("expected passed Mode B reward, got %+v", res.Reward)
	}

	suffixBytes, err := os.ReadFile(filepath.Join(attemptDir, "configs", "tooldock-suffix.sh"))
	if err != nil {
		t.Fatalf("expected tooldock-suffix.sh written: %v", err)
	}
	if !strings.Contains(string(suffixBytes), `export PATH="/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin:$PATH:/opt/prism-harness/bin:/opt/tool-shims/bin"`) {
		t.Fatalf("unexpected tooldock-suffix.sh content: %s", string(suffixBytes))
	}

	sawLayerMount, sawSuffixPATH, sawIsolatedHome, sawCommit, sawRmi := false, false, false, false, false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if call[0] == "run" && strings.Contains(joined, "prism-att_mb-harness") {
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
		if call[0] == "commit" && strings.Contains(joined, "prismbench/trial-state-att_mb:tmp") {
			sawCommit = true
		}
		if call[0] == "rmi" && strings.Contains(joined, "prismbench/trial-state-att_mb:tmp") {
			sawRmi = true
		}
	}
	if !sawLayerMount || !sawSuffixPATH || !sawIsolatedHome || !sawCommit || !sawRmi {
		t.Fatalf("Mode B invariants missing: layerMount=%v suffixPATH=%v home=%v commit=%v rmi=%v",
			sawLayerMount, sawSuffixPATH, sawIsolatedHome, sawCommit, sawRmi)
	}

	// Verify adaptContextMountForModeB uses declarative InstructionFile rather than hardcoded filenames
	customInstrMount := adaptContextMountForModeB(
		docker.Mount{HostPath: "/tmp/i.md", ContainerPath: "/workspace/CUSTOM_GUIDE.md", ReadOnly: true},
		"/app/service",
		"/run/prism-harness-home",
		"/workspace/CUSTOM_GUIDE.md",
	)
	if customInstrMount.ContainerPath != "/app/service/CUSTOM_GUIDE.md" {
		t.Fatalf("expected declarative instruction file remapped to workDir, got %q", customInstrMount.ContainerPath)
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
	if _, err := os.Stat(filepath.Join(trialDir, "deliverables", "assets", "style.css")); err != nil {
		t.Fatalf("expected sibling assets/style.css copied into deliverables: %v", err)
	}
	if dlvs[1].Kind != "text" || !strings.Contains(dlvs[1].InlineText, "Finished building pricing page.") {
		t.Fatalf("unexpected agent_output deliverable: %+v", dlvs[1])
	}
}

func TestDockerTrialRunnerSingleModeLayerOnlyAndSubjectiveTask(t *testing.T) {
	env := newRuntimeTestEnv(t)

	taskDir := filepath.Join(env.dir, "tasks", "saas-pricing-ui")
	_ = os.MkdirAll(taskDir, 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"saas-pricing-ui\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[[deliverables.items]]\nname = \"pricing_page\"\nkind = \"web_preview\"\npath = \"index.html\"\nroot = \".\"\n"), 0o644)

	ctx := context.Background()
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID:   "deepseek-flash",
		Kind: domain.AssetKindModel,
		Spec: map[string]any{"provider": "magpie", "upstream_protocol": "openai_chat", "base_url": "http://host.docker.internal:3425/v1", "api_key": "magpie"},
	})
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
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
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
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

	attemptID := "att_subj"
	attemptDir := env.art.AttemptDir("job_subj", attemptID)
	fx := &fakeDockerExec{
		onRunCalled: func(args []string) {
			if len(args) > 0 && args[0] == "run" && strings.Contains(strings.Join(args, " "), "prism-att_subj-harness") {
				_ = os.WriteFile(filepath.Join(attemptDir, "workspace", "index.html"), []byte("<html><body>Pricing UI</body></html>"), 0o644)
			}
		},
	}
	runner := env.newRunner(fx)

	trial := &domain.Trial{
		ID:              "tr_subj",
		JobID:           "job_subj",
		ActiveAttemptID: attemptID,
		ArtifactDir:     attemptDir,
		Axes: map[string]string{
			domain.AssetKindModel:      "deepseek-flash",
			domain.AssetKindHarness:    "layer-only-codex",
			domain.AssetKindNetProfile: "offline",
			domain.AssetKindBenchmark:  "saas-pricing-ui",
		},
	}

	events, err := shim.NewEventLogWriter(env.art.EventsPath("job_subj", attemptID), attemptID, trial.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	res, err := runner.RunAttempt(ctx, shim.AttemptSpec{
		AttemptID:          attemptID,
		TrialID:            trial.ID,
		JobID:              "job_subj",
		SliceNo:            1,
		AttemptDir:         attemptDir,
		Job:                &domain.Job{ID: "job_subj"},
		Trial:              trial,
		WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
	}, shim.NewControlState(), events, nil, nil)
	if err != nil {
		t.Fatalf("RunAttempt subjective: %v", err)
	}
	if res.Reward == nil || res.Reward.Status != "pending_evaluation" {
		t.Fatalf("expected pending_evaluation reward for subjective task without test.sh, got %+v", res.Reward)
	}
	if len(res.Deliverables) == 0 || res.Deliverables[0].Kind != "web_preview" || res.Deliverables[0].AttemptID != attemptID {
		t.Fatalf("expected web_preview deliverable collected with AttemptID=%s, got %+v", attemptID, res.Deliverables)
	}

	sawStateMount, sawDefaultBase := false, false
	for _, call := range fx.calls {
		joined := strings.Join(call, " ")
		if call[0] == "run" && strings.Contains(joined, "prism-att_subj-harness") {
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
	env := newRuntimeTestEnv(t)
	ctx := context.Background()
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID: "deepseek-flash", Kind: domain.AssetKindModel,
		Spec: map[string]any{"provider": "openai-compatible", "base_url": "https://api.example.com/v1", "upstream_model": "deepseek-chat"},
	})
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID: "smoke-agent", Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image":      "prismbench/smoke-harness:local",
			"invoke":     map[string]any{"cmd": []any{"/usr/local/bin/smoke"}},
			"resume_cmd": []any{"/usr/local/bin/smoke", "--resume"},
		},
	})
	_ = env.st.UpsertAsset(ctx, &domain.Asset{
		ID: "offline", Kind: domain.AssetKindNetProfile,
		Spec: map[string]any{"mode": "offline"},
	})

	checkDeadline := func(t *testing.T, trialID string, wallTimeoutSec int, expectDeadline bool) {
		t.Helper()
		attemptID := "att_" + trialID
		var waitHadDeadline bool
		var sawWait bool
		fx := &fakeDockerExec{
			onRunCtx: func(runCtx context.Context, args []string) {
				if len(args) >= 2 && args[0] == "wait" && strings.Contains(args[1], attemptID) {
					_, waitHadDeadline = runCtx.Deadline()
					sawWait = true
				}
			},
		}
		runner := env.newRunner(fx, func(c *DockerRunnerConfig) {
			c.DefaultWallTimeout = 10 * time.Minute // must NOT be applied when WallTimeoutSec == 0!
		})
		attemptDir := env.art.AttemptDir("job_wt", attemptID)
		trial := &domain.Trial{
			ID:              trialID,
			JobID:           "job_wt",
			ActiveAttemptID: attemptID,
			ArtifactDir:     attemptDir,
			Budget:          domain.BudgetPolicy{WallTimeoutSec: wallTimeoutSec},
			Axes: map[string]string{
				domain.AssetKindModel:      "deepseek-flash",
				domain.AssetKindHarness:    "smoke-agent",
				domain.AssetKindNetProfile: "offline",
			},
		}
		events, err := shim.NewEventLogWriter(env.art.EventsPath("job_wt", attemptID), attemptID, trialID, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer events.Close()
		if _, err := runner.RunAttempt(ctx, shim.AttemptSpec{
			AttemptID:          attemptID,
			TrialID:            trialID,
			JobID:              "job_wt",
			SliceNo:            1,
			AttemptDir:         attemptDir,
			Job:                &domain.Job{ID: "job_wt"},
			Trial:              trial,
			WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
		}, shim.NewControlState(), events, nil, nil); err != nil {
			t.Fatalf("RunAttempt(%d): %v", wallTimeoutSec, err)
		}
		if !sawWait {
			t.Fatalf("expected docker wait call for %s", attemptID)
		}
		// Container wait must NEVER impose a premature wall deadline before the first LLM request starts billing.
		if waitHadDeadline {
			t.Fatalf("WallTimeoutSec=%d: waitHadDeadline=true before first LLM request, want false", wallTimeoutSec)
		}
		gwCfgBytes, err := os.ReadFile(filepath.Join(attemptDir, "configs", "gateway", "config.yaml"))
		if err != nil {
			t.Fatalf("read gateway config.yaml: %v", err)
		}
		hasWallLine := strings.Contains(string(gwCfgBytes), fmt.Sprintf("wall_timeout_sec: %d", wallTimeoutSec))
		if expectDeadline && !hasWallLine {
			t.Fatalf("WallTimeoutSec=%d: expected wall_timeout_sec in gateway config, got:\n%s", wallTimeoutSec, string(gwCfgBytes))
		}
		if !expectDeadline && strings.Contains(string(gwCfgBytes), "wall_timeout_sec: 600") {
			t.Fatalf("WallTimeoutSec=0 must NOT inherit DefaultWallTimeout (600s), got:\n%s", string(gwCfgBytes))
		}
	}

	checkDeadline(t, "tr_unlimited", 0, false)
	checkDeadline(t, "tr_bounded", 45, true)
}

func TestSliceTraceIngesterStreamsIncrementallyWithoutDuplicates(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, "raw")
	_ = os.MkdirAll(rawDir, 0o755)
	llmPath := filepath.Join(rawDir, "llm_trace.jsonl")
	toolPath := filepath.Join(rawDir, "tool_trace.jsonl")

	events, err := shim.NewEventLogWriter(filepath.Join(dir, "events.jsonl"), "att_live", "tr_live", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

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

	ing := newSliceTraceIngester(rawDir, "tr_live", events, emit)
	stop := ing.Start(context.Background(), 20*time.Millisecond)
	defer stop()

	line1 := `{"seq":1,"stream":"llm","turn":1,"output_tokens":42,"duration_ms":500,"ttft_ms":100}` + "\n"
	line2PartA := `{"seq":2,"stream":"llm","turn":2,`
	line2PartB := `"output_tokens":88,"duration_ms":800,"ttft_ms":120}` + "\n"
	if err := os.WriteFile(llmPath, []byte(line1+line2PartA), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && countEmitted() < 1 {
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	if got := countEmitted(); got != 1 {
		t.Fatalf("expected exactly 1 live event while line 2 is partial, got %d", got)
	}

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

	stop()
	f2, err := os.OpenFile(llmPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f2.WriteString(`{"seq":3,"stream":"llm","turn":3,"output_tokens":15,"duration_ms":200,"ttft_ms":50}`)
	_ = f2.Close()

	all := ing.FlushFinal()
	if len(all) != 4 || countEmitted() != 4 {
		t.Fatalf("expected exactly 4 unique events total (zero duplicates), all=%d emitted=%d", len(all), countEmitted())
	}

	for i, ev := range all {
		if ev.Seq != int64(i+1) {
			t.Fatalf("expected monotonic seq %d, got %d (%+v)", i+1, ev.Seq, ev)
		}
		if ev.TrialID != "tr_live" || ev.AttemptID != "att_live" {
			t.Fatalf("expected TrialID=tr_live AttemptID=att_live, got %+v", ev)
		}
	}
}

func TestDockerTrialRunnerMCPProjectionMultiHarnessAndToolDockBridge(t *testing.T) {
	env := newRuntimeTestEnv(t)

	tdOutDir := filepath.Join(env.dir, "td-out")
	_ = os.MkdirAll(tdOutDir, 0o755)
	_ = os.WriteFile(filepath.Join(tdOutDir, "catalog.json"), []byte(`{"tools":[{"name":"jq","pod":"data","summary":"JSON tool"}]}`), 0o644)
	fakeMCPBin := filepath.Join(env.dir, "toolbus-mcp-linux")
	_ = os.WriteFile(fakeMCPBin, []byte("#!/bin/sh\n"), 0o755)

	ctx := context.Background()
	for _, asset := range []*domain.Asset{
		{
			ID:   "deepseek-flash",
			Kind: domain.AssetKindModel,
			Spec: map[string]any{
				"provider":          "magpie",
				"upstream_protocol": "openai_chat",
				"base_url":          "http://host.docker.internal:3425/v1",
				"api_key":           "magpie",
				"upstream_model":    "dpsk-modelhub/deepseek-flash",
			},
		},
		{
			ID:   "shared-td",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"project": "shared-pool", "out_dir": tdOutDir},
		},
		{
			ID:   "tooldock-mcp",
			Kind: "mcp",
			Spec: map[string]any{"transport": "tooldock_mcp", "socket": "/run/toolbus", "catalog": "/opt/tool-shims/catalog.json"},
		},
		{
			ID:   "filesystem-echo-stdio",
			Kind: "mcp",
			Spec: map[string]any{
				"transport": "stdio",
				"command":   "python3",
				"args":      []any{"-u", "-c", "pass"},
				"env":       map[string]any{"PYTHONUNBUFFERED": "1"},
			},
		},
		{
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
		},
		{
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
		},
		{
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
		},
	} {
		_ = env.st.UpsertAsset(ctx, asset)
	}

	cases := []struct {
		name               string
		trialID            string
		axes               map[string]string
		mounted            map[string][]string
		toolBusBin         string
		wantRunSubstrings  []string
		wantMergedContains []string
	}{
		{
			name:    "codex_merged_with_tooldock_bridge",
			trialID: "tr_codex_mcp",
			axes: map[string]string{
				domain.AssetKindModel:      "deepseek-flash",
				domain.AssetKindHarness:    "codex-cli",
				domain.AssetKindToolset:    "shared-td",
				domain.AssetKindNetProfile: "offline",
			},
			mounted:    map[string][]string{"mcp": {"tooldock-mcp", "filesystem-echo-stdio"}},
			toolBusBin: fakeMCPBin,
			wantRunSubstrings: []string{
				fakeMCPBin + ":/opt/prism-mcp/bin/toolbus-mcp:ro",
				"catalog.json:/opt/tool-shims/catalog.json:ro",
				"harness-model.conf:/run/prism-harness-home/.codex/config.toml:ro",
			},
			wantMergedContains: []string{
				`model = "slot/primary"`,
				`[mcp_servers.tooldock-mcp]`,
				`command = "/opt/prism-mcp/bin/toolbus-mcp"`,
				`[mcp_servers.filesystem-echo-stdio]`,
				`command = "python3"`,
			},
		},
		{
			name:    "claude_standalone_sweep_mcp",
			trialID: "tr_claude_mcp",
			axes: map[string]string{
				domain.AssetKindModel:      "deepseek-flash",
				domain.AssetKindHarness:    "claude-code",
				domain.AssetKindNetProfile: "offline",
				"mcp":                      "filesystem-echo-stdio",
			},
			wantRunSubstrings: []string{
				"mcp.json:/run/prism-harness-home/.claude/mcp.json:ro",
			},
		},
		{
			name:    "lancer_merged_config_json",
			trialID: "tr_lancer_mcp",
			axes: map[string]string{
				domain.AssetKindModel:      "deepseek-flash",
				domain.AssetKindHarness:    "lancer",
				domain.AssetKindNetProfile: "offline",
			},
			mounted: map[string][]string{"mcp": {"filesystem-echo-stdio"}},
			wantMergedContains: []string{
				`"filesystem-echo-stdio"`,
				`"prism-gateway"`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := &fakeDockerExec{}
			runner := env.newRunner(fx, func(c *DockerRunnerConfig) {
				c.ToolBusMCPBin = tc.toolBusBin
			})
			attemptID := "att_" + tc.trialID
			attemptDir := env.art.AttemptDir("job_mcp", attemptID)
			events, err := shim.NewEventLogWriter(env.art.EventsPath("job_mcp", attemptID), attemptID, tc.trialID, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer events.Close()
			if _, err := runner.RunAttempt(ctx, shim.AttemptSpec{
				AttemptID:  attemptID,
				TrialID:    tc.trialID,
				JobID:      "job_mcp",
				SliceNo:    1,
				AttemptDir: attemptDir,
				Job:        &domain.Job{ID: "job_mcp"},
				Trial: &domain.Trial{
					ID:              tc.trialID,
					JobID:           "job_mcp",
					ActiveAttemptID: attemptID,
					ArtifactDir:     attemptDir,
					Axes:            tc.axes,
					Mounted:         tc.mounted,
				},
				WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
			}, shim.NewControlState(), events, nil, nil); err != nil {
				t.Fatalf("RunAttempt %s: %v", tc.name, err)
			}

			if len(tc.wantMergedContains) > 0 {
				cfgBytes, err := os.ReadFile(filepath.Join(attemptDir, "configs", "harness-model.conf"))
				if err != nil {
					t.Fatalf("read harness-model.conf: %v", err)
				}
				cfgText := string(cfgBytes)
				for _, want := range tc.wantMergedContains {
					if !strings.Contains(cfgText, want) {
						t.Fatalf("merged config missing %q:\n%s", want, cfgText)
					}
				}
			}

			if len(tc.wantRunSubstrings) > 0 {
				var harnessRunLine string
				for _, call := range fx.calls {
					joined := strings.Join(call, " ")
					if call[0] == "run" && strings.Contains(joined, "prism-"+attemptID+"-harness") {
						harnessRunLine = joined
						break
					}
				}
				if harnessRunLine == "" {
					t.Fatalf("missing harness docker run call for %s", attemptID)
				}
				for _, want := range tc.wantRunSubstrings {
					if !strings.Contains(harnessRunLine, want) {
						t.Fatalf("harness run args missing %q:\n%s", want, harnessRunLine)
					}
				}
			}
		})
	}
}

func TestWaitForSidecarReadyRetriesPortAndFailsFastOnExit(t *testing.T) {
	t.Run("retries_transient_port_lookup_then_succeeds", func(t *testing.T) {
		var mu sync.Mutex
		portAttempts := 0
		fx := dockerExecStub(func(_ context.Context, args ...string) (string, string, int, error) {
			if len(args) > 0 && args[0] == "port" {
				mu.Lock()
				portAttempts++
				n := portAttempts
				mu.Unlock()
				if n < 3 {
					return "", "No public port published", 1, fmt.Errorf("port not ready")
				}
				return "127.0.0.1:49999\n", "", 0, nil
			}
			if len(args) > 0 && args[0] == "inspect" {
				return "running 0\n", "", 0, nil
			}
			return "", "", 0, nil
		})
		runner := NewDockerTrialRunner(DockerRunnerConfig{
			Docker:              docker.NewClientWithExecutor(fx),
			SidecarReadyTimeout: 2 * time.Second,
			HealthCheckClient: &http.Client{
				Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
				}),
			},
		})
		sess := &trialSession{runner: runner, logsDir: t.TempDir()}
		addr, err := sess.waitForSidecarReady(context.Background(), "gw-test", "8080/tcp", "gateway.log", "model-gateway")
		if err != nil {
			t.Fatalf("waitForSidecarReady: %v", err)
		}
		if addr != "127.0.0.1:49999" {
			t.Fatalf("addr = %q, want 127.0.0.1:49999", addr)
		}
		if portAttempts < 3 {
			t.Fatalf("expected >=3 port lookup attempts, got %d", portAttempts)
		}
	})

	t.Run("fails_fast_when_container_exits", func(t *testing.T) {
		fx := dockerExecStub(func(_ context.Context, args ...string) (string, string, int, error) {
			if len(args) > 0 && args[0] == "port" {
				return "127.0.0.1:49998\n", "", 0, nil
			}
			if len(args) > 0 && args[0] == "inspect" {
				return "exited 137\n", "", 0, nil
			}
			if len(args) > 0 && args[0] == "logs" {
				return "fatal: bad config\n", "", 0, nil
			}
			return "", "", 0, nil
		})
		runner := NewDockerTrialRunner(DockerRunnerConfig{
			Docker:              docker.NewClientWithExecutor(fx),
			SidecarReadyTimeout: 30 * time.Second,
			HealthCheckClient: &http.Client{
				Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return nil, fmt.Errorf("connection refused")
				}),
			},
		})
		sess := &trialSession{runner: runner, logsDir: t.TempDir()}
		start := time.Now()
		_, err := sess.waitForSidecarReady(context.Background(), "gw-dead", "8080/tcp", "gateway.log", "model-gateway")
		if err == nil || !strings.Contains(err.Error(), "exited prematurely") {
			t.Fatalf("expected premature exit error, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("expected fast fail on container exit, took %v", elapsed)
		}
	})
}

func TestEnsureNetDockCAHTTPFallbackAndHardFailure(t *testing.T) {
	t.Run("falls_back_to_http_ca_crt_when_bind_mount_lags", func(t *testing.T) {
		runner := NewDockerTrialRunner(DockerRunnerConfig{
			SidecarReadyTimeout: 3 * time.Second,
			HealthCheckClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/ca.crt" {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader("-----BEGIN CERTIFICATE-----\nFAKE\n-----END CERTIFICATE-----\n")),
						}, nil
					}
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
				}),
			},
		})
		sess := &trialSession{runner: runner}
		caPath := filepath.Join(t.TempDir(), "netdock-ca.crt")
		if err := sess.ensureNetDockCA(context.Background(), "127.0.0.1:49123", caPath); err != nil {
			t.Fatalf("ensureNetDockCA HTTP fallback failed: %v", err)
		}
		got, err := os.ReadFile(caPath)
		if err != nil || !strings.Contains(string(got), "BEGIN CERTIFICATE") {
			t.Fatalf("expected CA cert written from HTTP fallback, got %q (%v)", string(got), err)
		}
	})

	t.Run("returns_error_when_ca_unavailable", func(t *testing.T) {
		runner := NewDockerTrialRunner(DockerRunnerConfig{
			SidecarReadyTimeout: 700 * time.Millisecond,
			HealthCheckClient: &http.Client{
				Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return nil, fmt.Errorf("connection refused")
				}),
			},
		})
		sess := &trialSession{runner: runner}
		caPath := filepath.Join(t.TempDir(), "missing-ca.crt")
		if err := sess.ensureNetDockCA(context.Background(), "127.0.0.1:49124", caPath); err == nil {
			t.Fatalf("expected error when CA cert is unavailable (must not silently run without CA)")
		}
	})
}

type dockerExecStub func(ctx context.Context, args ...string) (string, string, int, error)

func (f dockerExecStub) Run(ctx context.Context, args ...string) (string, string, int, error) {
	return f(ctx, args...)
}

func TestTrialNetPauseStartupTeardownOrderAndComposeTransfer(t *testing.T) {
	var mu sync.Mutex
	var eventsLog []string
	record := func(ev string) {
		mu.Lock()
		eventsLog = append(eventsLog, ev)
		mu.Unlock()
	}

	fx := dockerExecStub(func(_ context.Context, args ...string) (string, string, int, error) {
		joined := strings.Join(args, " ")
		record(joined)
		if len(args) > 0 && (args[0] == "run" || args[0] == "create") {
			return "cid_stub\n", "", 0, nil
		}
		return "", "", 0, nil
	})

	runner := NewDockerTrialRunner(DockerRunnerConfig{
		Docker:       docker.NewClientWithExecutor(fx),
		WorkspaceDir: t.TempDir(),
	})

	dir := t.TempDir()
	job := &domain.Job{ID: "job_ord"}
	trial := &domain.Trial{
		ID:   "tr_ord",
		Axes: map[string]string{domain.AssetKindModel: "m1", domain.AssetKindHarness: "smoke"},
	}
	harnessAsset := &domain.Asset{
		ID:   "smoke",
		Kind: domain.AssetKindHarness,
		Spec: map[string]any{
			"image": "prismbench/harness-smoke:local",
			"model_binding": map[string]any{
				"protocol":     "openai_chat",
				"base_url_env": "OPENAI_BASE_URL",
				"api_key_env":  "OPENAI_API_KEY",
				"model_env":    "OPENAI_MODEL",
			},
			"invoke_cmd": []any{"echo", "ok"},
		},
	}

	sess := runner.newTrialSession(shim.AttemptSpec{
		AttemptID:  "att_ord",
		TrialID:    trial.ID,
		JobID:      job.ID,
		AttemptDir: dir,
		Job:        job,
		Trial:      trial,
		Assets: map[string]domain.Asset{
			shim.AssetKey(domain.AssetKindHarness, "smoke"): *harnessAsset,
		},
	}, shim.NewControlState(), nil, nil, nil)

	if err := sess.resolveAssets(context.Background()); err != nil {
		t.Fatalf("resolveAssets: %v", err)
	}
	sess.absAttemptDir = dir
	sess.configsDir = filepath.Join(dir, "configs")
	sess.logsDir = filepath.Join(dir, "logs")
	sess.rawLogsDir = filepath.Join(dir, "raw")
	sess.workspaceDir = filepath.Join(dir, "workspace")
	sess.harnessStateDir = filepath.Join(dir, "harness-state")
	for _, d := range []string{sess.configsDir, sess.logsDir, sess.rawLogsDir, sess.workspaceDir, sess.harnessStateDir} {
		_ = os.MkdirAll(d, 0o755)
	}

	// Simulate created network, compose stack with AgentNetworks + MainAliases, and sidecars.
	sess.networkCreated = true
	sess.composeStack = &benchdock.ComposeStack{
		ProjectName:   "prism-att_ord-bench",
		RenderedPath:  filepath.Join(dir, "compose.yml"),
		SidecarCount:  1,
		AllNetworks:   []string{"prism-att_ord-bench-target_net"},
		AgentNetworks: []string{"prism-att_ord-bench-target_net"},
		MainAliases:   []string{"main", "attacker"},
		MainEnv:       []string{"TARGET_URL=http://target:8000"},
	}
	sess.createdContainers = []string{sess.targetName, sess.gwName, sess.ndName}

	// Start trial-net-pause and launch Harness.
	if err := sess.startTrialNetPause(context.Background()); err != nil {
		t.Fatalf("startTrialNetPause: %v", err)
	}
	if err := sess.prepareDocksAndLaunchHarness(context.Background()); err != nil {
		t.Fatalf("prepareDocksAndLaunchHarness: %v", err)
	}
	// Inject a ToolDock cleanup hook to verify exact teardown order relative to harness & netpause.
	sess.tdCleanup = func(context.Context) error {
		record("tooldock-cleanup")
		return nil
	}

	sess.cleanup()

	indexOf := func(substr string) int {
		for i, ev := range eventsLog {
			if strings.Contains(ev, substr) {
				return i
			}
		}
		return -1
	}

	// Verify startup: netpause gets AgentNetworks + MainAliases; Harness joins container:<netpause> cleanly.
	npCreate := indexOf("create --name prism-att_ord-netpause --network prism-att_ord-net")
	npConn := indexOf("network connect --alias main --alias attacker prism-att_ord-bench-target_net prism-att_ord-netpause")
	npStart := indexOf("start prism-att_ord-netpause")
	hRun := indexOf("run -d --name prism-att_ord-harness --network container:prism-att_ord-netpause")
	if npCreate < 0 || npConn < 0 || npStart < 0 || hRun < 0 {
		t.Fatalf("missing expected startup sequence:\n%s", strings.Join(eventsLog, "\n"))
	}
	if !(npCreate < npConn && npConn < npStart && npStart < hRun) {
		t.Fatalf("invalid startup order: npCreate=%d npConn=%d npStart=%d hRun=%d", npCreate, npConn, npStart, hRun)
	}
	// Harness must NEVER receive ExtraNetworks / ExtraNetworkAliases / ExtraHosts / PublishPorts.
	for _, ev := range eventsLog {
		if strings.Contains(ev, "prism-att_ord-harness") && strings.HasPrefix(ev, "network connect") {
			t.Fatalf("harness must never be attached directly via network connect: %s", ev)
		}
		if strings.Contains(ev, "run -d --name prism-att_ord-harness") {
			for _, forbidden := range []string{"--network-alias", "--add-host", " -p ", "--hostname"} {
				if strings.Contains(ev, forbidden) {
					t.Fatalf("harness run args contain conflicting option %q: %s", forbidden, ev)
				}
			}
		}
	}

	// Verify strict reverse teardown order:
	// harness -> tooldock -> trial-net-pause -> netdock -> gw -> target -> compose down -> internal network rm.
	rmHarness := indexOf("rm -f prism-att_ord-harness")
	tdClean := indexOf("tooldock-cleanup")
	rmNetPause := indexOf("rm -f prism-att_ord-netpause")
	rmND := indexOf("rm -f prism-att_ord-netdock")
	rmGW := indexOf("rm -f prism-att_ord-gw")
	rmTarget := indexOf("rm -f prism-att_ord-target")
	composeDown := indexOf("compose -p prism-att_ord-bench")
	rmNet := indexOf("network rm prism-att_ord-net")
	if rmHarness < 0 || tdClean < 0 || rmNetPause < 0 || rmND < 0 || rmGW < 0 || rmTarget < 0 || composeDown < 0 || rmNet < 0 {
		t.Fatalf("missing expected teardown step:\n%s", strings.Join(eventsLog, "\n"))
	}
	order := []struct {
		name string
		idx  int
	}{
		{"rmHarness", rmHarness},
		{"tdClean", tdClean},
		{"rmNetPause", rmNetPause},
		{"rmND", rmND},
		{"rmGW", rmGW},
		{"rmTarget", rmTarget},
		{"composeDown", composeDown},
		{"rmNet", rmNet},
	}
	for i := 1; i < len(order); i++ {
		if order[i-1].idx >= order[i].idx {
			t.Fatalf("teardown order violated: %s (%d) must precede %s (%d)\nfull log:\n%s",
				order[i-1].name, order[i-1].idx, order[i].name, order[i].idx, strings.Join(eventsLog, "\n"))
		}
	}
}

func TestTrialNetPauseModeBColdSwapAndSharedPool(t *testing.T) {
	dir := t.TempDir()
	art, err := store.NewArtifactStore(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	taskDir := filepath.Join(dir, "tasks", "modeb-task")
	_ = os.MkdirAll(taskDir, 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"modeb-task\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[runtime]\nbenchpod_mode = \"inject_harness\"\n"), 0o644)

	var mu sync.Mutex
	var cmds []string
	waitStarted := make(chan string, 4)
	waitUnblock := make(chan struct{})
	fx := dockerExecStub(func(ctx context.Context, args ...string) (string, string, int, error) {
		joined := strings.Join(args, " ")
		mu.Lock()
		cmds = append(cmds, joined)
		ch := waitUnblock
		mu.Unlock()
		switch args[0] {
		case "port":
			return "127.0.0.1:49200\n", "", 0, nil
		case "image":
			if len(args) > 1 && args[1] == "inspect" {
				return `["PATH=/usr/local/bin:/usr/bin:/bin"]` + "\n", "", 0, nil
			}
		case "wait":
			select {
			case waitStarted <- args[1]:
			default:
			}
			select {
			case <-ch:
				return "0\n", "", 0, nil
			case <-ctx.Done():
				return "", "", -1, ctx.Err()
			}
		case "stop":
			mu.Lock()
			c := waitUnblock
			mu.Unlock()
			select {
			case <-c:
			default:
				close(c)
			}
		}
		return "cid-ok\n", "", 0, nil
	})

	runner := NewDockerTrialRunner(DockerRunnerConfig{
		RunsDir:      art.RootDir(),
		DataDir:      dir,
		WorkspaceDir: dir,
		Docker:       docker.NewClientWithExecutor(fx),
		HealthCheckClient: &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
		})},
	})

	assets := map[string]domain.Asset{
		shim.AssetKey(domain.AssetKindModel, "m1"): {
			ID:   "m1",
			Kind: domain.AssetKindModel,
			Spec: map[string]any{"provider": "openai", "upstream_protocol": "openai_chat", "upstream_model": "gpt-test", "api_key": "k"},
		},
		shim.AssetKey(domain.AssetKindHarness, "h-modeb"): {
			ID:   "h-modeb",
			Kind: domain.AssetKindHarness,
			Spec: map[string]any{
				"layer_image":      "prismbench/layer-test:local",
				"layer_mount":      "/opt/prism-harness",
				"layer_bin_dir":    "/opt/prism-harness/bin",
				"layer_invoke_cmd": []any{"agent", "exec", "{{instruction}}"},
				"layer_resume_cmd": []any{"agent", "resume", "{{resume_prompt}}"},
				"model_binding": map[string]any{
					"protocol":     "openai_chat",
					"base_url_env": "OPENAI_BASE_URL",
					"api_key_env":  "OPENAI_API_KEY",
					"model_env":    "OPENAI_MODEL",
				},
			},
		},
		shim.AssetKey(domain.AssetKindBenchmark, "modeb-task"): {
			ID:         "modeb-task",
			Kind:       domain.AssetKindBenchmark,
			SourcePath: taskDir,
			Spec:       map[string]any{"instruction": "Solve mode B task"},
		},
		shim.AssetKey(domain.AssetKindToolset, "shared-tools"): {
			ID:   "shared-tools",
			Kind: domain.AssetKindToolset,
			Spec: map[string]any{"project": "prismbench-shared-pool"},
		},
	}

	job := &domain.Job{ID: "job_mb", Mode: "docker"}
	attemptID := "att_mb"
	attemptDir := art.AttemptDir(job.ID, attemptID)
	trial := &domain.Trial{
		ID:              "tr_mb",
		JobID:           job.ID,
		ActiveAttemptID: attemptID,
		ArtifactDir:     attemptDir,
		Axes: map[string]string{
			domain.AssetKindModel:     "m1",
			domain.AssetKindHarness:   "h-modeb",
			domain.AssetKindBenchmark: "modeb-task",
			domain.AssetKindToolset:   "shared-tools",
		},
	}
	spec1 := shim.AttemptSpec{
		AttemptID:          attemptID,
		TrialID:            trial.ID,
		JobID:              job.ID,
		SliceNo:            1,
		AttemptDir:         attemptDir,
		Mode:               shim.ExecModeDocker,
		Job:                job,
		Trial:              trial,
		Assets:             assets,
		WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
	}
	spec1.ResolvePaths()

	events1, err := shim.NewEventLogWriter(spec1.EventsPath, attemptID, trial.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctrl1 := shim.NewControlState()
	done1 := make(chan shim.AttemptStatus, 1)
	go func() {
		st, runErr := runner.RunAttempt(context.Background(), spec1, ctrl1, events1, nil, nil)
		if runErr != nil {
			t.Errorf("slice 1 error: %v", runErr)
		}
		done1 <- st
	}()

	<-waitStarted
	ctrl1.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice})
	st1 := <-done1
	_ = events1.Close()

	if st1.State != domain.AttemptStatePaused || st1.SwapMode != shim.SwapModeColdSwap || st1.CheckpointImage == "" {
		t.Fatalf("expected Mode B cold-swap paused with checkpoint image, got %+v", st1)
	}

	mu.Lock()
	slice1Cmds := append([]string(nil), cmds...)
	cmds = nil
	waitUnblock = make(chan struct{})
	mu.Unlock()

	// Verify commit ran BEFORE netpause removal, and shared pool was never torn down via compose down.
	commitIdx, rmNetPauseIdx := -1, -1
	sawSharedPoolMount := false
	for i, c := range slice1Cmds {
		if strings.HasPrefix(c, "commit prism-att_mb-harness ") {
			commitIdx = i
		}
		if c == "rm -f prism-att_mb-netpause" {
			rmNetPauseIdx = i
		}
		if strings.Contains(c, "prismbench-shared-pool-toolbus-bus:/run/toolbus:ro") {
			sawSharedPoolMount = true
		}
		if strings.Contains(c, "compose") && strings.Contains(c, "prismbench-shared-pool") {
			t.Fatalf("shared pool must never be touched by compose commands: %s", c)
		}
	}
	if !sawSharedPoolMount {
		t.Fatalf("expected shared_pool bus mount attached to harness, cmds=%v", slice1Cmds)
	}
	if commitIdx < 0 || rmNetPauseIdx < 0 || commitIdx >= rmNetPauseIdx {
		t.Fatalf("Mode B commit (%d) must complete before removing netpause (%d), cmds=%v", commitIdx, rmNetPauseIdx, slice1Cmds)
	}

	// Slice 2: cold-resume from checkpoint image joins a fresh netpause container.
	spec2 := spec1
	spec2.SliceNo = 2
	spec2.Resume = true
	spec2.ResumeCount = 1
	spec2.CheckpointImage = st1.CheckpointImage
	spec2.PriorSlices = st1.Slices
	events2, err := shim.NewEventLogWriter(spec2.EventsPath, attemptID, trial.ID, st1.LastEventSeq)
	if err != nil {
		t.Fatal(err)
	}
	done2 := make(chan shim.AttemptStatus, 1)
	go func() {
		st, runErr := runner.RunAttempt(context.Background(), spec2, shim.NewControlState(), events2, nil, nil)
		if runErr != nil {
			t.Errorf("slice 2 error: %v", runErr)
		}
		done2 <- st
	}()
	<-waitStarted
	close(waitUnblock)
	st2 := <-done2
	_ = events2.Close()
	if st2.State != domain.AttemptStateCompleted {
		t.Fatalf("expected Mode B slice 2 completed, got %+v", st2)
	}
	mu.Lock()
	slice2Cmds := append([]string(nil), cmds...)
	mu.Unlock()
	sawFreshNetPause := false
	sawResumedHarness := false
	for _, c := range slice2Cmds {
		if strings.Contains(c, "run -d --name prism-att_mb-netpause --network prism-att_mb-net") && strings.Contains(c, "--pause") {
			sawFreshNetPause = true
		}
		if strings.Contains(c, "run -d --name prism-att_mb-harness --network container:prism-att_mb-netpause") && strings.Contains(c, st1.CheckpointImage) {
			sawResumedHarness = true
		}
	}
	if !sawFreshNetPause || !sawResumedHarness {
		t.Fatalf("slice 2 expected fresh netpause (%v) and resumed Mode B harness on container netns (%v), cmds=%v", sawFreshNetPause, sawResumedHarness, slice2Cmds)
	}
}
