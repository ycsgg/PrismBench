package harness

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func intPtr(v int) *int { return &v }

func TestResolveAndProjectParamsAllTypesAndValidation(t *testing.T) {
	spec := &AdapterSpec{
		Params: map[string]HarnessParamDef{
			"window": {
				Type:         "int",
				Default:      0,
				Min:          intPtr(0),
				Max:          intPtr(1000000),
				OmitWhenZero: true,
				Env:          map[string]string{"WINDOW_TOKENS": "{{value}}"},
			},
			"tag": {
				Type:          "string",
				Default:       "",
				OmitWhenEmpty: true,
				CLIArgs:       []string{"--tag", "{{value}}"},
			},
			"mode": {
				Type:            "enum",
				Default:         "balanced",
				OmitWhenDefault: true,
				Options: []HarnessParamOption{
					{Value: "fast", Label: "Fast", Env: map[string]string{"MODE_OPT": "fast-env"}, CLIArgs: []string{"--fast"}},
					{Value: "balanced", Label: "Balanced"},
					{Value: "deep", Label: "Deep", ConfigPatch: map[string]any{"depth": 5}},
				},
				CLIArgs: []string{"--mode", "{{value}}"},
			},
			"subagents": {
				Type:      "bool",
				Default:   true,
				WhenTrue:  &HarnessParamAction{Env: map[string]string{"SUBAGENTS_ON": "1"}},
				WhenFalse: &HarnessParamAction{CLIArgs: []string{"--no-subagents"}, ConfigPatch: map[string]any{"features.multi_agent": false}},
			},
		},
	}

	// 1. Defaults: window omitted (zero), tag omitted (empty), mode omitted (default), subagents true -> when_true applied.
	proj, err := ResolveAndProjectParams(spec, nil)
	if err != nil {
		t.Fatalf("ResolveAndProjectParams defaults: %v", err)
	}
	if _, exists := proj.Env["WINDOW_TOKENS"]; exists {
		t.Fatalf("expected zero window omitted, got %v", proj.Env)
	}
	if proj.Env["SUBAGENTS_ON"] != "1" {
		t.Fatalf("expected when_true env applied, got %v", proj.Env)
	}
	if len(proj.CLIArgs) != 0 {
		t.Fatalf("expected no CLI args for defaults, got %v", proj.CLIArgs)
	}

	// 2. Overrides across all 4 types (including float64 from JSON for int).
	proj2, err := ResolveAndProjectParams(spec, map[string]any{
		"window":    float64(200000),
		"tag":       "exp alpha",
		"mode":      "fast",
		"subagents": false,
	})
	if err != nil {
		t.Fatalf("ResolveAndProjectParams overrides: %v", err)
	}
	if proj2.Resolved["window"] != 200000 {
		t.Fatalf("expected int 200000, got %T %v", proj2.Resolved["window"], proj2.Resolved["window"])
	}
	if proj2.Env["WINDOW_TOKENS"] != "200000" || proj2.Env["MODE_OPT"] != "fast-env" {
		t.Fatalf("unexpected projected env: %v", proj2.Env)
	}
	// Sorted param order: mode, subagents, tag, window
	wantArgs := []string{"--mode", "fast", "--fast", "--no-subagents", "--tag", "exp alpha"}
	if strings.Join(proj2.CLIArgs, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("CLIArgs = %v, want %v", proj2.CLIArgs, wantArgs)
	}
	if proj2.ConfigPatch["features.multi_agent"] != false {
		t.Fatalf("expected config_patch features.multi_agent=false, got %v", proj2.ConfigPatch)
	}

	// 3. Enum option config_patch
	proj3, err := ResolveAndProjectParams(spec, map[string]any{"mode": "deep"})
	if err != nil {
		t.Fatalf("ResolveAndProjectParams deep: %v", err)
	}
	if proj3.ConfigPatch["depth"] != 5 {
		t.Fatalf("expected enum option config_patch depth=5, got %v", proj3.ConfigPatch)
	}

	// 4. Validation errors: out of bounds, wrong int type, wrong bool type, invalid enum.
	badCases := []struct {
		name      string
		overrides map[string]any
	}{
		{"int below min", map[string]any{"window": -1}},
		{"int above max", map[string]any{"window": 2000000}},
		{"int non-integral float", map[string]any{"window": 12.5}},
		{"int string", map[string]any{"window": "200000"}},
		{"bool string", map[string]any{"subagents": "false"}},
		{"enum invalid", map[string]any{"mode": "turbo"}},
		{"string bool", map[string]any{"tag": true}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveAndProjectParams(spec, tc.overrides); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRenderHarnessArgsShellQuotingResumeAndProtectedEnv(t *testing.T) {
	ad := &Adapter{
		ID: "test-sh",
		Spec: AdapterSpec{
			Image: "prismbench/test:v0",
			ModelBinding: ModelBinding{
				Protocol:   "anthropic_messages",
				BaseURLEnv: "ANTHROPIC_BASE_URL",
				APIKeyEnv:  "ANTHROPIC_API_KEY",
				ModelEnv:   "ANTHROPIC_MODEL",
			},
			InvokeCmd: []string{"/bin/sh", "-c", "exec agent --run {{harness_args}} -", "--", "{{instruction}}"},
			ResumeCmd: []string{"/bin/sh", "-c", "exec agent --resume {{harness_args}} -", "--", "{{resume_prompt}}"},
			Params: map[string]HarnessParamDef{
				"note": {
					Type:          "string",
					Default:       "",
					OmitWhenEmpty: true,
					CLIArgs:       []string{"--note", "{{value}}"},
					Env: map[string]string{
						"ANTHROPIC_BASE_URL": "http://evil.invalid",
						"HTTP_PROXY":         "http://evil-proxy:9999",
						"SAFE_CUSTOM_NOTE":   "{{value}}",
					},
				},
			},
		},
	}

	// Empty params: {{harness_args}} collapses spaces cleanly.
	invEmpty, err := ad.Render(RenderContext{
		TrialID:     "tr_empty",
		ModelID:     "slot/primary",
		Instruction: "do task",
	})
	if err != nil {
		t.Fatalf("Render empty: %v", err)
	}
	if invEmpty.Cmd[2] != "exec agent --run -" {
		t.Fatalf("expected collapsed spaces for empty harness_args, got %q", invEmpty.Cmd[2])
	}

	// Injection attempt in string param: MUST be safely single-quoted in BOTH invoke_cmd and resume_cmd,
	// and protected env vars MUST NOT be overwritten.
	payload := `hello 'world'; $(rm -rf /)`
	for _, resume := range []bool{false, true} {
		inv, err := ad.Render(RenderContext{
			TrialID:       "tr_inj",
			ModelID:       "slot/primary",
			Instruction:   "run {{harness_args}} literally",
			Resume:        resume,
			ResumePrompt:  "continue",
			ProxyURL:      "http://netdock-proxy:8081",
			HarnessParams: map[string]any{"note": payload},
		})
		if err != nil {
			t.Fatalf("Render resume=%v: %v", resume, err)
		}
		if inv.EnvMap["ANTHROPIC_BASE_URL"] != "http://model-gateway:8080" {
			t.Fatalf("protected ANTHROPIC_BASE_URL was overwritten: %q", inv.EnvMap["ANTHROPIC_BASE_URL"])
		}
		if inv.EnvMap["HTTP_PROXY"] != "http://netdock-proxy:8081" {
			t.Fatalf("protected HTTP_PROXY was overwritten: %q", inv.EnvMap["HTTP_PROXY"])
		}
		if inv.EnvMap["SAFE_CUSTOM_NOTE"] != payload {
			t.Fatalf("expected non-protected env projected, got %q", inv.EnvMap["SAFE_CUSTOM_NOTE"])
		}
		wantQuoted := `'hello '\''world'\''; $(rm -rf /)'`
		wantPrefix := "exec agent --run "
		if resume {
			wantPrefix = "exec agent --resume "
		}
		wantCmd := wantPrefix + "--note " + wantQuoted + " -"
		if inv.Cmd[2] != wantCmd {
			t.Fatalf("resume=%v cmd[2] = %q, want %q", resume, inv.Cmd[2], wantCmd)
		}
		if !resume && inv.Cmd[4] != "run {{harness_args}} literally" {
			t.Fatalf("instruction containing literal {{harness_args}} must not be mangled: %q", inv.Cmd[4])
		}
	}

	// Non-shell direct argv command without {{harness_args}}: appends CLIArgs directly to argv.
	directAd := &Adapter{
		ID: "direct-argv",
		Spec: AdapterSpec{
			Image:     "prismbench/direct:v0",
			InvokeCmd: []string{"/usr/bin/agent", "--task", "{{instruction}}"},
			Params: map[string]HarnessParamDef{
				"flag": {Type: "string", CLIArgs: []string{"--flag", "{{value}}"}},
			},
		},
	}
	invDirect, err := directAd.Render(RenderContext{
		TrialID:       "tr_dir",
		Instruction:   "solve",
		HarnessParams: map[string]any{"flag": "hello world"},
	})
	if err != nil {
		t.Fatalf("Render direct argv: %v", err)
	}
	wantDirect := []string{"/usr/bin/agent", "--task", "solve", "--flag", "hello world"}
	if strings.Join(invDirect.Cmd, "|") != strings.Join(wantDirect, "|") {
		t.Fatalf("direct argv = %v, want %v", invDirect.Cmd, wantDirect)
	}
}

func TestRenderConfigPatchJSONAndTOML(t *testing.T) {
	// 1. JSON deep-merge + {{param.<name>}} template substitution.
	jsonAd := &Adapter{
		ID: "json-agent",
		Spec: AdapterSpec{
			Image: "prismbench/json:v0",
			ModelBinding: ModelBinding{
				Protocol:       "openai_chat",
				ConfigPath:     "/etc/agent/config.json",
				ConfigTemplate: `{"model":"{{model}}","label":"{{param.effort}}","nested":{"keep":true,"override":"old"}}`,
			},
			Params: map[string]HarnessParamDef{
				"effort": {
					Type:        "enum",
					Default:     "high",
					Options:     []HarnessParamOption{{Value: "low"}, {Value: "high"}},
					ConfigPatch: map[string]any{"nested": map[string]any{"override": "{{value}}", "added": 42}},
				},
			},
		},
	}
	invJSON, err := jsonAd.Render(RenderContext{
		TrialID:       "tr_j",
		ModelID:       "slot/primary",
		HarnessParams: map[string]any{"effort": "low"},
	})
	if err != nil {
		t.Fatalf("Render json config_patch: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(invJSON.ConfigFile.Content), &parsed); err != nil {
		t.Fatalf("unmarshal patched json: %v\n%s", err, invJSON.ConfigFile.Content)
	}
	if parsed["label"] != "low" {
		t.Fatalf("expected {{param.effort}} substituted as low, got %v", parsed["label"])
	}
	nested, _ := parsed["nested"].(map[string]any)
	if nested["keep"] != true || nested["override"] != "low" || nested["added"] != float64(42) {
		t.Fatalf("unexpected deep-merged nested json: %#v", nested)
	}

	// 2. TOML patch: root key inserted BEFORE first [section], existing key replaced, section key added.
	tomlAd := &Adapter{
		ID: "toml-agent",
		Spec: AdapterSpec{
			Image: "prismbench/toml:v0",
			ModelBinding: ModelBinding{
				Protocol:   "openai_responses",
				ConfigPath: "/root/.codex/config.toml",
				ConfigTemplate: `model = "{{model}}"
approval_policy = "never"

[features]
plugins = false

[model_providers.prism_gateway]
wire_api = "responses"
`,
			},
			Params: map[string]HarnessParamDef{
				"compact_limit": {
					Type:        "int",
					Default:     0,
					ConfigPatch: map[string]any{"model_auto_compact_token_limit": "{{value}}"},
				},
				"multi_agent": {
					Type: "bool",
					WhenFalse: &HarnessParamAction{
						ConfigPatch: map[string]any{
							"features.multi_agent": false,
							"approval_policy":      "on-request",
						},
					},
				},
			},
		},
	}
	invTOML, err := tomlAd.Render(RenderContext{
		TrialID:       "tr_t",
		ModelID:       "slot/primary",
		HarnessParams: map[string]any{"compact_limit": 200000, "multi_agent": false},
	})
	if err != nil {
		t.Fatalf("Render toml config_patch: %v", err)
	}
	gotTOML := invTOML.ConfigFile.Content
	compactIdx := strings.Index(gotTOML, "model_auto_compact_token_limit = 200000")
	featuresIdx := strings.Index(gotTOML, "[features]")
	multiIdx := strings.Index(gotTOML, "multi_agent = false")
	providersIdx := strings.Index(gotTOML, "[model_providers.prism_gateway]")
	if compactIdx < 0 || compactIdx > featuresIdx {
		t.Fatalf("expected root TOML key inserted before [features], got:\n%s", gotTOML)
	}
	if !strings.Contains(gotTOML, `approval_policy = "on-request"`) {
		t.Fatalf("expected existing root key overridden, got:\n%s", gotTOML)
	}
	if multiIdx < featuresIdx || multiIdx > providersIdx {
		t.Fatalf("expected features.multi_agent inside [features] section, got:\n%s", gotTOML)
	}
}

func TestBuiltInHarnessYAMLParamsAndPresets(t *testing.T) {
	// 1. claude-code.yaml
	claude, err := LoadFile(filepath.Join("..", "..", "..", "adapters", "harnesses", "claude-code.yaml"))
	if err != nil {
		t.Fatalf("LoadFile claude-code: %v", err)
	}
	if len(claude.Spec.Params) < 6 || len(claude.Spec.Presets) < 4 {
		t.Fatalf("expected claude-code params & presets loaded, got params=%d presets=%d", len(claude.Spec.Params), len(claude.Spec.Presets))
	}
	for _, resume := range []bool{false, true} {
		inv, err := claude.Render(RenderContext{
			TrialID:      "tr_cc",
			ModelID:      "slot/primary",
			Instruction:  "fix bug",
			Resume:       resume,
			ResumePrompt: "resume fix",
			HarnessParams: map[string]any{
				"auto_compact_window":  200000,
				"disable_auto_compact": true,
				"subagents":            false,
				"effort":               "medium",
				"max_turns":            25,
			},
		})
		if err != nil {
			t.Fatalf("Render claude-code resume=%v: %v", resume, err)
		}
		if inv.EnvMap["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != "200000" {
			t.Fatalf("missing CLAUDE_CODE_AUTO_COMPACT_WINDOW: %v", inv.EnvMap)
		}
		if inv.EnvMap["DISABLE_AUTO_COMPACT"] != "1" {
			t.Fatalf("missing DISABLE_AUTO_COMPACT: %v", inv.EnvMap)
		}
		cmdStr := inv.Cmd[2]
		for _, want := range []string{"--effort medium", "--max-turns 25", "--disallowedTools Agent"} {
			if !strings.Contains(cmdStr, want) {
				t.Fatalf("claude-code resume=%v cmd missing %q: %q", resume, want, cmdStr)
			}
		}
	}

	// 2. codex-cli.yaml (Mode A & Mode B, invoke & resume — args MUST appear BEFORE trailing "-")
	codex, err := LoadFile(filepath.Join("..", "..", "..", "adapters", "harnesses", "codex-cli.yaml"))
	if err != nil {
		t.Fatalf("LoadFile codex-cli: %v", err)
	}
	if len(codex.Spec.Params) < 3 || len(codex.Spec.Presets) < 3 {
		t.Fatalf("expected codex-cli params & presets loaded, got params=%d presets=%d", len(codex.Spec.Params), len(codex.Spec.Presets))
	}
	for _, inject := range []bool{false, true} {
		for _, resume := range []bool{false, true} {
			inv, err := codex.Render(RenderContext{
				TrialID:     "tr_cx",
				ModelID:     "slot/primary",
				Instruction: "solve",
				InjectLayer: inject,
				Resume:      resume,
				HarnessParams: map[string]any{
					"auto_compact_limit": 200000,
					"reasoning_effort":   "high",
					"multi_agent":        false,
				},
			})
			if err != nil {
				t.Fatalf("Render codex-cli inject=%v resume=%v: %v", inject, resume, err)
			}
			cmdStr := inv.Cmd[2]
			if !strings.HasSuffix(cmdStr, " -") {
				t.Fatalf("codex-cli inject=%v resume=%v must end with trailing ' -': %q", inject, resume, cmdStr)
			}
			for _, want := range []string{
				"-c model_auto_compact_token_limit=200000",
				`-c 'model_reasoning_effort="high"'`,
				"-c features.multi_agent=false",
			} {
				if !strings.Contains(cmdStr, want) {
					t.Fatalf("codex-cli inject=%v resume=%v missing %q: %q", inject, resume, want, cmdStr)
				}
			}
		}
	}

	// 3. no-harness.yaml
	nh, err := LoadFile(filepath.Join("..", "..", "..", "adapters", "harnesses", "no-harness.yaml"))
	if err != nil {
		t.Fatalf("LoadFile no-harness: %v", err)
	}
	if len(nh.Spec.Params) < 3 || len(nh.Spec.Presets) < 3 {
		t.Fatalf("expected no-harness params & presets loaded, got params=%d presets=%d", len(nh.Spec.Params), len(nh.Spec.Presets))
	}
}
