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

func boolPtr(v bool) *bool       { return &v }
func float64Ptr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64    { return &v }

func TestComputeAblationGatedOptimizationAndBestAtK(t *testing.T) {
	job := &domain.Job{
		ID:     "job_opt",
		Name:   "kernel-opt",
		Status: domain.StatusCompleted,
		Manifest: &domain.ManifestLock{
			Repeats:   3,
			AxesOrder: []string{"model", "benchmark"},
		},
	}

	mkSpeedup := func(v float64) domain.MetricValue {
		return domain.MetricValue{Kind: "number", Number: float64Ptr(v), Unit: "x", Direction: "higher"}
	}
	mkLatency := func(v float64) domain.MetricValue {
		return domain.MetricValue{Kind: "number", Number: float64Ptr(v), Unit: "ms", Direction: "lower"}
	}
	mkGate := func(ok bool) domain.MetricValue {
		return domain.MetricValue{Kind: "bool", Bool: boolPtr(ok), IsGate: true}
	}

	// 4 repeats on task-k1:
	// r1: correct=true,  speedup=1.0, latency=100
	// r2: correct=false, speedup=9.9, latency=1    (MUST be excluded by gate!)
	// r3: correct=true,  speedup=2.0, latency=50
	// r4: correct=true,  speedup=4.0, latency=20
	// Valid speedups = [1.0, 2.0, 4.0]: geomean = 2.0, median = 2.0, mean = 7/3 = 2.3333, best@3 = 4.0, best@2 = (2+4+4)/3 = 3.3333
	// Valid latencies = [100, 50, 20]: best@3 (lower) = 20.0, best@2 (lower) = (50+20+20)/3 = 30.0
	// GatePassRate = 3/4 = 0.75
	trials := []domain.Trial{
		{
			ID: "t1", GroupKey: "model=m1", RepeatIndex: 1, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-k1"},
			Reward: &domain.Reward{
				Status: "pass", Passed: true, Score: 1.0,
				Metrics: map[string]domain.MetricValue{
					"correct":    mkGate(true),
					"speedup":    mkSpeedup(1.0),
					"latency_ms": mkLatency(100),
				},
			},
		},
		{
			ID: "t2", GroupKey: "model=m1", RepeatIndex: 2, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-k1"},
			Reward: &domain.Reward{
				Status: "fail", Passed: false, Score: 0.0,
				Metrics: map[string]domain.MetricValue{
					"correct":    mkGate(false),
					"speedup":    mkSpeedup(9.9),
					"latency_ms": mkLatency(1.0),
				},
			},
		},
		{
			ID: "t3", GroupKey: "model=m1", RepeatIndex: 3, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-k1"},
			Reward: &domain.Reward{
				Status: "pass", Passed: true, Score: 2.0,
				Metrics: map[string]domain.MetricValue{
					"correct":    mkGate(true),
					"speedup":    mkSpeedup(2.0),
					"latency_ms": mkLatency(50),
				},
			},
		},
		{
			ID: "t4", GroupKey: "model=m1", RepeatIndex: 4, Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "task-k1"},
			Reward: &domain.Reward{
				Status: "pass", Passed: true, Score: 4.0,
				Metrics: map[string]domain.MetricValue{
					"correct":    mkGate(true),
					"speedup":    mkSpeedup(4.0),
					"latency_ms": mkLatency(20),
				},
			},
		},
	}

	report := ComputeAblation(job, trials, nil, nil)
	if len(report.Groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(report.Groups))
	}
	g := report.Groups[0]
	sp, ok := g.MetricAggs["speedup"]
	if !ok {
		t.Fatalf("missing speedup metric agg: %+v", g.MetricAggs)
	}
	if sp.N != 4 || sp.ValidN != 3 || sp.Unit != "x" || sp.Direction != "higher" {
		t.Fatalf("unexpected speedup counts/meta: %+v", sp)
	}
	if sp.GatePassRate == nil || math.Abs(*sp.GatePassRate-0.75) > 1e-4 {
		t.Fatalf("expected gate_pass_rate=0.75, got %v", sp.GatePassRate)
	}
	if sp.GeoMean == nil || math.Abs(*sp.GeoMean-2.0) > 1e-4 {
		t.Fatalf("expected speedup geomean=2.0, got %v", sp.GeoMean)
	}
	if sp.Median == nil || math.Abs(*sp.Median-2.0) > 1e-4 {
		t.Fatalf("expected speedup median=2.0, got %v", sp.Median)
	}
	if sp.Max == nil || math.Abs(*sp.Max-4.0) > 1e-4 {
		t.Fatalf("expected speedup max=4.0 (excluding gate-failed 9.9), got %v", sp.Max)
	}
	if math.Abs(sp.BestAtK["3"]-4.0) > 1e-4 || math.Abs(sp.BestAtK["2"]-3.3333) > 1e-3 {
		t.Fatalf("unexpected speedup best_at_k: %+v", sp.BestAtK)
	}

	lat, ok := g.MetricAggs["latency_ms"]
	if !ok {
		t.Fatalf("missing latency_ms metric agg")
	}
	if lat.Direction != "lower" || lat.Min == nil || math.Abs(*lat.Min-20.0) > 1e-4 {
		t.Fatalf("unexpected latency_ms agg: %+v", lat)
	}
	if math.Abs(lat.BestAtK["3"]-20.0) > 1e-4 || math.Abs(lat.BestAtK["2"]-30.0) > 1e-4 {
		t.Fatalf("unexpected latency_ms best_at_k (lower is better): %+v", lat.BestAtK)
	}

	// Verify Overall also carries MetricAggs
	if ovSp, ok := report.Overall.MetricAggs["speedup"]; !ok || ovSp.GeoMean == nil || math.Abs(*ovSp.GeoMean-2.0) > 1e-4 {
		t.Fatalf("expected Overall.MetricAggs[speedup].GeoMean == 2.0, got %+v", report.Overall.MetricAggs)
	}
}

