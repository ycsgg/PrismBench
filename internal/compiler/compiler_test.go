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
	// 1. Omitted concurrency in YAML -> defaults to 4
	specOmittedYAML, err := ParseExperimentYAML([]byte(`
version: "0.2"
name: "conc-omitted-yaml"
sweep:
  model: ["m1"]
`))
	if err != nil {
		t.Fatalf("ParseExperimentYAML omitted: %v", err)
	}
	resOmittedYAML, err := Compile(context.Background(), specOmittedYAML, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile omitted YAML: %v", err)
	}
	if resOmittedYAML.Manifest.Concurrency != 4 {
		t.Fatalf("expected omitted YAML concurrency to default to 4, got %d", resOmittedYAML.Manifest.Concurrency)
	}

	// 2. Explicit concurrency: 0 in YAML -> compiles as 0 (unlimited)
	specZeroYAML, err := ParseExperimentYAML([]byte(`
version: "0.2"
name: "conc-zero-yaml"
concurrency: 0
sweep:
  model: ["m1", "m2"]
`))
	if err != nil {
		t.Fatalf("ParseExperimentYAML zero: %v", err)
	}
	resZeroYAML, err := Compile(context.Background(), specZeroYAML, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile zero YAML: %v", err)
	}
	if resZeroYAML.Manifest.Concurrency != 0 {
		t.Fatalf("expected explicit YAML concurrency: 0 to compile as 0, got %d", resZeroYAML.Manifest.Concurrency)
	}

	// 3. Explicit "concurrency": 0 in JSON -> compiles as 0 (unlimited)
	specZeroJSON, err := ParseExperimentJSON([]byte(`{"version":"0.2","name":"conc-zero-json","concurrency":0,"sweep":{"model":["m1","m2"]}}`))
	if err != nil {
		t.Fatalf("ParseExperimentJSON zero: %v", err)
	}
	resZeroJSON, err := Compile(context.Background(), specZeroJSON, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile zero JSON: %v", err)
	}
	if resZeroJSON.Manifest.Concurrency != 0 {
		t.Fatalf("expected explicit JSON concurrency: 0 to compile as 0, got %d", resZeroJSON.Manifest.Concurrency)
	}

	// 4. Omitted concurrency in JSON -> defaults to 4
	specOmittedJSON, err := ParseExperimentJSON([]byte(`{"version":"0.2","name":"conc-omitted-json","sweep":{"model":["m1"]}}`))
	if err != nil {
		t.Fatalf("ParseExperimentJSON omitted: %v", err)
	}
	resOmittedJSON, err := Compile(context.Background(), specOmittedJSON, nil, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile omitted JSON: %v", err)
	}
	if resOmittedJSON.Manifest.Concurrency != 4 {
		t.Fatalf("expected omitted JSON concurrency to default to 4, got %d", resOmittedJSON.Manifest.Concurrency)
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

func containsSubstr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
