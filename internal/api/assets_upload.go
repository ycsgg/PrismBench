package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/store"
	"gopkg.in/yaml.v3"
)

const (
	maxAssetUploadBytes    int64 = 100 << 20 // 100 MiB compressed upload
	maxAssetExtractedBytes int64 = 250 << 20 // 250 MiB total extracted size
	maxAssetExtractedFiles int   = 5000
)

var validAssetIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

var kindToAdapterFolder = map[string]string{
	domain.AssetKindModel:         "models",
	domain.AssetKindHarness:       "harnesses",
	domain.AssetKindHarnessPreset: "harness-presets",
	domain.AssetKindPrompt:        "prompts",
	domain.AssetKindContext:       "contexts",
	domain.AssetKindToolset:       "toolsets",
	domain.AssetKindMCP:           "mcp",
	domain.AssetKindNetProfile:    "net-profiles",
}

var adapterFolderToKind = map[string]string{
	"models":          domain.AssetKindModel,
	"harnesses":       domain.AssetKindHarness,
	"harness-presets": domain.AssetKindHarnessPreset,
	"harness_presets": domain.AssetKindHarnessPreset,
	"prompts":         domain.AssetKindPrompt,
	"contexts":        domain.AssetKindContext,
	"toolsets":        domain.AssetKindToolset,
	"mcp":             domain.AssetKindMCP,
	"net-profiles":    domain.AssetKindNetProfile,
	"net_profiles":    domain.AssetKindNetProfile,
}

type declarativeAssetYAML struct {
	ID          string         `yaml:"id"`
	Kind        string         `yaml:"kind"`
	Name        string         `yaml:"name"`
	Description string         `yaml:"description,omitempty"`
	Tags        []string       `yaml:"tags,omitempty"`
	Spec        map[string]any `yaml:"spec,omitempty"`
}

type uploadedAssetRecord struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Action string `json:"action"` // created | updated
}

type skippedAssetRecord struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

func (s *Server) writeDeclarativeAssetYAML(asset *domain.Asset) (string, error) {
	if s.workspaceDir == "" || asset == nil {
		return "", nil
	}
	folder, ok := kindToAdapterFolder[strings.ToLower(strings.TrimSpace(asset.Kind))]
	if !ok {
		return "", nil
	}
	absWS, err := filepath.Abs(s.workspaceDir)
	if err != nil {
		return "", err
	}
	targetDir := filepath.Join(absWS, "adapters", folder)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", err
	}
	targetPath := filepath.Join(targetDir, asset.ID+".yaml")
	if !isPathWithin(absWS, targetPath) {
		return "", fmt.Errorf("asset path escapes workspace")
	}

	doc := declarativeAssetYAML{
		ID:          asset.ID,
		Kind:        asset.Kind,
		Name:        asset.Name,
		Description: asset.Description,
		Tags:        asset.Tags,
		Spec:        asset.Spec,
	}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(targetPath, raw, 0o644); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absWS, targetPath)
	if err != nil {
		return filepath.ToSlash(targetPath), nil
	}
	return filepath.ToSlash(rel), nil
}

func (s *Server) removeAssetFromDisk(asset *domain.Asset) {
	if s.workspaceDir == "" || asset == nil {
		return
	}
	absWS, err := filepath.Abs(s.workspaceDir)
	if err != nil {
		return
	}

	// Declarative adapters under adapters/<folder>/<id>.yaml
	if folder, ok := kindToAdapterFolder[strings.ToLower(strings.TrimSpace(asset.Kind))]; ok {
		adaptersRoot := filepath.Join(absWS, "adapters")
		candidates := []string{
			filepath.Join(adaptersRoot, folder, asset.ID+".yaml"),
			filepath.Join(adaptersRoot, folder, asset.ID+".yml"),
		}
		if asset.SourcePath != "" {
			sp := asset.SourcePath
			if !filepath.IsAbs(sp) {
				sp = filepath.Join(absWS, filepath.FromSlash(sp))
			}
			candidates = append(candidates, sp)
		}
		for _, c := range candidates {
			if isPathWithin(adaptersRoot, c) {
				_ = os.Remove(c)
			}
		}
		// If this was an uploaded context bundle under contexts/<id>, also clean it up.
		if asset.Kind == domain.AssetKindContext {
			ctxBundleDir := filepath.Join(absWS, "contexts", asset.ID)
			if isPathWithin(filepath.Join(absWS, "contexts"), ctxBundleDir) {
				_ = os.RemoveAll(ctxBundleDir)
			}
		}
		return
	}

	// Uploaded/local benchmarks inside <workspace>/benchmarks/<id> or <workspace>/examples/tasks/<id>
	if asset.Kind == domain.AssetKindBenchmark {
		allowedRoots := []string{
			filepath.Join(absWS, "benchmarks"),
			filepath.Join(absWS, "examples", "tasks"),
		}
		if asset.SourcePath != "" {
			sp := asset.SourcePath
			if !filepath.IsAbs(sp) {
				sp = filepath.Join(absWS, filepath.FromSlash(sp))
			}
			for _, root := range allowedRoots {
				if isPathWithin(root, sp) && sp != root {
					_ = os.RemoveAll(sp)
					return
				}
			}
		}
		for _, root := range allowedRoots {
			targetDir := filepath.Join(root, asset.ID)
			if isPathWithin(root, targetDir) && targetDir != root {
				if _, err := os.Stat(targetDir); err == nil {
					_ = os.RemoveAll(targetDir)
				}
			}
		}
	}
}

