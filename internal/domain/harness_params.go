package domain

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// HarnessParamOption defines one allowed value for an "enum" harness parameter.
type HarnessParamOption struct {
	Value       string            `json:"value" yaml:"value"`
	Label       string            `json:"label,omitempty" yaml:"label,omitempty"`
	Env         map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	CLIArgs     []string          `json:"cli_args,omitempty" yaml:"cli_args,omitempty"`
	ConfigPatch map[string]any    `json:"config_patch,omitempty" yaml:"config_patch,omitempty"`
}

// HarnessParamAction defines conditional projection effects (e.g. bool when_true / when_false).
type HarnessParamAction struct {
	Env         map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	CLIArgs     []string          `json:"cli_args,omitempty" yaml:"cli_args,omitempty"`
	ConfigPatch map[string]any    `json:"config_patch,omitempty" yaml:"config_patch,omitempty"`
}

// HarnessParamDef declares a typed ablation parameter inside a Harness YAML `spec.params`.
type HarnessParamDef struct {
	Label           string               `json:"label,omitempty" yaml:"label,omitempty"`
	Description     string               `json:"description,omitempty" yaml:"description,omitempty"`
	Type            string               `json:"type" yaml:"type"` // "int" | "string" | "enum" | "bool"
	Default         any                  `json:"default,omitempty" yaml:"default,omitempty"`
	Min             *int                 `json:"min,omitempty" yaml:"min,omitempty"`
	Max             *int                 `json:"max,omitempty" yaml:"max,omitempty"`
	Options         []HarnessParamOption `json:"options,omitempty" yaml:"options,omitempty"`
	Env             map[string]string    `json:"env,omitempty" yaml:"env,omitempty"`
	CLIArgs         []string             `json:"cli_args,omitempty" yaml:"cli_args,omitempty"`
	ConfigPatch     map[string]any       `json:"config_patch,omitempty" yaml:"config_patch,omitempty"`
	WhenTrue        *HarnessParamAction  `json:"when_true,omitempty" yaml:"when_true,omitempty"`
	WhenFalse       *HarnessParamAction  `json:"when_false,omitempty" yaml:"when_false,omitempty"`
	OmitWhenZero    bool                 `json:"omit_when_zero,omitempty" yaml:"omit_when_zero,omitempty"`
	OmitWhenEmpty   bool                 `json:"omit_when_empty,omitempty" yaml:"omit_when_empty,omitempty"`
	OmitWhenDefault bool                 `json:"omit_when_default,omitempty" yaml:"omit_when_default,omitempty"`
}

