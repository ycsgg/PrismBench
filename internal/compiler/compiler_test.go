package compiler

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

const sampleG1G4YAML = `
version: "0.1"
name: "cve-search-vs-preloaded-ablation"
description: "G1-G4 ablation matrix"
repeats: 2
concurrency: 4
budget:
  max_turns: 40
  max_tokens: 200000
  max_cost_usd: 2.5
  wall_timeout_sec: 900
matrix:
  model: ["claude-sonnet-4-5"]
  harness: ["claude-code"]
  prompt: ["default", "anti-abandonment"]
  context: ["empty", "preloaded-cve-docs"]
  toolset: ["cyber-basic"]
  net_profile: ["offline", "filtered-vcr"]
  benchmark: ["cve-2024-demo-01", "cve-2024-demo-02"]
exclude:
  - net_profile: "filtered-vcr"
    context: "preloaded-cve-docs"
  - net_profile: "offline"
    prompt: "anti-abandonment"
extra:
  hypothesis: "G3 vs G4 post-search abandonment"
future_extension_key: "kept-intact"
`

func TestCompileCartesianExcludeRepeatsAndDeterminism(t *testing.T) {
	spec, err := ParseExperimentYAML([]byte(sampleG1G4YAML))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}

	if spec.Extra["hypothesis"] != "G3 vs G4 post-search abandonment" {
		t.Fatalf("expected extra.hypothesis preserved, got %#v", spec.Extra)
	}
	if spec.Extra["future_extension_key"] != "kept-intact" {
		t.Fatalf("expected unknown top-level key preserved, got %#v", spec.Extra)
	}

	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel: {
				"claude-sonnet-4-5": {ID: "claude-sonnet-4-5", Kind: domain.AssetKindModel, Name: "Claude Sonnet 4.5", SHA256: "sha_model_1"},
			},
			domain.AssetKindHarness: {
				"claude-code": {ID: "claude-code", Kind: domain.AssetKindHarness, Name: "Claude Code", SHA256: "sha_harness_1"},
			},
		},
	}

	fixedTime := func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	res1, err := Compile(context.Background(), spec, resolver, CompileOptions{Now: fixedTime})
	if err != nil {
		t.Fatalf("Compile 1: %v", err)
	}
	res2, err := Compile(context.Background(), spec, resolver, CompileOptions{Now: fixedTime})
	if err != nil {
		t.Fatalf("Compile 2: %v", err)
	}

	if res1.TrialCount != 16 {
		t.Fatalf("expected 16 trials, got %d", res1.TrialCount)
	}
	if res1.EstimatedMaxCostUSD != 40.0 {
		t.Fatalf("expected estimated max cost 40.0, got %v", res1.EstimatedMaxCostUSD)
	}
	if res1.Manifest.LockDigest != res2.Manifest.LockDigest {
		t.Fatalf("expected deterministic lock digest, got %s vs %s", res1.Manifest.LockDigest, res2.Manifest.LockDigest)
	}
	if len(res1.Warnings) == 0 {
		t.Fatalf("expected soft warnings for unresolved assets in flexible mode")
	}

	for _, tr := range res1.Manifest.Trials {
		if tr.Axes["net_profile"] == "filtered-vcr" && tr.Axes["context"] == "preloaded-cve-docs" {
			t.Fatalf("excluded filtered-vcr + preloaded-cve-docs trial found: %+v", tr)
		}
		if tr.Axes["net_profile"] == "offline" && tr.Axes["prompt"] == "anti-abandonment" {
			t.Fatalf("excluded offline + anti-abandonment trial found: %+v", tr)
		}
		if tr.ResolvedDigests["model"] != "sha_model_1" {
			t.Fatalf("expected resolved model digest sha_model_1, got %q", tr.ResolvedDigests["model"])
		}
	}
}

func TestCompileStrictModeFailsOnMissingAsset(t *testing.T) {
	spec := &domain.ExperimentSpec{
		Name: "strict-check",
		Matrix: map[string][]string{
			"model": {"missing-model"},
		},
	}
	_, err := Compile(context.Background(), spec, &MapResolver{}, CompileOptions{Strict: true})
	if err == nil {
		t.Fatalf("expected error in strict mode when asset is missing")
	}
}

