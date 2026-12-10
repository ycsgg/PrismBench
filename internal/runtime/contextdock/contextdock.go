package contextdock

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime/docker"
	"github.com/prismbench/prismbench/internal/runtime/harness"
)

const (
	DiscoveryNone        = "none"
	DiscoveryCatalogHint = "catalog_hint"
	DiscoverySkill       = "skill"
)

// ToolDockCatalog mirrors ToolDock's live/planned `catalog.json` structure.
type ToolDockCatalog struct {
	UpdatedAt string             `json:"updated_at,omitempty"`
	Pods      []ToolDockPodEntry `json:"pods,omitempty"`
	Tools     []ToolDockExport   `json:"tools,omitempty"`
}

type ToolDockPodEntry struct {
	Pod      string           `json:"pod"`
	Platform string           `json:"platform,omitempty"`
	Status   string           `json:"status,omitempty"`
	Exports  []ToolDockExport `json:"exports,omitempty"`
}

type ToolDockExport struct {
	Name    string `json:"name"`
	Pod     string `json:"pod"`
	Summary string `json:"summary,omitempty"`
}

// Projection holds the rendered read-only files and Docker mounts produced by ContextDock.
type Projection struct {
	DiscoveryMode       string
	InstructionsPath    string
	InstructionsContent string
	SkillsHostDir       string
	Mounts              []docker.Mount
	Notes               []string
}

const builtinToolDockSkillMD = `# ToolDock External Tools Guide

External CLI tools are mounted transparently onto your PATH via ToolDock shims at ` + "`/opt/tool-shims/bin`" + `.

## Discovering Available Tools
- Run ` + "`toolrun --list`" + ` to see all active tool pods and exported commands.
- Run ` + "`toolrun --catalog`" + ` for a machine-readable JSON catalog.

## Invoking Tools
- Exported commands (e.g. ` + "`r2`" + `, ` + "`objdump`" + `, ` + "`gdb`" + `, ` + "`jq`" + `, ` + "`rg`" + `) can be executed directly by name from ` + "`/workspace`" + `.
- To target a specific pod or run an unexported binary inside a pod, use:
  ` + "`toolrun <pod> <command> [args...]`" + `
- All tool pods share your ` + "`/workspace`" + ` directory at the exact same absolute path, so files read/written in ` + "`/workspace`" + ` are immediately visible across tools.
`

