package domain

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

// HarborTask represents a Harbor-compatible benchmark task directory:
//
//	task-dir/
//	  ├── task.toml          (required: Harbor task manifest)
//	  ├── instruction.md     (task prompt)
//	  ├── environment/       (Dockerfile / compose / runtime env)
//	  ├── tests/             (isolated verifier, e.g. test.sh)
//	  ├── solution/          (optional oracle solve.sh)
//	  └── prism.toml         (optional PrismBench extensions: spoiler_guard, etc.)
//
// Both TaskConfig and PrismConfig are stored as open maps alongside parsed summary
// fields so any Harbor or future PrismBench fields are preserved losslessly.
type HarborTask struct {
	ID                string         `json:"id"`
	Dir               string         `json:"dir"`
	Version           string         `json:"version,omitempty"`
	Name              string         `json:"name,omitempty"`
	Description       string         `json:"description,omitempty"`
	Tags              []string       `json:"tags,omitempty"`
	Instruction       string         `json:"instruction,omitempty"`
	TaskConfig        map[string]any `json:"task_config"`
	PrismConfig       map[string]any `json:"prism_config,omitempty"`
	HasEnvironment     bool           `json:"has_environment"`
	HasTests           bool           `json:"has_tests"`
	HasOracleSolution  bool           `json:"has_oracle_solution"`
	MainPrivileged     bool           `json:"main_privileged,omitempty"`
	PrivilegedServices []string       `json:"privileged_services,omitempty"`
	Files              []string       `json:"files,omitempty"`
	SHA256             string         `json:"sha256"`
}

// LoadHarborTask parses a Harbor-compatible task directory into a HarborTask.
func LoadHarborTask(dir string) (*HarborTask, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve task dir %q: %w", dir, err)
	}

	taskTOMLPath := filepath.Join(absDir, "task.toml")
	rawTaskTOML, err := os.ReadFile(taskTOMLPath)
	if err != nil {
		return nil, fmt.Errorf("read task.toml in %q: %w", absDir, err)
	}

	taskCfg := map[string]any{}
	if err := toml.Unmarshal(rawTaskTOML, &taskCfg); err != nil {
		return nil, fmt.Errorf("parse task.toml in %q: %w", absDir, err)
	}

	task := &HarborTask{
		ID:         filepath.Base(absDir),
		Dir:        absDir,
		TaskConfig: taskCfg,
	}

	if v, ok := taskCfg["version"].(string); ok {
		task.Version = v
	}

	if meta, ok := taskCfg["metadata"].(map[string]any); ok {
		if id, ok := meta["id"].(string); ok && id != "" {
			task.ID = id
		}
		if name, ok := meta["name"].(string); ok && name != "" {
			task.Name = name
		}
		if desc, ok := meta["description"].(string); ok {
			task.Description = desc
		}
		if rawTags, ok := meta["tags"].([]any); ok {
			for _, t := range rawTags {
				if s, ok := t.(string); ok {
					task.Tags = append(task.Tags, s)
				}
			}
		}
	}
	if task.Name == "" {
		task.Name = task.ID
	}

	// Read optional instruction.md
	if rawInst, err := os.ReadFile(filepath.Join(absDir, "instruction.md")); err == nil {
		task.Instruction = string(rawInst)
	}

	// Read optional prism.toml
	if rawPrism, err := os.ReadFile(filepath.Join(absDir, "prism.toml")); err == nil {
		prismCfg := map[string]any{}
		if err := toml.Unmarshal(rawPrism, &prismCfg); err != nil {
			return nil, fmt.Errorf("parse prism.toml in %q: %w", absDir, err)
		}
		task.PrismConfig = prismCfg
	}

	// Check standard Harbor subdirectories
	task.HasEnvironment = pathExists(filepath.Join(absDir, "environment"))
	task.HasTests = pathExists(filepath.Join(absDir, "tests"))
	task.HasOracleSolution = pathExists(filepath.Join(absDir, "solution", "solve.sh"))
	task.MainPrivileged, task.PrivilegedServices = inspectComposePrivilegedServices(absDir, task.PrismConfig)

	// Compute deterministic content hash across files in the task directory
	files, digest, err := hashDirectory(absDir)
	if err != nil {
		return nil, fmt.Errorf("hash task dir %q: %w", absDir, err)
	}
	task.Files = files
	task.SHA256 = digest

	return task, nil
}