func TestCompileCustomAxes(t *testing.T) {
	spec := &domain.ExperimentSpec{
		Name: "custom-axis-test",
		Matrix: map[string][]string{
			"model":          {"m1"},
			"grader_profile": {"strict", "lenient"},
			"fault_profile":  {"none", "rate-limit-10pct"},
		},
	}
	res, err := Compile(context.Background(), spec, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if res.TrialCount != 4 {
		t.Fatalf("expected 4 trials, got %d", res.TrialCount)
	}
	wantOrder := []string{"model", "fault_profile", "grader_profile"}
	for i, want := range wantOrder {
		if res.Manifest.AxesOrder[i] != want {
			t.Fatalf("axes_order[%d] = %q, want %q (full: %v)", i, res.Manifest.AxesOrder[i], want, res.Manifest.AxesOrder)
		}
	}
}

func TestCompileComposePureMountFactorOne(t *testing.T) {
	raw := `
version: "0.2"
name: "compose-mount-test"
sweep:
  model: ["claude-sonnet-4-5", "gpt-5-codex"]
compose:
  toolset:
    mount: ["web", "reverse"]
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel: {
				"claude-sonnet-4-5": {ID: "claude-sonnet-4-5", Kind: domain.AssetKindModel, SHA256: "sha_claude"},
				"gpt-5-codex":       {ID: "gpt-5-codex", Kind: domain.AssetKindModel, SHA256: "sha_codex"},
			},
			domain.AssetKindToolset: {
				"web":     {ID: "web", Kind: domain.AssetKindToolset, SHA256: "sha_web"},
				"reverse": {ID: "reverse", Kind: domain.AssetKindToolset, SHA256: "sha_rev"},
			},
		},
	}

	res, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// 2 models × 1 mounted toolset bundle = 2 trials (NO Cartesian explosion on web/reverse!)
	if res.TrialCount != 2 {
		t.Fatalf("expected 2 trials (mount factor x1), got %d", res.TrialCount)
	}
	for _, tr := range res.Manifest.Trials {
		wantMounted := []string{"web", "reverse"}
		if !reflect.DeepEqual(tr.Mounted["toolset"], wantMounted) {
			t.Fatalf("expected Mounted[toolset]=%v, got %v", wantMounted, tr.Mounted["toolset"])
		}
		if tr.Axes["toolset"] != "web+reverse" {
			t.Fatalf("expected Axes[toolset]=web+reverse, got %q", tr.Axes["toolset"])
		}
		if tr.ResolvedDigests["toolset:web"] != "sha_web" || tr.ResolvedDigests["toolset:reverse"] != "sha_rev" {
			t.Fatalf("expected individual toolset digests pinned, got %+v", tr.ResolvedDigests)
		}
		if tr.ResolvedDigests["toolset"] == "" {
			t.Fatalf("expected composite digest for toolset axis")
		}
	}

	// Verify formula breakdown
	foundToolsetFactor := false
	for _, f := range res.Formula {
		if f.Axis == "toolset" {
			foundToolsetFactor = true
			if f.Mode != domain.FormulaModeComposeMount || f.Factor != 1 || f.MountedCount != 2 {
				t.Fatalf("unexpected toolset formula factor: %+v", f)
			}
		}
	}
	if !foundToolsetFactor {
		t.Fatalf("expected toolset entry in Formula: %+v", res.Formula)
	}
}

func TestCompileComposeMountAndAblate(t *testing.T) {
	raw := `
version: "0.2"
name: "compose-ablate-test"
sweep:
  model: ["claude-sonnet-4-5"]
compose:
  context:
    mount: ["base"]
    ablate: ["skill-gdb", "skill-web"]
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	res, err := Compile(context.Background(), spec, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// 1 model × 2^2 = 4 trials
	if res.TrialCount != 4 {
		t.Fatalf("expected 4 trials (2^2 ablate), got %d", res.TrialCount)
	}

	wantSets := [][]string{
		{"base"},
		{"base", "skill-gdb"},
		{"base", "skill-web"},
		{"base", "skill-gdb", "skill-web"},
	}
	for i, tr := range res.Manifest.Trials {
		if !reflect.DeepEqual(tr.Mounted["context"], wantSets[i]) {
			t.Fatalf("trial %d: Mounted[context] = %v, want %v", i, tr.Mounted["context"], wantSets[i])
		}
	}

	foundContextFactor := false
	for _, f := range res.Formula {
		if f.Axis == "context" {
			foundContextFactor = true
			if f.Mode != domain.FormulaModeComposeAblate || f.Factor != 4 || f.MountedCount != 1 || f.AblateCount != 2 {
				t.Fatalf("unexpected context formula factor: %+v", f)
			}
		}
	}
	if !foundContextFactor {
		t.Fatalf("expected context formula factor")
	}
}

func TestCompileComposeVariants(t *testing.T) {
	raw := `
version: "0.2"
name: "compose-variants-test"
sweep:
  benchmark: ["t1", "t2"]
compose:
  prompt:
    variants:
      - name: "minimal"
        items: ["default"]
      - name: "hardened"
        items: ["default", "anti-abandonment"]
      - name: "empty-prompt"
        items: []
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	res, err := Compile(context.Background(), spec, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// 2 benchmarks × 3 variants = 6 trials
	if res.TrialCount != 6 {
		t.Fatalf("expected 6 trials, got %d", res.TrialCount)
	}

	var hardenedCount, emptyCount int
	for _, tr := range res.Manifest.Trials {
		switch tr.Axes["prompt"] {
		case "hardened":
			hardenedCount++
			if !reflect.DeepEqual(tr.Mounted["prompt"], []string{"default", "anti-abandonment"}) {
				t.Fatalf("unexpected hardened items: %v", tr.Mounted["prompt"])
			}
		case "empty-prompt":
			emptyCount++
			if len(tr.Mounted["prompt"]) != 0 {
				t.Fatalf("expected empty items for empty-prompt, got %v", tr.Mounted["prompt"])
			}
			if tr.ResolvedDigests["prompt"] != "empty" {
				t.Fatalf("expected digest=empty, got %q", tr.ResolvedDigests["prompt"])
			}
		}
	}
	if hardenedCount != 2 || emptyCount != 2 {
		t.Fatalf("expected 2 hardened and 2 empty-prompt trials, got %d and %d", hardenedCount, emptyCount)
	}

	for _, f := range res.Formula {
		if f.Axis == "prompt" {
			if f.Mode != domain.FormulaModeComposeVariants || f.Factor != 3 {
				t.Fatalf("unexpected prompt formula factor: %+v", f)
			}
		}
	}
}

func TestCompileComposeEmptyAxisDoesNotCrash(t *testing.T) {
	spec := &domain.ExperimentSpec{
		Version: "0.2",
		Name:    "empty-compose-axis",
		Sweep: map[string][]string{
			"model": {"m1"},
		},
		Compose: map[string]domain.ComposeAxis{
			"context": {},
		},
	}
	res, err := Compile(context.Background(), spec, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if res.TrialCount != 1 {
		t.Fatalf("expected 1 trial, got %d", res.TrialCount)
	}
	tr := res.Manifest.Trials[0]
	if tr.Axes["context"] != "none" || len(tr.Mounted["context"]) != 0 {
		t.Fatalf("expected empty bundle label=none and mounted=[], got axis=%q mounted=%v", tr.Axes["context"], tr.Mounted["context"])
	}
}

func TestCompileExcludeMatchesMountedItemsAndAxes(t *testing.T) {
	raw := `
version: "0.2"
name: "exclude-mounted-test"
sweep:
  net_profile: ["offline", "filtered-vcr"]
compose:
  context:
    mount: ["base"]
    ablate: ["skill-gdb"]
  prompt:
    variants:
      - name: "baseline"
        items: ["default"]
      - name: "anti-stack"
        items: ["default", "anti-abandonment"]
exclude:
  # Match an individual mounted item inside Mounted["prompt"]
  - net_profile: "offline"
    prompt: "anti-abandonment"
  # Match an individual mounted item inside Mounted["context"]
  - net_profile: "filtered-vcr"
    context: "skill-gdb"
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	res, err := Compile(context.Background(), spec, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// Pre-exclude: 2 net_profile × 2 context × 2 prompt = 8
	// Excluded:
	//   offline + anti-abandonment: 2 trials (base, base+skill-gdb)
	//   filtered-vcr + skill-gdb: 2 trials (baseline, anti-stack)
	// Remaining: 4 trials
	if res.TrialCount != 4 {
		t.Fatalf("expected 4 trials after mounted-aware excludes, got %d", res.TrialCount)
	}
	for _, tr := range res.Manifest.Trials {
		if tr.Axes["net_profile"] == "offline" {
			for _, p := range tr.Mounted["prompt"] {
				if p == "anti-abandonment" {
					t.Fatalf("offline trial should not mount anti-abandonment: %+v", tr)
				}
			}
		}
		if tr.Axes["net_profile"] == "filtered-vcr" {
			for _, c := range tr.Mounted["context"] {
				if c == "skill-gdb" {
					t.Fatalf("filtered-vcr trial should not mount skill-gdb: %+v", tr)
				}
			}
		}
	}
}

func TestCompileToolsAliasResolvesToolsetRegistry(t *testing.T) {
	spec := &domain.ExperimentSpec{
		Version: "0.2",
		Name:    "tools-alias",
		Sweep:   map[string][]string{"model": {"m1"}},
		Compose: map[string]domain.ComposeAxis{
			"tools": {Mount: []string{"web", "reverse"}},
		},
	}
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel:   {"m1": {ID: "m1", Kind: domain.AssetKindModel, SHA256: "sha_m1"}},
			domain.AssetKindToolset: {"web": {ID: "web", Kind: domain.AssetKindToolset, SHA256: "sha_web"}, "reverse": {ID: "reverse", Kind: domain.AssetKindToolset, SHA256: "sha_rev"}},
		},
	}
	res, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile with tools alias failed in strict mode: %v", err)
	}
	if res.TrialCount != 1 {
		t.Fatalf("expected 1 trial, got %d", res.TrialCount)
	}
	if res.Manifest.Trials[0].ResolvedDigests["tools:web"] != "sha_web" {
		t.Fatalf("expected tools:web digest sha_web, got %+v", res.Manifest.Trials[0].ResolvedDigests)
	}
}