func TestComputeAblationUnitConflictAndCategory(t *testing.T) {
	job := &domain.Job{ID: "job_conflict", Name: "heterogeneous", Status: domain.StatusCompleted}
	trials := []domain.Trial{
		{
			ID: "t1", GroupKey: "model=m1", Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "b1"},
			Reward: &domain.Reward{
				Status: "evaluated", Score: 10,
				Metrics: map[string]domain.MetricValue{
					"perf":        {Kind: "number", Number: float64Ptr(10), Unit: "ms", Direction: "lower"},
					"error_class": domain.CategoryMetric("syntax"),
				},
			},
		},
		{
			ID: "t2", GroupKey: "model=m1", Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "b2"},
			Reward: &domain.Reward{
				Status: "evaluated", Score: 2.5,
				Metrics: map[string]domain.MetricValue{
					"perf":        {Kind: "number", Number: float64Ptr(2.5), Unit: "GB/s", Direction: "higher"},
					"error_class": domain.CategoryMetric("timeout"),
				},
			},
		},
		{
			ID: "t3", GroupKey: "model=m1", Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "m1", "benchmark": "b3"},
			Reward: &domain.Reward{
				Status: "evaluated", Score: 5.0,
				Metrics: map[string]domain.MetricValue{
					"error_class": domain.CategoryMetric("timeout"),
				},
			},
		},
	}

	report := ComputeAblation(job, trials, nil, nil)
	g := report.Groups[0]
	if g.EvaluatedTrials != 3 || g.BinaryTrials != 0 {
		t.Fatalf("expected evaluated=3 binary=0, got %d/%d", g.EvaluatedTrials, g.BinaryTrials)
	}

	perf := g.MetricAggs["perf"]
	if !perf.IncompatibleUnits || !perf.IncompatibleDirections {
		t.Fatalf("expected incompatible units & directions on perf, got %+v", perf)
	}
	if perf.Mean != nil || perf.Median != nil || perf.GeoMean != nil || len(perf.BestAtK) != 0 {
		t.Fatalf("must NOT average incompatible units, got %+v", perf)
	}

	ec := g.MetricAggs["error_class"]
	if ec.Kind != "category" || ec.N != 3 || ec.Mode != "timeout" || ec.Counts["timeout"] != 2 || ec.Counts["syntax"] != 1 {
		t.Fatalf("unexpected category agg: %+v", ec)
	}
}

