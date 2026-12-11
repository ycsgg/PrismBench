package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestAssistantAssetFilesBenchmarkAndSecurity(t *testing.T) {
	srv, _, cleanup := newTestServer(t, 0)
	defer cleanup()

	ws := t.TempDir()
	srv.workspaceDir = ws
	ctx := context.Background()

	// Create a model YAML containing a secret key (must NEVER be readable via asset file tools).
	modelYAMLPath := filepath.Join(ws, "adapters", "models", "secret-model.yaml")
	if err := os.MkdirAll(filepath.Dir(modelYAMLPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelYAMLPath, []byte("id: secret-model\nkind: model\nspec:\n  api_key: sk-super-secret-value\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:         "secret-model",
		Kind:       domain.AssetKindModel,
		Name:       "Secret Model",
		SourcePath: "adapters/models/secret-model.yaml",
		Spec:       map[string]any{"api_key": "sk-super-secret-value", "protocol": "openai_chat"},
	}); err != nil {
		t.Fatal(err)
	}

	// Create a net_profile YAML with nested api_key + api_key_env.
	netYAMLPath := filepath.Join(ws, "adapters", "net-profiles", "filtered-net.yaml")
	if err := os.MkdirAll(filepath.Dir(netYAMLPath), 0o755); err != nil {
		t.Fatal(err)
	}
	netYAML := "id: filtered-net\nkind: net_profile\nspec:\n  reviewer_llm:\n    model: judge\n    api_key: net-secret-token\n    api_key_env: REVIEWER_KEY\n"
	if err := os.WriteFile(netYAMLPath, []byte(netYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:         "filtered-net",
		Kind:       domain.AssetKindNetProfile,
		Name:       "Filtered Net",
		SourcePath: "adapters/net-profiles/filtered-net.yaml",
		Spec: map[string]any{
			"reviewer_llm": map[string]any{
				"model":       "judge",
				"api_key":     "net-secret-token",
				"api_key_env": "REVIEWER_KEY",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Create a benchmark task directory with text, UTF-8, binary, .git, and symlink escapes.
	taskDir := filepath.Join(ws, "benchmarks", "demo-task")
	for _, sub := range []string{"solution", "tests", "attachments", ".git"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte("# 题目说明\nLine 2\nLine 3\nLine 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\necho solved\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binData := []byte{0x7f, 'E', 'L', 'F', 0x02, 0x01, 0x01, 0x00, 0x00, 0x00}
	if err := os.WriteFile(filepath.Join(taskDir, "attachments", "chall.bin"), binData, 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink escape inside taskDir pointing to model secret
	if err := os.Symlink(modelYAMLPath, filepath.Join(taskDir, "leak-model.yaml")); err != nil {
		t.Fatal(err)
	}
	// Symlink escape outside workspace
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(taskDir, "leak-outside.txt")); err != nil {
		t.Fatal(err)
	}

	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:         "demo-task",
		Kind:       domain.AssetKindBenchmark,
		Name:       "Demo Task",
		SourcePath: "benchmarks/demo-task",
		Spec:       map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}

	// Create a context asset with YAML + corpus dir + host skill file.
	ctxYAMLPath := filepath.Join(ws, "adapters", "contexts", "ref-ctx.yaml")
	if err := os.MkdirAll(filepath.Dir(ctxYAMLPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctxYAMLPath, []byte("id: ref-ctx\nkind: context\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	corpusDir := filepath.Join(ws, "contexts", "ref-ctx")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpusDir, "guide.md"), []byte("Reference Guide Content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillFile := filepath.Join(ws, "skills", "custom-skill.md")
	if err := os.MkdirAll(filepath.Dir(skillFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillFile, []byte("# Skill Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.UpsertAsset(ctx, &domain.Asset{
		ID:         "ref-ctx",
		Kind:       domain.AssetKindContext,
		Name:       "Ref Context",
		SourcePath: "adapters/contexts/ref-ctx.yaml",
		Spec: map[string]any{
			"skills": []any{"skills/custom-skill.md"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Model assets are blocked in both list_asset_files and read_asset_file.
	res := srv.toolListAssetFiles(ctx, json.RawMessage(`{"kind":"model","id":"secret-model"}`))
	if res.OK {
		t.Fatalf("expected model list_asset_files to fail, got ok: %s", res.Text)
	}
	res = srv.toolReadAssetFile(ctx, json.RawMessage(`{"kind":"model","id":"secret-model","path":"secret-model.yaml"}`))
	if res.OK {
		t.Fatalf("expected model read_asset_file to fail, got ok: %s", res.Text)
	}

	// 2. net_profile single-file asset: get_asset redacts nested api_key, read_asset_file defaults to single file & redacts api_key.
	getNet := srv.toolGetAsset(ctx, json.RawMessage(`{"kind":"net_profile","id":"filtered-net"}`))
	if !getNet.OK {
		t.Fatalf("get_asset net_profile failed: %s", getNet.Text)
	}
	if strings.Contains(getNet.Text, "net-secret-token") {
		t.Fatalf("get_asset leaked nested api_key: %s", getNet.Text)
	}
	var getNetPayload struct {
		BackingFilesAvailable bool   `json:"backing_files_available"`
		BackingRootType       string `json:"backing_root_type"`
	}
	if err := json.Unmarshal([]byte(getNet.Text), &getNetPayload); err != nil {
		t.Fatalf("unmarshal get_asset payload: %v", err)
	}
	if !getNetPayload.BackingFilesAvailable || getNetPayload.BackingRootType != "file" {
		t.Fatalf("expected backing_files_available=true & file in get_asset, got: %+v", getNetPayload)
	}
	readNet := srv.toolReadAssetFile(ctx, json.RawMessage(`{"kind":"net_profile","id":"filtered-net"}`))
	if !readNet.OK {
		t.Fatalf("read_asset_file net_profile failed: %s", readNet.Text)
	}
	if strings.Contains(readNet.Text, "net-secret-token") {
		t.Fatalf("read_asset_file leaked YAML api_key: %s", readNet.Text)
	}
	if !strings.Contains(readNet.Text, "REVIEWER_KEY") {
		t.Fatalf("expected api_key_env preserved: %s", readNet.Text)
	}

	// 3. Benchmark listing excludes .git and symlink escapes.
	listBench := srv.toolListAssetFiles(ctx, json.RawMessage(`{"kind":"benchmark","id":"demo-task"}`))
	if !listBench.OK {
		t.Fatalf("list_asset_files benchmark failed: %s", listBench.Text)
	}
	if !strings.Contains(listBench.Text, `"solution/solve.sh"`) || !strings.Contains(listBench.Text, `"attachments/chall.bin"`) {
		t.Fatalf("expected benchmark files in listing: %s", listBench.Text)
	}
	for _, forbidden := range []string{".git", "leak-model.yaml", "leak-outside.txt"} {
		if strings.Contains(listBench.Text, forbidden) {
			t.Fatalf("listing must not expose %q: %s", forbidden, listBench.Text)
		}
	}

	// 4. Benchmark subdir listing.
	listSub := srv.toolListAssetFiles(ctx, json.RawMessage(`{"kind":"benchmark","id":"demo-task","subdir":"solution"}`))
	if !listSub.OK || !strings.Contains(listSub.Text, `"solution/solve.sh"`) {
		t.Fatalf("expected subdir listing to contain solution/solve.sh, got: %s", listSub.Text)
	}

	// 5. Read text file with line range & Chinese UTF-8.
	readBench := srv.toolReadAssetFile(ctx, json.RawMessage(`{"kind":"benchmark","id":"demo-task","path":"instruction.md","start_line":1,"end_line":2}`))
	if !readBench.OK {
		t.Fatalf("read_asset_file instruction.md failed: %s", readBench.Text)
	}
	var readPayload struct {
		TotalLines int    `json:"total_lines"`
		StartLine  int    `json:"start_line"`
		EndLine    int    `json:"end_line"`
		Truncated  bool   `json:"truncated"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal([]byte(readBench.Text), &readPayload); err != nil {
		t.Fatalf("unmarshal read payload: %v", err)
	}
	if readPayload.TotalLines != 4 || readPayload.StartLine != 1 || readPayload.EndLine != 2 || !readPayload.Truncated {
		t.Fatalf("unexpected line metadata: %+v", readPayload)
	}
	if readPayload.Content != "# 题目说明\nLine 2" {
		t.Fatalf("unexpected content: %q", readPayload.Content)
	}

	// 6. Binary file returns metadata instead of raw bytes.
	readBin := srv.toolReadAssetFile(ctx, json.RawMessage(`{"kind":"benchmark","id":"demo-task","path":"attachments/chall.bin"}`))
	if !readBin.OK {
		t.Fatalf("read_asset_file binary failed: %s", readBin.Text)
	}
	var binPayload struct {
		IsBinary  bool   `json:"is_binary"`
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	}
	if err := json.Unmarshal([]byte(readBin.Text), &binPayload); err != nil {
		t.Fatalf("unmarshal bin payload: %v", err)
	}
	if !binPayload.IsBinary || binPayload.SizeBytes != int64(len(binData)) || len(binPayload.SHA256) != 64 {
		t.Fatalf("unexpected binary payload: %+v", binPayload)
	}

	// 7. Traversal, symlink escapes, .git, and directory reads are rejected.
	badPaths := []string{
		"../secret-model.yaml",
		"../../adapters/models/secret-model.yaml",
		"/etc/passwd",
		".git/config",
		"leak-model.yaml",
		"leak-outside.txt",
		"solution",
	}
	for _, bp := range badPaths {
		rawArgs, _ := json.Marshal(map[string]any{"kind": "benchmark", "id": "demo-task", "path": bp})
		r := srv.toolReadAssetFile(ctx, rawArgs)
		if r.OK {
			t.Fatalf("expected path %q to be rejected, got ok: %s", bp, r.Text)
		}
	}

	// 8. Context asset exposes YAML + corpus/ + skills/.
	listCtx := srv.toolListAssetFiles(ctx, json.RawMessage(`{"kind":"context","id":"ref-ctx"}`))
	if !listCtx.OK {
		t.Fatalf("list_asset_files context failed: %s", listCtx.Text)
	}
	for _, expected := range []string{`"ref-ctx.yaml"`, `"corpus/guide.md"`, `"skills/custom-skill.md"`} {
		if !strings.Contains(listCtx.Text, expected) {
			t.Fatalf("expected %s in context listing: %s", expected, listCtx.Text)
		}
	}
	readCorpus := srv.toolReadAssetFile(ctx, json.RawMessage(`{"kind":"context","id":"ref-ctx","path":"corpus/guide.md"}`))
	if !readCorpus.OK || !strings.Contains(readCorpus.Text, "Reference Guide Content") {
		t.Fatalf("read corpus/guide.md failed: %s", readCorpus.Text)
	}
	readSkill := srv.toolReadAssetFile(ctx, json.RawMessage(`{"kind":"context","id":"ref-ctx","path":"skills/custom-skill.md"}`))
	if !readSkill.OK || !strings.Contains(readSkill.Text, "# Skill Guide") {
		t.Fatalf("read skills/custom-skill.md failed: %s", readSkill.Text)
	}

	// 9. Verify tools are registered in buildAssistantTools().
	tools := srv.buildAssistantTools()
	found := map[string]bool{}
	for _, ts := range tools {
		found[ts.Name] = true
	}
	if !found["list_asset_files"] || !found["read_asset_file"] {
		t.Fatalf("expected list_asset_files and read_asset_file registered in assistant tools")
	}
}