func TestCompileModelSlotsSweepFormulaAndDigests(t *testing.T) {
	raw := `
version: "0.2"
name: "slots-sweep-test"
model_slots:
  primary: ["deepseek-flash-cyber"]
  subagent: ["deepseek-flash", "deepseek-flash-cyber"]
sweep:
  harness: ["smoke-agent"]
  benchmark: ["t1"]
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel: {
				"deepseek-flash-cyber": {ID: "deepseek-flash-cyber", Kind: domain.AssetKindModel, SHA256: "sha_cyber"},
				"deepseek-flash":       {ID: "deepseek-flash", Kind: domain.AssetKindModel, SHA256: "sha_flash"},
			},
			domain.AssetKindHarness:   {"smoke-agent": {ID: "smoke-agent", Kind: domain.AssetKindHarness, SHA256: "sha_smoke"}},
			domain.AssetKindBenchmark: {"t1": {ID: "t1", Kind: domain.AssetKindBenchmark, SHA256: "sha_t1"}},
		},
	}

	res, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if res.TrialCount != 2 {
		t.Fatalf("expected 2 trials, got %d", res.TrialCount)
	}

	// Verify formula includes model_slots.primary (×1) and model_slots.subagent (×2)
	seenSlots := map[string]int{}
	for _, f := range res.Formula {
		seenSlots[f.Axis] = f.Factor
	}
	if seenSlots["model_slots.primary"] != 1 || seenSlots["model_slots.subagent"] != 2 {
		t.Fatalf("unexpected model_slots formula factors: %+v", res.Formula)
	}

	tr0 := res.Manifest.Trials[0]
	if tr0.ModelSlots["primary"] != "deepseek-flash-cyber" || tr0.ModelSlots["subagent"] != "deepseek-flash" {
		t.Fatalf("unexpected trial 0 ModelSlots: %+v", tr0.ModelSlots)
	}
	if tr0.Axes["model"] != "primary=deepseek-flash-cyber+subagent=deepseek-flash" {
		t.Fatalf("unexpected concise Axes[model]: %q", tr0.Axes["model"])
	}
	if tr0.ResolvedDigests["model_slot:primary:deepseek-flash-cyber"] != "sha_cyber" ||
		tr0.ResolvedDigests["model_slot:subagent:deepseek-flash"] != "sha_flash" ||
		tr0.ResolvedDigests["model_slot:subagent"] != "sha_flash" {
		t.Fatalf("unexpected slot digests: %+v", tr0.ResolvedDigests)
	}
}

func TestCompileNamedModelStrategyInSweep(t *testing.T) {
	raw := `
version: "0.2"
name: "strategy-vs-single-test"
sweep:
  model: ["deepseek-flash-cyber", "cyber-main-flash-sub"]
  harness: ["smoke-agent"]
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel: {
				"deepseek-flash-cyber": {ID: "deepseek-flash-cyber", Kind: domain.AssetKindModel, SHA256: "sha_cyber"},
				"deepseek-flash":       {ID: "deepseek-flash", Kind: domain.AssetKindModel, SHA256: "sha_flash"},
				"cyber-main-flash-sub": {
					ID:     "cyber-main-flash-sub",
					Kind:   domain.AssetKindModel,
					SHA256: "sha_strat",
					Spec: map[string]any{
						"slots": map[string]any{
							"primary":  "deepseek-flash-cyber",
							"subagent": "deepseek-flash",
						},
					},
				},
			},
			domain.AssetKindHarness: {"smoke-agent": {ID: "smoke-agent", Kind: domain.AssetKindHarness, SHA256: "sha_smoke"}},
		},
	}

	res, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if res.TrialCount != 2 {
		t.Fatalf("expected 2 trials, got %d", res.TrialCount)
	}

	// Trial 0: single model (backward compatible, no ModelSlots)
	if len(res.Manifest.Trials[0].ModelSlots) != 0 {
		t.Fatalf("single model trial should not force ModelSlots: %+v", res.Manifest.Trials[0].ModelSlots)
	}
	// Trial 1: Named Model Strategy expanded into ModelSlots + underlying digests
	stratTrial := res.Manifest.Trials[1]
	if stratTrial.Axes["model"] != "cyber-main-flash-sub" {
		t.Fatalf("expected strategy ID on Axes[model], got %q", stratTrial.Axes["model"])
	}
	if stratTrial.ModelSlots["primary"] != "deepseek-flash-cyber" || stratTrial.ModelSlots["subagent"] != "deepseek-flash" {
		t.Fatalf("expected strategy ModelSlots populated, got %+v", stratTrial.ModelSlots)
	}
	if stratTrial.ResolvedDigests["model"] != "sha_strat" ||
		stratTrial.ResolvedDigests["model_slot:primary:deepseek-flash-cyber"] != "sha_cyber" ||
		stratTrial.ResolvedDigests["model_slot:subagent:deepseek-flash"] != "sha_flash" {
		t.Fatalf("unexpected strategy digests: %+v", stratTrial.ResolvedDigests)
	}
}

