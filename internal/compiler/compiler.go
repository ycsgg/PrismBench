package compiler

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

const ManifestSchemaVersion = "prismbench.manifest.v0"

const maxAblateItems = 20

// AssetResolver looks up declarative assets by kind and id.
// Implementations can be backed by SQLite, in-memory maps, or filesystem directories.
type AssetResolver interface {
	GetAsset(ctx context.Context, kind, id string) (*domain.Asset, error)
}

// MapResolver is a lightweight in-memory AssetResolver useful for CLI and tests.
type MapResolver struct {
	Assets map[string]map[string]*domain.Asset // kind -> id -> Asset
}

func (m *MapResolver) GetAsset(_ context.Context, kind, id string) (*domain.Asset, error) {
	if m == nil || m.Assets == nil {
		return nil, nil
	}
	if byID, ok := m.Assets[kind]; ok {
		return byID[id], nil
	}
	return nil, nil
}

// CompileOptions controls compilation strictness and reproducibility hooks.
type CompileOptions struct {
	// Strict fails compilation when any referenced asset is not found in the registry.
	// When false (default Phase 0 flexible mode), unresolved assets emit warnings and
	// receive deterministic synthetic digests so experiments stay runnable while iterating.
	Strict bool

	// Now overrides the compiled_at timestamp (useful for deterministic tests).
	Now func() time.Time
}

// CompileResult bundles the compiled lockfile with warnings, trial count formula, and cost estimate.
type CompileResult struct {
	Manifest            *domain.ManifestLock   `json:"manifest"`
	Warnings            []string               `json:"warnings,omitempty"`
	TrialCount          int                    `json:"trial_count"`
	EstimatedMaxCostUSD float64                `json:"estimated_max_cost_usd"`
	Formula             []domain.FormulaFactor `json:"formula,omitempty"`
}

// ParseExperimentYAML decodes an experiment.yaml document (v0.1 or v0.2) into an ExperimentSpec,
// preserving any unknown top-level keys inside Extra.
func ParseExperimentYAML(raw []byte) (*domain.ExperimentSpec, error) {
	var spec domain.ExperimentSpec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("parse experiment yaml: %w", err)
	}
	normalizeSpecExtra(&spec)
	return &spec, nil
}

