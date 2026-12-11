package benchdock

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
)

func TestParseRewardWithSpecV2MetricsMilestonesAndNoThreshold(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	s1End := t0.Add(30 * time.Second)
	s2Start := t0.Add(150 * time.Second) // 2-minute pause
	s2End := s2Start.Add(60 * time.Second)
	slices := []domain.TimeInterval{
		{Start: t0, End: &s1End},
		{Start: s2Start, End: &s2End},
	}

	baseline := 1.0
	evalSpec := &domain.EvaluationSpec{
		PrimaryMetric: "speedup",
		Metrics: map[string]domain.EvalMetricSpec{
			"correct": {Kind: "bool", IsGate: true},
			"speedup": {Kind: "number", Unit: "x", Direction: "higher", Baseline: &baseline},
		},
	}

	// 1. Gated optimization task with no pass_threshold and gate=true -> Status="evaluated", Passed=false, milestones projected!
	d1 := t.TempDir()
	m1TS := t0.Add(10 * time.Second).Format(time.RFC3339)
	m2TS := s2Start.Add(20 * time.Second).Format(time.RFC3339)
	rewardV2 := `{
		"metrics": {"correct": true, "speedup": 2.41, "error_class": "none"},
		"milestones": [
			{"id": "compile", "order": 1, "achieved": true, "achieved_at": "` + m1TS + `"},
			{"id": "optimize", "order": 2, "achieved": true, "achieved_at": "` + m2TS + `"}
		]
	}`
	_ = os.WriteFile(filepath.Join(d1, "reward.json"), []byte(rewardV2), 0o644)

	rw1 := ParseRewardWithSpec(d1, 0, "ok", evalSpec, slices)
	if rw1.Status != "evaluated" || rw1.Passed || rw1.Score != 2.41 || rw1.PrimaryMetric != "speedup" {
		t.Fatalf("expected evaluated reward with score=2.41, got %+v", rw1)
	}
	if rw1.Metrics["speedup"].Unit != "x" || rw1.Metrics["speedup"].Direction != "higher" || !rw1.Metrics["correct"].IsGate {
		t.Fatalf("expected evalSpec metadata applied: %+v", rw1.Metrics)
	}
	if len(rw1.Milestones) != 2 || *rw1.Milestones[0].AchievedAtMS != 10_000 || *rw1.Milestones[1].AchievedAtMS != 50_000 {
		t.Fatalf("unexpected milestone active timestamp projection: %+v", rw1.Milestones)
	}

	// 2. Gated optimization task with gate=false -> Status="fail"
	d2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d2, "reward.json"), []byte(`{"metrics":{"correct":false,"speedup":5.0}}`), 0o644)
	rw2 := ParseRewardWithSpec(d2, 0, "wrong output", evalSpec, slices)
	if rw2.Status != "fail" || rw2.Passed {
		t.Fatalf("expected fail when gate=false, got %+v", rw2)
	}

	// 3. No evalSpec, reward.json v2 with only metrics (no passed field) -> Status="evaluated"
	d3 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d3, "reward.json"), []byte(`{"metrics":{"bleu":0.82}}`), 0o644)
	rw3 := ParseRewardWithSpec(d3, 0, "done", nil, nil)
	if rw3.Status != "evaluated" || rw3.Passed || rw3.Score != 0.82 || rw3.PrimaryMetric != "bleu" {
		t.Fatalf("expected evaluated for metric-only reward.json, got %+v", rw3)
	}
}

func TestRunOracleAcceptsEvaluatedNonBinaryTask(t *testing.T) {
	taskDir := filepath.Join(t.TempDir(), "opt-task")
	for _, sub := range []string{"environment", "tests", "solution"} {
		if err := os.MkdirAll(filepath.Join(taskDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(taskDir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"opt-task\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "prism.toml"), []byte("[evaluation]\nprimary_metric = \"speedup\"\n[evaluation.metrics.correct]\nkind = \"bool\"\nis_gate = true\n[evaluation.metrics.speedup]\nkind = \"number\"\nunit = \"x\"\ndirection = \"higher\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "environment", "Dockerfile"), []byte("FROM python:3.12-slim\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "solution", "solve.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)
	_ = os.WriteFile(filepath.Join(taskDir, "tests", "test.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)

	fx := &fakeDockerExec{
		onGraderRun: func(verifierDir string) {
			_ = os.WriteFile(filepath.Join(verifierDir, "reward.json"), []byte(`{"metrics":{"correct":true,"speedup":3.2}}`), 0o644)
		},
	}

	mgr := NewManager(docker.NewClientWithExecutor(fx), "")
	res, err := mgr.RunOracle(context.Background(), taskDir)
	if err != nil {
		t.Fatalf("RunOracle: %v", err)
	}
	if !res.Passed || res.Reward == nil || res.Reward.Status != "evaluated" || res.Score != 3.2 {
		t.Fatalf("expected OracleResult.Passed=true for gate-valid evaluated optimization task, got %+v", res)
	}
}