func TestCompileModelSlotsExclude(t *testing.T) {
	raw := `
version: "0.2"
name: "slots-exclude-test"
model_slots:
  primary: ["m1", "m2"]
  subagent: ["s1", "s2"]
exclude:
  - model_slots.primary: "m2"
    model_slots.subagent: "s1"
`
	spec, err := ParseExperimentYAML([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Compile(context.Background(), spec, nil, CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.TrialCount != 3 {
		t.Fatalf("expected 3 trials after slot exclude, got %d", res.TrialCount)
	}
	for _, tr := range res.Manifest.Trials {
		if tr.ModelSlots["primary"] == "m2" && tr.ModelSlots["subagent"] == "s1" {
			t.Fatalf("excluded slot pair leaked: %+v", tr.ModelSlots)
		}
	}
}

func TestCompileDualTierBudgetsAndPerTaskDefaultBudget(t *testing.T) {
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel:   {"deepseek-flash": {ID: "deepseek-flash", Kind: domain.AssetKindModel, SHA256: "sha_m"}},
			domain.AssetKindHarness: {"codex-cli": {ID: "codex-cli", Kind: domain.AssetKindHarness, SHA256: "sha_h", Spec: map[string]any{"layer_image": "prismbench/harness-layer-codex:local"}}},
			domain.AssetKindBenchmark: {
				"saas-pricing-ui": {
					ID: "saas-pricing-ui", Kind: domain.AssetKindBenchmark, SHA256: "sha_b1",
					Spec: map[string]any{
						"prism_toml": map[string]any{
							"budget": map[string]any{
								"max_turns":        15,
								"max_tokens":       60000,
								"max_cost":         1.5,
								"wall_timeout_sec": 300,
							},
						},
					},
				},
				"re-vault-challenge": {
					ID: "re-vault-challenge", Kind: domain.AssetKindBenchmark, SHA256: "sha_b2",
					Spec: map[string]any{
						"prism_toml": map[string]any{
							"budget": map[string]any{
								"max_turns":        40,
								"max_tokens":       180000,
								"max_cost":         4.0,
								"wall_timeout_sec": 900,
							},
						},
					},
				},
			},
		},
	}

	// 1. Omitted budget & trial_budget -> inherits full per-task prism.toml [budget]
	rawInherit := `
version: "0.2"
name: "inherit-task-budget"
sweep:
  model: ["deepseek-flash"]
  harness: ["codex-cli"]
  benchmark: ["saas-pricing-ui", "re-vault-challenge"]
`
	specInherit, err := ParseExperimentYAML([]byte(rawInherit))
	if err != nil {
		t.Fatalf("ParseExperimentYAML inherit: %v", err)
	}
	resInherit, err := Compile(context.Background(), specInherit, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile inherit: %v", err)
	}
	if resInherit.EstimatedMaxCostUSD != 5.5 {
		t.Fatalf("expected sum of per-task max_cost 1.5+4.0=5.5, got %v", resInherit.EstimatedMaxCostUSD)
	}
	for _, tr := range resInherit.Manifest.Trials {
		if tr.Axes["benchmark"] == "saas-pricing-ui" && (tr.Budget.MaxTurns != 15 || tr.Budget.MaxTokens != 60000 || tr.Budget.WallTimeoutSec != 300) {
			t.Fatalf("expected full task default on saas-pricing-ui, got %+v", tr.Budget)
		}
		if tr.Axes["benchmark"] == "re-vault-challenge" && (tr.Budget.MaxTurns != 40 || tr.Budget.MaxTokens != 180000 || tr.Budget.WallTimeoutSec != 900) {
			t.Fatalf("expected full task default on re-vault-challenge, got %+v", tr.Budget)
		}
	}

	// 2. Legacy `budget` (no `trial_budget`) -> partial merge over task defaults
	rawLegacy := `
version: "0.2"
name: "legacy-partial-budget"
budget:
  max_turns: 25
  token_accounting: "billable"
job_budget:
  total_max_tokens: 500000
  total_max_cost: 12.5
  currency: "USD"
sweep:
  model: ["deepseek-flash"]
  harness: ["codex-cli"]
  benchmark: ["saas-pricing-ui", "re-vault-challenge"]
`
	specLegacy, err := ParseExperimentYAML([]byte(rawLegacy))
	if err != nil {
		t.Fatalf("ParseExperimentYAML legacy: %v", err)
	}
	resLegacy, err := Compile(context.Background(), specLegacy, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile legacy: %v", err)
	}
	if resLegacy.Manifest.JobBudget.TotalMaxTokens != 500000 || resLegacy.Manifest.JobBudget.TotalMaxCost != 12.5 {
		t.Fatalf("unexpected JobBudget: %+v", resLegacy.Manifest.JobBudget)
	}
	for _, tr := range resLegacy.Manifest.Trials {
		if tr.Budget.MaxTurns != 25 || tr.Budget.TokenAccounting != "billable" {
			t.Fatalf("expected legacy budget partial override on %s: %+v", tr.Axes["benchmark"], tr.Budget)
		}
		if tr.Axes["benchmark"] == "saas-pricing-ui" && tr.Budget.MaxTokens != 60000 {
			t.Fatalf("expected task default max_tokens=60000 preserved under legacy budget, got %+v", tr.Budget)
		}
		if tr.Axes["benchmark"] == "re-vault-challenge" && tr.Budget.MaxTokens != 180000 {
			t.Fatalf("expected task default max_tokens=180000 preserved under legacy budget, got %+v", tr.Budget)
		}
	}

	// 3. Explicit `trial_budget` with 0 fields -> AUTHORITATIVE override (0 = UNLIMITED, does NOT fall back to task defaults!)
	rawUnlimited := `
version: "0.2"
name: "explicit-trial-budget-unlimited"
trial_budget:
  max_turns: 0
  max_tokens: 0
  max_cost: 0
  wall_timeout_sec: 0
  token_accounting: "billable"
sweep:
  model: ["deepseek-flash"]
  harness: ["codex-cli"]
  benchmark: ["saas-pricing-ui", "re-vault-challenge"]
`
	specUnlimited, err := ParseExperimentYAML([]byte(rawUnlimited))
	if err != nil {
		t.Fatalf("ParseExperimentYAML unlimited: %v", err)
	}
	resUnlimited, err := Compile(context.Background(), specUnlimited, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile unlimited: %v", err)
	}
	for _, tr := range resUnlimited.Manifest.Trials {
		if tr.Budget.MaxTurns != 0 || tr.Budget.MaxTokens != 0 || tr.Budget.MaxCost != 0 || tr.Budget.WallTimeoutSec != 0 || tr.Budget.TokenAccounting != "billable" {
			t.Fatalf("expected explicit trial_budget 0 fields to override task defaults to unlimited on %s, got %+v", tr.Axes["benchmark"], tr.Budget)
		}
	}
}

func TestCompileConcurrencyOmittedVsExplicitZero(t *testing.T) {
	cases := []struct {
		name  string
		parse func([]byte) (*domain.ExperimentSpec, error)
		raw   string
		want  int
	}{
		{
			name:  "omitted_yaml_defaults_to_4",
			parse: ParseExperimentYAML,
			raw:   "version: \"0.2\"\nname: \"conc-omitted-yaml\"\nsweep:\n  model: [\"m1\"]\n",
			want:  4,
		},
		{
			name:  "explicit_zero_yaml_unlimited",
			parse: ParseExperimentYAML,
			raw:   "version: \"0.2\"\nname: \"conc-zero-yaml\"\nconcurrency: 0\nsweep:\n  model: [\"m1\", \"m2\"]\n",
			want:  0,
		},
		{
			name:  "explicit_zero_json_unlimited",
			parse: ParseExperimentJSON,
			raw:   `{"version":"0.2","name":"conc-zero-json","concurrency":0,"sweep":{"model":["m1","m2"]}}`,
			want:  0,
		},
		{
			name:  "omitted_json_defaults_to_4",
			parse: ParseExperimentJSON,
			raw:   `{"version":"0.2","name":"conc-omitted-json","sweep":{"model":["m1"]}}`,
			want:  4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := tc.parse([]byte(tc.raw))
			if err != nil {
				t.Fatalf("parse failed: %v", err)
			}
			res, err := Compile(context.Background(), spec, nil, CompileOptions{})
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			if res.Manifest.Concurrency != tc.want {
				t.Fatalf("Concurrency = %d, want %d", res.Manifest.Concurrency, tc.want)
			}
		})
	}
}

