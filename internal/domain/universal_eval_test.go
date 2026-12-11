package domain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMetricValueJSONRoundtripAndLegacyCompat(t *testing.T) {
	// 1. Bare JSON primitives + structured objects + shorthand value objects
	raw := `{
		"correct": true,
		"speedup": 2.41,
		"error_class": "none",
		"latency": {"kind":"number","number":12.5,"unit":"ms","direction":"lower","baseline":20.0},
		"shorthand_num": {"value": 98.5, "unit": "%", "direction": "higher"},
		"shorthand_bool": {"value": false, "is_gate": true},
		"shorthand_cat": {"value": "timeout"}
	}`
	var metrics map[string]MetricValue
	if err := json.Unmarshal([]byte(raw), &metrics); err != nil {
		t.Fatalf("unmarshal mixed MetricValue map: %v", err)
	}
	if metrics["correct"].Kind != "bool" || metrics["correct"].Bool == nil || !*metrics["correct"].Bool {
		t.Fatalf("unexpected bool metric: %+v", metrics["correct"])
	}
	if metrics["speedup"].Kind != "number" || metrics["speedup"].Number == nil || *metrics["speedup"].Number != 2.41 {
		t.Fatalf("unexpected number metric: %+v", metrics["speedup"])
	}
	if metrics["error_class"].Kind != "category" || metrics["error_class"].Text != "none" {
		t.Fatalf("unexpected category metric: %+v", metrics["error_class"])
	}
	if metrics["latency"].Kind != "number" || metrics["latency"].Unit != "ms" || metrics["latency"].Direction != "lower" || metrics["latency"].Baseline == nil || *metrics["latency"].Baseline != 20.0 {
		t.Fatalf("unexpected structured metric: %+v", metrics["latency"])
	}
	if metrics["shorthand_num"].Kind != "number" || metrics["shorthand_num"].Number == nil || *metrics["shorthand_num"].Number != 98.5 || metrics["shorthand_num"].Unit != "%" {
		t.Fatalf("unexpected shorthand_num: %+v", metrics["shorthand_num"])
	}
	if metrics["shorthand_bool"].Kind != "bool" || metrics["shorthand_bool"].Bool == nil || *metrics["shorthand_bool"].Bool || !metrics["shorthand_bool"].IsGate {
		t.Fatalf("unexpected shorthand_bool: %+v", metrics["shorthand_bool"])
	}
	if metrics["shorthand_cat"].Kind != "category" || metrics["shorthand_cat"].Text != "timeout" {
		t.Fatalf("unexpected shorthand_cat: %+v", metrics["shorthand_cat"])
	}

	// 2. MarshalJSON always emits structured object with kind + typed field
	encoded, err := json.Marshal(metrics["speedup"])
	if err != nil {
		t.Fatalf("marshal MetricValue: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("unmarshal marshaled MetricValue: %v", err)
	}
	if wire["kind"] != "number" || wire["number"] != 2.41 {
		t.Fatalf("expected structured object wire format, got %s", string(encoded))
	}

	// 3. Legacy Observation with map[string]float64 metrics_json unmarshals losslessly
	legacyObsJSON := `{"id":"obs_1","trial_id":"tr_1","job_id":"job_1","source":"llm","metrics":{"accuracy":0.9,"clarity":0.75}}`
	var obs Observation
	if err := json.Unmarshal([]byte(legacyObsJSON), &obs); err != nil {
		t.Fatalf("unmarshal legacy Observation: %v", err)
	}
	if obs.Metrics["accuracy"].Kind != "number" || obs.Metrics["accuracy"].Number == nil || *obs.Metrics["accuracy"].Number != 0.9 {
		t.Fatalf("expected legacy float64 metric decoded as number MetricValue, got %+v", obs.Metrics["accuracy"])
	}
}

func TestHarborTaskEvaluationSpecParsingAndAssetProjection(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "task.toml"), []byte("version = \"1.0\"\n[metadata]\nid = \"kernel-opt\"\nname = \"Kernel Opt\"\n"), 0o644)
	prismTOML := `
[evaluation]
primary_metric = "speedup"
primary_evaluator = "harbor_script"
aggregations = ["geomean", "median"]

[evaluation.metrics.correct]
kind = "bool"
is_gate = true

[evaluation.metrics.speedup]
kind = "number"
unit = "x"
direction = "higher"
baseline = 1.0
aggregation = "geomean"

[[evaluation.evaluators]]
id = "behavior-judge"
type = "llm_judge"
trigger = "auto"
inputs = ["deliverables", "trajectory"]
model_asset_id = "judge-pro"
rubric = "Check memory safety."
`
	_ = os.WriteFile(filepath.Join(dir, "prism.toml"), []byte(prismTOML), 0o644)

	ht, err := LoadHarborTask(dir)
	if err != nil {
		t.Fatalf("LoadHarborTask: %v", err)
	}
	es := ht.EvaluationSpec()
	if es == nil || es.PrimaryMetric != "speedup" || es.PrimaryEvaluator != "harbor_script" {
		t.Fatalf("unexpected EvaluationSpec: %+v", es)
	}
	if !es.Metrics["correct"].IsGate || es.Metrics["speedup"].Unit != "x" || es.Metrics["speedup"].Baseline == nil || *es.Metrics["speedup"].Baseline != 1.0 {
		t.Fatalf("unexpected metric specs: %+v", es.Metrics)
	}
	if len(es.Evaluators) != 1 || es.Evaluators[0].ID != "behavior-judge" || es.Evaluators[0].Trigger != "auto" {
		t.Fatalf("unexpected evaluators: %+v", es.Evaluators)
	}

	asset := ht.ToAsset("benchmarks/kernel-opt")
	// Simulate JSON roundtrip as stored in SQLite spec_json
	rawSpec, _ := json.Marshal(asset.Spec)
	var restoredSpec map[string]any
	_ = json.Unmarshal(rawSpec, &restoredSpec)
	restoredAsset := &Asset{ID: asset.ID, Kind: AssetKindBenchmark, Spec: restoredSpec}

	got := BenchmarkEvaluationSpec(restoredAsset)
	if got == nil || got.PrimaryMetric != "speedup" || len(got.Evaluators) != 1 || !got.Metrics["correct"].IsGate {
		t.Fatalf("BenchmarkEvaluationSpec after JSON roundtrip mismatch: %+v", got)
	}
}