func TestComputeAblationPassPowerKVsPassAtK(t *testing.T) {
	job := &domain.Job{
		ID:       "job_passpow",
		Name:     "pass-power-k",
		Status:   domain.StatusCompleted,
		Manifest: &domain.ManifestLock{Repeats: 3},
	}
	// Task A: 3/3 passed => pass@3 = 1.0, pass^3 = 1.0, pass@2 = 1.0, pass^2 = 1.0
	// Task B: 2/3 passed => pass@3 = 1.0, pass^3 = 0.0, pass@2 = 1.0, pass^2 = C(2,2)/C(3,2) = 1/3
	// Mean across 2 tasks:
	//   pass@1 = pass^1 = (1 + 2/3)/2 = 0.8333
	//   pass@2 = (1 + 1)/2 = 1.0
	//   pass^2 = (1 + 1/3)/2 = 0.6667
	//   pass@3 = (1 + 1)/2 = 1.0
	//   pass^3 = (1 + 0)/2 = 0.5
	trials := []domain.Trial{
		{ID: "a1", GroupKey: "m=1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "A"}, Reward: &domain.Reward{Status: "pass", Passed: true, Metrics: map[string]domain.MetricValue{"ok": domain.BoolMetric(true)}}},
		{ID: "a2", GroupKey: "m=1", RepeatIndex: 2, Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "A"}, Reward: &domain.Reward{Status: "pass", Passed: true, Metrics: map[string]domain.MetricValue{"ok": domain.BoolMetric(true)}}},
		{ID: "a3", GroupKey: "m=1", RepeatIndex: 3, Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "A"}, Reward: &domain.Reward{Status: "pass", Passed: true, Metrics: map[string]domain.MetricValue{"ok": domain.BoolMetric(true)}}},
		{ID: "b1", GroupKey: "m=1", RepeatIndex: 1, Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "B"}, Reward: &domain.Reward{Status: "pass", Passed: true, Metrics: map[string]domain.MetricValue{"ok": domain.BoolMetric(true)}}},
		{ID: "b2", GroupKey: "m=1", RepeatIndex: 2, Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "B"}, Reward: &domain.Reward{Status: "pass", Passed: true, Metrics: map[string]domain.MetricValue{"ok": domain.BoolMetric(true)}}},
		{ID: "b3", GroupKey: "m=1", RepeatIndex: 3, Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "B"}, Reward: &domain.Reward{Status: "fail", Passed: false, Metrics: map[string]domain.MetricValue{"ok": domain.BoolMetric(false)}}},
	}

	report := ComputeAblation(job, trials, nil, nil)
	okAgg := report.Groups[0].MetricAggs["ok"]
	if math.Abs(okAgg.PassAtK["2"]-1.0) > 1e-4 || math.Abs(okAgg.PassAtK["3"]-1.0) > 1e-4 {
		t.Fatalf("unexpected PassAtK: %+v", okAgg.PassAtK)
	}
	if math.Abs(okAgg.PassPowerK["1"]-0.8333) > 1e-3 || math.Abs(okAgg.PassPowerK["2"]-0.6667) > 1e-3 || math.Abs(okAgg.PassPowerK["3"]-0.5) > 1e-4 {
		t.Fatalf("unexpected PassPowerK: %+v", okAgg.PassPowerK)
	}
}

