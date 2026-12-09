package mcpdock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"gopkg.in/yaml.v3"
)

func TestParseAssetAllTransports(t *testing.T) {
	stdioAsset := &domain.Asset{
		ID:   "fs-echo",
		Kind: AssetKindMCP,
		Spec: map[string]any{
			"transport": "stdio",
			"command":   "python3",
			"args":      []any{"-u", "server.py"},
			"env":       map[string]any{"PYTHONUNBUFFERED": "1"},
		},
	}
	s1, err := ParseAsset(stdioAsset)
	if err != nil {
		t.Fatalf("ParseAsset stdio: %v", err)
	}
	if s1.Name != "fs-echo" || s1.Transport != TransportStdio || s1.Command != "python3" || len(s1.Args) != 2 || s1.Env["PYTHONUNBUFFERED"] != "1" {
		t.Fatalf("unexpected stdio spec: %+v", s1)
	}

	httpAsset := &domain.Asset{
		ID:   "docs-http",
		Kind: AssetKindMCP,
		Spec: map[string]any{
			"transport": "streamable_http",
			"url":       "http://127.0.0.1:8787/mcp",
			"headers":   map[string]any{"Authorization": "Bearer tok"},
		},
	}
	s2, err := ParseAsset(httpAsset)
	if err != nil {
		t.Fatalf("ParseAsset http: %v", err)
	}
	if s2.Transport != TransportStreamableHTTP || s2.URL != "http://127.0.0.1:8787/mcp" || s2.Headers["Authorization"] != "Bearer tok" {
		t.Fatalf("unexpected http spec: %+v", s2)
	}

	tdAsset := &domain.Asset{
		ID:   "tooldock-mcp",
		Kind: AssetKindMCP,
		Spec: map[string]any{
			"transport":   "tooldock_mcp",
			"tool_prefix": "td_",
		},
	}
	s3, err := ParseAsset(tdAsset)
	if err != nil {
		t.Fatalf("ParseAsset tooldock_mcp: %v", err)
	}
	if s3.Transport != TransportToolDockMCP || s3.ToolPrefix != "td_" {
		t.Fatalf("unexpected tooldock_mcp spec: %+v", s3)
	}

	// Invalid stdio missing command
	if _, err := ParseAsset(&domain.Asset{
		ID:   "bad",
		Kind: AssetKindMCP,
		Spec: map[string]any{"transport": "stdio"},
	}); err == nil {
		t.Fatalf("expected error for stdio asset without command")
	}
}

