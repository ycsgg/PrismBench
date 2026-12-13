package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/prismbench/prismbench/internal/domain"
)

const (
	assetFileDefaultMaxDepth  = 4
	assetFileMaxAllowedDepth  = 8
	assetFileDefaultListLimit = 200
	assetFileMaxListLimit     = 500

	assetFileDefaultLineSpan = 250
	assetFileMaxLineSpan     = 400
	assetFileMaxOutputBytes  = 32 * 1024       // 32 KiB per read_asset_file response
	assetFileMaxScanBytes    = 4 * 1024 * 1024 // 4 MiB max text scan ceiling
	assetFileMaxHashBytes    = 16 * 1024 * 1024
)

var yamlAPIKeyLineRe = regexp.MustCompile(`(?im)^(\s*["']?api_key["']?\s*:\s*)(.+)$`)

type assetBackingMount struct {
	Prefix            string // "" for root directory; "corpus", "skills/foo", or "<file>.yaml"
	HostPath          string // resolved real path inside workspace
	IsDir             bool
	RedactYAMLSecrets bool
}

type assetBackingRoot struct {
	RootType string // "directory" | "file" | "virtual"
	Mounts   []assetBackingMount
	EvalWS   string
}

type assetFileListEntry struct {
	Path         string `json:"path"`
	IsDir        bool   `json:"is_dir"`
	SizeBytes    int64  `json:"size_bytes,omitempty"`
	IsTextLikely *bool  `json:"is_text_likely,omitempty"`
}

func (s *Server) buildAssetFileTools() []assistantToolSpec {
	return []assistantToolSpec{
		{
			Name:        "list_asset_files",
			Source:      "prismbench",
			Category:    "read",
			Description: "List read-only backing files on disk for any registered non-model PrismBench asset (e.g., benchmark task directory with instructions/tests/solutions/Dockerfiles/attachments, context corpus/skills directories, or harness/prompt/toolset/net_profile/mcp YAML definitions). Always call this before read_asset_file to discover exact relative paths.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"kind", "id"},
				"properties": map[string]any{
					"kind": map[string]any{
						"type":        "string",
						"description": "Asset kind: benchmark, context, harness, harness_preset, prompt, toolset, mcp, net_profile (model is blocked; use get_asset for models).",
					},
					"id": map[string]any{
						"type":        "string",
						"description": "Exact asset ID.",
					},
					"subdir": map[string]any{
						"type":        "string",
						"description": "Optional relative subdirectory inside the asset root to list (default: root).",
					},
					"max_depth": map[string]any{
						"type":        "integer",
						"description": "Maximum traversal depth (1..8, default 4).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum entries to return (1..500, default 200).",
					},
				},
			},
			Handler: s.toolListAssetFiles,
		},
		{
			Name:        "read_asset_file",
			Source:      "prismbench",
			Category:    "read",
			Description: "Read a line-bounded, read-only slice of a text backing file belonging to a registered non-model PrismBench asset (e.g., benchmark instruction.md, solution/solve.sh, tests/test.sh, environment/Dockerfile, context corpus/skills files, or adapter YAML). Automatically detects binary files and returns metadata instead of raw bytes. Output is capped at 400 lines / 32 KiB per call; paginate with start_line and end_line for larger files.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"kind", "id"},
				"properties": map[string]any{
					"kind": map[string]any{
						"type":        "string",
						"description": "Asset kind: benchmark, context, harness, harness_preset, prompt, toolset, mcp, net_profile (model is blocked).",
					},
					"id": map[string]any{
						"type":        "string",
						"description": "Exact asset ID.",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "Relative POSIX path returned by list_asset_files. May be omitted for single-file YAML assets.",
					},
					"start_line": map[string]any{
						"type":        "integer",
						"description": "1-indexed start line (default 1).",
					},
					"end_line": map[string]any{
						"type":        "integer",
						"description": "1-indexed inclusive end line (default start_line + 249, max 400 lines per call).",
					},
				},
			},
			Handler: s.toolReadAssetFile,
		},
	}
}