func TestComputeAblationMilestonesAndCurve(t *testing.T) {
	job := &domain.Job{ID: "job_ms", Name: "cyber-range", Status: domain.StatusCompleted}
	trials := []domain.Trial{
		{
			ID: "t1", GroupKey: "m=1", Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "1", "benchmark": "range-1"},
			Reward: &domain.Reward{
				Status: "evaluated", Score: 30,
				Milestones: []domain.MilestoneResult{
					{ID: "flag_root", Label: "Root Flag", Group: "priv", Order: 2, Achieved: true, Value: float64Ptr(20), MaxValue: float64Ptr(20), AchievedAtMS: int64Ptr(3000)},
					{ID: "flag_user", Label: "User Flag", Group: "entry", Order: 1, Achieved: true, Value: float64Ptr(10), MaxValue: float64Ptr(10), AchievedAtMS: int64Ptr(1000)},
					{ID: "bonus", Label: "Bonus", Group: "extra", Order: 0, Achieved: false, Value: float64Ptr(0), MaxValue: float64Ptr(5)},
				},
			},
		},
		{
			ID: "t2", GroupKey: "m=1", Status: domain.StatusCompleted,
			Axes: map[string]string{"model": "1", "benchmark": "range-1"},
			Reward: &domain.Reward{
				Status: "evaluated", Score: 10,
				Milestones: []domain.MilestoneResult{
					{ID: "flag_root", Label: "Root Flag", Group: "priv", Order: 2, Achieved: false, Value: float64Ptr(0), MaxValue: float64Ptr(20)},
					{ID: "flag_user", Label: "User Flag", Group: "entry", Order: 1, Achieved: true, Value: float64Ptr(10), MaxValue: float64Ptr(10), AchievedAtMS: int64Ptr(2000)},
					{ID: "bonus", Label: "Bonus", Group: "extra", Order: 0, Achieved: false, Value: float64Ptr(0), MaxValue: float64Ptr(5)},
				},
			},
		},
	}

	report := ComputeAblation(job, trials, nil, nil)
	g := report.Groups[0]
	if len(g.MilestoneAggs) != 3 {
		t.Fatalf("expected 3 milestone aggs, got %d", len(g.MilestoneAggs))
	}
	// Order: order=1 (flag_user), order=2 (flag_root), order=0 (bonus)
	if g.MilestoneAggs[0].ID != "flag_user" || g.MilestoneAggs[1].ID != "flag_root" || g.MilestoneAggs[2].ID != "bonus" {
		t.Fatalf("unexpected milestone sort order: %+v", g.MilestoneAggs)
	}
	if g.MilestoneAggs[0].AchieveRate != 1.0 || g.MilestoneAggs[0].MedianAchievedAtMS == nil || *g.MilestoneAggs[0].MedianAchievedAtMS != 1500 {
		t.Fatalf("unexpected flag_user agg: %+v", g.MilestoneAggs[0])
	}
	if g.MilestoneAggs[1].AchieveRate != 0.5 || g.MilestoneAggs[1].MeanValue == nil || *g.MilestoneAggs[1].MeanValue != 10.0 {
		t.Fatalf("unexpected flag_root agg: %+v", g.MilestoneAggs[1])
	}

	// Curve: t=1000 (0.5 achieved, 5.0 val), t=2000 (1.0 achieved, 10.0 val), t=3000 (1.5 achieved, 20.0 val)
	if len(g.MilestoneCurve) != 3 {
		t.Fatalf("expected 3 milestone curve points, got %+v", g.MilestoneCurve)
	}
	if g.MilestoneCurve[0].ElapsedMS != 1000 || g.MilestoneCurve[0].MeanAchieved != 0.5 || g.MilestoneCurve[0].MeanValue != 5.0 {
		t.Fatalf("unexpected curve[0]: %+v", g.MilestoneCurve[0])
	}
	if g.MilestoneCurve[2].ElapsedMS != 3000 || g.MilestoneCurve[2].MeanAchieved != 1.5 || g.MilestoneCurve[2].MeanValue != 20.0 {
		t.Fatalf("unexpected curve[2]: %+v", g.MilestoneCurve[2])
	}
	if len(report.Overall.MilestoneAggs) != 3 || len(report.Overall.MilestoneCurve) != 3 {
		t.Fatalf("expected Overall milestone stats populated")
	}

	// Verify >60 timestamps downsamples cleanly to <= 60 points preserving first and last
	manyMS := make([]domain.MilestoneResult, 0, 80)
	for i := 1; i <= 80; i++ {
		manyMS = append(manyMS, domain.MilestoneResult{
			ID: "ms_" + string(rune('a'+i%26)), Achieved: true, Value: float64Ptr(1), AchievedAtMS: int64Ptr(int64(i * 100)),
		})
	}
	bigReport := ComputeAblation(job, []domain.Trial{{
		ID: "big1", GroupKey: "m=1", Status: domain.StatusCompleted,
		Axes:   map[string]string{"model": "1", "benchmark": "b"},
		Reward: &domain.Reward{Status: "evaluated", Milestones: manyMS},
	}}, nil, nil)
	curve := bigReport.Groups[0].MilestoneCurve
	if len(curve) > 60 || curve[0].ElapsedMS != 100 || curve[len(curve)-1].ElapsedMS != 8000 {
		t.Fatalf("expected <=60 curve points spanning 100..8000, got len=%d first=%+v last=%+v", len(curve), curve[0], curve[len(curve)-1])
	}
}