func TestPrepareClaudeJSONMultipleComposableServers(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "toolbus-mcp")
	fakeCatalog := filepath.Join(dir, "catalog.json")
	_ = os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(fakeCatalog, []byte(`{"tools":[]}`), 0o644)

	claude := &harness.Adapter{
		ID: "claude-code",
		Spec: harness.AdapterSpec{
			ContextProjection: harness.ContextProjection{
				MCPConfigPath:   "/root/.claude/mcp.json",
				MCPConfigFormat: FormatClaudeJSON,
			},
		},
	}

	proj, err := Prepare(PrepareOptions{
		TrialDir:        dir,
		TrialID:         "tr_claude_01",
		Adapter:         claude,
		ToolDockActive:  true,
		ToolDockCatalog: fakeCatalog,
		ToolBusMCPBin:   fakeBin,
		IsolatedHomeDir: harness.DefaultIsolatedHomeDir,
		MCPAssets: []*domain.Asset{
			{
				ID:   "tooldock-mcp",
				Kind: AssetKindMCP,
				Spec: map[string]any{
					"transport":   "tooldock_mcp",
					"tool_prefix": "td_",
				},
			},
			{
				ID:   "remote-docs",
				Kind: AssetKindMCP,
				Spec: map[string]any{
					"transport": "streamable_http",
					"url":       "https://docs.internal/mcp",
					"headers":   map[string]any{"X-Token": "abc"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Prepare claude: %v", err)
	}
	if proj.MergedIntoBase {
		t.Fatalf("expected standalone mount for Claude Code mcp.json")
	}
	if proj.Format != FormatClaudeJSON {
		t.Fatalf("format = %q, want %q", proj.Format, FormatClaudeJSON)
	}
	if proj.ConfigTargetPath != harness.DefaultIsolatedHomeDir+"/.claude/mcp.json" {
		t.Fatalf("unexpected target path: %q", proj.ConfigTargetPath)
	}

	// Verify 3 mounts: toolbus-mcp binary, catalog.json, mcp.json
	var sawBin, sawCat, sawCfg bool
	for _, m := range proj.Mounts {
		switch m.ContainerPath {
		case DefaultToolBusMCPContainerBin:
			sawBin = m.ReadOnly
		case DefaultToolBusMCPCatalogContainer:
			sawCat = m.ReadOnly
		case harness.DefaultIsolatedHomeDir + "/.claude/mcp.json":
			sawCfg = m.ReadOnly
		}
	}
	if !sawBin || !sawCat || !sawCfg {
		t.Fatalf("missing expected mounts: bin=%v cat=%v cfg=%v (%+v)", sawBin, sawCat, sawCfg, proj.Mounts)
	}

	raw, err := os.ReadFile(proj.ConfigHostPath)
	if err != nil {
		t.Fatalf("read rendered mcp.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, string(raw))
	}
	servers := doc["mcpServers"].(map[string]any)
	tdSrv := servers["tooldock-mcp"].(map[string]any)
	if tdSrv["command"] != DefaultToolBusMCPContainerBin {
		t.Fatalf("unexpected tooldock-mcp command: %+v", tdSrv)
	}
	httpSrv := servers["remote-docs"].(map[string]any)
	if httpSrv["type"] != "http" || httpSrv["url"] != "https://docs.internal/mcp" {
		t.Fatalf("unexpected remote-docs entry: %+v", httpSrv)
	}
}

func TestPrepareCodexTOMLMergedIntoExistingConfig(t *testing.T) {
	dir := t.TempDir()
	codex := &harness.Adapter{
		ID: "codex-cli",
		Spec: harness.AdapterSpec{
			ContextProjection: harness.ContextProjection{
				MCPConfigPath:   "/root/.codex/config.toml",
				MCPConfigFormat: FormatCodexTOML,
			},
		},
	}

	existing := &harness.RenderedConfigFile{
		ContainerPath: harness.DefaultIsolatedHomeDir + "/.codex/config.toml",
		Content:       "model = \"slot/primary\"\nmodel_provider = \"prism_gateway\"\n",
	}

	proj, err := Prepare(PrepareOptions{
		TrialDir:        dir,
		TrialID:         "tr_codex_01",
		Adapter:         codex,
		ExistingConfig:  existing,
		IsolatedHomeDir: harness.DefaultIsolatedHomeDir,
		MCPAssets: []*domain.Asset{
			{
				ID:   "echo-stdio",
				Kind: AssetKindMCP,
				Spec: map[string]any{
					"transport": "stdio",
					"command":   "python3",
					"args":      []any{"-u", "-c", "print('hi')"},
					"env":       map[string]any{"FOO": "bar"},
				},
			},
			{
				ID:   "http-srv",
				Kind: AssetKindMCP,
				Spec: map[string]any{
					"transport": "streamable_http",
					"url":       "http://127.0.0.1:8787/mcp",
					"headers":   map[string]any{"Authorization": "Bearer secret"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Prepare codex: %v", err)
	}
	if !proj.MergedIntoBase {
		t.Fatalf("expected Codex config.toml to merge into ExistingConfig")
	}
	if len(proj.Mounts) != 0 {
		t.Fatalf("merged config should not create duplicate mount, got %+v", proj.Mounts)
	}

	wantSubstrings := []string{
		`model = "slot/primary"`,
		`[mcp_servers.echo-stdio]`,
		`command = "python3"`,
		`args = ["-u", "-c", "print('hi')"]`,
		`env = { FOO = "bar" }`,
		`[mcp_servers.http-srv]`,
		`url = "http://127.0.0.1:8787/mcp"`,
		`http_headers = { Authorization = "Bearer secret" }`,
	}
	for _, sub := range wantSubstrings {
		if !strings.Contains(proj.MergedContent, sub) {
			t.Fatalf("expected %q in merged Codex TOML:\n%s", sub, proj.MergedContent)
		}
	}
}

func TestPrepareLancerJSONMergedWithoutModifyingLancerYAML(t *testing.T) {
	dir := t.TempDir()
	// Lancer adapter does not set mcp_config_path / mcp_config_format explicitly;
	// mcpdock should infer lancer_json and merge into /etc/prism-lancer/config.json!
	lancer := &harness.Adapter{
		ID: "lancer",
		Spec: harness.AdapterSpec{
			ContextProjection: harness.ContextProjection{
				InstructionFile: "/workspace/AGENTS.md",
			},
		},
	}
	existing := &harness.RenderedConfigFile{
		ContainerPath: "/etc/prism-lancer/config.json",
		Content: `{
  "providers": {"prism-gateway": {"base_url": "http://model-gateway:8080/v1"}},
  "lancer": {"cwd": "/workspace"},
  "mcp": {"servers": {}}
}`,
	}

	proj, err := Prepare(PrepareOptions{
		TrialDir:       dir,
		TrialID:        "tr_lancer_01",
		Adapter:        lancer,
		ExistingConfig: existing,
		MCPAssets: []*domain.Asset{
			{
				ID:   "fs-echo",
				Kind: AssetKindMCP,
				Spec: map[string]any{
					"transport": "stdio",
					"command":   "python3",
					"args":      []any{"-m", "echo_mcp"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Prepare lancer: %v", err)
	}
	if proj.Format != FormatLancerJSON || !proj.MergedIntoBase {
		t.Fatalf("expected lancer_json merged into base, got format=%q merged=%v", proj.Format, proj.MergedIntoBase)
	}

	var doc map[string]any
	if err := json.Unmarshal([]byte(proj.MergedContent), &doc); err != nil {
		t.Fatalf("invalid merged lancer json: %v\n%s", err, proj.MergedContent)
	}
	if _, ok := doc["providers"]; !ok {
		t.Fatalf("existing providers block must be preserved: %s", proj.MergedContent)
	}
	mcpObj := doc["mcp"].(map[string]any)
	servers := mcpObj["servers"].(map[string]any)
	fsEcho := servers["fs-echo"].(map[string]any)
	if fsEcho["transport"] != "stdio" || fsEcho["command"] != "python3" {
		t.Fatalf("unexpected lancer mcp server entry: %+v", fsEcho)
	}
}

func TestToolDockMCPSkippedWhenToolDockNotAttached(t *testing.T) {
	dir := t.TempDir()
	proj, err := Prepare(PrepareOptions{
		TrialDir:       dir,
		TrialID:        "tr_notd",
		ToolDockActive: false,
		MCPAssets: []*domain.Asset{
			{
				ID:   "tooldock-mcp",
				Kind: AssetKindMCP,
				Spec: map[string]any{"transport": "tooldock_mcp"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(proj.Servers) != 0 || len(proj.Mounts) != 0 {
		t.Fatalf("expected no active servers/mounts when ToolDock is inactive, got %+v", proj)
	}
	if len(proj.Notes) == 0 {
		t.Fatalf("expected explanatory note when tooldock_mcp is skipped")
	}
}

func TestSampleDeclarativeMCPAssetsParseCleanly(t *testing.T) {
	files := []struct {
		name      string
		transport string
	}{
		{"tooldock-mcp.yaml", TransportToolDockMCP},
		{"filesystem-echo-stdio.yaml", TransportStdio},
	}
	for _, tc := range files {
		p := filepath.Join("..", "..", "..", "examples", "adapters", "mcp", tc.name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var asset domain.Asset
		if err := yaml.Unmarshal(raw, &asset); err != nil {
			t.Fatalf("unmarshal %s: %v", p, err)
		}
		if asset.Kind != AssetKindMCP {
			t.Fatalf("%s kind = %q, want %q", tc.name, asset.Kind, AssetKindMCP)
		}
		spec, err := ParseAsset(&asset)
		if err != nil {
			t.Fatalf("ParseAsset(%s): %v", tc.name, err)
		}
		if spec.Transport != tc.transport {
			t.Fatalf("%s transport = %q, want %q", tc.name, spec.Transport, tc.transport)
		}
	}
}