func (s *Server) resolveAssetBackingRoot(asset *domain.Asset) (*assetBackingRoot, error) {
	if asset == nil {
		return nil, fmt.Errorf("asset is nil")
	}
	if strings.EqualFold(strings.TrimSpace(asset.Kind), domain.AssetKindModel) {
		return nil, fmt.Errorf("direct file access is disabled for model assets to protect credentials; use get_asset(kind=\"model\", id=%q) for the redacted specification", asset.ID)
	}
	if strings.TrimSpace(s.workspaceDir) == "" {
		return nil, fmt.Errorf("workspace directory is not configured on this server")
	}

	absWS, err := filepath.Abs(s.workspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace dir: %w", err)
	}
	evalWS := absWS
	if resolved, err := filepath.EvalSymlinks(absWS); err == nil {
		evalWS = resolved
	}
	modelsDir := filepath.Join(evalWS, "adapters", "models")

	resolvePath := func(raw string) (string, os.FileInfo, bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.ContainsRune(raw, 0) {
			return "", nil, false
		}
		candidate := filepath.FromSlash(raw)
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(absWS, candidate)
		}
		candidate = filepath.Clean(candidate)
		if !isPathWithin(absWS, candidate) {
			return "", nil, false
		}
		realPath, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", nil, false
		}
		if !isPathWithin(evalWS, realPath) {
			return "", nil, false
		}
		// Never allow any asset pointer to resolve into adapters/models/
		if isPathWithin(modelsDir, realPath) {
			return "", nil, false
		}
		info, err := os.Stat(realPath)
		if err != nil {
			return "", nil, false
		}
		return realPath, info, true
	}

	// Primary backing path: asset.SourcePath, with benchmark fallback to spec.task_dir.
	primaryPath := strings.TrimSpace(asset.SourcePath)
	if primaryPath == "" && strings.EqualFold(asset.Kind, domain.AssetKindBenchmark) && asset.Spec != nil {
		if td, ok := asset.Spec["task_dir"].(string); ok {
			primaryPath = strings.TrimSpace(td)
		}
	}

	var mounts []assetBackingMount
	var primaryInfo os.FileInfo
	var primaryReal string
	hasPrimary := false
	if primaryPath != "" {
		if realPath, info, ok := resolvePath(primaryPath); ok {
			primaryReal = realPath
			primaryInfo = info
			hasPrimary = true
		}
	}

	// Case 1: Primary backing path is a directory (e.g. Harbor benchmark task dir).
	if hasPrimary && primaryInfo.IsDir() {
		return &assetBackingRoot{
			RootType: "directory",
			EvalWS:   evalWS,
			Mounts: []assetBackingMount{
				{
					Prefix:            "",
					HostPath:          primaryReal,
					IsDir:             true,
					RedactYAMLSecrets: false,
				},
			},
		}, nil
	}

	// Case 2: Declarative YAML file (and optional companion directories for context assets).
	if hasPrimary && !primaryInfo.IsDir() {
		mounts = append(mounts, assetBackingMount{
			Prefix:            filepath.Base(primaryReal),
			HostPath:          primaryReal,
			IsDir:             false,
			RedactYAMLSecrets: true,
		})
	}

	// For context assets, also expose workspace-local corpus & host skill directories/files.
	if strings.EqualFold(asset.Kind, domain.AssetKindContext) {
		corpusDirRaw := ""
		if asset.Spec != nil {
			if sd, ok := asset.Spec["source_dir"].(string); ok && strings.TrimSpace(sd) != "" {
				corpusDirRaw = strings.TrimSpace(sd)
			}
			if corpusMap, ok := asset.Spec["corpus"].(map[string]any); ok {
				if sd, ok := corpusMap["source_dir"].(string); ok && strings.TrimSpace(sd) != "" {
					corpusDirRaw = strings.TrimSpace(sd)
				}
			}
		}
		if corpusDirRaw == "" && strings.TrimSpace(asset.ID) != "" {
			// Uploaded context bundles live at <workspace>/contexts/<id>
			defaultBundle := filepath.Join("contexts", asset.ID)
			if _, info, ok := resolvePath(defaultBundle); ok && info.IsDir() {
				corpusDirRaw = defaultBundle
			}
		}
		if corpusDirRaw != "" {
			if realDir, info, ok := resolvePath(corpusDirRaw); ok && info.IsDir() {
				mounts = append(mounts, assetBackingMount{
					Prefix:            "corpus",
					HostPath:          realDir,
					IsDir:             true,
					RedactYAMLSecrets: false,
				})
			}
		}

		if asset.Spec != nil {
			var skillPaths []string
			switch rawSkills := asset.Spec["skills"].(type) {
			case []any:
				for _, item := range rawSkills {
					if sp, ok := item.(string); ok && strings.TrimSpace(sp) != "" {
						skillPaths = append(skillPaths, strings.TrimSpace(sp))
					}
				}
			case []string:
				for _, sp := range rawSkills {
					if strings.TrimSpace(sp) != "" {
						skillPaths = append(skillPaths, strings.TrimSpace(sp))
					}
				}
			}
			usedSkillNames := map[string]int{}
			for _, sp := range skillPaths {
				realSkill, info, ok := resolvePath(sp)
				if !ok {
					continue
				}
				base := filepath.Base(realSkill)
				if base == "" || base == "." || base == "/" {
					continue
				}
				if count := usedSkillNames[base]; count > 0 {
					usedSkillNames[base] = count + 1
					base = fmt.Sprintf("%s-%d", base, count+1)
				} else {
					usedSkillNames[base] = 1
				}
				mounts = append(mounts, assetBackingMount{
					Prefix:            path.Join("skills", base),
					HostPath:          realSkill,
					IsDir:             info.IsDir(),
					RedactYAMLSecrets: false,
				})
			}
		}
	}

	if len(mounts) == 0 {
		return nil, fmt.Errorf("asset %s/%s has no backing files on disk within the workspace", asset.Kind, asset.ID)
	}

	rootType := "virtual"
	if len(mounts) == 1 && !mounts[0].IsDir {
		rootType = "file"
	}
	return &assetBackingRoot{
		RootType: rootType,
		EvalWS:   evalWS,
		Mounts:   mounts,
	}, nil
}

