package domain

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestV2AttemptStateAndSliceHelpers(t *testing.T) {
	if !AttemptStateCompleted.IsTerminal() || !AttemptStateFailed.IsTerminal() || !AttemptStateCancelled.IsTerminal() {
		t.Fatalf("expected completed/failed/cancelled to be terminal")
	}
	for _, st := range []AttemptState{AttemptStatePending, AttemptStateStarting, AttemptStateRunning, AttemptStatePaused, AttemptStateGrading} {
		if st.IsTerminal() {
			t.Fatalf("expected %q not terminal", st)
		}
	}
	if !AttemptStateStarting.IsActive() || !AttemptStateRunning.IsActive() || !AttemptStateGrading.IsActive() {
		t.Fatalf("expected starting/running/grading to be active")
	}
	if AttemptStatePending.IsActive() || AttemptStatePaused.IsActive() || AttemptStateCompleted.IsActive() {
		t.Fatalf("expected pending/paused/completed not active")
	}
	if got := AttemptStateStarting.TrialStatus(); got != StatusRunning {
		t.Fatalf("expected starting -> running, got %q", got)
	}
	if got := AttemptStatePaused.TrialStatus(); got != StatusPaused {
		t.Fatalf("expected paused -> paused, got %q", got)
	}
	if got := AttemptState("").TrialStatus(); got != StatusPending {
		t.Fatalf("expected empty -> pending, got %q", got)
	}

	t0 := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(2500 * time.Millisecond)
	closed := AttemptSlice{SliceID: "slc_1", AttemptID: "att_1", SliceNo: 1, StartedAt: t0, EndedAt: &t1}
	if got := closed.DurationMS(t0.Add(10 * time.Second)); got != 2500 {
		t.Fatalf("expected closed slice duration 2500ms, got %d", got)
	}
	open := AttemptSlice{SliceID: "slc_2", AttemptID: "att_1", SliceNo: 2, StartedAt: t0}
	if got := open.DurationMS(time.Time{}); got != 0 {
		t.Fatalf("expected open slice duration 0 with zero now, got %d", got)
	}
	if got := open.DurationMS(t0.Add(1200 * time.Millisecond)); got != 1200 {
		t.Fatalf("expected open slice duration 1200ms, got %d", got)
	}
}