func isPathWithin(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func sanitizeSlug(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-._")
	if out == "" || !validAssetIDRe.MatchString(out) {
		return ""
	}
	return out
}

func archiveStem(filename string) string {
	base := filepath.Base(strings.TrimSpace(filename))
	lower := strings.ToLower(base)
	for _, suf := range []string{".tar.gz", ".tgz", ".tar", ".zip", ".yaml", ".yml"} {
		if strings.HasSuffix(lower, suf) {
			return base[:len(base)-len(suf)]
		}
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// handleUploadAssetArchive handles POST /api/v1/assets/upload.
// Accepts multipart/form-data with `file` (.zip, .tar, .tar.gz, .tgz, .yaml, .yml),
// optional `kind` (auto|benchmark|context|model|harness|prompt|toolset|mcp|net_profile),
// optional `id`, `name`, and `overwrite` (true|false).
func (s *Server) handleUploadAssetArchive(w http.ResponseWriter, r *http.Request) {
	if s.workspaceDir == "" {
		writeError(w, http.StatusBadRequest, "server workspace directory is not configured")
		return
	}
	absWS, err := filepath.Abs(s.workspaceDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "resolve workspace: "+err.Error())
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAssetUploadBytes+(4<<20))
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d MB limit", maxAssetUploadBytes>>20))
			return
		}
		writeError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing multipart field 'file': "+err.Error())
		return
	}
	defer file.Close()

	rawBytes, err := io.ReadAll(io.LimitReader(file, maxAssetUploadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read uploaded file: "+err.Error())
		return
	}
	if int64(len(rawBytes)) > maxAssetUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d MB limit", maxAssetUploadBytes>>20))
		return
	}
	if len(rawBytes) == 0 {
		writeError(w, http.StatusBadRequest, "uploaded file is empty")
		return
	}

	filename := ""
	if header != nil {
		filename = header.Filename
	}
	reqKind := strings.ToLower(strings.TrimSpace(r.FormValue("kind")))
	if reqKind == "" {
		reqKind = "auto"
	}
	reqID := strings.ToLower(strings.TrimSpace(r.FormValue("id")))
	if reqID != "" && !validAssetIDRe.MatchString(reqID) {
		writeError(w, http.StatusBadRequest, "invalid id override (must match ^[a-z0-9][a-z0-9._-]*$)")
		return
	}
	reqName := strings.TrimSpace(r.FormValue("name"))
	owVal := strings.ToLower(strings.TrimSpace(r.FormValue("overwrite")))
	overwrite := owVal == "true" || owVal == "1" || owVal == "yes"

	imported := []uploadedAssetRecord{}
	skipped := []skippedAssetRecord{}
	warnings := []string{}

	lowerName := strings.ToLower(filename)
	// Fast path: standalone YAML asset upload
	if strings.HasSuffix(lowerName, ".yaml") || strings.HasSuffix(lowerName, ".yml") {
		rec, skipRec, warn, err := s.importSingleYAMLBytes(absWS, rawBytes, filename, reqKind, reqID, reqName, overwrite)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if warn != "" {
			warnings = append(warnings, warn)
		}
		if rec != nil {
			imported = append(imported, *rec)
		}
		if skipRec != nil {
			skipped = append(skipped, *skipRec)
		}
	} else {
		tmpDir, err := os.MkdirTemp("", "prism-upload-*")
		if err != nil {
			writeError(w, http.StatusInternalServerError, "create temp dir: "+err.Error())
			return
		}
		defer os.RemoveAll(tmpDir)

		if err := extractUploadedArchive(rawBytes, filename, tmpDir); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		rootDir := unwrapSingleTopDir(tmpDir)

		// Detect structure inside unpacked archive
		benchDirs, err := findHarborBenchmarkDirs(rootDir)
		if err != nil {
			writeError(w, http.StatusBadRequest, "scan benchmark dirs: "+err.Error())
			return
		}
		yamlFiles := findDeclarativeYAMLFiles(rootDir, benchDirs)
		hasSkillMD := len(findSkillDirs(rootDir)) > 0

		// Decide mode:
		// 1. Explicit context upload (no task.toml) -> import entire archive as a Context skill/corpus bundle.
		// 2. Explicit benchmark or auto with task.toml / declarative YAMLs -> import benchmarks & YAMLs.
		// 3. Auto with SKILL.md and no task.toml / declarative YAMLs -> import as Context skill bundle.
		isContextBundle := (reqKind == domain.AssetKindContext && len(yamlFiles) == 0 && len(benchDirs) == 0) ||
			(reqKind == "auto" && len(benchDirs) == 0 && len(yamlFiles) == 0 && hasSkillMD)

		if isContextBundle {
			rec, skipRec, err := s.importContextBundle(absWS, rootDir, filename, reqID, reqName, overwrite)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if rec != nil {
				imported = append(imported, *rec)
			}
			if skipRec != nil {
				skipped = append(skipped, *skipRec)
			}
		} else {
			// Import benchmarks (unless user explicitly forced a non-benchmark declarative kind)
			if reqKind == "auto" || reqKind == domain.AssetKindBenchmark {
				for _, bDir := range benchDirs {
					idOverride := ""
					if len(benchDirs) == 1 && reqID != "" {
						idOverride = reqID
					}
					rec, skipRec, warn, err := s.importBenchmarkDir(absWS, bDir, idOverride, overwrite)
					if err != nil {
						warnings = append(warnings, fmt.Sprintf("benchmark %s: %v", filepath.Base(bDir), err))
						continue
					}
					if warn != "" {
						warnings = append(warnings, warn)
					}
					if rec != nil {
						imported = append(imported, *rec)
					}
					if skipRec != nil {
						skipped = append(skipped, *skipRec)
					}
				}
			}

			// Import declarative YAMLs (unless user explicitly requested only benchmark)
			if reqKind != domain.AssetKindBenchmark {
				for _, yPath := range yamlFiles {
					yBytes, err := os.ReadFile(yPath)
					if err != nil {
						warnings = append(warnings, fmt.Sprintf("read %s: %v", filepath.Base(yPath), err))
						continue
					}
					inferredKind := reqKind
					if inferredKind == "auto" {
						parentFolder := filepath.Base(filepath.Dir(yPath))
						if mapped, ok := adapterFolderToKind[strings.ToLower(parentFolder)]; ok {
							inferredKind = mapped
						}
					}
					idOverride := ""
					if len(yamlFiles) == 1 && reqID != "" {
						idOverride = reqID
					}
					rec, skipRec, warn, err := s.importSingleYAMLBytes(absWS, yBytes, filepath.Base(yPath), inferredKind, idOverride, reqName, overwrite)
					if err != nil {
						warnings = append(warnings, fmt.Sprintf("%s: %v", filepath.Base(yPath), err))
						continue
					}
					if warn != "" {
						warnings = append(warnings, warn)
					}
					if rec != nil {
						imported = append(imported, *rec)
					}
					if skipRec != nil {
						skipped = append(skipped, *skipRec)
					}
				}
			}
		}
	}

	if len(imported) == 0 && len(skipped) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    "all discovered assets already exist (enable overwrite to replace)",
			"imported": imported,
			"skipped":  skipped,
			"warnings": warnings,
		})
		return
	}
	if len(imported) == 0 {
		msg := "no valid PrismBench assets found in archive (expected Harbor task.toml, declarative adapter .yaml, SKILL.md bundle, or set kind=context for raw doc corpora)"
		if len(warnings) > 0 {
			msg += ": " + strings.Join(warnings, "; ")
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	summary, err := store.SyncWorkspaceAssets(r.Context(), s.store, s.workspaceDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "sync assets after upload: "+err.Error())
		return
	}
	if summary != nil && len(summary.Warnings) > 0 {
		warnings = append(warnings, summary.Warnings...)
	}

	assetsLoaded := 0
	tasksLoaded := 0
	if summary != nil {
		assetsLoaded = summary.AssetsLoaded
		tasksLoaded = summary.TasksLoaded
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"imported":      imported,
		"skipped":       skipped,
		"warnings":      warnings,
		"assets_loaded": assetsLoaded,
		"tasks_loaded":  tasksLoaded,
	})
}