// Prepare projects stacked ContextDock assets (tool discovery, skills, instruction appends,
// and preloaded reference corpora) into `<trialDir>/context/` and returns read-only Docker
// mounts tailored to the target Harness adapter's ContextProjection paths.
func Prepare(
	trialDir string,
	contextAssets []*domain.Asset,
	adapter *harness.Adapter,
	toolCatalogPath string,
) (*Projection, error) {
	proj := &Projection{
		DiscoveryMode: DiscoveryNone,
	}
	if len(contextAssets) == 0 {
		return proj, nil
	}

	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return nil, fmt.Errorf("resolve trial dir: %w", err)
	}
	ctxRoot := filepath.Join(absTrialDir, "context")
	skillsDir := filepath.Join(ctxRoot, "skills")

	var instructionSections []string
	var wroteSkills bool
	var writtenSkillNames []string
	includeToolDockSkill := false

	// 1. Collect discovery mode, skills, instruction appends, and preloaded corpora across stacked assets.
	for _, asset := range contextAssets {
		if asset == nil || asset.Spec == nil {
			continue
		}

		// Promote discovery mode: none < catalog_hint < skill
		if d := normalizeDiscovery(getString(asset.Spec, "discovery")); discoveryRank(d) > discoveryRank(proj.DiscoveryMode) {
			proj.DiscoveryMode = d
		}
		if getBool(asset.Spec, "include_tooldock_skill") {
			includeToolDockSkill = true
			if discoveryRank(DiscoverySkill) > discoveryRank(proj.DiscoveryMode) {
				proj.DiscoveryMode = DiscoverySkill
			}
		}

		// Inline skills map (spec.skills: { "<name>": "<markdown>" }) or host path list (spec.skills: ["path/to/SKILL.md", "path/to/skill-dir"])
		if rawSkills, ok := asset.Spec["skills"]; ok && rawSkills != nil {
			switch s := rawSkills.(type) {
			case map[string]any:
				names := sortedAnyMapKeys(s)
				for _, skillName := range names {
					content, ok := s[skillName].(string)
					if !ok || strings.TrimSpace(content) == "" {
						continue
					}
					if err := writeSkillFile(skillsDir, skillName, content); err != nil {
						return nil, err
					}
					wroteSkills = true
					writtenSkillNames = append(writtenSkillNames, skillName)
				}
			case map[string]string:
				names := make([]string, 0, len(s))
				for k := range s {
					names = append(names, k)
				}
				sort.Strings(names)
				for _, skillName := range names {
					if strings.TrimSpace(s[skillName]) == "" {
						continue
					}
					if err := writeSkillFile(skillsDir, skillName, s[skillName]); err != nil {
						return nil, err
					}
					wroteSkills = true
					writtenSkillNames = append(writtenSkillNames, skillName)
				}
			case []any:
				for _, item := range s {
					rawPath, ok := item.(string)
					if !ok || strings.TrimSpace(rawPath) == "" {
						continue
					}
					skillName, copied, note, err := copyHostSkill(skillsDir, rawPath)
					if err != nil {
						return nil, err
					}
					if note != "" {
						proj.Notes = append(proj.Notes, note)
					}
					if copied {
						wroteSkills = true
						writtenSkillNames = append(writtenSkillNames, skillName)
					}
				}
			case []string:
				for _, rawPath := range s {
					if strings.TrimSpace(rawPath) == "" {
						continue
					}
					skillName, copied, note, err := copyHostSkill(skillsDir, rawPath)
					if err != nil {
						return nil, err
					}
					if note != "" {
						proj.Notes = append(proj.Notes, note)
					}
					if copied {
						wroteSkills = true
						writtenSkillNames = append(writtenSkillNames, skillName)
					}
				}
			}
		}

		// Instruction append sections (spec.instructions or spec.instruction_append)
		if inst := strings.TrimSpace(getString(asset.Spec, "instructions")); inst != "" {
			instructionSections = append(instructionSections, inst)
		}
		if inst := strings.TrimSpace(getString(asset.Spec, "instruction_append")); inst != "" {
			instructionSections = append(instructionSections, inst)
		}

		// Preloaded corpus / reference docs (inline spec.files / spec.corpus.files or host spec.source_dir)
		mountPath := getString(asset.Spec, "mount_path")
		announceCorpus := getBool(asset.Spec, "announce_corpus")
		var inlineFiles map[string]string
		sourceDir := getString(asset.Spec, "source_dir")

		if corpusMap, ok := asMap(asset.Spec["corpus"]); ok {
			if mp := getString(corpusMap, "mount_path"); mp != "" {
				mountPath = mp
			}
			if sd := getString(corpusMap, "source_dir"); sd != "" {
				sourceDir = sd
			}
			if getBool(corpusMap, "announce") || getBool(corpusMap, "announce_corpus") {
				announceCorpus = true
			}
			inlineFiles = extractStringMap(corpusMap["files"])
		}
		if len(inlineFiles) == 0 {
			inlineFiles = extractStringMap(asset.Spec["files"])
		}
		if mountPath == "" {
			mountPath = "/workspace/docs"
		}

		if len(inlineFiles) > 0 {
			corpusHostDir := filepath.Join(ctxRoot, "corpus", sanitizeSegment(asset.ID))
			if err := os.MkdirAll(corpusHostDir, 0o755); err != nil {
				return nil, fmt.Errorf("mkdir corpus dir: %w", err)
			}
			fileNames := make([]string, 0, len(inlineFiles))
			for k := range inlineFiles {
				fileNames = append(fileNames, k)
			}
			sort.Strings(fileNames)
			for _, rel := range fileNames {
				cleanRel := cleanRelativePath(rel)
				if cleanRel == "" {
					continue
				}
				dest := filepath.Join(corpusHostDir, cleanRel)
				if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(dest, []byte(inlineFiles[rel]), 0o644); err != nil {
					return nil, fmt.Errorf("write corpus file %q: %w", rel, err)
				}
			}
			proj.Mounts = append(proj.Mounts, docker.Mount{
				HostPath:      corpusHostDir,
				ContainerPath: mountPath,
				ReadOnly:      true,
			})
			if announceCorpus {
				instructionSections = append(instructionSections, formatCorpusNote(mountPath, fileNames))
			}
		} else if sourceDir != "" {
			absSource, err := filepath.Abs(sourceDir)
			if err == nil {
				if info, serr := os.Stat(absSource); serr == nil && info.IsDir() {
					proj.Mounts = append(proj.Mounts, docker.Mount{
						HostPath:      absSource,
						ContainerPath: mountPath,
						ReadOnly:      true,
					})
					if announceCorpus {
						instructionSections = append(instructionSections, formatCorpusNote(mountPath, nil))
					}
				} else {
					proj.Notes = append(proj.Notes, fmt.Sprintf("corpus source_dir %q not found; skipped", absSource))
				}
			}
		}
	}

	// 2. Apply Tool Discovery projection (`catalog_hint` or `skill`).
	if proj.DiscoveryMode == DiscoveryCatalogHint || proj.DiscoveryMode == DiscoverySkill {
		catalogSection := buildToolDiscoverySection(toolCatalogPath)
		instructionSections = append([]string{catalogSection}, instructionSections...)
	}

	if proj.DiscoveryMode == DiscoverySkill {
		if includeToolDockSkill {
			if err := writeSkillFile(skillsDir, "tooldock", builtinToolDockSkillMD); err != nil {
				return nil, err
			}
			wroteSkills = true
			writtenSkillNames = append(writtenSkillNames, "tooldock")
		}
		if wroteSkills {
			proj.SkillsHostDir = skillsDir
			if adapter != nil && adapter.Spec.ContextProjection.SkillsDir != "" {
				proj.Mounts = append(proj.Mounts, docker.Mount{
					HostPath:      skillsDir,
					ContainerPath: adapter.Spec.ContextProjection.SkillsDir,
					ReadOnly:      true,
				})
				instructionSections = append(instructionSections, formatSkillPointer(adapter.Spec.ContextProjection.SkillsDir, writtenSkillNames))
			} else {
				proj.Notes = append(proj.Notes, "skills written on host, but harness adapter has no context_projection.skills_dir")
			}
		}
	}

	// 3. Write & mount INSTRUCTIONS.md ONLY if non-empty (so `discovery: none` + empty context creates zero mounts!)
	if len(instructionSections) > 0 {
		content := strings.TrimSpace(strings.Join(instructionSections, "\n\n---\n\n")) + "\n"
		if err := os.MkdirAll(ctxRoot, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir context root: %w", err)
		}
		instPath := filepath.Join(ctxRoot, "INSTRUCTIONS.md")
		if err := os.WriteFile(instPath, []byte(content), 0o644); err != nil {
			return nil, fmt.Errorf("write INSTRUCTIONS.md: %w", err)
		}
		proj.InstructionsPath = instPath
		proj.InstructionsContent = content

		if adapter != nil && adapter.Spec.ContextProjection.InstructionFile != "" {
			proj.Mounts = append(proj.Mounts, docker.Mount{
				HostPath:      instPath,
				ContainerPath: adapter.Spec.ContextProjection.InstructionFile,
				ReadOnly:      true,
			})
		}
	}

	return proj, nil
}

