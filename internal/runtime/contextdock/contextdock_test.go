package contextdock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/harness"
)

func testCodexAdapter() *harness.Adapter {
	return &harness.Adapter{
		ID: "codex-cli",
		Spec: harness.AdapterSpec{
			Image: "prismbench/harness-codex-cli:v0",
			ContextProjection: harness.ContextProjection{
				InstructionFile: "/workspace/AGENTS.md",
				SkillsDir:       "/root/.codex/skills",
			},
		},
	}
}

func TestPrepareDiscoveryNoneProducesZeroMounts(t *testing.T) {
	proj, err := Prepare(t.TempDir(), []*domain.Asset{
		{
			ID:   "empty",
			Kind: domain.AssetKindContext,
			Spec: map[string]any{"discovery": "none"},
		},
	}, testCodexAdapter(), "")
	if err != nil {
		t.Fatalf("Prepare none: %v", err)
	}
	if proj.DiscoveryMode != DiscoveryNone || len(proj.Mounts) != 0 || proj.InstructionsPath != "" {
		t.Fatalf("expected zero mounts and no instructions for discovery=none, got %+v", proj)
	}
}

func TestPrepareCatalogHintParsesToolDockCatalog(t *testing.T) {
	dir := t.TempDir()
	catalogPath := filepath.Join(dir, "catalog.json")
	catalogJSON := `{
  "updated_at": "2026-12-08T12:00:00Z",
  "pods": [
    {"pod": "re", "platform": "linux/arm64", "status": "running", "exports": [
      {"name": "r2", "pod": "re", "summary": "radare2 disassembler"}
    ]}
  ],
  "tools": [
    {"name": "r2", "pod": "re", "summary": "radare2 disassembler"},
    {"name": "objdump", "pod": "re", "summary": "ELF object file dumper"}
  ]
}`
	if err := os.WriteFile(catalogPath, []byte(catalogJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	proj, err := Prepare(dir, []*domain.Asset{
		{
			ID:   "tooldock-hint",
			Kind: domain.AssetKindContext,
			Spec: map[string]any{"discovery": "catalog_hint"},
		},
	}, testCodexAdapter(), catalogPath)
	if err != nil {
		t.Fatalf("Prepare catalog_hint: %v", err)
	}
	if proj.DiscoveryMode != DiscoveryCatalogHint {
		t.Fatalf("expected catalog_hint, got %q", proj.DiscoveryMode)
	}
	if !strings.Contains(proj.InstructionsContent, "`r2` (pod: `re`): radare2 disassembler") ||
		!strings.Contains(proj.InstructionsContent, "`objdump` (pod: `re`): ELF object file dumper") ||
		!strings.Contains(proj.InstructionsContent, "toolrun --list") {
		t.Fatalf("unexpected catalog hint content:\n%s", proj.InstructionsContent)
	}
	if len(proj.Mounts) != 1 || proj.Mounts[0].ContainerPath != "/workspace/AGENTS.md" || !proj.Mounts[0].ReadOnly {
		t.Fatalf("expected AGENTS.md :ro mount, got %+v", proj.Mounts)
	}
}

func TestPrepareSkillAndStackedCorpus(t *testing.T) {
	dir := t.TempDir()
	assets := []*domain.Asset{
		{
			ID:   "skill-tooldock",
			Kind: domain.AssetKindContext,
			Spec: map[string]any{
				"discovery":              "skill",
				"include_tooldock_skill": true,
				"skills": map[string]any{
					"re-triage": "# Reverse Engineering Triage\nUse r2 -AA to analyze stripped binaries.\n",
				},
			},
		},
		{
			ID:   "preloaded-cve-docs",
			Kind: domain.AssetKindContext,
			Spec: map[string]any{
				"mount_path":      "/workspace/docs",
				"announce_corpus": true,
				"files": map[string]any{
					"advisory.md": "# Advisory Notes\nCheck path normalization.\n",
				},
			},
		},
	}

	proj, err := Prepare(dir, assets, testCodexAdapter(), "")
	if err != nil {
		t.Fatalf("Prepare skill+corpus: %v", err)
	}
	if proj.DiscoveryMode != DiscoverySkill {
		t.Fatalf("expected skill mode, got %q", proj.DiscoveryMode)
	}
	// Verify both built-in tooldock skill and custom re-triage skill written
	if _, err := os.Stat(filepath.Join(proj.SkillsHostDir, "tooldock", "SKILL.md")); err != nil {
		t.Fatalf("missing tooldock/SKILL.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(proj.SkillsHostDir, "re-triage", "SKILL.md")); err != nil {
		t.Fatalf("missing re-triage/SKILL.md: %v", err)
	}

	// Expect 3 mounts: /workspace/docs (:ro), /root/.codex/skills (:ro), /workspace/AGENTS.md (:ro)
	mountTargets := map[string]bool{}
	for _, m := range proj.Mounts {
		if !m.ReadOnly {
			t.Fatalf("expected all ContextDock mounts read-only, got %+v", m)
		}
		mountTargets[m.ContainerPath] = true
	}
	for _, want := range []string{"/workspace/docs", "/root/.codex/skills", "/workspace/AGENTS.md"} {
		if !mountTargets[want] {
			t.Fatalf("missing expected mount %q in %+v", want, proj.Mounts)
		}
	}
	if !strings.Contains(proj.InstructionsContent, "Reference Documentation") ||
		!strings.Contains(proj.InstructionsContent, "/workspace/docs/advisory.md") {
		t.Fatalf("expected announced corpus note in INSTRUCTIONS.md:\n%s", proj.InstructionsContent)
	}
}