func cleanRelativeVirtualPath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "." {
		return "", nil
	}
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("invalid path: contains NUL byte")
	}
	// Reject Windows drive prefixes or leading slashes before normalization.
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "\\") || (len(s) >= 2 && s[1] == ':') {
		return "", fmt.Errorf("invalid path %q: must be relative to asset root", raw)
	}
	normalized := strings.ReplaceAll(s, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid path %q: path traversal ('..') is not allowed", raw)
		}
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("invalid path %q: .git internals are not accessible", raw)
		}
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid path %q: escapes asset root", raw)
	}
	return cleaned, nil
}

func (s *Server) toolListAssetFiles(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Kind     string `json:"kind"`
		ID       string `json:"id"`
		Subdir   string `json:"subdir"`
		MaxDepth int    `json:"max_depth"`
		Limit    int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	kind := strings.TrimSpace(args.Kind)
	id := strings.TrimSpace(args.ID)
	if kind == "" || id == "" {
		return errToolResult("kind and id are required")
	}
	if strings.EqualFold(kind, domain.AssetKindModel) {
		return errToolResult(fmt.Sprintf("direct file access is disabled for model assets to protect credentials; use get_asset(kind=\"model\", id=%q)", id))
	}

	asset, err := s.store.GetAsset(ctx, kind, id)
	if err != nil {
		return errToolResult("get asset: " + err.Error())
	}
	if asset == nil {
		return errToolResult(fmt.Sprintf("asset %s/%s not found", kind, id))
	}

	root, err := s.resolveAssetBackingRoot(asset)
	if err != nil {
		return errToolResult(err.Error())
	}

	subdir, err := cleanRelativeVirtualPath(args.Subdir)
	if err != nil {
		return errToolResult(err.Error())
	}

	maxDepth := args.MaxDepth
	if maxDepth <= 0 {
		maxDepth = assetFileDefaultMaxDepth
	}
	if maxDepth > assetFileMaxAllowedDepth {
		maxDepth = assetFileMaxAllowedDepth
	}
	limit := args.Limit
	if limit <= 0 {
		limit = assetFileDefaultListLimit
	}
	if limit > assetFileMaxListLimit {
		limit = assetFileMaxListLimit
	}

	var entries []assetFileListEntry
	truncated := false
	matchedSubdir := subdir == ""

	addEntry := func(e assetFileListEntry) bool {
		if len(entries) >= limit {
			truncated = true
			return false
		}
		entries = append(entries, e)
		return true
	}

	walkMountDir := func(m assetBackingMount, startHostDir, baseVirtPath string) error {
		return filepath.WalkDir(startHostDir, func(curPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if curPath == startHostDir {
				return nil
			}
			name := d.Name()
			if strings.EqualFold(name, ".git") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			relFromStart, err := filepath.Rel(startHostDir, curPath)
			if err != nil {
				return nil
			}
			relPosix := filepath.ToSlash(relFromStart)
			depth := strings.Count(relPosix, "/") + 1
			if depth > maxDepth {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}

			// Verify symlink targets stay within both mount root and workspace.
			realPath, err := filepath.EvalSymlinks(curPath)
			if err != nil || !isPathWithin(m.HostPath, realPath) || !isPathWithin(root.EvalWS, realPath) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := os.Stat(realPath)
			if err != nil {
				return nil
			}

			virtPath := relPosix
			if baseVirtPath != "" {
				virtPath = path.Join(baseVirtPath, relPosix)
			}

			if info.IsDir() {
				if !addEntry(assetFileListEntry{Path: virtPath, IsDir: true}) {
					return fs.SkipAll
				}
				if depth == maxDepth {
					return filepath.SkipDir
				}
				return nil
			}

			isText := isLikelyTextFile(realPath, info.Size())
			if !addEntry(assetFileListEntry{
				Path:         virtPath,
				IsDir:        false,
				SizeBytes:    info.Size(),
				IsTextLikely: &isText,
			}) {
				return fs.SkipAll
			}
			return nil
		})
	}

	for _, m := range root.Mounts {
		if truncated {
			break
		}
		if !m.IsDir {
			if subdir == "" || subdir == m.Prefix || strings.HasPrefix(m.Prefix, subdir+"/") {
				if subdir != "" && m.Prefix == subdir {
					return errToolResult(fmt.Sprintf("%q is a file, not a directory; call read_asset_file instead", subdir))
				}
				matchedSubdir = true
				info, err := os.Stat(m.HostPath)
				if err != nil {
					continue
				}
				isText := true
				addEntry(assetFileListEntry{
					Path:         m.Prefix,
					IsDir:        false,
					SizeBytes:    info.Size(),
					IsTextLikely: &isText,
				})
			}
			continue
		}

		// Directory mount
		if subdir == "" {
			if m.Prefix != "" {
				if !addEntry(assetFileListEntry{Path: m.Prefix, IsDir: true}) {
					break
				}
			}
			_ = walkMountDir(m, m.HostPath, m.Prefix)
			continue
		}

		if m.Prefix == "" {
			target := filepath.Join(m.HostPath, filepath.FromSlash(subdir))
			if !isPathWithin(m.HostPath, target) {
				return errToolResult(fmt.Sprintf("subdir %q escapes asset root", args.Subdir))
			}
			realTarget, err := filepath.EvalSymlinks(target)
			if err != nil || !isPathWithin(m.HostPath, realTarget) || !isPathWithin(root.EvalWS, realTarget) {
				continue
			}
			info, err := os.Stat(realTarget)
			if err != nil {
				continue
			}
			if !info.IsDir() {
				return errToolResult(fmt.Sprintf("%q is a file, not a directory; call read_asset_file instead", subdir))
			}
			matchedSubdir = true
			_ = walkMountDir(m, realTarget, subdir)
			continue
		}

		if subdir == m.Prefix {
			matchedSubdir = true
			_ = walkMountDir(m, m.HostPath, m.Prefix)
		} else if strings.HasPrefix(subdir, m.Prefix+"/") {
			subRel := strings.TrimPrefix(subdir, m.Prefix+"/")
			target := filepath.Join(m.HostPath, filepath.FromSlash(subRel))
			if !isPathWithin(m.HostPath, target) {
				return errToolResult(fmt.Sprintf("subdir %q escapes asset root", args.Subdir))
			}
			realTarget, err := filepath.EvalSymlinks(target)
			if err != nil || !isPathWithin(m.HostPath, realTarget) || !isPathWithin(root.EvalWS, realTarget) {
				continue
			}
			info, err := os.Stat(realTarget)
			if err != nil {
				continue
			}
			if !info.IsDir() {
				return errToolResult(fmt.Sprintf("%q is a file, not a directory; call read_asset_file instead", subdir))
			}
			matchedSubdir = true
			_ = walkMountDir(m, realTarget, subdir)
		} else if strings.HasPrefix(m.Prefix, subdir+"/") {
			matchedSubdir = true
			if !addEntry(assetFileListEntry{Path: m.Prefix, IsDir: true}) {
				break
			}
			_ = walkMountDir(m, m.HostPath, m.Prefix)
		}
	}

	if !matchedSubdir {
		return errToolResult(fmt.Sprintf("subdir %q not found in asset %s/%s", subdir, kind, id))
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	return okToolResult(map[string]any{
		"kind":          asset.Kind,
		"id":            asset.ID,
		"root_type":     root.RootType,
		"subdir":        subdir,
		"total_entries": len(entries),
		"truncated":     truncated,
		"entries":       entries,
	}, fmt.Sprintf("%s/%s: %d entries", asset.Kind, asset.ID, len(entries)))
}

func (s *Server) toolReadAssetFile(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Kind      string `json:"kind"`
		ID        string `json:"id"`
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	kind := strings.TrimSpace(args.Kind)
	id := strings.TrimSpace(args.ID)
	if kind == "" || id == "" {
		return errToolResult("kind and id are required")
	}
	if strings.EqualFold(kind, domain.AssetKindModel) {
		return errToolResult(fmt.Sprintf("direct file access is disabled for model assets to protect credentials; use get_asset(kind=\"model\", id=%q)", id))
	}

	asset, err := s.store.GetAsset(ctx, kind, id)
	if err != nil {
		return errToolResult("get asset: " + err.Error())
	}
	if asset == nil {
		return errToolResult(fmt.Sprintf("asset %s/%s not found", kind, id))
	}

	root, err := s.resolveAssetBackingRoot(asset)
	if err != nil {
		return errToolResult(err.Error())
	}

	relPath, err := cleanRelativeVirtualPath(args.Path)
	if err != nil {
		return errToolResult(err.Error())
	}
	if relPath == "" {
		if root.RootType == "file" && len(root.Mounts) == 1 {
			relPath = root.Mounts[0].Prefix
		} else {
			return errToolResult("path is required for directory-backed assets; call list_asset_files first")
		}
	}

	hostPath, redactYAML, err := resolveVirtualFileInRoot(root, relPath)
	if err != nil {
		return errToolResult(err.Error())
	}

	info, err := os.Stat(hostPath)
	if err != nil {
		return errToolResult(fmt.Sprintf("stat %q: %v", relPath, err))
	}
	if info.IsDir() {
		return errToolResult(fmt.Sprintf("%q is a directory; call list_asset_files(kind=%q, id=%q, subdir=%q) instead", relPath, kind, id, relPath))
	}

	f, err := os.Open(hostPath)
	if err != nil {
		return errToolResult(fmt.Sprintf("open %q: %v", relPath, err))
	}
	defer f.Close()

	// Sniff first 8 KiB for binary detection.
	sniffBuf := make([]byte, 8192)
	n, readErr := f.Read(sniffBuf)
	if readErr != nil && readErr != io.EOF {
		return errToolResult(fmt.Sprintf("read %q: %v", relPath, readErr))
	}
	sniff := sniffBuf[:n]
	if isBinarySample(sniff) {
		meta := map[string]any{
			"kind":         asset.Kind,
			"id":           asset.ID,
			"path":         relPath,
			"is_binary":    true,
			"size_bytes":   info.Size(),
			"content_type": http.DetectContentType(sniff),
			"note":         "Binary file cannot be displayed as text.",
		}
		if info.Size() <= assetFileMaxHashBytes {
			if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
				h := sha256.New()
				if _, copyErr := io.Copy(h, io.LimitReader(f, assetFileMaxHashBytes)); copyErr == nil {
					meta["sha256"] = hex.EncodeToString(h.Sum(nil))
				}
			}
		}
		return okToolResult(meta, fmt.Sprintf("%s (binary, %d bytes)", relPath, info.Size()))
	}

	// Rewind and read bounded text up to assetFileMaxScanBytes.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return errToolResult(fmt.Sprintf("seek %q: %v", relPath, err))
	}
	limited := io.LimitReader(f, assetFileMaxScanBytes+1)
	rawBytes, err := io.ReadAll(limited)
	if err != nil {
		return errToolResult(fmt.Sprintf("read %q: %v", relPath, err))
	}
	fileScanCapped := false
	if len(rawBytes) > assetFileMaxScanBytes {
		rawBytes = rawBytes[:assetFileMaxScanBytes]
		fileScanCapped = true
	}

	text := string(rawBytes)
	if redactYAML {
		text = redactYAMLSecrets(text)
	}

	lines := splitLinesPreserveEmpty(text)
	totalLines := len(lines)

	startLine := args.StartLine
	if startLine <= 0 {
		startLine = 1
	}
	endLine := args.EndLine
	if endLine <= 0 {
		endLine = startLine + assetFileDefaultLineSpan - 1
	}
	if endLine < startLine {
		endLine = startLine
	}
	if endLine-startLine+1 > assetFileMaxLineSpan {
		endLine = startLine + assetFileMaxLineSpan - 1
	}

	if totalLines == 0 {
		return okToolResult(map[string]any{
			"kind":        asset.Kind,
			"id":          asset.ID,
			"path":        relPath,
			"is_binary":   false,
			"size_bytes":  info.Size(),
			"total_lines": 0,
			"start_line":  1,
			"end_line":    0,
			"truncated":   false,
			"content":     "",
		}, fmt.Sprintf("%s (empty)", relPath))
	}

	if startLine > totalLines {
		return errToolResult(fmt.Sprintf("start_line %d exceeds file length (%d lines)", startLine, totalLines))
	}
	if endLine > totalLines {
		endLine = totalLines
	}

	var out strings.Builder
	actualEnd := startLine - 1
	bytesCapped := false
	for ln := startLine; ln <= endLine; ln++ {
		line := lines[ln-1]
		addLen := len(line)
		if actualEnd >= startLine {
			addLen++ // newline separator
		}
		if out.Len()+addLen > assetFileMaxOutputBytes {
			if out.Len() == 0 {
				// Even a single line exceeds output cap: truncate cleanly on UTF-8 boundary.
				out.WriteString(truncateUTF8Bytes(line, assetFileMaxOutputBytes))
				actualEnd = ln
			}
			bytesCapped = true
			break
		}
		if actualEnd >= startLine {
			out.WriteByte('\n')
		}
		out.WriteString(line)
		actualEnd = ln
	}

	truncated := actualEnd < totalLines || bytesCapped || fileScanCapped
	payload := map[string]any{
		"kind":        asset.Kind,
		"id":          asset.ID,
		"path":        relPath,
		"is_binary":   false,
		"size_bytes":  info.Size(),
		"total_lines": totalLines,
		"start_line":  startLine,
		"end_line":    actualEnd,
		"truncated":   truncated,
		"content":     out.String(),
	}
	if fileScanCapped {
		payload["note"] = fmt.Sprintf("File exceeds %d MiB scan limit; only the first %d MiB were indexed.", assetFileMaxScanBytes/(1024*1024), assetFileMaxScanBytes/(1024*1024))
	}
	return okToolResult(payload, fmt.Sprintf("%s L%d-%d/%d", relPath, startLine, actualEnd, totalLines))
}

