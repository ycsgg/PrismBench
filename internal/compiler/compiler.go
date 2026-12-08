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
	// Capture any unknown top-level JSON keys into Extra as well.
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err == nil {
		known := map[string]bool{
			"version": true, "name": true, "description": true,
			"repeats": true, "concurrency": true, "budget": true,
			"matrix": true, "sweep": true, "compose": true,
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

// axisChoice is one concrete option along an axis after expanding exclusive or compose semantics.
type axisChoice struct {
	Label     string   // concise display / group label placed into TrialLock.Axes[axis]
	Items     []string // exact ordered list of asset IDs mounted/selected for this axis
	IsCompose bool     // true for compose axes (populates TrialLock.Mounted[axis])
}

type expandedCombo struct {
	Axes    map[string]string
	Mounted map[string][]string
}

// Compile expands a v0.1 (`matrix`) or v0.2 (`sweep` + `compose`) ExperimentSpec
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
	concurrency := spec.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	var warnings []string

	// 1. Merge exclusive axes from legacy `matrix` and v0.2 `sweep`.
	cleanSweep := map[string][]string{}
	addExclusive := func(src map[string][]string) {
		// Process in deterministic key order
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

	// 2. Normalize v0.2 `compose` axes. If an axis appears in both exclusive and compose, compose wins.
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

	// 3. Determine deterministic axis ordering across all exclusive + compose axes.
	allAxisSet := map[string]bool{}
	for k := range cleanSweep {
		allAxisSet[k] = true
	}
	for k := range cleanCompose {
		allAxisSet[k] = true
	}
	axesOrder := orderedAxesFromSet(allAxisSet)
	if len(axesOrder) == 0 {
		warnings = append(warnings, "experiment defines no axes (matrix/sweep/compose); 0 trials generated")
	}

	// 4. Expand each axis into its discrete choices & collect FormulaFactors + referenced asset IDs.
	choicesByAxis := make(map[string][]axisChoice, len(axesOrder))
	referencedIDsByAxis := make(map[string][]string, len(axesOrder))
	formula := make([]domain.FormulaFactor, 0, len(axesOrder)+1)

	for _, axis := range axesOrder {
		if ca, isCompose := cleanCompose[axis]; isCompose {
			choices, factor, refs, err := expandComposeAxis(axis, ca, &warnings)
			if err != nil {
				return nil, err
			}
			choicesByAxis[axis] = choices
			referencedIDsByAxis[axis] = refs
			formula = append(formula, factor)
		} else {
			vals := cleanSweep[axis]
			choices := make([]axisChoice, 0, len(vals))
			for _, v := range vals {
				choices = append(choices, axisChoice{
					Label:     v,
					Items:     []string{v},
					IsCompose: false,
				})
			}
			choicesByAxis[axis] = choices
			referencedIDsByAxis[axis] = vals
			formula = append(formula, domain.FormulaFactor{
				Axis:   axis,
				Mode:   domain.FormulaModeExclusive,
				Label:  fmt.Sprintf("%s (%d)", axis, len(vals)),
				Factor: len(vals),
			})
		}
	}

	if len(axesOrder) > 0 {
		formula = append(formula, domain.FormulaFactor{
			Axis:   "repeats",
			Mode:   domain.FormulaModeRepeats,
			Label:  fmt.Sprintf("repeats (×%d)", repeats),
			Factor: repeats,
		})
	}

	// 5. Resolve SHA256 digests for every referenced asset ID across both exclusive & compose axes.
	resolvedAssets := make(map[string]map[string]domain.AssetDigest, len(axesOrder))
	for _, axis := range axesOrder {
		resolvedAssets[axis] = make(map[string]domain.AssetDigest, len(referencedIDsByAxis[axis]))
		for _, id := range referencedIDsByAxis[axis] {
			asset, err := lookupAssetFlexible(ctx, resolver, axis, id)
			if err != nil {
				return nil, fmt.Errorf("resolve asset %s/%s: %w", axis, id, err)
			}
			if asset == nil {
				if opts.Strict {
					return nil, fmt.Errorf("unresolved asset %s/%s (strict mode enabled)", axis, id)
				}
				warnings = append(warnings, fmt.Sprintf("asset %s/%s not found in registry; pinned synthetic digest", axis, id))
				resolvedAssets[axis][id] = domain.AssetDigest{
					ID:       id,
					Kind:     axis,
					Name:     id,
					SHA256:   "unresolved:" + domain.ShortHash(axis+":"+id, 16),
					Resolved: false,
				}
				continue
			}
			digest := asset.SHA256
			if digest == "" {
				digest, err = asset.ComputeDigest()
				if err != nil {
					return nil, fmt.Errorf("compute digest for %s/%s: %w", axis, id, err)
				}
			}
			resolvedAssets[axis][id] = domain.AssetDigest{
				ID:         asset.ID,
				Kind:       asset.Kind,
				Name:       asset.Name,
				SHA256:     digest,
				SourcePath: asset.SourcePath,
				Resolved:   true,
			}
		}
	}

	// 6. Expand Cartesian product across axis choices.
	combos := cartesianChoices(axesOrder, choicesByAxis)

	// 7. Filter excludes and expand repeats.
	var trials []domain.TrialLock
	excludedCount := 0
	for _, combo := range combos {
		if matchesAnyExclude(combo.Axes, combo.Mounted, spec.Exclude) {
			excludedCount++
			continue
		}

		digests := make(map[string]string, len(axesOrder))
		for _, axis := range axesOrder {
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
			digestsCopy := make(map[string]string, len(digests))
			for k, v := range digests {
				digestsCopy[k] = v
			}
			trialID := computeTrialLockID(name, axesOrder, axesCopy, mountedCopy, digestsCopy, rep)
			trials = append(trials, domain.TrialLock{
				TrialID:         trialID,
				GroupKey:        groupKey,
				RepeatIndex:     rep,
				Axes:            axesCopy,
				Mounted:         mountedCopy,
				ResolvedDigests: digestsCopy,
				Budget:          spec.Budget,
			})
		}
	}

	if len(combos) > 0 && len(trials) == 0 {
		warnings = append(warnings, fmt.Sprintf("all %d matrix combinations were filtered out by exclude rules", excludedCount))
	}

	estMaxCost := estimateMaxCost(len(trials), spec.Budget, &warnings)

	// Preserve clean legacy Matrix vs v0.2 Sweep/Compose fields on ManifestLock
	var manifestMatrix map[string][]string
	var manifestSweep map[string][]string
	var manifestCompose map[string]domain.ComposeAxis
	if len(spec.Matrix) > 0 && len(spec.Sweep) == 0 && len(spec.Compose) == 0 {
		manifestMatrix = cleanSweep
	} else {
		if len(cleanSweep) > 0 {
			manifestSweep = cleanSweep
		}
		if len(cleanCompose) > 0 {
			manifestCompose = cleanCompose
		}
		// Keep Matrix populated for legacy readers only when spec explicitly provided Matrix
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
		Budget:              spec.Budget,
		AxesOrder:           axesOrder,
		Matrix:              manifestMatrix,
		Sweep:               manifestSweep,
		Compose:             manifestCompose,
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

	// Mode 1: Explicit named variants (×len(variants))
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

	// Remove any ablate items already present in mount to avoid redundant 2^k expansion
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

	// Mode 2: Mount + Ablate (×2^k)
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

	// Mode 3: Pure Mount (×1) or Empty ComposeAxis (×1)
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

func cartesianChoices(axesOrder []string, choicesByAxis map[string][]axisChoice) []expandedCombo {
	if len(axesOrder) == 0 {
		return nil
	}
	results := []expandedCombo{{Axes: map[string]string{}}}
	for _, axis := range axesOrder {
		choices := choicesByAxis[axis]
		next := make([]expandedCombo, 0, len(results)*len(choices))
		for _, prefix := range results {
			for _, ch := range choices {
				axes := make(map[string]string, len(prefix.Axes)+1)
				for pk, pv := range prefix.Axes {
					axes[pk] = pv
				}
				axes[axis] = ch.Label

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
				next = append(next, expandedCombo{Axes: axes, Mounted: mounted})
			}
		}
		results = next
	}
	return results
}

func matchesAnyExclude(axes map[string]string, mounted map[string][]string, excludes []map[string]string) bool {
	for _, rule := range excludes {
		if len(rule) == 0 {
			continue
		}
		matched := true
		for k, want := range rule {
			gotLabel, hasAxis := axes[k]
			mountedItems, hasMounted := mounted[k]
			if !hasAxis && !hasMounted {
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
			matched = false
			break
		}
		if matched {
			return true
		}
	}
	return false
}

func computeTrialLockID(expName string, axesOrder []string, axes map[string]string, mounted map[string][]string, digests map[string]string, repeat int) string {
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
		b.WriteByte('@')
		b.WriteString(digests[k])
		b.WriteByte(';')
	}
	fmt.Fprintf(&b, "rep=%d", repeat)
	return "tr_" + domain.ShortHash(b.String(), 12)
}

func computeLockDigest(m *domain.ManifestLock) (string, error) {
	// Exclude volatile CompiledAt and Warnings so identical inputs always yield the exact same digest.
	canonical := struct {
		SchemaVersion  string                                   `json:"schema_version"`
		ExperimentName string                                   `json:"experiment_name"`
		Repeats        int                                      `json:"repeats"`
		Concurrency    int                                      `json:"concurrency"`
		Budget         domain.BudgetPolicy                      `json:"budget"`
		AxesOrder      []string                                 `json:"axes_order"`
		Matrix         map[string][]string                      `json:"matrix,omitempty"`
		Sweep          map[string][]string                      `json:"sweep,omitempty"`
		Compose        map[string]domain.ComposeAxis            `json:"compose,omitempty"`
		Exclude        []map[string]string                      `json:"exclude,omitempty"`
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
		AxesOrder:      m.AxesOrder,
		Matrix:         m.Matrix,
		Sweep:          m.Sweep,
		Compose:        m.Compose,
		Exclude:        m.Exclude,
		Formula:        m.Formula,
		ResolvedAssets: m.ResolvedAssets,
		Trials:         m.Trials,
		Extra:          m.Extra,
	}
	return domain.SHA256Canonical(canonical)
}

func estimateMaxCost(trialCount int, budget domain.BudgetPolicy, warnings *[]string) float64 {
	if trialCount == 0 {
		return 0
	}
	perTrial := budget.MaxCostUSD
	if perTrial <= 0 {
		if budget.MaxTokens > 0 {
			// Conservative blended estimate ($10 per 1M tokens) when max_cost_usd is unset.
			perTrial = (float64(budget.MaxTokens) / 1_000_000.0) * 10.0
		} else {
			perTrial = 1.0
			*warnings = append(*warnings, "budget.max_cost_usd not set; estimated ceiling assumes $1.00/trial")
		}
	}
	return math.Round(float64(trialCount)*perTrial*10000) / 10000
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