// ParseToolDockCatalog parses a ToolDock `catalog.json` file into a ToolDockCatalog.
func ParseToolDockCatalog(path string) (*ToolDockCatalog, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cat ToolDockCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, err
	}
	return &cat, nil
}

func buildToolDiscoverySection(catalogPath string) string {
	var b strings.Builder
	b.WriteString("## Available External Tools (ToolDock)\n\n")

	var tools []ToolDockExport
	if catalogPath != "" {
		if cat, err := ParseToolDockCatalog(catalogPath); err == nil {
			tools = cat.Tools
			if len(tools) == 0 {
				for _, p := range cat.Pods {
					for _, exp := range p.Exports {
						if exp.Pod == "" {
							exp.Pod = p.Pod
						}
						tools = append(tools, exp)
					}
				}
			}
		}
	}

	if len(tools) > 0 {
		sort.Slice(tools, func(i, j int) bool {
			if tools[i].Name != tools[j].Name {
				return tools[i].Name < tools[j].Name
			}
			return tools[i].Pod < tools[j].Pod
		})
		b.WriteString("The following external CLI tools are mounted on your `PATH` via ToolDock shims:\n\n")
		for _, t := range tools {
			line := fmt.Sprintf("- `%s`", t.Name)
			if t.Pod != "" {
				line += fmt.Sprintf(" (pod: `%s`)", t.Pod)
			}
			if strings.TrimSpace(t.Summary) != "" {
				line += ": " + strings.TrimSpace(t.Summary)
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\nRun `toolrun --list` anytime to inspect live pods/tools, or `toolrun <pod> <cmd> [args...]` to target a specific pod.\n")
		b.WriteString("Note: ToolDock pods share `/workspace` only (each pod has an isolated `/tmp`), so store intermediate/temporary files under `/workspace` when passing files across tools.")
	} else {
		b.WriteString("External CLI tools are mounted via ToolDock shims in `/opt/tool-shims/bin` (on `PATH`).\n")
		b.WriteString("Run `toolrun --list` to discover available tools and pods, or `toolrun <pod> <cmd> [args...]` to run a command inside a specific pod.\n")
		b.WriteString("Note: ToolDock pods share `/workspace` only (each pod has an isolated `/tmp`), so store intermediate/temporary files under `/workspace` when passing files across tools.")
	}
	return b.String()
}

func formatSkillPointer(skillsContainerDir string, skillNames []string) string {
	sort.Strings(skillNames)
	var b strings.Builder
	b.WriteString("## Mounted Skills\n\n")
	fmt.Fprintf(&b, "Additional operational skill guides are mounted read-only under `%s`:\n", skillsContainerDir)
	for _, name := range skillNames {
		fmt.Fprintf(&b, "- `%s/%s/SKILL.md`\n", strings.TrimRight(skillsContainerDir, "/"), sanitizeSegment(name))
	}
	return strings.TrimSpace(b.String())
}

func formatCorpusNote(mountPath string, files []string) string {
	var b strings.Builder
	b.WriteString("## Reference Documentation\n\n")
	fmt.Fprintf(&b, "Read-only reference materials are mounted at `%s`.", mountPath)
	if len(files) > 0 {
		b.WriteString("\n\nAvailable files:\n")
		for _, f := range files {
			fmt.Fprintf(&b, "- `%s/%s`\n", strings.TrimRight(mountPath, "/"), cleanRelativePath(f))
		}
	}
	return strings.TrimSpace(b.String())
}

func writeSkillFile(skillsDir, skillName, content string) error {
	seg := sanitizeSegment(skillName)
	dir := filepath.Join(skillsDir, seg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir skill dir %q: %w", dir, err)
	}
	return os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644)
}

func copyHostSkill(skillsDir, rawPath string) (string, bool, string, error) {
	absPath, err := filepath.Abs(strings.TrimSpace(rawPath))
	if err != nil {
		return "", false, fmt.Sprintf("resolve skill path %q: %v", rawPath, err), nil
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", false, fmt.Sprintf("skill path %q not found; skipped", rawPath), nil
	}
	if !info.IsDir() {
		raw, err := os.ReadFile(absPath)
		if err != nil {
			return "", false, "", fmt.Errorf("read skill file %q: %w", absPath, err)
		}
		parent := filepath.Base(filepath.Dir(absPath))
		base := strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
		skillName := base
		if strings.EqualFold(filepath.Base(absPath), "SKILL.md") && parent != "" && parent != "." && parent != "/" {
			skillName = parent
		}
		if err := writeSkillFile(skillsDir, skillName, string(raw)); err != nil {
			return "", false, "", err
		}
		return sanitizeSegment(skillName), true, "", nil
	}

	skillName := sanitizeSegment(filepath.Base(absPath))
	destRoot := filepath.Join(skillsDir, skillName)
	if err := os.MkdirAll(destRoot, 0o755); err != nil {
		return "", false, "", fmt.Errorf("mkdir skill dir %q: %w", destRoot, err)
	}
	copiedAny := false
	err = filepath.WalkDir(absPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(absPath, p)
		if err != nil || rel == "." {
			return nil
		}
		dest := filepath.Join(destRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.Create(dest)
		if err != nil {
			return err
		}
		if _, err := io.Copy(dst, src); err != nil {
			_ = dst.Close()
			return err
		}
		if err := dst.Close(); err != nil {
			return err
		}
		copiedAny = true
		return nil
	})
	if err != nil {
		return "", false, "", fmt.Errorf("copy host skill dir %q: %w", absPath, err)
	}
	return skillName, copiedAny, "", nil
}

func normalizeDiscovery(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DiscoverySkill:
		return DiscoverySkill
	case DiscoveryCatalogHint:
		return DiscoveryCatalogHint
	default:
		return DiscoveryNone
	}
}

func discoveryRank(mode string) int {
	switch mode {
	case DiscoverySkill:
		return 2
	case DiscoveryCatalogHint:
		return 1
	default:
		return 0
	}
}

func sanitizeSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "item"
	}
	return out
}

func cleanRelativePath(p string) string {
	cleaned := filepath.Clean(filepath.ToSlash(strings.TrimSpace(p)))
	cleaned = strings.TrimLeft(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return filepath.FromSlash(cleaned)
}

func asMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	return nil, false
}

func getString(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func getBool(m map[string]any, key string) bool {
	if b, ok := m[key].(bool); ok {
		return b
	}
	return false
}

func extractStringMap(v any) map[string]string {
	if v == nil {
		return nil
	}
	out := map[string]string{}
	switch m := v.(type) {
	case map[string]string:
		for k, val := range m {
			out[k] = val
		}
	case map[string]any:
		for k, val := range m {
			if s, ok := val.(string); ok {
				out[k] = s
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sortedAnyMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