// SupportsNoHarness reports whether this Harbor task explicitly opts into
// No Harness (Direct LLM) evaluation via `[runtime] supports_no_harness = true` in prism.toml.
func (t *HarborTask) SupportsNoHarness() bool {
	if t == nil || t.PrismConfig == nil {
		return false
	}
	if rt, ok := t.PrismConfig["runtime"].(map[string]any); ok {
		if b, ok := rt["supports_no_harness"].(bool); ok && b {
			return true
		}
	}
	return false
}

// AllowsPrivileged reports whether this Harbor task explicitly opts into privileged
// compose sidecars via `[benchpod] allow_privileged = true` in prism.toml.
func (t *HarborTask) AllowsPrivileged() bool {
	if t == nil || t.PrismConfig == nil {
		return false
	}
	if bp, ok := t.PrismConfig["benchpod"].(map[string]any); ok {
		if b, ok := bp["allow_privileged"].(bool); ok && b {
			return true
		}
	}
	return false
}

// BenchmarkAllowsPrivileged reports whether a benchmark asset declares `[benchpod] allow_privileged = true`.
func BenchmarkAllowsPrivileged(bench *Asset) bool {
	if bench == nil || bench.Spec == nil {
		return false
	}
	if b, ok := bench.Spec["allow_privileged"].(bool); ok && b {
		return true
	}
	if prismTOML, ok := bench.Spec["prism_toml"].(map[string]any); ok && prismTOML != nil {
		if bp, ok := prismTOML["benchpod"].(map[string]any); ok {
			if b, ok := bp["allow_privileged"].(bool); ok && b {
				return true
			}
		}
	}
	return false
}

// BenchmarkMainPrivileged reports whether a benchmark asset's compose `services.main` sets `privileged: true`.
func BenchmarkMainPrivileged(bench *Asset) bool {
	if bench == nil || bench.Spec == nil {
		return false
	}
	b, _ := bench.Spec["main_privileged"].(bool)
	return b
}

// BenchmarkPrivilegedServices returns the sorted list of non-main compose sidecar service names
// declared with `privileged: true` in this benchmark asset.
func BenchmarkPrivilegedServices(bench *Asset) []string {
	if bench == nil || bench.Spec == nil {
		return nil
	}
	switch raw := bench.Spec["privileged_services"].(type) {
	case []string:
		if len(raw) == 0 {
			return nil
		}
		out := append([]string(nil), raw...)
		sort.Strings(out)
		return out
	case []any:
		var out []string
		for _, item := range raw {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		sort.Strings(out)
		return out
	default:
		return nil
	}
}

// FormatPrivilegedSidecarWarning formats the canonical high-visibility warning emitted when
// a benchmark opts into privileged compose sidecar containers.
func FormatPrivilegedSidecarWarning(benchmarkID string, services []string) string {
	id := strings.TrimSpace(benchmarkID)
	if id == "" {
		id = "unknown"
	}
	if len(services) > 0 {
		return fmt.Sprintf(
			"WARNING: benchmark %q enables privileged: true on sidecar service(s) [%s] via [benchpod] allow_privileged = true. Compromising a privileged sidecar can lead to host container escape — run at your own risk on dedicated/isolated hosts only.",
			id,
			strings.Join(services, ", "),
		)
	}
	return fmt.Sprintf(
		"WARNING: benchmark %q declares [benchpod] allow_privileged = true. Privileged sidecar containers can lead to host container escape if compromised — run at your own risk on dedicated/isolated hosts only.",
		id,
	)
}

func inspectComposePrivilegedServices(absTaskDir string, prismCfg map[string]any) (bool, []string) {
	composePath := ""
	if prismCfg != nil {
		if bp, ok := prismCfg["benchpod"].(map[string]any); ok {
			if cf, ok := bp["compose_file"].(string); ok && strings.TrimSpace(cf) != "" {
				cand := strings.TrimSpace(cf)
				if !filepath.IsAbs(cand) {
					cand = filepath.Join(absTaskDir, filepath.FromSlash(cand))
				}
				if absCand, err := filepath.Abs(cand); err == nil {
					if rel, rErr := filepath.Rel(absTaskDir, absCand); rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						if pathExists(absCand) {
							composePath = absCand
						}
					}
				}
			}
		}
	}
	if composePath == "" {
		for _, name := range []string{"docker-compose.yaml", "docker-compose.yml", "compose.yaml", "compose.yml"} {
			cand := filepath.Join(absTaskDir, "environment", name)
			if pathExists(cand) {
				composePath = cand
				break
			}
		}
	}
	if composePath == "" {
		return false, nil
	}
	raw, err := os.ReadFile(composePath)
	if err != nil {
		return false, nil
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return false, nil
	}
	svcs, ok := doc["services"].(map[string]any)
	if !ok {
		return false, nil
	}
	mainPriv := false
	var sidecars []string
	for name, val := range svcs {
		svcMap, ok := val.(map[string]any)
		if !ok {
			continue
		}
		priv, ok := svcMap["privileged"].(bool)
		if !ok || !priv {
			continue
		}
		if name == "main" {
			mainPriv = true
		} else {
			sidecars = append(sidecars, name)
		}
	}
	sort.Strings(sidecars)
	return mainPriv, sidecars
}