func TestProjectMilestoneTimestampsAcrossColdSwapSlices(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	s1End := t0.Add(60 * time.Second)
	s2Start := t0.Add(360 * time.Second) // 5-minute cold-swap pause
	s2End := s2Start.Add(120 * time.Second)

	slices := []TimeInterval{
		{Start: t0, End: &s1End},
		{Start: s2Start, End: &s2End},
	}

	pre := t0.Add(-5 * time.Second)
	inSlice1 := t0.Add(25 * time.Second)
	inGap := t0.Add(180 * time.Second)
	inSlice2 := s2Start.Add(45 * time.Second)
	post := s2End.Add(10 * time.Second)
	presetMS := int64(999)

	milestones := []MilestoneResult{
		{ID: "pre", Achieved: true, AchievedAt: &pre},
		{ID: "s1", Achieved: true, AchievedAt: &inSlice1},
		{ID: "gap", Achieved: true, AchievedAt: &inGap},
		{ID: "s2", Achieved: true, AchievedAt: &inSlice2},
		{ID: "post", Achieved: true, AchievedAt: &post},
		{ID: "preset", Achieved: true, AchievedAt: &inSlice2, AchievedAtMS: &presetMS},
		{ID: "unachieved", Achieved: false},
	}

	ProjectMilestoneTimestamps(milestones, slices)

	want := map[string]int64{
		"pre":    0,
		"s1":     25_000,
		"gap":    60_000,
		"s2":     105_000,
		"post":   180_000,
		"preset": 999,
	}
	for _, m := range milestones {
		if m.ID == "unachieved" {
			if m.AchievedAtMS != nil {
				t.Fatalf("expected nil AchievedAtMS for unachieved milestone, got %v", *m.AchievedAtMS)
			}
			continue
		}
		if m.AchievedAtMS == nil || *m.AchievedAtMS != want[m.ID] {
			t.Fatalf("milestone %q: AchievedAtMS=%v, want %d", m.ID, m.AchievedAtMS, want[m.ID])
		}
	}
}