func resolveVirtualFileInRoot(root *assetBackingRoot, relPath string) (string, bool, error) {
	for _, m := range root.Mounts {
		if !m.IsDir {
			if relPath == m.Prefix {
				return m.HostPath, m.RedactYAMLSecrets, nil
			}
			continue
		}

		subRel := ""
		if m.Prefix == "" {
			subRel = relPath
		} else if relPath == m.Prefix {
			return m.HostPath, m.RedactYAMLSecrets, nil
		} else if strings.HasPrefix(relPath, m.Prefix+"/") {
			subRel = strings.TrimPrefix(relPath, m.Prefix+"/")
		} else {
			continue
		}

		candidate := filepath.Join(m.HostPath, filepath.FromSlash(subRel))
		if !isPathWithin(m.HostPath, candidate) {
			return "", false, fmt.Errorf("path %q escapes asset root", relPath)
		}
		realPath, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			if os.IsNotExist(err) {
				return "", false, fmt.Errorf("file %q not found", relPath)
			}
			return "", false, fmt.Errorf("resolve %q: %w", relPath, err)
		}
		if !isPathWithin(m.HostPath, realPath) || !isPathWithin(root.EvalWS, realPath) {
			return "", false, fmt.Errorf("path %q escapes asset root via symlink", relPath)
		}
		return realPath, m.RedactYAMLSecrets, nil
	}
	return "", false, fmt.Errorf("file %q not found in asset", relPath)
}