func (s *Server) importSingleYAMLBytes(
	absWS string,
	raw []byte,
	filename string,
	kindHint string,
	idOverride string,
	nameOverride string,
	overwrite bool,
) (*uploadedAssetRecord, *skippedAssetRecord, string, error) {
	var asset domain.Asset
	if err := yaml.Unmarshal(raw, &asset); err != nil {
		return nil, nil, "", fmt.Errorf("parse yaml %q: %w", filename, err)
	}
	if idOverride != "" {
		asset.ID = idOverride
	}
	if strings.TrimSpace(asset.ID) == "" {
		asset.ID = sanitizeSlug(archiveStem(filename))
	}
	asset.ID = strings.ToLower(strings.TrimSpace(asset.ID))
	if !validAssetIDRe.MatchString(asset.ID) {
		return nil, nil, "", fmt.Errorf("invalid asset id %q in %q", asset.ID, filename)
	}

	kind := strings.ToLower(strings.TrimSpace(asset.Kind))
	if kind == "" && kindHint != "" && kindHint != "auto" {
		kind = kindHint
	}
	folder, ok := kindToAdapterFolder[kind]
	if !ok {
		return nil, nil, "", fmt.Errorf("unsupported or missing declarative asset kind %q in %q", kind, filename)
	}
	asset.Kind = kind

	if nameOverride != "" {
		asset.Name = nameOverride
	}
	if strings.TrimSpace(asset.Name) == "" {
		asset.Name = asset.ID
	}
	asset.Tags = cleanTags(asset.Tags)
	if asset.Spec == nil {
		asset.Spec = map[string]any{}
	}

	targetPath := filepath.Join(absWS, "adapters", folder, asset.ID+".yaml")
	action := "created"
	if _, err := os.Stat(targetPath); err == nil {
		if !overwrite {
			return nil, &skippedAssetRecord{
				Kind:   asset.Kind,
				ID:     asset.ID,
				Reason: "already exists (enable overwrite to replace)",
			}, "", nil
		}
		action = "updated"
	}

	relPath, err := s.writeDeclarativeAssetYAML(&asset)
	if err != nil {
		return nil, nil, "", err
	}
	return &uploadedAssetRecord{
		Kind:   asset.Kind,
		ID:     asset.ID,
		Name:   asset.Name,
		Path:   relPath,
		Action: action,
	}, nil, "", nil
}