func TestCompileRootfsCompatibilityWarning(t *testing.T) {
	spec := &domain.ExperimentSpec{
		Version: "0.2",
		Name:    "compat-warn-test",
		Sweep: map[string][]string{
			"harness":   {"monolithic-only"},
			"benchmark": {"swebench-task"},
		},
	}
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindHarness: {
				"monolithic-only": {
					ID: "monolithic-only", Kind: domain.AssetKindHarness, SHA256: "sha_h",
					Spec: map[string]any{"image": "some/monolithic:latest"},
				},
			},
			domain.AssetKindBenchmark: {
				"swebench-task": {
					ID: "swebench-task", Kind: domain.AssetKindBenchmark, SHA256: "sha_b",
					Spec: map[string]any{
						"prism_toml": map[string]any{
							"runtime": map[string]any{"needs_rootfs": true},
						},
					},
				},
			},
		},
	}
	res, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	foundCompatWarn := false
	for _, w := range res.Warnings {
		if len(w) > 0 && (containsSubstr(w, "incompatible pair") || containsSubstr(w, "needs_rootfs")) {
			foundCompatWarn = true
		}
	}
	if !foundCompatWarn {
		t.Fatalf("expected rootfs compatibility warning, got warnings=%v", res.Warnings)
	}
}

func TestCompileDirectLLMCompatibilityRules(t *testing.T) {
	baseResolver := func() *MapResolver {
		return &MapResolver{
			Assets: map[string]map[string]*domain.Asset{
				domain.AssetKindModel: {
					"m1": {ID: "m1", Kind: domain.AssetKindModel, SHA256: "sha_m1"},
				},
				domain.AssetKindHarness: {
					"no-harness": {
						ID: "no-harness", Kind: domain.AssetKindHarness, SHA256: "sha_nh",
						Spec: map[string]any{"execution_mode": "direct_llm"},
					},
					"claude-code": {
						ID: "claude-code", Kind: domain.AssetKindHarness, SHA256: "sha_cc",
						Spec: map[string]any{"image": "prismbench/harness-claude-code:v0"},
					},
				},
				domain.AssetKindToolset: {
					"pwntools": {ID: "pwntools", Kind: domain.AssetKindToolset, SHA256: "sha_pwn"},
				},
				domain.AssetKindBenchmark: {
					"creative-story": {
						ID: "creative-story", Kind: domain.AssetKindBenchmark, SHA256: "sha_story",
						Spec: map[string]any{
							"supports_no_harness": true,
							"prism_toml": map[string]any{
								"runtime": map[string]any{"supports_no_harness": true},
							},
						},
					},
					"ctf-pwn": {
						ID: "ctf-pwn", Kind: domain.AssetKindBenchmark, SHA256: "sha_ctf",
						Spec: map[string]any{},
					},
					"bad-compose-optin": {
						ID: "bad-compose-optin", Kind: domain.AssetKindBenchmark, SHA256: "sha_bad",
						Spec: map[string]any{
							"supports_no_harness": true,
							"files":               []string{"task.toml", "environment/docker-compose.yaml"},
							"prism_toml": map[string]any{
								"runtime": map[string]any{"supports_no_harness": true},
							},
						},
					},
				},
			},
		}
	}

	// 1. Rejects benchmark without supports_no_harness = true
	_, err := Compile(context.Background(), &domain.ExperimentSpec{
		Version: "0.2",
		Name:    "reject-unsupported",
		Sweep:   map[string][]string{"model": {"m1"}, "harness": {"no-harness"}, "benchmark": {"ctf-pwn"}},
	}, baseResolver(), CompileOptions{Strict: true})
	if err == nil || !containsSubstr(err.Error(), "supports_no_harness") {
		t.Fatalf("expected supports_no_harness error, got %v", err)
	}

	// 2. Rejects benchmark that opts in but requires docker-compose
	_, err = Compile(context.Background(), &domain.ExperimentSpec{
		Version: "0.2",
		Name:    "reject-compose",
		Sweep:   map[string][]string{"model": {"m1"}, "harness": {"no-harness"}, "benchmark": {"bad-compose-optin"}},
	}, baseResolver(), CompileOptions{Strict: true})
	if err == nil || !containsSubstr(err.Error(), "requires container runtime") {
		t.Fatalf("expected container runtime conflict error, got %v", err)
	}

	// 3. Succeeds cleanly for opted-in benchmark, and warns (not errors) on mixed ablation with mounted toolset
	res, err := Compile(context.Background(), &domain.ExperimentSpec{
		Version: "0.2",
		Name:    "mixed-ablation",
		Sweep:   map[string][]string{"model": {"m1"}, "harness": {"no-harness", "claude-code"}, "benchmark": {"creative-story"}},
		Compose: map[string]domain.ComposeAxis{
			"toolset": {Mount: []string{"pwntools"}},
		},
	}, baseResolver(), CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("expected mixed ablation compile to succeed, got %v", err)
	}
	if res.TrialCount != 2 {
		t.Fatalf("expected 2 trials, got %d", res.TrialCount)
	}
	foundToolWarn := false
	for _, w := range res.Warnings {
		if containsSubstr(w, "direct_llm") && containsSubstr(w, "toolsets") {
			foundToolWarn = true
		}
	}
	if !foundToolWarn {
		t.Fatalf("expected direct_llm toolset ignore warning, got %v", res.Warnings)
	}
}