// HarnessIsDirectLLM reports whether a declarative harness asset uses direct_llm (no-harness) execution.
func HarnessIsDirectLLM(h *Asset) bool {
	if h == nil || h.Spec == nil {
		return false
	}
	mode, _ := h.Spec["execution_mode"].(string)
	return strings.EqualFold(strings.TrimSpace(mode), "direct_llm")
}

// BenchmarkSupportsNoHarness reports whether a benchmark asset declares `[runtime] supports_no_harness = true`.
func BenchmarkSupportsNoHarness(bench *Asset) bool {
	if bench == nil || bench.Spec == nil {
		return false
	}
	if b, ok := bench.Spec["supports_no_harness"].(bool); ok {
		return b
	}
	prismTOML, ok := bench.Spec["prism_toml"].(map[string]any)
	if !ok || prismTOML == nil {
		return false
	}
	if rt, ok := prismTOML["runtime"].(map[string]any); ok {
		if b, ok := rt["supports_no_harness"].(bool); ok && b {
			return true
		}
	}
	return false
}

// PrismConfigNeedsRootfs reports whether a parsed prism.toml explicitly opts into
// Mode B rootfs injection via either [runtime] or [benchpod] (`needs_rootfs = true`
// or `mode = "inject_harness"`).
func PrismConfigNeedsRootfs(prismCfg map[string]any) (bool, string) {
	if prismCfg == nil {
		return false, ""
	}
	if rt, ok := prismCfg["runtime"].(map[string]any); ok {
		if nr, ok := rt["needs_rootfs"].(bool); ok && nr {
			return true, "runtime.needs_rootfs = true"
		}
		if mode, ok := rt["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "inject_harness") {
			return true, "runtime.mode = inject_harness"
		}
	}
	if bp, ok := prismCfg["benchpod"].(map[string]any); ok {
		if nr, ok := bp["needs_rootfs"].(bool); ok && nr {
			return true, "benchpod.needs_rootfs = true"
		}
		if mode, ok := bp["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "inject_harness") {
			return true, "benchpod.mode = inject_harness"
		}
	}
	return false, ""
}

// BenchmarkContainerRuntimeRequirement returns (true, reason) when a benchmark requires
// container/target orchestration (compose, target_cmd, or rootfs injection) incompatible with no-harness.
func BenchmarkContainerRuntimeRequirement(bench *Asset) (bool, string) {
	if bench == nil || bench.Spec == nil {
		return false, ""
	}
	prismTOML, ok := bench.Spec["prism_toml"].(map[string]any)
	if !ok || prismTOML == nil {
		return false, ""
	}
	if needs, reason := PrismConfigNeedsRootfs(prismTOML); needs {
		return true, reason
	}
	if bp, ok := prismTOML["benchpod"].(map[string]any); ok {
		if cf, ok := bp["compose_file"].(string); ok && strings.TrimSpace(cf) != "" {
			return true, "benchpod.compose_file"
		}
		if tc, ok := bp["target_cmd"].([]any); ok && len(tc) > 0 {
			return true, "benchpod.target_cmd"
		}
		if tc, ok := bp["target_cmd"].([]string); ok && len(tc) > 0 {
			return true, "benchpod.target_cmd"
		}
	}
	if files, ok := bench.Spec["files"].([]any); ok {
		for _, raw := range files {
			if s, ok := raw.(string); ok && isComposeRelPath(s) {
				return true, s
			}
		}
	} else if files, ok := bench.Spec["files"].([]string); ok {
		for _, s := range files {
			if isComposeRelPath(s) {
				return true, s
			}
		}
	}
	return false, ""
}

