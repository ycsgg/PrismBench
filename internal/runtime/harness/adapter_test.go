package harness

import (
	"path/filepath"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestLoadAndRenderDeclarativeHarnesses(t *testing.T) {
	claudePath := filepath.Join("..", "..", "..", "adapters", "harnesses", "claude-code.yaml")
	claude, err := LoadFile(claudePath)
	if err != nil {
		t.Fatalf("LoadFile claude-code: %v", err)
	}
	if claude.Spec.ContextProjection.MCPConfigFormat != "claude_json" {
		t.Fatalf("expected claude-code mcp_config_format=claude_json, got %q", claude.Spec.ContextProjection.MCPConfigFormat)
	}

	inv, err := claude.Render(RenderContext{
		JobID:           "job_1",
		TrialID:         "tr_01",
		ModelID:         "claude-sonnet-4-5",
		Instruction:     "Solve task 1",
		GatewayURL:      "http://model-gateway:8080",
		IsolatedHomeDir: DefaultIsolatedHomeDir,
	})
	if err != nil {
		t.Fatalf("Render claude-code: %v", err)
	}
	if inv.EnvMap["CLAUDE_CONFIG_DIR"] != DefaultIsolatedHomeDir+"/.claude" {
		t.Fatalf("expected declarative CLAUDE_CONFIG_DIR expanded, got %q", inv.EnvMap["CLAUDE_CONFIG_DIR"])
	}
	if inv.EnvMap["ANTHROPIC_BASE_URL"] != "http://model-gateway:8080" {
		t.Fatalf("unexpected ANTHROPIC_BASE_URL: %q", inv.EnvMap["ANTHROPIC_BASE_URL"])
	}
	if inv.EnvMap["ANTHROPIC_API_KEY"] != "prism-trial-tr_01" {
		t.Fatalf("unexpected ANTHROPIC_API_KEY: %q", inv.EnvMap["ANTHROPIC_API_KEY"])
	}
	if _, hasProxy := inv.EnvMap["HTTP_PROXY"]; hasProxy {
		t.Fatalf("offline trial should not set HTTP_PROXY")
	}
	if inv.Cmd[len(inv.Cmd)-1] != "Solve task 1" {
		t.Fatalf("expected instruction substituted in invoke_cmd, got %v", inv.Cmd)
	}

	codexPath := filepath.Join("..", "..", "..", "adapters", "harnesses", "codex-cli.yaml")
	codex, err := LoadFile(codexPath)
	if err != nil {
		t.Fatalf("LoadFile codex-cli: %v", err)
	}
	if codex.Spec.ContextProjection.MCPConfigFormat != "codex_toml" {
		t.Fatalf("expected codex-cli mcp_config_format=codex_toml, got %q", codex.Spec.ContextProjection.MCPConfigFormat)
	}
	inv2, err := codex.Render(RenderContext{
		JobID:               "job_1",
		TrialID:             "tr_02",
		ModelID:             "gpt-5-codex",
		Instruction:         "Solve task 2",
		ProxyURL:            "http://netdock-proxy:8081",
		CACertContainerPath: "/etc/prismbench/netdock-ca.crt",
		IsolatedHomeDir:     DefaultIsolatedHomeDir,
	})
	if err != nil {
		t.Fatalf("Render codex-cli: %v", err)
	}
	if inv2.EnvMap["CODEX_HOME"] != DefaultIsolatedHomeDir+"/.codex" {
		t.Fatalf("expected declarative CODEX_HOME expanded, got %q", inv2.EnvMap["CODEX_HOME"])
	}
	if inv2.EnvMap["OPENAI_BASE_URL"] != "http://model-gateway:8080/v1" {
		t.Fatalf("unexpected OPENAI_BASE_URL: %q", inv2.EnvMap["OPENAI_BASE_URL"])
	}
	if inv2.EnvMap["HTTPS_PROXY"] != "http://netdock-proxy:8081" {
		t.Fatalf("expected HTTPS_PROXY set, got %q", inv2.EnvMap["HTTPS_PROXY"])
	}
	if inv2.EnvMap["SSL_CERT_FILE"] != "/etc/prismbench/netdock-ca.crt" {
		t.Fatalf("expected SSL_CERT_FILE set, got %q", inv2.EnvMap["SSL_CERT_FILE"])
	}
	if inv2.EnvMap["NO_PROXY"] != "model-gateway,localhost,127.0.0.1" {
		t.Fatalf("expected NO_PROXY set, got %q", inv2.EnvMap["NO_PROXY"])
	}

	smokePath := filepath.Join("..", "..", "..", "examples", "adapters", "harnesses", "smoke-agent.yaml")
	smoke, err := LoadFile(smokePath)
	if err != nil {
		t.Fatalf("LoadFile smoke-agent: %v", err)
	}
	inv3, err := smoke.Render(RenderContext{
		JobID:       "job_smoke",
		TrialID:     "tr_smoke",
		ModelID:     "gpt-5-codex",
		Instruction: "Run smoke check",
	})
	if err != nil {
		t.Fatalf("Render smoke-agent: %v", err)
	}
	if inv3.Image != "prismbench/harness-smoke:local" {
		t.Fatalf("unexpected smoke image: %q", inv3.Image)
	}
	if inv3.EnvMap["OPENAI_BASE_URL"] != "http://model-gateway:8080/v1" {
		t.Fatalf("unexpected smoke OPENAI_BASE_URL: %q", inv3.EnvMap["OPENAI_BASE_URL"])
	}
}

func TestModelSlotsFallbackAndConfigTemplate(t *testing.T) {
	// 1. Verify smoke-agent.yaml injects both primary and subagent slots, with fallback_slot inheritance
	smokePath := filepath.Join("..", "..", "..", "examples", "adapters", "harnesses", "smoke-agent.yaml")
	smoke, err := LoadFile(smokePath)
	if err != nil {
		t.Fatalf("LoadFile smoke-agent: %v", err)
	}

	// Only primary provided -> subagent inherits primary via fallback_slot
	invFallback, err := smoke.Render(RenderContext{
		JobID:       "job_1",
		TrialID:     "tr_fb",
		SlotAliases: map[string]string{"primary": "slot/primary"},
		Instruction: "check",
	})
	if err != nil {
		t.Fatalf("Render fallback: %v", err)
	}
	if invFallback.EnvMap["OPENAI_MODEL"] != "slot/primary" || invFallback.EnvMap["PRISM_SUBAGENT_MODEL"] != "slot/primary" {
		t.Fatalf("expected fallback_slot inheritance to slot/primary, got OPENAI_MODEL=%q PRISM_SUBAGENT_MODEL=%q",
			invFallback.EnvMap["OPENAI_MODEL"], invFallback.EnvMap["PRISM_SUBAGENT_MODEL"])
	}

	// Both primary and subagent provided -> distinct aliases injected
	invDual, err := smoke.Render(RenderContext{
		JobID:   "job_1",
		TrialID: "tr_dual",
		SlotAliases: map[string]string{
			"primary":  "slot/primary",
			"subagent": "slot/subagent",
		},
		Instruction: "check",
	})
	if err != nil {
		t.Fatalf("Render dual: %v", err)
	}
	if invDual.EnvMap["OPENAI_MODEL"] != "slot/primary" || invDual.EnvMap["PRISM_SUBAGENT_MODEL"] != "slot/subagent" {
		t.Fatalf("expected distinct slot aliases, got OPENAI_MODEL=%q PRISM_SUBAGENT_MODEL=%q",
			invDual.EnvMap["OPENAI_MODEL"], invDual.EnvMap["PRISM_SUBAGENT_MODEL"])
	}

	// 2. Verify config_template + config_path rendering
	custom := &Adapter{
		ID: "custom-multi",
		Spec: AdapterSpec{
			Image: "prismbench/custom:local",
			ModelBinding: ModelBinding{
				Protocol:       "openai_chat",
				BaseURLEnv:     "OPENAI_BASE_URL",
				APIKeyEnv:      "OPENAI_API_KEY",
				ConfigPath:     "/etc/agent/models.json",
				ConfigTemplate: `{"base_url":"{{base_url}}","api_key":"{{api_key}}","planner":"{{slot.planner}}","executor":"{{slot.executor}}"}`,
				ModelSlots: map[string]ModelSlotSpec{
					"planner":  {Env: "PLANNER_MODEL", Required: true},
					"executor": {Env: "EXECUTOR_MODEL", FallbackSlot: "planner"},
				},
			},
		},
	}
	invCfg, err := custom.Render(RenderContext{
		TrialID: "tr_cfg",
		SlotAliases: map[string]string{
			"planner":  "slot/planner",
			"executor": "slot/executor",
		},
	})
	if err != nil {
		t.Fatalf("Render custom config_template: %v", err)
	}
	if invCfg.ConfigFile == nil || invCfg.ConfigFile.ContainerPath != "/etc/agent/models.json" {
		t.Fatalf("expected rendered ConfigFile, got %+v", invCfg.ConfigFile)
	}
	wantJSON := `{"base_url":"http://model-gateway:8080/v1","api_key":"prism-trial-tr_cfg","planner":"slot/planner","executor":"slot/executor"}`
	if invCfg.ConfigFile.Content != wantJSON {
		t.Fatalf("rendered config = %s, want %s", invCfg.ConfigFile.Content, wantJSON)
	}
}

func TestModeBInjectHarnessSuffixPathAndIsolatedHome(t *testing.T) {
	codex := &Adapter{
		ID: "codex-cli",
		Spec: AdapterSpec{
			Image:          "prismbench/harness-codex-cli:v0",
			LayerImage:     "prismbench/harness-layer-codex:local",
			LayerMount:     "/opt/prism-harness",
			LayerBinDir:    "/opt/prism-harness/bin",
			LayerInvokeCmd: []string{"/opt/prism-harness/bin/codex", "exec", "{{instruction}}"},
			Env:            map[string]string{"CODEX_HOME": "{{isolated_home}}/.codex"},
			ModelBinding: ModelBinding{
				Protocol:   "openai_responses",
				BaseURLEnv: "OPENAI_BASE_URL",
				APIKeyEnv:  "OPENAI_API_KEY",
				ModelEnv:   "OPENAI_MODEL",
			},
		},
	}

	inv, err := codex.Render(RenderContext{
		JobID:           "job_b",
		TrialID:         "tr_b",
		ModelID:         "slot/primary",
		Instruction:     "Fix /app/service bug",
		WorkspaceDir:    "/app/service",
		InjectLayer:     true,
		NativePath:      "/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin",
		ToolDockEnabled: true,
		ExtraEnv: map[string]string{
			// Simulate ToolDock prefix PATH passed in ExtraEnv — Mode B MUST ignore it!
			"PATH":               "/opt/tool-shims/bin:/usr/bin:/bin",
			"TOOLBUS_SOCKET_DIR": "/run/toolbus",
		},
	})
	if err != nil {
		t.Fatalf("Render Mode B: %v", err)
	}

	wantPATH := "/opt/app-venv/bin:/usr/local/bin:/usr/bin:/bin:/opt/prism-harness/bin:/opt/tool-shims/bin"
	if inv.EnvMap["PATH"] != wantPATH {
		t.Fatalf("Mode B PATH = %q, want %q", inv.EnvMap["PATH"], wantPATH)
	}
	if inv.EnvMap["HOME"] != DefaultIsolatedHomeDir {
		t.Fatalf("expected isolated HOME=%q, got %q", DefaultIsolatedHomeDir, inv.EnvMap["HOME"])
	}
	if inv.EnvMap["CODEX_HOME"] != DefaultIsolatedHomeDir+"/.codex" {
		t.Fatalf("expected CODEX_HOME=%q, got %q", DefaultIsolatedHomeDir+"/.codex", inv.EnvMap["CODEX_HOME"])
	}
	if inv.EnvMap["TOOLBUS_SOCKET_DIR"] != "/run/toolbus" {
		t.Fatalf("expected non-PATH ExtraEnv preserved, got %+v", inv.EnvMap)
	}
	if len(inv.Cmd) != 3 || inv.Cmd[0] != "/opt/prism-harness/bin/codex" || inv.Cmd[2] != "Fix /app/service bug" {
		t.Fatalf("expected LayerInvokeCmd rendered, got %v", inv.Cmd)
	}
}

func TestImplicitToolbusDefaultsAndSingleModeLayerOnly(t *testing.T) {
	asset := &domain.Asset{
		ID:   "layer-only-agent",
		Kind: domain.AssetKindHarness,
		Name: "Layer Only Agent",
		Spec: map[string]any{
			"layer_image": "prismbench/harness-layer-only:local",
			"env": map[string]any{
				"CUSTOM_AGENT_HOME": "{{isolated_home}}/.custom",
			},
			"model_binding": map[string]any{
				"protocol":        "openai_chat",
				"base_url_env":    "OPENAI_BASE_URL",
				"api_key_env":     "OPENAI_API_KEY",
				"model_env":       "OPENAI_MODEL",
				"config_path":     "/root/.codex/config.toml",
				"config_template": `model = "{{model}}"`,
			},
			"invoke_cmd": []any{"agent", "{{instruction}}"},
		},
	}

	ad, err := FromAsset(asset)
	if err != nil {
		t.Fatalf("FromAsset: %v", err)
	}
	if ad.HasMonolithicImage() || !ad.SupportsLayerInjection() {
		t.Fatalf("expected layer-only harness flags, got mono=%v layer=%v", ad.HasMonolithicImage(), ad.SupportsLayerInjection())
	}
	if ad.Spec.ToolbusAttach.SocketMount != DefaultToolbusSocketMount ||
		ad.Spec.ToolbusAttach.ShimsBin != DefaultToolbusShimsBin ||
		ad.Spec.ToolbusAttach.ProfileHook != DefaultToolbusProfileHook {
		t.Fatalf("expected implicit toolbus defaults, got %+v", ad.Spec.ToolbusAttach)
	}

	inv, err := ad.Render(RenderContext{
		TrialID:         "tr_lo",
		ModelID:         "slot/primary",
		Instruction:     "build pricing page",
		InjectLayer:     true,
		IsolatedHomeDir: DefaultIsolatedHomeDir,
	})
	if err != nil {
		t.Fatalf("Render layer-only: %v", err)
	}
	wantEnvKeys := map[string]string{
		"HOME":              DefaultIsolatedHomeDir,
		"XDG_CONFIG_HOME":   DefaultIsolatedHomeDir + "/.config",
		"XDG_CACHE_HOME":    DefaultIsolatedHomeDir + "/.cache",
		"XDG_DATA_HOME":     DefaultIsolatedHomeDir + "/.local/share",
		"XDG_STATE_HOME":    DefaultIsolatedHomeDir + "/.local/state",
		"CUSTOM_AGENT_HOME": DefaultIsolatedHomeDir + "/.custom",
	}
	for k, want := range wantEnvKeys {
		if inv.EnvMap[k] != want {
			t.Fatalf("env[%s] = %q, want %q", k, inv.EnvMap[k], want)
		}
	}
	for _, leaked := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "LANCER_SESSIONS_ROOT"} {
		if _, exists := inv.EnvMap[leaked]; exists {
			t.Fatalf("generic Render must NOT hardcode harness-specific env %q", leaked)
		}
	}
	if inv.ConfigFile == nil || inv.ConfigFile.ContainerPath != DefaultIsolatedHomeDir+"/.codex/config.toml" {
		t.Fatalf("expected /root config_path remapped under isolated home, got %+v", inv.ConfigFile)
	}
}