func redactYAMLSecrets(text string) string {
	return yamlAPIKeyLineRe.ReplaceAllString(text, `${1}"***"`)
}

func isBinarySample(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	// Trim up to 3 trailing bytes in case the 8 KiB read split a multi-byte UTF-8 rune.
	trimmed := sample
	for i := 0; i < 3 && len(trimmed) > 0 && !utf8.Valid(trimmed); i++ {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if !utf8.Valid(trimmed) {
		return true
	}
	// Count non-printable control characters (excluding \t, \n, \r, \f, \v).
	ctrl := 0
	for _, b := range trimmed {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' && b != '\v' {
			ctrl++
		}
	}
	return len(trimmed) > 0 && float64(ctrl)/float64(len(trimmed)) > 0.15
}

func isLikelyTextFile(filePath string, size int64) bool {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".pdf",
		".zip", ".gz", ".tgz", ".bz2", ".xz", ".7z", ".rar", ".tar",
		".so", ".dylib", ".dll", ".exe", ".o", ".a", ".elf", ".bin", ".pyc", ".class", ".wasm",
		".mp3", ".mp4", ".wav", ".ogg", ".avi", ".mov", ".ttf", ".otf", ".woff", ".woff2", ".db", ".sqlite", ".sqlite3":
		return false
	case ".txt", ".md", ".markdown", ".toml", ".yaml", ".yml", ".json", ".jsonl",
		".py", ".go", ".rs", ".c", ".h", ".cpp", ".hpp", ".cc", ".js", ".ts", ".tsx", ".jsx",
		".sh", ".bash", ".zsh", ".ps1", ".rb", ".pl", ".php", ".java", ".kt", ".swift",
		".html", ".htm", ".css", ".scss", ".xml", ".svg", ".sql", ".csv", ".tsv", ".ini", ".cfg", ".conf", ".sage":
		return true
	}
	if size == 0 {
		return true
	}
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	return !isBinarySample(buf[:n])
}

func splitLinesPreserveEmpty(text string) []string {
	if text == "" {
		return nil
	}
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(text))
	// Allow long single lines up to assetFileMaxScanBytes
	sc.Buffer(make([]byte, 0, 64*1024), assetFileMaxScanBytes+1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	out := s[:maxBytes]
	for len(out) > 0 && !utf8.ValidString(out) {
		out = out[:len(out)-1]
	}
	return out
}

func sanitizeSpecRecursive(v any) any {
	switch m := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(m))
		for k, val := range m {
			if strings.EqualFold(k, "api_key") {
				cp[k] = "***"
			} else {
				cp[k] = sanitizeSpecRecursive(val)
			}
		}
		return cp
	case []any:
		cp := make([]any, len(m))
		for i, item := range m {
			cp[i] = sanitizeSpecRecursive(item)
		}
		return cp
	default:
		return v
	}
}