func (s *Server) importBenchmarkDir(
	absWS string,
	srcDir string,
	idOverride string,
	overwrite bool,
) (*uploadedAssetRecord, *skippedAssetRecord, string, error) {
	ht, err := domain.LoadHarborTask(srcDir)
	if err != nil {
		return nil, nil, "", fmt.Errorf("invalid harbor task: %w", err)
	}
	taskID := strings.ToLower(strings.TrimSpace(ht.ID))
	if idOverride != "" {
		taskID = idOverride
	}
	if !validAssetIDRe.MatchString(taskID) {
		taskID = sanitizeSlug(taskID)
	}
	if taskID == "" {
		taskID = sanitizeSlug(filepath.Base(srcDir))
	}
	if taskID == "" {
		return nil, nil, "", fmt.Errorf("cannot determine valid benchmark id")
	}

	benchRoot := filepath.Join(absWS, "benchmarks")
	destDir := filepath.Join(benchRoot, taskID)
	if !isPathWithin(benchRoot, destDir) {
		return nil, nil, "", fmt.Errorf("benchmark path escapes workspace")
	}

	action := "created"
	if _, err := os.Stat(destDir); err == nil {
		if !overwrite {
			return nil, &skippedAssetRecord{
				Kind:   domain.AssetKindBenchmark,
				ID:     taskID,
				Reason: "already exists (enable overwrite to replace)",
			}, "", nil
		}
		action = "updated"
		if err := os.RemoveAll(destDir); err != nil {
			return nil, nil, "", fmt.Errorf("remove existing benchmark dir: %w", err)
		}
	}

	if err := copyDirClean(srcDir, destDir); err != nil {
		return nil, nil, "", fmt.Errorf("install benchmark dir: %w", err)
	}
	// Make tests/test.sh and solution/solve.sh executable if present
	for _, scriptRel := range []string{filepath.Join("tests", "test.sh"), filepath.Join("solution", "solve.sh")} {
		p := filepath.Join(destDir, scriptRel)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
	}

	rel, _ := filepath.Rel(absWS, destDir)
	name := strings.TrimSpace(ht.Name)
	if name == "" {
		name = taskID
	}
	warn := ""
	if ht.MainPrivileged {
		warn = fmt.Sprintf("WARNING: benchmark %q compose service \"main\" sets privileged: true (disallowed: the agent container must never run privileged)", taskID)
	} else if len(ht.PrivilegedServices) > 0 && !ht.AllowsPrivileged() {
		warn = fmt.Sprintf("WARNING: benchmark %q compose sidecar service(s) [%s] set privileged: true without [benchpod] allow_privileged = true in prism.toml (will be rejected at compile/run time)", taskID, strings.Join(ht.PrivilegedServices, ", "))
	} else if ht.AllowsPrivileged() {
		warn = domain.FormatPrivilegedSidecarWarning(taskID, ht.PrivilegedServices)
	}
	return &uploadedAssetRecord{
		Kind:   domain.AssetKindBenchmark,
		ID:     taskID,
		Name:   name,
		Path:   filepath.ToSlash(rel),
		Action: action,
	}, nil, warn, nil
}