func TestMaterializeRewardScenarios(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	boolPtr := func(v bool) *bool { return &v }
	floatPtr := func(v float64) *float64 { return &v }

	t.Run("binary script pass and Reward.PassedState", func(t *testing.T) {
		rw := MaterializeReward(nil, []Observation{{
			Source:      "script",
			EvaluatorID: "harbor_script",
			Passed:      boolPtr(true),
			Score:       floatPtr(1.0),
			CreatedAt:   now,
		}}, 0, nil)
		if rw.Status != "pass" || !rw.Passed || rw.Score != 1.0 || !rw.HasPassFail() || !*rw.PassedState() {
			t.Fatalf("unexpected binary pass reward: %+v", rw)
		}
	})

	t.Run("gated optimization: valid gate -> evaluated, invalid gate -> fail", func(t *testing.T) {
		spec := &EvaluationSpec{
			PrimaryMetric: "speedup",
			Metrics: map[string]EvalMetricSpec{
				"correct": {Kind: "bool", IsGate: true},
				"speedup": {Kind: "number", Unit: "x", Direction: "higher", Baseline: floatPtr(1.0)},
			},
		}
		okObs := Observation{
			Source:      "script",
			EvaluatorID: "harbor_script",
			Metrics: map[string]MetricValue{
				"correct": BoolMetric(true),
				"speedup": NumberMetric(2.41),
			},
			CreatedAt: now,
		}
		rwOK := MaterializeReward(spec, []Observation{okObs}, 0, nil)
		if rwOK.Status != "evaluated" || rwOK.Passed || rwOK.HasPassFail() || rwOK.Score != 2.41 || rwOK.PrimaryMetric != "speedup" {
			t.Fatalf("expected evaluated gated optimization reward, got %+v", rwOK)
		}
		if rwOK.Metrics["speedup"].Unit != "x" || rwOK.Metrics["speedup"].Direction != "higher" || !rwOK.Metrics["correct"].IsGate {
			t.Fatalf("expected evalSpec metadata inherited on metrics: %+v", rwOK.Metrics)
		}

		badObs := Observation{
			Source:      "script",
			EvaluatorID: "harbor_script",
			Metrics: map[string]MetricValue{
				"correct": BoolMetric(false),
				"speedup": NumberMetric(9.99),
			},
			CreatedAt: now,
		}
		rwBad := MaterializeReward(spec, []Observation{badObs}, 0, nil)
		if rwBad.Status != "fail" || rwBad.Passed || !rwBad.HasPassFail() || *rwBad.PassedState() {
			t.Fatalf("expected fail when gate is false, got %+v", rwBad)
		}
	})

	t.Run("pass_threshold with lower direction", func(t *testing.T) {
		spec := &EvaluationSpec{
			PrimaryMetric: "latency_ms",
			Metrics: map[string]EvalMetricSpec{
				"latency_ms": {Kind: "number", Unit: "ms", Direction: "lower", PassThreshold: floatPtr(50.0)},
			},
		}
		rwFast := MaterializeReward(spec, []Observation{{
			Source:      "script",
			EvaluatorID: "bench",
			Metrics:     map[string]MetricValue{"latency_ms": NumberMetric(32.0)},
			CreatedAt:   now,
		}}, 0, nil)
		if rwFast.Status != "pass" || !rwFast.Passed {
			t.Fatalf("expected pass for 32ms <= 50ms, got %+v", rwFast)
		}
		rwSlow := MaterializeReward(spec, []Observation{{
			Source:      "script",
			EvaluatorID: "bench",
			Metrics:     map[string]MetricValue{"latency_ms": NumberMetric(75.0)},
			CreatedAt:   now,
		}}, 0, nil)
		if rwSlow.Status != "fail" || rwSlow.Passed {
			t.Fatalf("expected fail for 75ms > 50ms, got %+v", rwSlow)
		}
	})

	t.Run("multi-evaluator collision prefixing, dedup latest, and human > script > llm precedence", func(t *testing.T) {
		obs := []Observation{
			// Older script obs should be superseded by newer script obs
			{
				Source:      "script",
				EvaluatorID: "harbor_script",
				Passed:      boolPtr(false),
				Metrics:     map[string]MetricValue{"quality": NumberMetric(0.2)},
				CreatedAt:   now,
			},
			{
				Source:      "script",
				EvaluatorID: "harbor_script",
				Passed:      boolPtr(true),
				Metrics:     map[string]MetricValue{"quality": NumberMetric(0.7), "tests_ok": BoolMetric(true)},
				CreatedAt:   now.Add(time.Second),
			},
			{
				Source:      "llm",
				EvaluatorID: "behavior-judge",
				Passed:      boolPtr(false),
				Metrics:     map[string]MetricValue{"quality": NumberMetric(0.85)},
				CreatedAt:   now.Add(2 * time.Second),
			},
			{
				Source:      "human",
				EvaluatorID: "human:alice",
				Passed:      boolPtr(false),
				Metrics:     map[string]MetricValue{"quality": NumberMetric(0.4)},
				CreatedAt:   now.Add(3 * time.Second),
			},
		}
		rw := MaterializeReward(nil, obs, 0, nil)
		// human > script > llm -> human verdict (false) wins!
		if rw.Status != "fail" || rw.Passed {
			t.Fatalf("expected human verdict (fail) to override script pass, got %+v", rw)
		}
		// human gets unprefixed "quality", script & llm get prefixed "<evaluator_id>.quality"
		if rw.Metrics["quality"].Number == nil || *rw.Metrics["quality"].Number != 0.4 || rw.Metrics["quality"].EvaluatorID != "human:alice" {
			t.Fatalf("expected unprefixed quality from human:alice=0.4, got %+v", rw.Metrics["quality"])
		}
		if rw.Metrics["harbor_script.quality"].Number == nil || *rw.Metrics["harbor_script.quality"].Number != 0.7 || rw.Metrics["harbor_script.quality"].EvaluatorID != "harbor_script" {
			t.Fatalf("expected prefixed harbor_script.quality=0.7 (latest deduped), got %+v", rw.Metrics["harbor_script.quality"])
		}
		if rw.Metrics["behavior-judge.quality"].Number == nil || *rw.Metrics["behavior-judge.quality"].Number != 0.85 || rw.Metrics["behavior-judge.quality"].EvaluatorID != "behavior-judge" {
			t.Fatalf("expected prefixed behavior-judge.quality=0.85, got %+v", rw.Metrics["behavior-judge.quality"])
		}
		if rw.Metrics["tests_ok"].Bool == nil || !*rw.Metrics["tests_ok"].Bool {
			t.Fatalf("expected non-colliding tests_ok preserved, got %+v", rw.Metrics["tests_ok"])
		}
	})

	t.Run("arena non-clobbering: pending -> evaluated, existing verdict preserved", func(t *testing.T) {
		pending := &Reward{Status: "pending_evaluation", Extra: map[string]any{"subjective": true}}
		rwEval := MaterializeReward(nil, nil, 2, pending)
		if rwEval.Status != "evaluated" || rwEval.Passed || rwEval.HasPassFail() || rwEval.Extra["arena_matches"] != 2 {
			t.Fatalf("expected pending_evaluation with arena matches -> evaluated (not pass/fail), got %+v", rwEval)
		}

		// With an existing script pass observation, arena matches never overwrite pass!
		rwKeep := MaterializeReward(nil, []Observation{{
			Source:      "script",
			EvaluatorID: "harbor_script",
			Passed:      boolPtr(true),
			Score:       floatPtr(1.0),
			CreatedAt:   now,
		}}, 3, nil)
		if rwKeep.Status != "pass" || !rwKeep.Passed || rwKeep.Score != 1.0 || rwKeep.Extra["arena_matches"] != 3 {
			t.Fatalf("expected arena matches not to clobber script pass, got %+v", rwKeep)
		}
	})
}
