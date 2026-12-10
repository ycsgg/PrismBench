package domain

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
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
	HasEnvironment    bool           `json:"has_environment"`
	HasTests          bool           `json:"has_tests"`
	HasOracleSolution bool           `json:"has_oracle_solution"`
	Files             []string       `json:"files,omitempty"`
	SHA256            string         `json:"sha256"`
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
	if rt, ok := prismTOML["runtime"].(map[string]any); ok {
		if nr, ok := rt["needs_rootfs"].(bool); ok && nr {
			return true, "runtime.needs_rootfs = true"
		}
		if mode, ok := rt["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "inject_harness") {
			return true, "runtime.mode = inject_harness"
		}
	}
	if bp, ok := prismTOML["benchpod"].(map[string]any); ok {
		if mode, ok := bp["mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "inject_harness") {
			return true, "benchpod.mode = inject_harness"
		}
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