func isComposeRelPath(rel string) bool {
	switch strings.ToLower(strings.TrimSpace(rel)) {
	case "environment/docker-compose.yaml", "environment/docker-compose.yml", "environment/compose.yaml", "environment/compose.yml":
		return true
	default:
		return false
	}
}

// EvaluationSpec parses the optional `[evaluation]` section of prism.toml into
// a structured *EvaluationSpec, returning nil if absent or empty.
func (t *HarborTask) EvaluationSpec() *EvaluationSpec {
	if t == nil || t.PrismConfig == nil {
		return nil
	}
	return ParseEvaluationSpec(t.PrismConfig["evaluation"])
}

// RuntimeSecretsSpec parses and validates the optional `[runtime.secrets]` section of prism.toml.
func (t *HarborTask) RuntimeSecretsSpec() (*RuntimeSecretsSpec, error) {
	if t == nil || t.PrismConfig == nil {
		return nil, nil
	}
	return ParseRuntimeSecretsSpec(t.PrismConfig)
}

// BenchmarkEvaluationSpec extracts the *EvaluationSpec from a stored benchmark Asset
// (checking `spec["evaluation"]` first and falling back to `spec["prism_toml"]["evaluation"]`).
func BenchmarkEvaluationSpec(bench *Asset) *EvaluationSpec {
	if bench == nil || bench.Spec == nil {
		return nil
	}
	if es := ParseEvaluationSpec(bench.Spec["evaluation"]); es != nil {
		return es
	}
	if prismTOML, ok := bench.Spec["prism_toml"].(map[string]any); ok && prismTOML != nil {
		return ParseEvaluationSpec(prismTOML["evaluation"])
	}
	return nil
}

// ParseEvaluationSpec converts an untyped TOML/JSON evaluation map (or *EvaluationSpec)
// into a normalized *EvaluationSpec, returning nil when raw is nil or empty.
func ParseEvaluationSpec(raw any) *EvaluationSpec {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case *EvaluationSpec:
		if v == nil {
			return nil
		}
		cp := *v
		normalizeEvaluationSpec(&cp)
		if isEvaluationSpecEmpty(&cp) {
			return nil
		}
		return &cp
	case EvaluationSpec:
		cp := v
		normalizeEvaluationSpec(&cp)
		if isEvaluationSpecEmpty(&cp) {
			return nil
		}
		return &cp
	}

	rawBytes, err := json.Marshal(raw)
	if err != nil || len(rawBytes) == 0 || string(rawBytes) == "null" {
		return nil
	}
	var spec EvaluationSpec
	if err := json.Unmarshal(rawBytes, &spec); err != nil {
		return nil
	}
	normalizeEvaluationSpec(&spec)
	if isEvaluationSpecEmpty(&spec) {
		return nil
	}
	return &spec
}