func (s *Server) importContextBundle(
	absWS string,
	srcDir string,
	filename string,
	idOverride string,
	nameOverride string,
	overwrite bool,
) (*uploadedAssetRecord, *skippedAssetRecord, error) {
	ctxID := idOverride
	if ctxID == "" {
		ctxID = sanitizeSlug(archiveStem(filename))
	}
	if ctxID == "" {
		ctxID = fmt.Sprintf("context-%d", time.Now().Unix())
	}

	yamlPath := filepath.Join(absWS, "adapters", "contexts", ctxID+".yaml")
	action := "created"
	if _, err := os.Stat(yamlPath); err == nil {
		if !overwrite {
			return nil, &skippedAssetRecord{
				Kind:   domain.AssetKindContext,
				ID:     ctxID,
				Reason: "already exists (enable overwrite to replace)",
			}, nil
		}
		action = "updated"
	}

	bundleRoot := filepath.Join(absWS, "contexts")
	destDir := filepath.Join(bundleRoot, ctxID)
	if !isPathWithin(bundleRoot, destDir) {
		return nil, nil, fmt.Errorf("context bundle path escapes workspace")
	}
	if err := os.RemoveAll(destDir); err != nil {
		return nil, nil, err
	}
	if err := copyDirClean(srcDir, destDir); err != nil {
		return nil, nil, fmt.Errorf("install context bundle: %w", err)
	}

	name := nameOverride
	if name == "" {
		name = ctxID
	}

	skillDirs := findSkillDirs(destDir)
	var asset domain.Asset
	if len(skillDirs) > 0 {
		relSkills := make([]string, 0, len(skillDirs))
		for _, sd := range skillDirs {
			rel, err := filepath.Rel(absWS, sd)
			if err == nil {
				relSkills = append(relSkills, filepath.ToSlash(rel))
			}
		}
		sort.Strings(relSkills)
		asset = domain.Asset{
			ID:          ctxID,
			Kind:        domain.AssetKindContext,
			Name:        name,
			Description: fmt.Sprintf("Uploaded Skill bundle (%d skill(s)) from %s", len(relSkills), filepath.Base(filename)),
			Tags:        []string{"skill", "uploaded"},
			Spec: map[string]any{
				"discovery": "skill",
				"skills":    relSkills,
			},
		}
	} else {
		relDir, _ := filepath.Rel(absWS, destDir)
		asset = domain.Asset{
			ID:          ctxID,
			Kind:        domain.AssetKindContext,
			Name:        name,
			Description: fmt.Sprintf("Uploaded reference corpus mounted at /workspace/docs from %s", filepath.Base(filename)),
			Tags:        []string{"corpus", "uploaded"},
			Spec: map[string]any{
				"discovery":       "none",
				"mount_path":      "/workspace/docs",
				"announce_corpus": true,
				"source_dir":      filepath.ToSlash(relDir),
			},
		}
	}

	relYAML, err := s.writeDeclarativeAssetYAML(&asset)
	if err != nil {
		return nil, nil, err
	}
	return &uploadedAssetRecord{
		Kind:   asset.Kind,
		ID:     asset.ID,
		Name:   asset.Name,
		Path:   relYAML,
		Action: action,
	}, nil, nil
}

