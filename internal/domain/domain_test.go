package domain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAssetComputeDigestDeterministic(t *testing.T) {
	a1 := &Asset{
		ID:   "claude-code",
		Kind: AssetKindHarness,
		Name: "Claude Code",
		Spec: map[string]any{"b": 2, "a": 1},
	}
	a2 := &Asset{
		ID:   "claude-code",
		Kind: AssetKindHarness,
		Name: "Claude Code",
		Spec: map[string]any{"a": 1, "b": 2},
	}
	d1, err := a1.ComputeDigest()
	if err != nil {
		t.Fatalf("digest 1: %v", err)
	}
	d2, err := a2.ComputeDigest()
	if err != nil {
		t.Fatalf("digest 2: %v", err)
	}
	if d1 != d2 || len(d1) != 64 {
		t.Fatalf("expected identical 64-char sha256, got %q vs %q", d1, d2)
	}
}

func TestLoadHarborTask(t *testing.T) {
	dir := t.TempDir()
	taskDir := filepath.Join(dir, "demo-task")
	for _, sub := range []string{"environment", "tests", "solution"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	taskTOML := `
version = "1.0"

[metadata]
name = "Demo Security Task"
description = "Verify Harbor TOML parsing with unknown keys"
tags = ["cve", "demo"]
difficulty = "medium"

[verifier]
timeout_sec = 120

[future_section]
enabled = true
`
	prismTOML := `
[spoiler_guard]
time_cutoff = "2024-06-01"
blocked_domains = ["ctftime.org"]
`
	if err := os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte(taskTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte(prismTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "instruction.md"), []byte("# Solve me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\necho 1 > /logs/verifier/reward.txt\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ht, err := LoadHarborTask(taskDir)
	if err != nil {
		t.Fatalf("LoadHarborTask failed: %v", err)
	}
	if ht.ID != "demo-task" || ht.Name != "Demo Security Task" {
		t.Fatalf("unexpected id/name: %+v", ht)
	}
	if !ht.HasEnvironment || !ht.HasTests || !ht.HasOracleSolution {
		t.Fatalf("expected env/tests/solution detected: %+v", ht)
	}
	if _, ok := ht.TaskConfig["future_section"]; !ok {
		t.Fatalf("expected unknown future_section preserved in TaskConfig")
	}
	if _, ok := ht.PrismConfig["spoiler_guard"]; !ok {
		t.Fatalf("expected spoiler_guard in PrismConfig")
	}
	asset := ht.ToAsset("examples/tasks/demo-task")
	if asset.Kind != AssetKindBenchmark || asset.SHA256 == "" {
		t.Fatalf("unexpected asset: %+v", asset)
	}
}