func normalizeEvaluationSpec(spec *EvaluationSpec) {
	if spec == nil {
		return
	}
	spec.PrimaryMetric = strings.TrimSpace(spec.PrimaryMetric)
	spec.PrimaryEvaluator = strings.TrimSpace(spec.PrimaryEvaluator)
	if len(spec.Aggregations) > 0 {
		out := make([]string, 0, len(spec.Aggregations))
		for _, a := range spec.Aggregations {
			if s := strings.ToLower(strings.TrimSpace(a)); s != "" {
				out = append(out, s)
			}
		}
		spec.Aggregations = out
	}
	if len(spec.Metrics) > 0 {
		clean := make(map[string]EvalMetricSpec, len(spec.Metrics))
		for k, m := range spec.Metrics {
			key := strings.TrimSpace(k)
			if key == "" {
				continue
			}
			m.Kind = strings.ToLower(strings.TrimSpace(m.Kind))
			m.Label = strings.TrimSpace(m.Label)
			m.Unit = strings.TrimSpace(m.Unit)
			m.Direction = strings.ToLower(strings.TrimSpace(m.Direction))
			m.Aggregation = strings.ToLower(strings.TrimSpace(m.Aggregation))
			clean[key] = m
		}
		spec.Metrics = clean
	}
	for i := range spec.Evaluators {
		ev := &spec.Evaluators[i]
		ev.ID = strings.TrimSpace(ev.ID)
		ev.Type = strings.ToLower(strings.TrimSpace(ev.Type))
		ev.Trigger = strings.ToLower(strings.TrimSpace(ev.Trigger))
		ev.ModelAssetID = strings.TrimSpace(ev.ModelAssetID)
		ev.Rubric = strings.TrimSpace(ev.Rubric)
		for j := range ev.Inputs {
			ev.Inputs[j] = strings.ToLower(strings.TrimSpace(ev.Inputs[j]))
		}
		for j := range ev.Dimensions {
			d := &ev.Dimensions[j]
			d.Name = strings.TrimSpace(d.Name)
			d.Kind = strings.ToLower(strings.TrimSpace(d.Kind))
			d.Label = strings.TrimSpace(d.Label)
			d.Unit = strings.TrimSpace(d.Unit)
			d.Direction = strings.ToLower(strings.TrimSpace(d.Direction))
			d.Aggregation = strings.ToLower(strings.TrimSpace(d.Aggregation))
		}
	}
	if spec.LiveObserver != nil {
		spec.LiveObserver.Service = strings.TrimSpace(spec.LiveObserver.Service)
		if spec.LiveObserver.Service == "" {
			spec.LiveObserver = nil
		}
	}
}

func isEvaluationSpecEmpty(spec *EvaluationSpec) bool {
	if spec == nil {
		return true
	}
	return spec.PrimaryMetric == "" &&
		spec.PrimaryEvaluator == "" &&
		len(spec.Aggregations) == 0 &&
		len(spec.Metrics) == 0 &&
		len(spec.Evaluators) == 0 &&
		(spec.LiveObserver == nil || spec.LiveObserver.Service == "")
}

// ToAsset converts a HarborTask into a generic PrismBench Asset of kind "benchmark".
func (t *HarborTask) ToAsset(relSourcePath string) *Asset {
	spec := map[string]any{
		"format":              "harbor",
		"version":             t.Version,
		"task_toml":           t.TaskConfig,
		"instruction":         t.Instruction,
		"has_environment":     t.HasEnvironment,
		"has_tests":           t.HasTests,
		"has_oracle_solution": t.HasOracleSolution,
		"supports_no_harness": t.SupportsNoHarness(),
		"files":               t.Files,
	}
	if len(t.PrismConfig) > 0 {
		spec["prism_toml"] = t.PrismConfig
	}
	if t.AllowsPrivileged() {
		spec["allow_privileged"] = true
	}
	if t.MainPrivileged {
		spec["main_privileged"] = true
	}
	if len(t.PrivilegedServices) > 0 {
		spec["privileged_services"] = t.PrivilegedServices
	}
	if evalSpec := t.EvaluationSpec(); evalSpec != nil {
		spec["evaluation"] = evalSpec
	}
	src := relSourcePath
	if src == "" {
		src = t.Dir
	}
	return &Asset{
		ID:          t.ID,
		Kind:        AssetKindBenchmark,
		Name:        t.Name,
		Description: t.Description,
		Tags:        t.Tags,
		Spec:        spec,
		SourcePath:  src,
		SHA256:      t.SHA256,
		UpdatedAt:   time.Now().UTC(),
	}
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func hashDirectory(root string) ([]string, string, error) {
	var relFiles []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		relFiles = append(relFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(relFiles)

	var b strings.Builder
	for _, rel := range relFiles {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, "", err
		}
		b.WriteString(rel)
		b.WriteByte(':')
		b.WriteString(SHA256Hex(data))
		b.WriteByte('\n')
	}
	return relFiles, SHA256Hex([]byte(b.String())), nil
}