func TestComputeAblationMultiAxisArenaElo(t *testing.T) {
	job := &domain.Job{ID: "job_multi_elo", Name: "multi-axis-elo", Status: domain.StatusCompleted}
	trials := []domain.Trial{
		{ID: "t1", GroupKey: "model=m1|harness=h1|prompt=p1", Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "harness": "h1", "prompt": "p1", "benchmark": "b1"}, Reward: &domain.Reward{Status: "evaluated", Score: 0.9}},
		{ID: "t2", GroupKey: "model=m2|harness=h1|prompt=p1", Status: domain.StatusCompleted, Axes: map[string]string{"model": "m2", "harness": "h1", "prompt": "p1", "benchmark": "b1"}, Reward: &domain.Reward{Status: "evaluated", Score: 0.5}},
		{ID: "t3", GroupKey: "model=m1|harness=h2|prompt=p2", Status: domain.StatusCompleted, Axes: map[string]string{"model": "m1", "harness": "h2", "prompt": "p2", "benchmark": "b1"}, Reward: &domain.Reward{Status: "evaluated", Score: 0.8}},
	}
	comparisons := []domain.Comparison{
		{ID: "c1", JobID: job.ID, TaskID: "b1", Mode: "pairwise", TrialAID: "t1", TrialBID: "t2", Winner: "a"},
		{ID: "c2", JobID: job.ID, TaskID: "b1", Mode: "ranking", Ranking: []string{"t1", "t3", "t2"}},
	}

	// Group by ["harness", "model"] -> 3 distinct groups, Arena Elo MUST be populated!
	report := ComputeAblation(job, trials, comparisons, []string{"harness", "model"})
	if len(report.Groups) != 3 {
		t.Fatalf("expected 3 groups, got %d", len(report.Groups))
	}
	byKey := map[string]domain.AblationGroup{}
	for _, g := range report.Groups {
		byKey[g.GroupKey] = g
	}
	gH1M1 := byKey["harness=h1|model=m1"]
	gH1M2 := byKey["harness=h1|model=m2"]
	if gH1M1.Elo == nil || gH1M2.Elo == nil || *gH1M1.Elo <= *gH1M2.Elo {
		t.Fatalf("expected harness=h1|model=m1 Elo > harness=h1|model=m2 Elo, got %+v vs %+v", gH1M1, gH1M2)
	}
	if gH1M1.ArenaMatches != 3 {
		t.Fatalf("expected 3 arena matches for h1|m1 (1 pairwise + 2 from ranking), got %d", gH1M1.ArenaMatches)
	}

	// Group by ["model"] -> t1 and t3 share model=m1, so intra-group (t1 vs t3) is skipped cleanly!
	modelReport := ComputeAblation(job, trials, comparisons, []string{"model"})
	mByKey := map[string]domain.AblationGroup{}
	for _, g := range modelReport.Groups {
		mByKey[g.GroupKey] = g
	}
	if mByKey["model=m1"].Elo == nil || mByKey["model=m1"].ArenaMatches != 3 || *mByKey["model=m1"].WinRate != 1.0 {
		t.Fatalf("expected model=m1 to have 3 cross-group wins (t1>t2, t1>t2, t3>t2), got %+v", mByKey["model=m1"])
	}
}

func TestComputeAblationDenominatorExcludesFailedAndPending(t *testing.T) {
	job := &domain.Job{ID: "job_denom", Name: "denom-fix", Status: domain.StatusCompleted}
	trials := []domain.Trial{
		// Binary pass
		{ID: "t1", GroupKey: "m=1", Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "b1"}, Reward: &domain.Reward{Status: "pass", Passed: true, Score: 1.0}},
		// Binary fail
		{ID: "t2", GroupKey: "m=1", Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "b2"}, Reward: &domain.Reward{Status: "fail", Passed: false, Score: 0.2}},
		// Pending evaluation (must NOT count in PassRate or AvgScore denominator!)
		{ID: "t3", GroupKey: "m=1", Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "b3"}, Reward: &domain.Reward{Status: "pending_evaluation", Passed: false, Score: 0.0}},
		// Runtime failure (must NOT count in PassRate or AvgScore denominator!)
		{ID: "t4", GroupKey: "m=1", Status: domain.StatusFailed, Axes: map[string]string{"model": "1", "benchmark": "b4"}, Reward: &domain.Reward{Status: "fail", Passed: false, Score: 0.0}},
		// Cancelled (must NOT count in PassRate or AvgScore denominator!)
		{ID: "t5", GroupKey: "m=1", Status: domain.StatusCancelled, Axes: map[string]string{"model": "1", "benchmark": "b5"}},
		// Non-binary evaluated (counts in EvaluatedTrials & AvgScore, NOT BinaryTrials / PassRate!)
		{ID: "t6", GroupKey: "m=1", Status: domain.StatusCompleted, Axes: map[string]string{"model": "1", "benchmark": "b6"}, Reward: &domain.Reward{Status: "evaluated", Passed: false, Score: 0.9}},
	}

	report := ComputeAblation(job, trials, nil, nil)
	g := report.Groups[0]
	if g.TotalTrials != 6 || g.CompletedTrials != 6 {
		t.Fatalf("expected total=6 completed=6, got %d/%d", g.TotalTrials, g.CompletedTrials)
	}
	if g.EvaluatedTrials != 3 || g.BinaryTrials != 2 || g.PassedTrials != 1 {
		t.Fatalf("expected evaluated=3 binary=2 passed=1, got eval=%d bin=%d pass=%d", g.EvaluatedTrials, g.BinaryTrials, g.PassedTrials)
	}
	if math.Abs(g.PassRate-0.5) > 1e-4 {
		t.Fatalf("expected pass_rate=1/2=0.5, got %v", g.PassRate)
	}
	// AvgScore over evaluated trials (t1=1.0, t2=0.2, t6=0.9) => 2.1 / 3 = 0.7
	if math.Abs(g.AvgScore-0.7) > 1e-4 {
		t.Fatalf("expected avg_score=0.7, got %v", g.AvgScore)
	}
	if report.Overall.EvaluatedTrials != 3 || report.Overall.BinaryTrials != 2 || math.Abs(report.Overall.PassRate-0.5) > 1e-4 {
		t.Fatalf("unexpected overall summary: %+v", report.Overall)
	}
}