func extractUploadedArchive(raw []byte, filename string, destDir string) error {
	lower := strings.ToLower(strings.TrimSpace(filename))
	switch {
	case strings.HasSuffix(lower, ".zip") || isZipMagic(raw):
		return extractZipSafe(raw, destDir)
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || isGzipMagic(raw):
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("invalid gzip archive: %w", err)
		}
		defer gz.Close()
		return extractTarSafe(gz, destDir)
	case strings.HasSuffix(lower, ".tar"):
		return extractTarSafe(bytes.NewReader(raw), destDir)
	default:
		return fmt.Errorf("unsupported archive format %q (supported: .zip, .tar, .tar.gz, .tgz, .yaml, .yml)", filename)
	}
}

func isZipMagic(b []byte) bool {
	return len(b) >= 4 && b[0] == 'P' && b[1] == 'K' && (b[2] == 3 || b[2] == 5 || b[2] == 7)
}

func isGzipMagic(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

func shouldSkipArchiveEntry(cleanSlash string) bool {
	if cleanSlash == "" || cleanSlash == "." {
		return true
	}
	parts := strings.Split(cleanSlash, "/")
	for _, p := range parts {
		if p == "__MACOSX" || p == ".DS_Store" || strings.HasPrefix(p, "._") {
			return true
		}
	}
	return false
}

func sanitizeArchiveEntryPath(rawName string) (string, error) {
	if strings.ContainsRune(rawName, 0) {
		return "", fmt.Errorf("archive entry contains NUL byte")
	}
	slashed := strings.ReplaceAll(rawName, "\\", "/")
	if strings.HasPrefix(slashed, "/") {
		return "", fmt.Errorf("archive entry %q uses absolute path", rawName)
	}
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("archive entry %q contains path traversal ('..')", rawName)
		}
	}
	cleaned := filepath.ToSlash(filepath.Clean(slashed))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("archive entry %q escapes extraction root", rawName)
	}
	return cleaned, nil
}