func containsSubstr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestCompileHarnessParamsScopedCartesianAndValidation(t *testing.T) {
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel: {
				"claude-sonnet": {ID: "claude-sonnet", Kind: domain.AssetKindModel, Name: "Claude Sonnet", SHA256: "sha_m1"},
			},
			domain.AssetKindHarness: {
				"claude-code": {
					ID: "claude-code", Kind: domain.AssetKindHarness, Name: "Claude Code", SHA256: "sha_cc",
					Spec: map[string]any{
						"image": "prismbench/harness-claude-code:v0",
						"params": map[string]any{
							"auto_compact_window": map[string]any{"type": "int", "default": 0, "min": 0, "max": 1000000},
							"subagents":           map[string]any{"type": "bool", "default": true},
							"effort": map[string]any{
								"type": "enum", "default": "high",
								"options": []map[string]any{
									{"value": "low"}, {"value": "medium"}, {"value": "high"},
								},
							},
						},
					},
				},
				"codex-cli": {
					ID: "codex-cli", Kind: domain.AssetKindHarness, Name: "Codex CLI", SHA256: "sha_cx",
					Spec: map[string]any{
						"image": "prismbench/harness-codex-cli:v0",
						"params": map[string]any{
							"auto_compact_limit": map[string]any{"type": "int", "default": 0, "min": 0, "max": 1000000},
						},
					},
				},
			},
			domain.AssetKindBenchmark: {
				"task-1": {ID: "task-1", Kind: domain.AssetKindBenchmark, Name: "Task 1", SHA256: "sha_b1"},
			},
		},
	}

	// 1. Multi-harness scoped ablation: claude-code (2x2 = 4 combos) + codex-cli (1 combo) = 5 total, NOT 8!
	yamlDoc := `
version: "0.2"
name: "scoped-harness-params"
repeats: 1
sweep:
  model: ["claude-sonnet"]
  harness: ["claude-code", "codex-cli"]
  benchmark: ["task-1"]
harness_params:
  claude-code:
    auto_compact_window: [200000, 1000000, 200000]
    subagents: [true, false]
`
	spec, err := ParseExperimentYAML([]byte(yamlDoc))
	if err != nil {
		t.Fatalf("ParseExperimentYAML: %v", err)
	}
	res, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile scoped harness_params: %v", err)
	}
	if res.TrialCount != 5 || len(res.Manifest.Trials) != 5 {
		t.Fatalf("expected 5 trials (4 claude-code + 1 codex-cli, NOT 8), got trial_count=%d len=%d", res.TrialCount, len(res.Manifest.Trials))
	}

	// Verify Formula factor for harness equals 5 so formula product == 5.
	formulaProduct := 1
	harnessFactor := 0
	for _, f := range res.Formula {
		formulaProduct *= f.Factor
		if f.Axis == domain.AssetKindHarness {
			harnessFactor = f.Factor
		}
	}
	if harnessFactor != 5 || formulaProduct != 5 {
		t.Fatalf("expected harness factor=5 and product=5, got harness=%d product=%d formula=%+v", harnessFactor, formulaProduct, res.Formula)
	}

	ccCount := 0
	cxCount := 0
	groupKeys := map[string]bool{}
	for _, tr := range res.Manifest.Trials {
		groupKeys[tr.GroupKey] = true
		switch tr.Axes[domain.AssetKindHarness] {
		case "claude-code":
			ccCount++
			if _, ok := tr.HarnessParams["auto_compact_window"].(int); !ok {
				t.Fatalf("expected typed int auto_compact_window, got %T (%v)", tr.HarnessParams["auto_compact_window"], tr.HarnessParams["auto_compact_window"])
			}
			if _, ok := tr.HarnessParams["subagents"].(bool); !ok {
				t.Fatalf("expected typed bool subagents, got %T (%v)", tr.HarnessParams["subagents"], tr.HarnessParams["subagents"])
			}
			if tr.Axes["harness_param.auto_compact_window"] == "" || tr.Axes["harness_param.subagents"] == "" {
				t.Fatalf("expected harness_param.* axes populated on claude-code trial, got %+v", tr.Axes)
			}
			if _, leakedDigest := tr.ResolvedDigests["harness_param.subagents"]; leakedDigest {
				t.Fatalf("virtual harness_param.* axis must not pollute ResolvedDigests: %+v", tr.ResolvedDigests)
			}
		case "codex-cli":
			cxCount++
			if len(tr.HarnessParams) != 0 {
				t.Fatalf("codex-cli trial must NOT have claude-code HarnessParams: %+v", tr.HarnessParams)
			}
			if _, has := tr.Axes["harness_param.auto_compact_window"]; has {
				t.Fatalf("codex-cli trial must NOT have claude-code harness_param.* axis: %+v", tr.Axes)
			}
			if containsSubstr(tr.GroupKey, "harness_param.") {
				t.Fatalf("codex-cli GroupKey must NOT contain claude-code params: %q", tr.GroupKey)
			}
		}
	}
	if ccCount != 4 || cxCount != 1 || len(groupKeys) != 5 {
		t.Fatalf("unexpected counts: cc=%d cx=%d uniqueGroups=%d", ccCount, cxCount, len(groupKeys))
	}

	// 2. Exclude rule targeting harness_param.* works cleanly.
	spec.Exclude = []map[string]string{
		{"harness": "claude-code", "harness_param.subagents": "false"},
	}
	resExcl, err := Compile(context.Background(), spec, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile with exclude: %v", err)
	}
	if resExcl.TrialCount != 3 {
		t.Fatalf("expected 3 trials after excluding subagents=false (2 claude + 1 codex), got %d", resExcl.TrialCount)
	}

	// 3. ParseExperimentJSON normalizes scalar values to 1-element slice and does NOT leak harness_params into Extra.
	jsonDoc := `{
		"name": "json-scalar-hp",
		"sweep": {"model": ["claude-sonnet"], "harness": ["claude-code"], "benchmark": ["task-1"]},
		"harness_params": {"claude-code": {"auto_compact_window": 256000, "subagents": false}}
	}`
	specJSON, err := ParseExperimentJSON([]byte(jsonDoc))
	if err != nil {
		t.Fatalf("ParseExperimentJSON: %v", err)
	}
	if specJSON.Extra != nil && specJSON.Extra["harness_params"] != nil {
		t.Fatalf("harness_params must not leak into spec.Extra: %#v", specJSON.Extra)
	}
	resJSON, err := Compile(context.Background(), specJSON, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("Compile json scalar harness_params: %v", err)
	}
	if resJSON.TrialCount != 1 || resJSON.Manifest.Trials[0].HarnessParams["auto_compact_window"] != 256000 || resJSON.Manifest.Trials[0].HarnessParams["subagents"] != false {
		t.Fatalf("unexpected json scalar trial: %+v", resJSON.Manifest.Trials)
	}

	// 4. Validation errors on out-of-range int, invalid enum, invalid bool; warning on undeclared param.
	badSpecs := []struct {
		name string
		hp   map[string]map[string][]any
	}{
		{"int above max", map[string]map[string][]any{"claude-code": {"auto_compact_window": {2000000}}}},
		{"int wrong type", map[string]map[string][]any{"claude-code": {"auto_compact_window": {"200k"}}}},
		{"invalid enum", map[string]map[string][]any{"claude-code": {"effort": {"ultra"}}}},
		{"invalid bool", map[string]map[string][]any{"claude-code": {"subagents": {"yes"}}}},
	}
	for _, tc := range badSpecs {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile(context.Background(), &domain.ExperimentSpec{
				Name:          tc.name,
				Sweep:         map[string][]string{"model": {"claude-sonnet"}, "harness": {"claude-code"}, "benchmark": {"task-1"}},
				HarnessParams: tc.hp,
			}, resolver, CompileOptions{Strict: true})
			if err == nil {
				t.Fatalf("expected compile error for %s", tc.name)
			}
		})
	}

	resWarn, err := Compile(context.Background(), &domain.ExperimentSpec{
		Name:          "undeclared-param-warn",
		Sweep:         map[string][]string{"model": {"claude-sonnet"}, "harness": {"claude-code"}, "benchmark": {"task-1"}},
		HarnessParams: map[string]map[string][]any{"claude-code": {"mystery_flag": {"on"}}},
	}, resolver, CompileOptions{Strict: true})
	if err != nil {
		t.Fatalf("expected undeclared param to warn rather than fail, got: %v", err)
	}
	foundUndeclaredWarn := false
	for _, w := range resWarn.Warnings {
		if containsSubstr(w, "mystery_flag") {
			foundUndeclaredWarn = true
		}
	}
	if !foundUndeclaredWarn {
		t.Fatalf("expected warning for undeclared param mystery_flag, got %v", resWarn.Warnings)
	}
}