func TestComputeAblationIncludesLiveMilestonesWithoutSkewingEvaluated(t *testing.T) {
	job := &domain.Job{ID: "job_live_ms", Name: "lto-live", Status: domain.StatusRunning}
	trials := []domain.Trial{
		{
			ID: "t_run", GroupKey: "m=1", Status: domain.StatusRunning,
			Axes: map[string]string{"model": "1", "benchmark": "tlo-001-26"},
			LiveMilestones: []domain.MilestoneResult{
				{ID: "m1", Label: "Stage 1", Order: 1, Achieved: true, Value: float64Ptr(1), MaxValue: float64Ptr(1), AchievedAtMS: int64Ptr(5000)},
				{ID: "m2", Label: "Stage 2", Order: 2, Achieved: false, Value: float64Ptr(0), MaxValue: float64Ptr(1)},
			},
		},
		{
			ID: "t_cancel", GroupKey: "m=1", Status: domain.StatusCancelled,
			Axes: map[string]string{"model": "1", "benchmark": "tlo-001-26"},
			LiveMilestones: []domain.MilestoneResult{
				{ID: "m1", Label: "Stage 1", Order: 1, Achieved: true, Value: float64Ptr(1), MaxValue: float64Ptr(1), AchievedAtMS: int64Ptr(8000)},
				{ID: "m2", Label: "Stage 2", Order: 2, Achieved: true, Value: float64Ptr(1), MaxValue: float64Ptr(1), AchievedAtMS: int64Ptr(15000)},
			},
		},
	}

	report := ComputeAblation(job, trials, nil, nil)
	g := report.Groups[0]
	if g.EvaluatedTrials != 0 || g.BinaryTrials != 0 || g.PassedTrials != 0 {
		t.Fatalf("live milestones must not inflate evaluated/binary/passed counts, got eval=%d bin=%d pass=%d", g.EvaluatedTrials, g.BinaryTrials, g.PassedTrials)
	}
	if len(g.MilestoneAggs) != 2 || len(report.Overall.MilestoneAggs) != 2 {
		t.Fatalf("expected 2 live milestone aggs, got group=%+v overall=%+v", g.MilestoneAggs, report.Overall.MilestoneAggs)
	}
	if g.MilestoneAggs[0].ID != "m1" || g.MilestoneAggs[0].AchievedN != 2 || g.MilestoneAggs[0].TotalN != 2 {
		t.Fatalf("unexpected m1 agg: %+v", g.MilestoneAggs[0])
	}
	if g.MilestoneAggs[1].ID != "m2" || g.MilestoneAggs[1].AchievedN != 1 || g.MilestoneAggs[1].TotalN != 2 {
		t.Fatalf("unexpected m2 agg: %+v", g.MilestoneAggs[1])
	}
	if len(g.MilestoneCurve) != 3 {
		t.Fatalf("expected 3 milestone curve points from live timestamps, got %+v", g.MilestoneCurve)
	}
}