// ParseExperimentJSON decodes a JSON experiment spec into an ExperimentSpec.
func ParseExperimentJSON(raw []byte) (*domain.ExperimentSpec, error) {
	var spec domain.ExperimentSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("parse experiment json: %w", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err == nil {
		known := map[string]bool{
			"version": true, "name": true, "description": true,
			"repeats": true, "concurrency": true, "budget": true,
			"trial_budget": true, "job_budget": true, "resources": true, "preemption": true,
			"workspace_retention": true,
			"matrix": true, "sweep": true, "compose": true, "model_slots": true,
			"harness_params": true, "default_judge_model": true, "eval_judges": true,
			"exclude": true, "extra": true,
		}
		for k, v := range generic {
			if !known[k] {
				if spec.Extra == nil {
					spec.Extra = map[string]any{}
				}
				spec.Extra[k] = v
			}
		}
	}
	normalizeSpecExtra(&spec)
	return &spec, nil
}

func normalizeSpecExtra(spec *domain.ExperimentSpec) {
	if spec.Extra == nil {
		return
	}
	if nested, ok := spec.Extra["extra"].(map[string]any); ok {
		delete(spec.Extra, "extra")
		for k, v := range nested {
			if _, exists := spec.Extra[k]; !exists {
				spec.Extra[k] = v
			}
		}
	}
	if len(spec.Extra) == 0 {
		spec.Extra = nil
	}
}

// axisChoice is one concrete option along an axis after expanding exclusive, compose, or slot semantics.
type axisChoice struct {
	Label     string   // concise display / group label placed into TrialLock.Axes[axis]
	Items     []string // exact ordered list of asset IDs mounted/selected for this axis
	IsCompose bool     // true for compose axes (populates TrialLock.Mounted[axis])
	SlotName  string   // non-empty for model_slots.<slot> expansion
}

type expandedCombo struct {
	Axes          map[string]string
	Mounted       map[string][]string
	ModelSlots    map[string]string
	HarnessParams map[string]any
}

// Compile expands a v0.1 (`matrix`) or v0.2 (`sweep` + `compose` + `model_slots`) ExperimentSpec
// into a deterministic, immutable ManifestLock.
func Compile(ctx context.Context, spec *domain.ExperimentSpec, resolver AssetResolver, opts CompileOptions) (*CompileResult, error) {
	if spec == nil {
		return nil, fmt.Errorf("experiment spec is nil")
	}

	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = "unnamed-experiment"
	}
	repeats := spec.Repeats
	if repeats <= 0 {
		repeats = 1
	}
	concurrency := 4
	if spec.Concurrency != nil {
		if *spec.Concurrency == 0 {
			concurrency = 0 // explicit 0 = unlimited
		} else if *spec.Concurrency > 0 {
			concurrency = *spec.Concurrency
		}
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	var warnings []string

	// 1. Merge exclusive axes from legacy `matrix` and v0.2 `sweep`.
	cleanSweep := map[string][]string{}
	addExclusive := func(src map[string][]string) {
		keys := sortedMapKeys(src)
		for _, axis := range keys {
			rawVals := src[axis]
			vals := dedupeStrings(rawVals, func(dup string) {
				warnings = append(warnings, fmt.Sprintf("duplicate value %q in axis %q ignored", dup, axis))
			})
			if len(vals) == 0 {
				continue
			}
			if existing, exists := cleanSweep[axis]; exists {
				warnings = append(warnings, fmt.Sprintf("axis %q specified in both matrix and sweep; values merged", axis))
				cleanSweep[axis] = dedupeStrings(append(existing, vals...), nil)
			} else {
				cleanSweep[axis] = vals
			}
		}
	}
	addExclusive(spec.Matrix)
	addExclusive(spec.Sweep)

	// 2. Normalize v0.2 `model_slots` (multi-model role routing sweep).
	cleanModelSlots := map[string][]string{}
	slotOrder := orderedSlotNames(spec.ModelSlots)
	for _, slot := range slotOrder {
		vals := dedupeStrings(spec.ModelSlots[slot], func(dup string) {
			warnings = append(warnings, fmt.Sprintf("duplicate model %q in model_slots.%s ignored", dup, slot))
		})
		if len(vals) > 0 {
			cleanModelSlots[slot] = vals
		}
	}
	slotOrder = orderedSlotNames(cleanModelSlots)
	if len(slotOrder) > 0 {
		if _, hasModelSweep := cleanSweep[domain.AssetKindModel]; hasModelSweep {
			warnings = append(warnings, "both model_slots and sweep/matrix.model specified; model_slots takes precedence")
			delete(cleanSweep, domain.AssetKindModel)
		}
	}

	// 3. Normalize v0.2 `compose` axes. If an axis appears in both exclusive and compose, compose wins.
	cleanCompose := map[string]domain.ComposeAxis{}
	for _, axis := range sortedComposeKeys(spec.Compose) {
		rawCA := spec.Compose[axis]
		if _, inExclusive := cleanSweep[axis]; inExclusive {
			warnings = append(warnings, fmt.Sprintf("axis %q specified in both sweep/matrix and compose; compose takes precedence", axis))
			delete(cleanSweep, axis)
		}
		cleanCA := domain.ComposeAxis{
			Mount:  dedupeStrings(rawCA.Mount, nil),
			Ablate: dedupeStrings(rawCA.Ablate, nil),
			Extra:  rawCA.Extra,
		}
		for _, v := range rawCA.Variants {
			cleanCA.Variants = append(cleanCA.Variants, domain.ComposeVariant{
				Name:  strings.TrimSpace(v.Name),
				Items: dedupeStrings(v.Items, nil),
				Extra: v.Extra,
			})
		}
		cleanCompose[axis] = cleanCA
	}

	// 4. Determine deterministic axis ordering across all exclusive + compose + model_slots axes.
	allAxisSet := map[string]bool{}
	for k := range cleanSweep {
		allAxisSet[k] = true
	}
	for k := range cleanCompose {
		allAxisSet[k] = true
	}
	if len(slotOrder) > 0 {
		allAxisSet[domain.AssetKindModel] = true
	}
	axesOrder := orderedAxesFromSet(allAxisSet)

	// Build internal expansion order: replace "model" with "model_slots.<slot>" entries when model_slots is active.
	var expandOrder []string
	for _, axis := range axesOrder {
		if axis == domain.AssetKindModel && len(slotOrder) > 0 {
			for _, slot := range slotOrder {
				expandOrder = append(expandOrder, "model_slots."+slot)
			}
			continue
		}
		expandOrder = append(expandOrder, axis)
	}

	if len(expandOrder) == 0 {
		warnings = append(warnings, "experiment defines no axes (matrix/sweep/compose/model_slots); 0 trials generated")
	}

	// 5. Expand each axis into discrete choices & collect FormulaFactors + referenced asset IDs.
	choicesByAxis := make(map[string][]axisChoice, len(expandOrder))
	referencedIDsByKind := map[string][]string{}
	addKindRef := func(kind, id string) {
		for _, existing := range referencedIDsByKind[kind] {
			if existing == id {
				return
			}
		}
		referencedIDsByKind[kind] = append(referencedIDsByKind[kind], id)
	}

	formula := make([]domain.FormulaFactor, 0, len(expandOrder)+1)
	for _, expAxis := range expandOrder {
		if strings.HasPrefix(expAxis, "model_slots.") {
			slot := strings.TrimPrefix(expAxis, "model_slots.")
			vals := cleanModelSlots[slot]
			choices := make([]axisChoice, 0, len(vals))
			for _, v := range vals {
				choices = append(choices, axisChoice{
					Label:    v,
					Items:    []string{v},
					SlotName: slot,
				})
				addKindRef(domain.AssetKindModel, v)
			}
			choicesByAxis[expAxis] = choices
			formula = append(formula, domain.FormulaFactor{
				Axis:   expAxis,
				Mode:   domain.FormulaModeExclusive,
				Label:  fmt.Sprintf("model_slots.%s (%d)", slot, len(vals)),
				Factor: len(vals),
			})
			continue
		}

		if ca, isCompose := cleanCompose[expAxis]; isCompose {
			choices, factor, refs, err := expandComposeAxis(expAxis, ca, &warnings)
			if err != nil {
				return nil, err
			}
			choicesByAxis[expAxis] = choices
			for _, id := range refs {
				addKindRef(expAxis, id)
			}
			formula = append(formula, factor)
		} else {
			vals := cleanSweep[expAxis]
			choices := make([]axisChoice, 0, len(vals))
			for _, v := range vals {
				choices = append(choices, axisChoice{
					Label:     v,
					Items:     []string{v},
					IsCompose: false,
				})
				addKindRef(expAxis, v)
			}
			choicesByAxis[expAxis] = choices
			formula = append(formula, domain.FormulaFactor{
				Axis:   expAxis,
				Mode:   domain.FormulaModeExclusive,
				Label:  fmt.Sprintf("%s (%d)", expAxis, len(vals)),
				Factor: len(vals),
			})
		}
	}

	if len(expandOrder) > 0 {
		formula = append(formula, domain.FormulaFactor{
			Axis:   "repeats",
			Mode:   domain.FormulaModeRepeats,
			Label:  fmt.Sprintf("repeats (×%d)", repeats),
			Factor: repeats,
		})
	}

	// 6. Resolve SHA256 digests for every referenced asset ID (plus underlying models of Named Model Strategies).
	resolvedAssets := make(map[string]map[string]domain.AssetDigest, len(axesOrder))
	resolvedFullAssets := make(map[string]map[string]*domain.Asset, len(axesOrder))
	modelStrategies := map[string]map[string]string{} // strategy model ID -> spec.slots

	resolveOne := func(kind, id string) error {
		if resolvedAssets[kind] == nil {
			resolvedAssets[kind] = map[string]domain.AssetDigest{}
		}
		if resolvedFullAssets[kind] == nil {
			resolvedFullAssets[kind] = map[string]*domain.Asset{}
		}
		if _, already := resolvedAssets[kind][id]; already {
			return nil
		}
		asset, err := lookupAssetFlexible(ctx, resolver, kind, id)
		if err != nil {
			return fmt.Errorf("resolve asset %s/%s: %w", kind, id, err)
		}
		if asset == nil {
			if opts.Strict {
				return fmt.Errorf("unresolved asset %s/%s (strict mode enabled)", kind, id)
			}
			warnings = append(warnings, fmt.Sprintf("asset %s/%s not found in registry; pinned synthetic digest", kind, id))
			resolvedAssets[kind][id] = domain.AssetDigest{
				ID:       id,
				Kind:     kind,
				Name:     id,
				SHA256:   "unresolved:" + domain.ShortHash(kind+":"+id, 16),
				Resolved: false,
			}
			return nil
		}
		digest := asset.SHA256
		if digest == "" {
			digest, err = asset.ComputeDigest()
			if err != nil {
				return fmt.Errorf("compute digest for %s/%s: %w", kind, id, err)
			}
		}
		resolvedFullAssets[kind][id] = asset
		resolvedAssets[kind][id] = domain.AssetDigest{
			ID:         asset.ID,
			Kind:       asset.Kind,
			Name:       asset.Name,
			SHA256:     digest,
			SourcePath: asset.SourcePath,
			Resolved:   true,
		}
		if kind == domain.AssetKindModel {
			if slots := asset.ModelSlotsSpec(); len(slots) > 0 {
				modelStrategies[id] = slots
			}
		}
		return nil
	}

	for _, axis := range axesOrder {
		if resolvedAssets[axis] == nil {
			resolvedAssets[axis] = map[string]domain.AssetDigest{}
		}
		for _, id := range referencedIDsByKind[axis] {
			if err := resolveOne(axis, id); err != nil {
				return nil, err
			}
		}
	}

	// Resolve every underlying model referenced inside Named Model Strategy assets (`spec.slots`).
	for _, stratID := range sortedStrategyKeys(modelStrategies) {
		slots := modelStrategies[stratID]
		for _, slot := range orderedSlotNamesFromSingle(slots) {
			underlyingID := slots[slot]
			if err := resolveOne(domain.AssetKindModel, underlyingID); err != nil {
				return nil, fmt.Errorf("strategy %q slot %q: %w", stratID, slot, err)
			}
		}
	}

	// Resolve optional judge model overrides (default_judge_model & eval_judges).
	defaultJudgeModel := strings.TrimSpace(spec.DefaultJudgeModel)
	if defaultJudgeModel != "" {
		if err := resolveOne(domain.AssetKindModel, defaultJudgeModel); err != nil {
			return nil, fmt.Errorf("default_judge_model %q: %w", defaultJudgeModel, err)
		}
	}
	var cleanEvalJudges map[string]string
	if len(spec.EvalJudges) > 0 {
		evalKeys := make([]string, 0, len(spec.EvalJudges))
		for k := range spec.EvalJudges {
			evalKeys = append(evalKeys, k)
		}
		sort.Strings(evalKeys)
		for _, rawKey := range evalKeys {
			k := strings.TrimSpace(rawKey)
			mID := strings.TrimSpace(spec.EvalJudges[rawKey])
			if k == "" || mID == "" {
				continue
			}
			if err := resolveOne(domain.AssetKindModel, mID); err != nil {
				return nil, fmt.Errorf("eval_judges[%q] model %q: %w", k, mID, err)
			}
			if cleanEvalJudges == nil {
				cleanEvalJudges = make(map[string]string, len(spec.EvalJudges))
			}
			cleanEvalJudges[k] = mID
		}
	}

	// 6b. Validate, normalize, and prepare scoped Harness Parameter Ablation (`harness_params`).
	cleanHarnessParams, harnessParamCombos, activeParamAxes, err := prepareScopedHarnessParams(
		spec.HarnessParams,
		cleanSweep[domain.AssetKindHarness],
		resolvedFullAssets[domain.AssetKindHarness],
		&warnings,
	)
	if err != nil {
		return nil, err
	}
	if len(activeParamAxes) > 0 {
		axesOrder = append(axesOrder, activeParamAxes...)
	}
	if len(harnessParamCombos) > 0 {
		selectedHarnesses := cleanSweep[domain.AssetKindHarness]
		totalHarnessCombos := 0
		for _, hID := range selectedHarnesses {
			if pc := harnessParamCombos[hID]; len(pc) > 0 {
				totalHarnessCombos += len(pc)
			} else {
				totalHarnessCombos++
			}
		}
		if totalHarnessCombos > len(selectedHarnesses) {
			for i := range formula {
				if formula[i].Axis == domain.AssetKindHarness {
					formula[i].Factor = totalHarnessCombos
					if len(selectedHarnesses) == 1 {
						formula[i].Label = fmt.Sprintf("harness (%d param configs)", totalHarnessCombos)
					} else {
						formula[i].Label = fmt.Sprintf("harness (%d configs across %d harnesses)", totalHarnessCombos, len(selectedHarnesses))
					}
					break
				}
			}
		}
	}

	// Effective experiment-level trial budget.
	// When explicit `trial_budget` is provided, its 0 fields mean UNLIMITED and authoritatively override task defaults.
	var expTrialBudget domain.BudgetPolicy
	if spec.TrialBudget != nil {
		expTrialBudget = *spec.TrialBudget
		if strings.TrimSpace(expTrialBudget.TokenAccounting) == "" && strings.TrimSpace(spec.Budget.TokenAccounting) != "" {
			expTrialBudget.TokenAccounting = strings.TrimSpace(spec.Budget.TokenAccounting)
		}
		if !expTrialBudget.BudgetNotices && spec.Budget.BudgetNotices {
			expTrialBudget.BudgetNotices = true
		}
		if len(expTrialBudget.BudgetNoticePcts) == 0 && len(spec.Budget.BudgetNoticePcts) > 0 {
			expTrialBudget.BudgetNoticePcts = append([]int(nil), spec.Budget.BudgetNoticePcts...)
		}
		if len(spec.Budget.Extra) > 0 {
			mergedExtra := make(map[string]any, len(spec.Budget.Extra)+len(expTrialBudget.Extra))
			for k, v := range spec.Budget.Extra {
				mergedExtra[k] = v
			}
			for k, v := range expTrialBudget.Extra {
				mergedExtra[k] = v
			}
			expTrialBudget.Extra = mergedExtra
		}
	} else {
		expTrialBudget = spec.Budget
	}

	// 7. Expand Cartesian product across axis choices, then apply scoped harness_params expansion.
	combos := cartesianChoices(expandOrder, choicesByAxis)
	if len(harnessParamCombos) > 0 {
		combos = expandScopedHarnessParams(combos, harnessParamCombos)
	}

	// 8. Filter excludes and expand repeats.
	var trials []domain.TrialLock
	excludedCount := 0
	warnedCompat := map[string]bool{}
	checkedPrivileged := map[string]bool{}
	for _, combo := range combos {
		// If explicit model_slots was swept, synthesize concise Axes["model"] label.
		if len(slotOrder) > 0 && len(combo.ModelSlots) > 0 {
			combo.Axes[domain.AssetKindModel] = formatModelSlotsLabel(slotOrder, combo.ModelSlots)
		} else if modelID := combo.Axes[domain.AssetKindModel]; modelID != "" {
			// If sweep.model picked a Named Model Strategy asset, populate ModelSlots from spec.slots.
			if stratSlots, ok := modelStrategies[modelID]; ok {
				cp := make(map[string]string, len(stratSlots))
				for k, v := range stratSlots {
					cp[k] = v
				}
				combo.ModelSlots = cp
			}
		}

		if matchesAnyExclude(combo.Axes, combo.Mounted, combo.ModelSlots, spec.Exclude) {
			excludedCount++
			continue
		}

		// Per-task default budget from benchmark's prism.toml [budget].
		// - If explicit `trial_budget` is set on the experiment, it is authoritative (0 = unlimited, does NOT fall back to task defaults).
		// - If `trial_budget` is omitted, inherit task defaults with optional partial overrides from legacy `budget`.
		benchAsset := resolvedFullAssets[domain.AssetKindBenchmark][combo.Axes[domain.AssetKindBenchmark]]
		harnessAsset := resolvedFullAssets[domain.AssetKindHarness][combo.Axes[domain.AssetKindHarness]]

		if benchAsset != nil && !checkedPrivileged[benchAsset.ID] {
			checkedPrivileged[benchAsset.ID] = true
			if domain.BenchmarkMainPrivileged(benchAsset) {
				return nil, fmt.Errorf("benchmark %q: compose service \"main\" sets privileged: true (disallowed: the agent container must never run privileged)", benchAsset.ID)
			}
			privSvcs := domain.BenchmarkPrivilegedServices(benchAsset)
			allowPriv := domain.BenchmarkAllowsPrivileged(benchAsset)
			if len(privSvcs) > 0 && !allowPriv {
				return nil, fmt.Errorf("benchmark %q: compose sidecar service(s) [%s] set privileged: true (disallowed by default; set [benchpod] allow_privileged = true in prism.toml to explicitly opt in on a dedicated host)", benchAsset.ID, strings.Join(privSvcs, ", "))
			}
			if allowPriv {
				warnings = append(warnings, domain.FormatPrivilegedSidecarWarning(benchAsset.ID, privSvcs))
			}
		}
		taskDefaultBudget := extractBenchmarkBudget(benchAsset)
		var trialBudget domain.BudgetPolicy
		if spec.TrialBudget != nil {
			trialBudget = expTrialBudget
			if strings.TrimSpace(trialBudget.TokenAccounting) == "" && strings.TrimSpace(taskDefaultBudget.TokenAccounting) != "" {
				trialBudget.TokenAccounting = strings.TrimSpace(taskDefaultBudget.TokenAccounting)
			}
		} else {
			trialBudget = mergeBudgetPolicies(taskDefaultBudget, &expTrialBudget)
		}

		// Compatibility check: rootfs-injection benchmark paired with monolithic-only harness.
		if benchmarkRequiresRootfs(benchAsset) && harnessAsset != nil && !harnessHasLayerImage(harnessAsset) && !domain.HarnessIsDirectLLM(harnessAsset) {
			compatKey := harnessAsset.ID + "|" + benchAsset.ID
			if !warnedCompat[compatKey] {
				warnedCompat[compatKey] = true
				warnings = append(warnings, fmt.Sprintf("incompatible pair: benchmark %q requires rootfs injection (needs_rootfs / inject_harness), but harness %q only defines a monolithic image (no spec.layer_image)", benchAsset.ID, harnessAsset.ID))
			}
		}

		// Compatibility check: Direct LLM (no-harness) requires explicit benchmark opt-in (`[runtime] supports_no_harness = true`)
		// and cannot run container/target-dependent benchmarks.
		if domain.HarnessIsDirectLLM(harnessAsset) {
			if benchAsset == nil {
				return nil, fmt.Errorf("harness %q (direct_llm) requires a resolved benchmark declaring [runtime] supports_no_harness = true", harnessAsset.ID)
			}
			if !domain.BenchmarkSupportsNoHarness(benchAsset) {
				return nil, fmt.Errorf("incompatible pair: benchmark %q does not support no-harness mode (add [runtime] supports_no_harness = true in prism.toml)", benchAsset.ID)
			}
			if reqContainer, reason := domain.BenchmarkContainerRuntimeRequirement(benchAsset); reqContainer {
				return nil, fmt.Errorf("incompatible pair: benchmark %q declares supports_no_harness = true but requires container runtime (%s)", benchAsset.ID, reason)
			}
			if len(combo.Mounted[domain.AssetKindToolset]) > 0 || len(combo.Mounted[domain.AssetKindMCP]) > 0 {
				warnKey := "direct_llm_tools|" + harnessAsset.ID
				if !warnedCompat[warnKey] {
					warnedCompat[warnKey] = true
					warnings = append(warnings, fmt.Sprintf("harness %q (direct_llm) does not attach ToolDock/MCP/NetDock; mounted toolsets/mcp will be ignored for its trials", harnessAsset.ID))
				}
			}
		}

		digests := make(map[string]string, len(axesOrder))
		for _, axis := range axesOrder {
			if strings.HasPrefix(axis, "harness_param.") {
				continue
			}
			if axis == domain.AssetKindModel && len(combo.ModelSlots) > 0 {
				orderedSlots := orderedSlotNamesFromSingle(combo.ModelSlots)
				var slotDigestParts []string
				for _, slot := range orderedSlots {
					mid := combo.ModelSlots[slot]
					d := resolvedAssets[domain.AssetKindModel][mid].SHA256
					digests["model_slot:"+slot+":"+mid] = d
					digests["model_slot:"+slot] = d
					slotDigestParts = append(slotDigestParts, slot+"="+mid+"@"+d)
				}
				if len(slotOrder) > 0 {
					if len(orderedSlots) == 1 {
						digests[domain.AssetKindModel] = digests["model_slot:"+orderedSlots[0]]
					} else {
						digests[domain.AssetKindModel] = domain.SHA256Hex([]byte(strings.Join(slotDigestParts, "|")))
					}
				} else {
					// Named strategy asset: keep strategy asset's own digest on digests["model"]
					digests[domain.AssetKindModel] = resolvedAssets[domain.AssetKindModel][combo.Axes[domain.AssetKindModel]].SHA256
				}
				continue
			}

			if items, isCompose := combo.Mounted[axis]; isCompose {
				if len(items) == 0 {
					digests[axis] = "empty"
				} else {
					var itemDigests []string
					for _, id := range items {
						d := resolvedAssets[axis][id].SHA256
						digests[axis+":"+id] = d
						itemDigests = append(itemDigests, id+"@"+d)
					}
					if len(items) == 1 {
						digests[axis] = resolvedAssets[axis][items[0]].SHA256
					} else {
						digests[axis] = domain.SHA256Hex([]byte(strings.Join(itemDigests, "|")))
					}
				}
			} else {
				id := combo.Axes[axis]
				digests[axis] = resolvedAssets[axis][id].SHA256
			}
		}

		groupKey := BuildGroupKey(axesOrder, combo.Axes)
		for rep := 0; rep < repeats; rep++ {
			axesCopy := make(map[string]string, len(combo.Axes))
			for k, v := range combo.Axes {
				axesCopy[k] = v
			}
			var mountedCopy map[string][]string
			if len(combo.Mounted) > 0 {
				mountedCopy = make(map[string][]string, len(combo.Mounted))
				for k, list := range combo.Mounted {
					cp := make([]string, len(list))
					copy(cp, list)
					mountedCopy[k] = cp
				}
			}
			var slotsCopy map[string]string
			if len(combo.ModelSlots) > 0 {
				slotsCopy = make(map[string]string, len(combo.ModelSlots))
				for k, v := range combo.ModelSlots {
					slotsCopy[k] = v
				}
			}
			var hpCopy map[string]any
			if len(combo.HarnessParams) > 0 {
				hpCopy = make(map[string]any, len(combo.HarnessParams))
				for k, v := range combo.HarnessParams {
					hpCopy[k] = v
				}
			}
			digestsCopy := make(map[string]string, len(digests))
			for k, v := range digests {
				digestsCopy[k] = v
			}
			trialID := computeTrialLockID(name, axesOrder, axesCopy, mountedCopy, slotsCopy, digestsCopy, rep)
			trials = append(trials, domain.TrialLock{
				TrialID:         trialID,
				GroupKey:        groupKey,
				RepeatIndex:     rep,
				Axes:            axesCopy,
				Mounted:         mountedCopy,
				ModelSlots:      slotsCopy,
				HarnessParams:   hpCopy,
				ResolvedDigests: digestsCopy,
				Budget:          trialBudget,
				Resources:       spec.Resources,
			})
		}
	}

	if len(combos) > 0 && len(trials) == 0 {
		warnings = append(warnings, fmt.Sprintf("all %d matrix combinations were filtered out by exclude rules", excludedCount))
	}

	estMaxCost := estimateMaxCost(trials, expTrialBudget, &warnings)

	var manifestMatrix map[string][]string
	var manifestSweep map[string][]string
	var manifestCompose map[string]domain.ComposeAxis
	var manifestModelSlots map[string][]string
	if len(spec.Matrix) > 0 && len(spec.Sweep) == 0 && len(spec.Compose) == 0 && len(spec.ModelSlots) == 0 {
		manifestMatrix = cleanSweep
	} else {
		if len(cleanSweep) > 0 {
			manifestSweep = cleanSweep
		}
		if len(cleanCompose) > 0 {
			manifestCompose = cleanCompose
		}
		if len(cleanModelSlots) > 0 {
			manifestModelSlots = cleanModelSlots
		}
		if len(spec.Matrix) > 0 {
			manifestMatrix = cleanSweep
		}
	}

	manifest := &domain.ManifestLock{
		SchemaVersion:       ManifestSchemaVersion,
		CompiledAt:          nowFn().UTC(),
		ExperimentName:      name,
		Description:         spec.Description,
		Repeats:             repeats,
		Concurrency:         concurrency,
		Budget:              expTrialBudget,
		JobBudget:           spec.JobBudget,
		Resources:           spec.Resources,
		Preemption:          spec.Preemption,
		WorkspaceRetention:  spec.WorkspaceRetention,
		AxesOrder:           axesOrder,
		Matrix:              manifestMatrix,
		Sweep:               manifestSweep,
		Compose:             manifestCompose,
		ModelSlots:          manifestModelSlots,
		HarnessParams:       cleanHarnessParams,
		DefaultJudgeModel:   defaultJudgeModel,
		EvalJudges:          cleanEvalJudges,
		Exclude:             spec.Exclude,
		Formula:             formula,
		ResolvedAssets:      resolvedAssets,
		Trials:              trials,
		EstimatedMaxCostUSD: estMaxCost,
		Warnings:            warnings,
		Extra:               spec.Extra,
	}

	lockDigest, err := computeLockDigest(manifest)
	if err != nil {
		return nil, fmt.Errorf("compute manifest lock digest: %w", err)
	}
	manifest.LockDigest = lockDigest

	return &CompileResult{
		Manifest:            manifest,
		Warnings:            warnings,
		TrialCount:          len(trials),
		EstimatedMaxCostUSD: estMaxCost,
		Formula:             formula,
	}, nil
}

func expandComposeAxis(axis string, ca domain.ComposeAxis, warnings *[]string) ([]axisChoice, domain.FormulaFactor, []string, error) {
	refSet := map[string]bool{}
	var refs []string
	addRef := func(id string) {
		if id != "" && !refSet[id] {
			refSet[id] = true
			refs = append(refs, id)
		}
	}

	if len(ca.Variants) > 0 {
		if len(ca.Mount) > 0 || len(ca.Ablate) > 0 {
			*warnings = append(*warnings, fmt.Sprintf("compose.%s defines variants alongside mount/ablate; variants takes precedence", axis))
		}
		choices := make([]axisChoice, 0, len(ca.Variants))
		for i, v := range ca.Variants {
			items := dedupeStrings(v.Items, nil)
			for _, id := range items {
				addRef(id)
			}
			label := v.Name
			if label == "" {
				if len(items) == 0 {
					label = fmt.Sprintf("variant-%d", i+1)
				} else {
					label = strings.Join(items, "+")
				}
			}
			choices = append(choices, axisChoice{
				Label:     label,
				Items:     items,
				IsCompose: true,
			})
		}
		factor := domain.FormulaFactor{
			Axis:   axis,
			Mode:   domain.FormulaModeComposeVariants,
			Label:  fmt.Sprintf("%s (%d variants)", axis, len(choices)),
			Factor: len(choices),
		}
		return choices, factor, refs, nil
	}

	mountSet := map[string]bool{}
	for _, id := range ca.Mount {
		mountSet[id] = true
		addRef(id)
	}
	var ablate []string
	for _, id := range ca.Ablate {
		if mountSet[id] {
			*warnings = append(*warnings, fmt.Sprintf("compose.%s item %q is in both mount and ablate; keeping in mount only", axis, id))
			continue
		}
		ablate = append(ablate, id)
		addRef(id)
	}

	if len(ablate) > 0 {
		if len(ablate) > maxAblateItems {
			return nil, domain.FormulaFactor{}, nil, fmt.Errorf("compose.%s has %d ablate items (max %d)", axis, len(ablate), maxAblateItems)
		}
		total := 1 << len(ablate)
		choices := make([]axisChoice, 0, total)
		for mask := 0; mask < total; mask++ {
			items := make([]string, 0, len(ca.Mount)+len(ablate))
			items = append(items, ca.Mount...)
			for bit := 0; bit < len(ablate); bit++ {
				if (mask>>bit)&1 == 1 {
					items = append(items, ablate[bit])
				}
			}
			label := "none"
			if len(items) > 0 {
				label = strings.Join(items, "+")
			}
			choices = append(choices, axisChoice{
				Label:     label,
				Items:     items,
				IsCompose: true,
			})
		}
		factor := domain.FormulaFactor{
			Axis:         axis,
			Mode:         domain.FormulaModeComposeAblate,
			Label:        fmt.Sprintf("%s (%d mounted, %d ablated -> 2^%d)", axis, len(ca.Mount), len(ablate), len(ablate)),
			Factor:       total,
			MountedCount: len(ca.Mount),
			AblateCount:  len(ablate),
		}
		return choices, factor, refs, nil
	}

	items := make([]string, len(ca.Mount))
	copy(items, ca.Mount)
	label := "none"
	factorLabel := fmt.Sprintf("%s (empty)", axis)
	if len(items) > 0 {
		label = strings.Join(items, "+")
		factorLabel = fmt.Sprintf("%s (%d mounted)", axis, len(items))
	}
	choices := []axisChoice{{
		Label:     label,
		Items:     items,
		IsCompose: true,
	}}
	factor := domain.FormulaFactor{
		Axis:         axis,
		Mode:         domain.FormulaModeComposeMount,
		Label:        factorLabel,
		Factor:       1,
		MountedCount: len(items),
	}
	return choices, factor, refs, nil
}

// lookupAssetFlexible resolves an asset by axis name, with friendly singular/alias
// fallback (e.g. "tools" -> "toolset") so experiments aren't brittle on naming.
func lookupAssetFlexible(ctx context.Context, resolver AssetResolver, axis, id string) (*domain.Asset, error) {
	if resolver == nil {
		return nil, nil
	}
	asset, err := resolver.GetAsset(ctx, axis, id)
	if err != nil || asset != nil {
		return asset, err
	}
	aliasMap := map[string]string{
		"tools":        domain.AssetKindToolset,
		"skills":       domain.AssetKindContext,
		"skill":        domain.AssetKindContext,
		"contexts":     domain.AssetKindContext,
		"prompts":      domain.AssetKindPrompt,
		"net":          domain.AssetKindNetProfile,
		"net_profiles": domain.AssetKindNetProfile,
		"models":       domain.AssetKindModel,
		"harnesses":    domain.AssetKindHarness,
		"benchmarks":   domain.AssetKindBenchmark,
	}
	if mapped, ok := aliasMap[axis]; ok && mapped != axis {
		return resolver.GetAsset(ctx, mapped, id)
	}
	return nil, nil
}

// BuildGroupKey builds a deterministic, human-readable treatment group identifier.
// When multiple axes exist alongside "benchmark", "benchmark" is omitted from the
// group key so ablation aggregation naturally rolls up across tasks in the benchmark suite.
func BuildGroupKey(axesOrder []string, axes map[string]string) string {
	var parts []string
	hasNonBenchmark := false
	for _, k := range axesOrder {
		if k != domain.AssetKindBenchmark {
			hasNonBenchmark = true
			break
		}
	}
	for _, k := range axesOrder {
		if hasNonBenchmark && k == domain.AssetKindBenchmark {
			continue
		}
		if v, ok := axes[k]; ok {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, "|")
}

func formatModelSlotsLabel(slotOrder []string, slots map[string]string) string {
	if len(slotOrder) == 1 && slotOrder[0] == "primary" {
		return slots["primary"]
	}
	parts := make([]string, 0, len(slotOrder))
	for _, s := range slotOrder {
		if v, ok := slots[s]; ok {
			parts = append(parts, s+"="+v)
		}
	}
	return strings.Join(parts, "+")
}

func orderedSlotNames(m map[string][]string) []string {
	if len(m) == 0 {
		return nil
	}
	var out []string
	var rest []string
	for k := range m {
		if k == "primary" {
			out = append(out, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func orderedSlotNamesFromSingle(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	var out []string
	var rest []string
	for k := range m {
		if k == "primary" {
			out = append(out, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func sortedStrategyKeys(m map[string]map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func orderedAxesFromSet(axisSet map[string]bool) []string {
	if len(axisSet) == 0 {
		return nil
	}
	canonicalSet := make(map[string]bool, len(domain.CanonicalAxisOrder))
	var out []string
	for _, k := range domain.CanonicalAxisOrder {
		canonicalSet[k] = true
		if axisSet[k] {
			out = append(out, k)
		}
	}
	var custom []string
	for k := range axisSet {
		if !canonicalSet[k] {
			custom = append(custom, k)
		}
	}
	sort.Strings(custom)
	return append(out, custom...)
}

func cartesianChoices(expandOrder []string, choicesByAxis map[string][]axisChoice) []expandedCombo {
	if len(expandOrder) == 0 {
		return nil
	}
	results := []expandedCombo{{Axes: map[string]string{}}}
	for _, axis := range expandOrder {
		choices := choicesByAxis[axis]
		next := make([]expandedCombo, 0, len(results)*len(choices))
		for _, prefix := range results {
			for _, ch := range choices {
				axes := make(map[string]string, len(prefix.Axes)+1)
				for pk, pv := range prefix.Axes {
					axes[pk] = pv
				}
				var mounted map[string][]string
				if len(prefix.Mounted) > 0 || ch.IsCompose {
					mounted = make(map[string][]string, len(prefix.Mounted)+1)
					for mk, mv := range prefix.Mounted {
						cp := make([]string, len(mv))
						copy(cp, mv)
						mounted[mk] = cp
					}
					if ch.IsCompose {
						cp := make([]string, len(ch.Items))
						copy(cp, ch.Items)
						mounted[axis] = cp
					}
				}
				var slots map[string]string
				if len(prefix.ModelSlots) > 0 || ch.SlotName != "" {
					slots = make(map[string]string, len(prefix.ModelSlots)+1)
					for sk, sv := range prefix.ModelSlots {
						slots[sk] = sv
					}
					if ch.SlotName != "" {
						slots[ch.SlotName] = ch.Label
					}
				}
				if ch.SlotName == "" {
					axes[axis] = ch.Label
				}
				next = append(next, expandedCombo{Axes: axes, Mounted: mounted, ModelSlots: slots})
			}
		}
		results = next
	}
	return results
}

func matchesAnyExclude(axes map[string]string, mounted map[string][]string, modelSlots map[string]string, excludes []map[string]string) bool {
	for _, rule := range excludes {
		if len(rule) == 0 {
			continue
		}
		matched := true
		for k, want := range rule {
			if strings.HasPrefix(k, "model_slots.") {
				slot := strings.TrimPrefix(k, "model_slots.")
				got, ok := modelSlots[slot]
				if !ok || (want != "*" && got != want) {
					matched = false
					break
				}
				continue
			}

			gotLabel, hasAxis := axes[k]
			mountedItems, hasMounted := mounted[k]
			gotSlot, hasSlot := modelSlots[k]
			if !hasAxis && !hasMounted && !hasSlot {
				matched = false
				break
			}
			if want == "*" {
				continue
			}
			if hasAxis && gotLabel == want {
				continue
			}
			if hasMounted && sliceContains(mountedItems, want) {
				continue
			}
			if hasSlot && gotSlot == want {
				continue
			}
			matched = false
			break
		}
		if matched {
			return true
		}
	}
	return false
}

func computeTrialLockID(expName string, axesOrder []string, axes map[string]string, mounted map[string][]string, modelSlots map[string]string, digests map[string]string, repeat int) string {
	var b strings.Builder
	b.WriteString(expName)
	b.WriteByte('|')
	for _, k := range axesOrder {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(axes[k])
		if items, ok := mounted[k]; ok {
			b.WriteByte('[')
			b.WriteString(strings.Join(items, ","))
			b.WriteByte(']')
		}
		if k == domain.AssetKindModel && len(modelSlots) > 0 {
			b.WriteByte('{')
			for _, s := range orderedSlotNamesFromSingle(modelSlots) {
				b.WriteString(s)
				b.WriteByte(':')
				b.WriteString(modelSlots[s])
				b.WriteByte(',')
			}
			b.WriteByte('}')
		}
		b.WriteByte('@')
		b.WriteString(digests[k])
		b.WriteByte(';')
	}
	fmt.Fprintf(&b, "rep=%d", repeat)
	return "tr_" + domain.ShortHash(b.String(), 12)
}

func computeLockDigest(m *domain.ManifestLock) (string, error) {
	canonical := struct {
		SchemaVersion  string                                   `json:"schema_version"`
		ExperimentName string                                   `json:"experiment_name"`
		Repeats        int                                      `json:"repeats"`
		Concurrency    int                                      `json:"concurrency"`
		Budget         domain.BudgetPolicy                      `json:"budget"`
		JobBudget      domain.JobBudgetPolicy                   `json:"job_budget,omitempty"`
		Resources      domain.ResourceLimits                    `json:"resources,omitempty"`
		AxesOrder      []string                                 `json:"axes_order"`
		Matrix         map[string][]string                      `json:"matrix,omitempty"`
		Sweep          map[string][]string                      `json:"sweep,omitempty"`
		Compose        map[string]domain.ComposeAxis            `json:"compose,omitempty"`
		ModelSlots        map[string][]string                      `json:"model_slots,omitempty"`
		HarnessParams     map[string]map[string][]any              `json:"harness_params,omitempty"`
		DefaultJudgeModel string                                   `json:"default_judge_model,omitempty"`
		EvalJudges        map[string]string                        `json:"eval_judges,omitempty"`
		Exclude           []map[string]string                      `json:"exclude,omitempty"`
		Formula        []domain.FormulaFactor                   `json:"formula,omitempty"`
		ResolvedAssets map[string]map[string]domain.AssetDigest `json:"resolved_assets"`
		Trials         []domain.TrialLock                       `json:"trials"`
		Extra          map[string]any                           `json:"extra,omitempty"`
	}{
		SchemaVersion:  m.SchemaVersion,
		ExperimentName: m.ExperimentName,
		Repeats:        m.Repeats,
		Concurrency:    m.Concurrency,
		Budget:         m.Budget,
		JobBudget:      m.JobBudget,
		Resources:      m.Resources,
		AxesOrder:      m.AxesOrder,
		Matrix:         m.Matrix,
		Sweep:          m.Sweep,
		Compose:        m.Compose,
		ModelSlots:        m.ModelSlots,
		HarnessParams:     m.HarnessParams,
		DefaultJudgeModel: m.DefaultJudgeModel,
		EvalJudges:        m.EvalJudges,
		Exclude:           m.Exclude,
		Formula:        m.Formula,
		ResolvedAssets: m.ResolvedAssets,
		Trials:         m.Trials,
		Extra:          m.Extra,
	}
	return domain.SHA256Canonical(canonical)
}

func estimateMaxCost(trials []domain.TrialLock, fallbackBudget domain.BudgetPolicy, warnings *[]string) float64 {
	if len(trials) == 0 {
		return 0
	}
	total := 0.0
	assumedDefault := false
	for _, tr := range trials {
		b := tr.Budget
		perTrial := b.MaxCost
		if perTrial <= 0 {
			perTrial = b.MaxCostUSD
		}
		if perTrial <= 0 {
			if b.MaxTokens > 0 {
				perTrial = (float64(b.MaxTokens) / 1_000_000.0) * 10.0
			} else if fallbackBudget.MaxTokens > 0 {
				perTrial = (float64(fallbackBudget.MaxTokens) / 1_000_000.0) * 10.0
			} else {
				perTrial = 1.0
				assumedDefault = true
			}
		}
		total += perTrial
	}
	if assumedDefault {
		*warnings = append(*warnings, "budget.max_cost / max_cost_usd not set; estimated ceiling assumes 1.00/trial")
	}
	return math.Round(total*10000) / 10000
}

func mergeBudgetPolicies(base domain.BudgetPolicy, override *domain.BudgetPolicy) domain.BudgetPolicy {
	out := base
	if override == nil {
		return out
	}
	if override.MaxTurns > 0 {
		out.MaxTurns = override.MaxTurns
	}
	if override.MaxTokens > 0 {
		out.MaxTokens = override.MaxTokens
	}
	if strings.TrimSpace(override.TokenAccounting) != "" {
		out.TokenAccounting = strings.TrimSpace(override.TokenAccounting)
	}
	if override.MaxCost > 0 {
		out.MaxCost = override.MaxCost
	}
	if override.MaxCostUSD > 0 {
		out.MaxCostUSD = override.MaxCostUSD
	}
	if override.WallTimeoutSec > 0 {
		out.WallTimeoutSec = override.WallTimeoutSec
	}
	if override.BudgetNotices {
		out.BudgetNotices = true
	}
	if len(override.BudgetNoticePcts) > 0 {
		out.BudgetNoticePcts = append([]int(nil), override.BudgetNoticePcts...)
	}
	if len(override.Extra) > 0 {
		if out.Extra == nil {
			out.Extra = map[string]any{}
		}
		for k, v := range override.Extra {
			out.Extra[k] = v
		}
	}
	return out
}

func extractBenchmarkBudget(bench *domain.Asset) domain.BudgetPolicy {
	var b domain.BudgetPolicy
	if bench == nil || bench.Spec == nil {
		return b
	}
	prismTOML, ok := bench.Spec["prism_toml"].(map[string]any)
	if !ok || prismTOML == nil {
		return b
	}
	bm, ok := prismTOML["budget"].(map[string]any)
	if !ok || bm == nil {
		return b
	}
	b.MaxTurns = anyToInt(bm["max_turns"])
	b.MaxTokens = anyToInt(bm["max_tokens"])
	b.MaxCost = anyToFloat(bm["max_cost"])
	b.MaxCostUSD = anyToFloat(bm["max_cost_usd"])
	b.WallTimeoutSec = anyToInt(bm["wall_timeout_sec"])
	if ta, ok := bm["token_accounting"].(string); ok {
		b.TokenAccounting = strings.TrimSpace(ta)
	}
	return b
}

func benchmarkRequiresRootfs(bench *domain.Asset) bool {
	if bench == nil || bench.Spec == nil {
		return false
	}
	prismTOML, ok := bench.Spec["prism_toml"].(map[string]any)
	if !ok || prismTOML == nil {
		return false
	}
	if rt, ok := prismTOML["runtime"].(map[string]any); ok {
		if nr, ok := rt["needs_rootfs"].(bool); ok && nr {
			return true
		}
		if mode, ok := rt["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "inject_harness") {
			return true
		}
	}
	if bp, ok := prismTOML["benchpod"].(map[string]any); ok {
		if mode, ok := bp["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "inject_harness") {
			return true
		}
	}
	return false
}

func harnessHasLayerImage(h *domain.Asset) bool {
	if h == nil || h.Spec == nil {
		return false
	}
	li, _ := h.Spec["layer_image"].(string)
	return strings.TrimSpace(li) != ""
}

func anyToInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func anyToFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}

func dedupeStrings(in []string, onDup func(string)) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		val := strings.TrimSpace(raw)
		if val == "" {
			continue
		}
		if seen[val] {
			if onDup != nil {
				onDup(val)
			}
			continue
		}
		seen[val] = true
		out = append(out, val)
	}
	return out
}

func sortedMapKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedComposeKeys(m map[string]domain.ComposeAxis) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sliceContains(items []string, target string) bool {
	for _, s := range items {
		if s == target {
			return true
		}
	}
	return false
}
