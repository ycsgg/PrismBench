package compiler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestCompilePrivilegedSidecarPolicyAndWarnings(t *testing.T) {
	ctx := context.Background()

	makeBenchmarkAsset := func(t *testing.T, id, prismTOML, composeYAML string) *domain.Asset {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "environment"), 0o755); err != nil {
			t.Fatalf("mkdir env: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \""+id+"\"\nname = \""+id+"\"\n"), 0o644); err != nil {
			t.Fatalf("write task.toml: %v", err)
		}
		if prismTOML != "" {
			if err := os.WriteFile(filepath.Join(dir, "prism.toml"), []byte(prismTOML), 0o644); err != nil {
				t.Fatalf("write prism.toml: %v", err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "environment", "docker-compose.yaml"), []byte(composeYAML), 0o644); err != nil {
			t.Fatalf("write compose: %v", err)
		}
		ht, err := domain.LoadHarborTask(dir)
		if err != nil {
			t.Fatalf("LoadHarborTask: %v", err)
		}
		return ht.ToAsset(dir)
	}

	compileOne := func(bench *domain.Asset) (*CompileResult, error) {
		resolver := &MapResolver{
			Assets: map[string]map[string]*domain.Asset{
				domain.AssetKindModel: {
					"m1": {ID: "m1", Kind: domain.AssetKindModel, Name: "M1"},
				},
				domain.AssetKindBenchmark: {
					bench.ID: bench,
				},
			},
		}
		spec, err := ParseExperimentYAML([]byte("version: \"0.2\"\nname: \"priv-test\"\nsweep:\n  model: [\"m1\"]\n  benchmark: [\"" + bench.ID + "\"]\n"))
		if err != nil {
			t.Fatalf("ParseExperimentYAML: %v", err)
		}
		return Compile(ctx, spec, resolver, CompileOptions{Strict: true})
	}

	// 1. Privileged sidecar without allow_privileged = true MUST fail compile.
	unopted := makeBenchmarkAsset(t, "priv-denied", "", `services:
  main:
    image: alpine:3.20
  target:
    image: alpine:3.20
    privileged: true
`)
	if _, err := compileOne(unopted); err == nil || !strings.Contains(err.Error(), "allow_privileged = true") {
		t.Fatalf("expected compile rejection for un-opted privileged sidecar, got %v", err)
	}

	// 2. Privileged sidecar WITH allow_privileged = true succeeds and emits prominent WARNING.
	opted := makeBenchmarkAsset(t, "priv-opted", "[benchpod]\nallow_privileged = true\n", `services:
  main:
    image: alpine:3.20
  target_kernel:
    image: alpine:3.20
    privileged: true
`)
	res, err := compileOne(opted)
	if err != nil {
		t.Fatalf("expected compile success with allow_privileged=true, got %v", err)
	}
	foundWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "WARNING:") && strings.Contains(w, "priv-opted") && strings.Contains(w, "target_kernel") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected prominent privileged sidecar warning in CompileResult.Warnings, got %v", res.Warnings)
	}

	// 3. Privileged services.main MUST fail compile even when allow_privileged = true.
	mainPriv := makeBenchmarkAsset(t, "priv-main", "[benchpod]\nallow_privileged = true\n", `services:
  main:
    image: alpine:3.20
    privileged: true
  target:
    image: alpine:3.20
`)
	if _, err := compileOne(mainPriv); err == nil || !strings.Contains(err.Error(), `service "main" sets privileged: true`) {
		t.Fatalf("expected compile rejection for privileged main, got %v", err)
	}
}
