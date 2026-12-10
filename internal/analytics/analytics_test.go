package analytics

import (
	"math"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestComputeAblationPassAtKAndArenaElo(t *testing.T) {
	now := time.Now().UTC()
	job := &domain.Job{
		ID:          "job_analytics_01",
		Name:        "ablation-and-elo",
		Status:      domain.StatusCompleted,
		Mode:        "docker",
		TotalTrials: 4,
		CreatedAt:   now,
		Manifest: &domain.ManifestLock{
			Repeats:   2,
			AxesOrder: []string{"model", "benchmark"},
		},
	}

	trials := []domain.Trial{
		{ID: "t1", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: true, Score: 1.0}, DurationMS: 1000, CostNative: 0.10, Currency: "USD"},
		{ID: "t2", JobID: job.ID, GroupKey: "model=m1", RepeatIndex: 2, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 2000, CostNative: 0.20, Currency: "USD"},
		{ID: "t3", JobID: job.ID, GroupKey: "model=m2", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m2", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 1500, CostNative: 0.15, Currency: "USD"},
		{ID: "t4", JobID: job.ID, GroupKey: "model=m2", RepeatIndex: 2, Status: domain.StatusCompleted, Axes: map[string]string{"model": "m2", "benchmark": "task-a"}, Reward: &domain.Reward{Passed: false, Score: 0.0}, DurationMS: 1500, CostNative: 0.15, Currency: "USD"},
	}
	comparisons := []domain.Comparison{
		{ID: "c1", JobID: job.ID, TaskID: "task-a", Mode: "pairwise", TrialAID: "t1", TrialBID: "t3", Winner: "a"},
		{ID: "c2", JobID: job.ID, TaskID: "task-a", Mode: "ranking", Ranking: []string{"t2", "t4"}},
	}

	report := ComputeAblation(job, trials, comparisons, nil)
	if report == nil || len(report.Groups) != 2 {
		t.Fatalf("expected 2 ablation groups, got %+v", report)
	}
	g1 := report.Groups[0]
	if g1.GroupKey != "model=m1" || g1.PassAtK == nil || math.Abs(*g1.PassAtK-1.0) > 1e-4 {
		t.Fatalf("unexpected m1 group: %+v", g1)
	}
	if g1.Elo == nil || *g1.Elo <= 1500 || g1.ArenaMatches != 2 {
		t.Fatalf("expected m1 Elo > 1500 with 2 matches, got elo=%v matches=%d", g1.Elo, g1.ArenaMatches)
	}

	lb := ComputeArenaLeaderboard(job.ID, trials, comparisons)
	if lb.TotalComparisons != 2 || len(lb.Entries) != 2 {
		t.Fatalf("unexpected leaderboard: %+v", lb)
	}
	if lb.Entries[0].GroupKey != "model=m1" || lb.Entries[0].Rank != 1 || lb.Entries[0].Wins != 2 {
		t.Fatalf("expected model=m1 rank 1 with 2 wins, got %+v", lb.Entries[0])
	}
}