func TestCompileEmptyHarnessParamsPreservesExactLockDigest(t *testing.T) {
	fixedTime := func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	resolver := &MapResolver{
		Assets: map[string]map[string]*domain.Asset{
			domain.AssetKindModel:     {"m1": {ID: "m1", Kind: domain.AssetKindModel, SHA256: "sha_m1"}},
			domain.AssetKindHarness:   {"claude-code": {ID: "claude-code", Kind: domain.AssetKindHarness, SHA256: "sha_cc"}},
			domain.AssetKindBenchmark: {"t1": {ID: "t1", Kind: domain.AssetKindBenchmark, SHA256: "sha_t1"}},
		},
	}

	specNil := &domain.ExperimentSpec{
		Name:  "compat-digest",
		Sweep: map[string][]string{"model": {"m1"}, "harness": {"claude-code"}, "benchmark": {"t1"}},
	}
	specEmpty := &domain.ExperimentSpec{
		Name:          "compat-digest",
		Sweep:         map[string][]string{"model": {"m1"}, "harness": {"claude-code"}, "benchmark": {"t1"}},
		HarnessParams: map[string]map[string][]any{},
	}
	r1, err := Compile(context.Background(), specNil, resolver, CompileOptions{Now: fixedTime, Strict: true})
	if err != nil {
		t.Fatalf("Compile nil: %v", err)
	}
	r2, err := Compile(context.Background(), specEmpty, resolver, CompileOptions{Now: fixedTime, Strict: true})
	if err != nil {
		t.Fatalf("Compile empty: %v", err)
	}
	if r1.Manifest.LockDigest != r2.Manifest.LockDigest {
		t.Fatalf("expected identical lock digests for nil vs empty harness_params: %s vs %s", r1.Manifest.LockDigest, r2.Manifest.LockDigest)
	}
	if r1.Manifest.HarnessParams != nil || r2.Manifest.HarnessParams != nil {
		t.Fatalf("expected Manifest.HarnessParams omitted when empty")
	}
	if r1.Manifest.Trials[0].HarnessParams != nil {
		t.Fatalf("expected TrialLock.HarnessParams omitted when empty")
	}
}
