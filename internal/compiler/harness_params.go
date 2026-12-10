package compiler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// prepareScopedHarnessParams validates, normalizes, and deduplicates `spec.HarnessParams`
// against each selected harness asset's declared `spec.params`, and builds the per-harness
// Cartesian combinations plus the sorted list of virtual `harness_param.<name>` axis names.
func prepareScopedHarnessParams(
	raw map[string]map[string][]any,
	selectedHarnesses []string,
	resolvedHarnesses map[string]*domain.Asset,
	warnings *[]string,
) (
	clean map[string]map[string][]any,
	combosByHarness map[string][]map[string]any,
	activeParamAxes []string,
	err error,
) {
	if len(raw) == 0 {
		return nil, nil, nil, nil
	}

	selectedSet := make(map[string]bool, len(selectedHarnesses))
	for _, h := range selectedHarnesses {
		selectedSet[h] = true
	}

	harnessKeys := make([]string, 0, len(raw))
	for hID := range raw {
		harnessKeys = append(harnessKeys, hID)
	}
	sort.Strings(harnessKeys)

	clean = map[string]map[string][]any{}
	combosByHarness = map[string][]map[string]any{}
	paramAxisSet := map[string]bool{}

	for _, hID := range harnessKeys {
		paramsMap := raw[hID]
		if len(paramsMap) == 0 {
			continue
		}
		if !selectedSet[hID] {
			*warnings = append(*warnings, fmt.Sprintf("harness_params specified for %q which is not in selected harnesses; ignored", hID))
			continue
		}

		var hAsset *domain.Asset
		if resolvedHarnesses != nil {
			hAsset = resolvedHarnesses[hID]
		}
		var paramDefs map[string]domain.HarnessParamDef
		if hAsset != nil {
			paramDefs, err = hAsset.HarnessParamDefs()
			if err != nil {
				return nil, nil, nil, err
			}
		}

		paramNames := make([]string, 0, len(paramsMap))
		for pName := range paramsMap {
			paramNames = append(paramNames, pName)
		}
		sort.Strings(paramNames)

		cleanForH := map[string][]any{}
		for _, pName := range paramNames {
			trimmed := strings.TrimSpace(pName)
			rawVals := paramsMap[pName]
			if trimmed == "" || len(rawVals) == 0 {
				continue
			}

			def, declared := paramDefs[trimmed]
			if !declared && hAsset != nil {
				*warnings = append(*warnings, fmt.Sprintf("harness %q does not declare param %q in spec.params; passing through untyped", hID, trimmed))
			}

			seen := map[string]bool{}
			normVals := make([]any, 0, len(rawVals))
			for _, rv := range rawVals {
				if rv == nil {
					return nil, nil, nil, fmt.Errorf("invalid harness_params.%s.%s: null value is not allowed", hID, trimmed)
				}
				var nv any
				if declared {
					nv, err = domain.NormalizeParamValue(def, rv)
					if err != nil {
						return nil, nil, nil, fmt.Errorf("invalid harness_params.%s.%s: %w", hID, trimmed, err)
					}
				} else {
					nv = domain.NormalizeUntypedParamValue(rv)
				}
				canon := domain.CanonicalParamString(nv)
				if seen[canon] {
					*warnings = append(*warnings, fmt.Sprintf("duplicate value %q in harness_params.%s.%s ignored", canon, hID, trimmed))
					continue
				}
				seen[canon] = true
				normVals = append(normVals, nv)
			}

			if len(normVals) > 0 {
				cleanForH[trimmed] = normVals
				paramAxisSet["harness_param."+trimmed] = true
			}
		}

		if len(cleanForH) > 0 {
			clean[hID] = cleanForH
			combosByHarness[hID] = cartesianHarnessParams(cleanForH)
		}
	}

	if len(clean) == 0 {
		return nil, nil, nil, nil
	}

	activeParamAxes = make([]string, 0, len(paramAxisSet))
	for ax := range paramAxisSet {
		activeParamAxes = append(activeParamAxes, ax)
	}
	sort.Strings(activeParamAxes)

	return clean, combosByHarness, activeParamAxes, nil
}

func cartesianHarnessParams(params map[string][]any) []map[string]any {
	names := make([]string, 0, len(params))
	for k := range params {
		names = append(names, k)
	}
	sort.Strings(names)

	results := []map[string]any{{}}
	for _, name := range names {
		vals := params[name]
		next := make([]map[string]any, 0, len(results)*len(vals))
		for _, prefix := range results {
			for _, v := range vals {
				cp := make(map[string]any, len(prefix)+1)
				for pk, pv := range prefix {
					cp[pk] = pv
				}
				cp[name] = v
				next = append(next, cp)
			}
		}
		results = next
	}
	return results
}

// expandScopedHarnessParams expands ONLY combos whose harness axis has configured param
// combinations. Other harnesses pass through untouched (1×) without inheriting unrelated params.
func expandScopedHarnessParams(base []expandedCombo, combosByHarness map[string][]map[string]any) []expandedCombo {
	if len(base) == 0 || len(combosByHarness) == 0 {
		return base
	}
	out := make([]expandedCombo, 0, len(base))
	for _, c := range base {
		hID := c.Axes[domain.AssetKindHarness]
		paramCombos := combosByHarness[hID]
		if len(paramCombos) == 0 {
			out = append(out, c)
			continue
		}
		for _, pc := range paramCombos {
			axes := make(map[string]string, len(c.Axes)+len(pc))
			for k, v := range c.Axes {
				axes[k] = v
			}
			hp := make(map[string]any, len(pc))
			for pName, val := range pc {
				hp[pName] = val
				axes["harness_param."+pName] = domain.CanonicalParamString(val)
			}
			var mounted map[string][]string
			if len(c.Mounted) > 0 {
				mounted = make(map[string][]string, len(c.Mounted))
				for k, list := range c.Mounted {
					cp := make([]string, len(list))
					copy(cp, list)
					mounted[k] = cp
				}
			}
			var slots map[string]string
			if len(c.ModelSlots) > 0 {
				slots = make(map[string]string, len(c.ModelSlots))
				for k, v := range c.ModelSlots {
					slots[k] = v
				}
			}
			out = append(out, expandedCombo{
				Axes:          axes,
				Mounted:       mounted,
				ModelSlots:    slots,
				HarnessParams: hp,
			})
		}
	}
	return out
}
