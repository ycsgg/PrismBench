package compiler

import (
	"context"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestCompileJudgeOverridesPropagationAndValidation(t *testing.T) {
	ctx := context.Background()
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel: {
				"model-a":     {ID: "model-a", Kind: domain.AssetKindModel, Name: "Model A"},
				"judge-main":  {ID: "judge-main", Kind: domain.AssetKindModel, Name: "Judge Main"},
				"judge-style": {ID: "judge-style", Kind: domain.AssetKindModel, Name: "Judge Style"},
			},
			domain.AssetKindBenchmark: {
				"task-1": {ID: "task-1", Kind: domain.AssetKindBenchmark, Name: "Task 1"},
			},
		},
	}

	rawYAML := `
version: "0.2"
name: "judge-override-test"
default_judge_model: "judge-main"
eval_judges:
  style-judge: "judge-style"
sweep:
  model: ["model-a"]
  benchmark: ["task-1"]
`
	spec, err := ParseExperimentYAML([]byte(rawYAML))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	res, err := Compile(ctx, spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile strict: %v", err)
	}
	if res.Manifest.DefaultJudgeModel != "judge-main" || res.Manifest.EvalJudges["style-judge"] != "judge-style" {
		t.Fatalf("expected judge overrides propagated to manifest, got default=%q map=%+v", res.Manifest.DefaultJudgeModel, res.Manifest.EvalJudges)
	}
	if !res.Manifest.ResolvedAssets[domain.AssetKindModel]["judge-main"].Resolved || !res.Manifest.ResolvedAssets[domain.AssetKindModel]["judge-style"].Resolved {
		t.Fatalf("expected judge models pinned in ResolvedAssets: %+v", res.Manifest.ResolvedAssets[domain.AssetKindModel])
	}

	// Strict mode must reject unknown judge model
	badSpec := *spec
	badSpec.EvalJudges = map[string]string{"style-judge": "missing-model"}
	if _, err := Compile(ctx, &badSpec, resolver, CompileOptions{Strict: true}); err == nil {
		t.Fatalf("expected strict compile error for unresolved eval_judges model")
	}

	// ParseExperimentJSON must recognize default_judge_model & eval_judges as known keys (not Extra)
	jsonSpec, err := ParseExperimentJSON([]byte(`{"name":"j","default_judge_model":"judge-main","eval_judges":{"a":"judge-style"},"sweep":{"model":["model-a"]}}`))
	if err != nil {
		t.Fatalf("ParseExperimentJSON: %v", err)
	}
	if jsonSpec.DefaultJudgeModel != "judge-main" || jsonSpec.EvalJudges["a"] != "judge-style" || jsonSpec.Extra != nil {
		t.Fatalf("unexpected ParseExperimentJSON result: %+v", jsonSpec)
	}
}