// HarnessPresetDef declares a built-in parameter preset inside a Harness YAML `spec.presets`.
type HarnessPresetDef struct {
	ID          string         `json:"id" yaml:"id"`
	Name        string         `json:"name" yaml:"name"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Params      map[string]any `json:"params,omitempty" yaml:"params,omitempty"`
}

// HarnessParamDefs decodes `spec.params` from a harness Asset.
func (a *Asset) HarnessParamDefs() (map[string]HarnessParamDef, error) {
	if a == nil || a.Spec == nil {
		return nil, nil
	}
	raw, ok := a.Spec["params"]
	if !ok || raw == nil {
		return nil, nil
	}
	encoded, err := yaml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("marshal harness %q spec.params: %w", a.ID, err)
	}
	var defs map[string]HarnessParamDef
	if err := yaml.Unmarshal(encoded, &defs); err != nil {
		return nil, fmt.Errorf("decode harness %q spec.params: %w", a.ID, err)
	}
	if len(defs) == 0 {
		return nil, nil
	}
	return defs, nil
}

// NormalizeParamValue validates and coerces a raw value against a HarnessParamDef,
// returning a concrete typed value (int, bool, or string).
func NormalizeParamValue(def HarnessParamDef, raw any) (any, error) {
	paramType := strings.ToLower(strings.TrimSpace(def.Type))
	switch paramType {
	case "int":
		v, ok := toStrictInt(raw)
		if !ok {
			return nil, fmt.Errorf("expected int, got %T (%v)", raw, raw)
		}
		if def.Min != nil && v < *def.Min {
			return nil, fmt.Errorf("value %d is below min %d", v, *def.Min)
		}
		if def.Max != nil && v > *def.Max {
			return nil, fmt.Errorf("value %d exceeds max %d", v, *def.Max)
		}
		return v, nil

	case "bool":
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("expected bool, got %T (%v)", raw, raw)
		}
		return b, nil

	case "enum":
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("expected enum string, got %T (%v)", raw, raw)
		}
		if len(def.Options) > 0 {
			allowed := make([]string, 0, len(def.Options))
			matched := false
			for _, opt := range def.Options {
				allowed = append(allowed, fmt.Sprintf("%q", opt.Value))
				if opt.Value == s {
					matched = true
				}
			}
			if !matched {
				return nil, fmt.Errorf("value %q is not in allowed options [%s]", s, strings.Join(allowed, ", "))
			}
		}
		return s, nil

	case "string":
		switch v := raw.(type) {
		case string:
			return v, nil
		case int:
			return strconv.Itoa(v), nil
		case int64:
			return strconv.FormatInt(v, 10), nil
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("invalid non-finite float for string param")
			}
			return strconv.FormatFloat(v, 'f', -1, 64), nil
		case json.Number:
			return v.String(), nil
		default:
			return nil, fmt.Errorf("expected string, got %T (%v)", raw, raw)
		}

	default:
		return nil, fmt.Errorf("unsupported param type %q", def.Type)
	}
}

// DefaultParamValue returns the normalized default value for a HarnessParamDef,
// falling back to the type's zero value when Default is omitted.
func DefaultParamValue(def HarnessParamDef) (any, error) {
	if def.Default != nil {
		return NormalizeParamValue(def, def.Default)
	}
	switch strings.ToLower(strings.TrimSpace(def.Type)) {
	case "int":
		return 0, nil
	case "bool":
		return false, nil
	case "string", "enum":
		return "", nil
	default:
		return "", nil
	}
}

// NormalizeUntypedParamValue normalizes a param value for undeclared/passthrough params
// (converting integral float64 from JSON into int so YAML and JSON behave identically).
func NormalizeUntypedParamValue(raw any) any {
	if i, ok := toStrictInt(raw); ok {
		return i
	}
	return raw
}

// CanonicalParamString renders a concrete param value deterministically for Axes,
// GroupKey, template substitution, and deduplication.
func CanonicalParamString(val any) string {
	switch v := val.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if math.Trunc(v) == v && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	default:
		return fmt.Sprint(v)
	}
}

// NormalizeParamValueSlice normalizes a raw scalar or slice into []any.
func NormalizeParamValueSlice(raw any) []any {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if item != nil {
				out = append(out, NormalizeUntypedParamValue(item))
			}
		}
		return out
	case []string:
		out := make([]any, len(v))
		for i, s := range v {
			out[i] = s
		}
		return out
	case []int:
		out := make([]any, len(v))
		for i, n := range v {
			out[i] = n
		}
		return out
	case []bool:
		out := make([]any, len(v))
		for i, b := range v {
			out[i] = b
		}
		return out
	default:
		return []any{NormalizeUntypedParamValue(raw)}
	}
}

// NormalizeHarnessParamValues normalizes a map of paramName -> scalar|slice into paramName -> []any.
func NormalizeHarnessParamValues(raw map[string]any) map[string][]any {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string][]any, len(raw))
	for k, v := range raw {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		vals := NormalizeParamValueSlice(v)
		if len(vals) > 0 {
			out[key] = vals
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeHarnessParamsMatrix normalizes harnessID -> paramName -> scalar|slice into harnessID -> paramName -> []any.
func NormalizeHarnessParamsMatrix(raw map[string]map[string]any) map[string]map[string][]any {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]map[string][]any, len(raw))
	for hID, params := range raw {
		hid := strings.TrimSpace(hID)
		if hid == "" {
			continue
		}
		norm := NormalizeHarnessParamValues(params)
		if len(norm) > 0 {
			out[hid] = norm
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toStrictInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int8:
		return int(v), true
	case int16:
		return int(v), true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case uint:
		return int(v), true
	case uint8:
		return int(v), true
	case uint16:
		return int(v), true
	case uint32:
		return int(v), true
	case uint64:
		if v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return 0, false
		}
		return int(f), true
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	default:
		return 0, false
	}
}

// UnmarshalJSON accepts both slice and scalar values inside ExperimentSpec.HarnessParams,
// normalizing scalars into 1-element slices while preserving all other fields identically.
func (s *ExperimentSpec) UnmarshalJSON(data []byte) error {
	type Alias ExperimentSpec
	aux := &struct {
		HarnessParams map[string]map[string]any `json:"harness_params,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(s),
	}
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}
	s.HarnessParams = NormalizeHarnessParamsMatrix(aux.HarnessParams)
	return nil
}

// UnmarshalYAML accepts both slice and scalar values inside ExperimentSpec.HarnessParams
// while preserving yaml:",inline" capture of unknown top-level keys into Extra.
func (s *ExperimentSpec) UnmarshalYAML(node *yaml.Node) error {
	if node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value != "harness_params" {
				continue
			}
			hpNode := node.Content[i+1]
			if hpNode.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(hpNode.Content); j += 2 {
					paramsNode := hpNode.Content[j+1]
					if paramsNode.Kind != yaml.MappingNode {
						continue
					}
					for k := 0; k+1 < len(paramsNode.Content); k += 2 {
						valNode := paramsNode.Content[k+1]
						if valNode.Kind != yaml.SequenceNode && valNode.Tag != "!!null" {
							paramsNode.Content[k+1] = &yaml.Node{
								Kind:    yaml.SequenceNode,
								Tag:     "!!seq",
								Content: []*yaml.Node{valNode},
							}
						}
					}
				}
			}
		}
	}
	type Alias ExperimentSpec
	if err := node.Decode((*Alias)(s)); err != nil {
		return err
	}
	// Normalize untyped numeric types inside HarnessParams for consistency.
	for hID, params := range s.HarnessParams {
		for pName, vals := range params {
			for idx, v := range vals {
				vals[idx] = NormalizeUntypedParamValue(v)
			}
			s.HarnessParams[hID][pName] = vals
		}
	}
	return nil
}