func extractZipSafe(raw []byte, destDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return fmt.Errorf("invalid zip archive: %w", err)
	}
	var totalBytes int64
	var fileCount int

	for _, f := range zr.File {
		cleanSlash, err := sanitizeArchiveEntryPath(f.Name)
		if err != nil {
			return err
		}
		if shouldSkipArchiveEntry(cleanSlash) {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive entry %q is a symlink (disallowed for safety)", f.Name)
		}

		target := filepath.Join(destDir, filepath.FromSlash(cleanSlash))
		if !isPathWithin(destDir, target) {
			return fmt.Errorf("archive entry %q escapes destination", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}

		fileCount++
		if fileCount > maxAssetExtractedFiles {
			return fmt.Errorf("archive exceeds max file count (%d)", maxAssetExtractedFiles)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		remaining := maxAssetExtractedBytes - totalBytes
		n, copyErr := io.Copy(out, io.LimitReader(rc, remaining+1))
		closeOutErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeOutErr != nil {
			return closeOutErr
		}
		totalBytes += n
		if totalBytes > maxAssetExtractedBytes {
			return fmt.Errorf("extracted archive exceeds %d MB limit", maxAssetExtractedBytes>>20)
		}
	}
	return nil
}

func extractTarSafe(r io.Reader, destDir string) error {
	tr := tar.NewReader(r)
	var totalBytes int64
	var fileCount int

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid tar archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		cleanSlash, err := sanitizeArchiveEntryPath(hdr.Name)
		if err != nil {
			return err
		}
		if shouldSkipArchiveEntry(cleanSlash) {
			continue
		}

		target := filepath.Join(destDir, filepath.FromSlash(cleanSlash))
		if !isPathWithin(destDir, target) {
			return fmt.Errorf("archive entry %q escapes destination", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			fileCount++
			if fileCount > maxAssetExtractedFiles {
				return fmt.Errorf("archive exceeds max file count (%d)", maxAssetExtractedFiles)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := fs.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			remaining := maxAssetExtractedBytes - totalBytes
			n, copyErr := io.Copy(out, io.LimitReader(tr, remaining+1))
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalBytes += n
			if totalBytes > maxAssetExtractedBytes {
				return fmt.Errorf("extracted archive exceeds %d MB limit", maxAssetExtractedBytes>>20)
			}
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("archive entry %q is a link/symlink (disallowed for safety)", hdr.Name)
		}
	}
	return nil
}

// unwrapSingleTopDir descends into a single top-level wrapper folder when an archive
// wraps everything inside one directory (standard macOS/Linux folder zip behavior),
// unless that directory itself is a well-known PrismBench root folder (adapters/benchmarks).
func unwrapSingleTopDir(root string) string {
	cur := root
	for range 2 {
		entries, err := os.ReadDir(cur)
		if err != nil {
			break
		}
		var visible []os.DirEntry
		for _, e := range entries {
			if e.Name() == "__MACOSX" || e.Name() == ".DS_Store" || strings.HasPrefix(e.Name(), "._") {
				continue
			}
			visible = append(visible, e)
		}
		if len(visible) != 1 || !visible[0].IsDir() {
			break
		}
		name := strings.ToLower(visible[0].Name())
		if name == "adapters" || name == "benchmarks" || name == "examples" {
			break
		}
		next := filepath.Join(cur, visible[0].Name())
		// If next contains task.toml directly, keep cur as next (single benchmark folder)
		// If next contains SKILL.md directly, keep cur as next
		cur = next
	}
	return cur
}

func findHarborBenchmarkDirs(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		if _, err := os.Stat(filepath.Join(p, "task.toml")); err == nil {
			found = append(found, p)
			return filepath.SkipDir
		}
		return nil
	})
	sort.Strings(found)
	return found, err
}

func findDeclarativeYAMLFiles(root string, benchDirs []string) []string {
	var found []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			for _, b := range benchDirs {
				if p == b {
					return filepath.SkipDir
				}
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == ".yaml" || ext == ".yml" {
			found = append(found, p)
		}
		return nil
	})
	sort.Strings(found)
	return found
}

func findSkillDirs(root string) []string {
	var found []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if !d.IsDir() && strings.EqualFold(d.Name(), "SKILL.md") {
			found = append(found, filepath.Dir(p))
		}
		return nil
	})
	sort.Strings(found)
	return found
}

func copyDirClean(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		info, err := d.Info()
		mode := fs.FileMode(0o644)
		if err == nil && info.Mode().Perm() != 0 {
			mode = info.Mode().Perm()
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

// Helper for JSON validation in handleCreateAsset / handleUpdateAsset
func normalizeDeclarativeAsset(asset *domain.Asset) error {
	asset.Kind = strings.ToLower(strings.TrimSpace(asset.Kind))
	asset.ID = strings.ToLower(strings.TrimSpace(asset.ID))
	if asset.Kind == "" || asset.ID == "" {
		return fmt.Errorf("asset kind and id are required")
	}
	if !validAssetIDRe.MatchString(asset.ID) {
		return fmt.Errorf("invalid asset id %q (must match ^[a-z0-9][a-z0-9._-]*$)", asset.ID)
	}
	asset.Name = strings.TrimSpace(asset.Name)
	if asset.Name == "" {
		asset.Name = asset.ID
	}
	asset.Description = strings.TrimSpace(asset.Description)
	asset.Tags = cleanTags(asset.Tags)
	if asset.Spec == nil {
		asset.Spec = map[string]any{}
	}
	// Validate spec is JSON-roundtrippable cleanly
	if _, err := json.Marshal(asset.Spec); err != nil {
		return fmt.Errorf("invalid spec: %w", err)
	}
	return nil
}
