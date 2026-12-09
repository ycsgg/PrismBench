package runtime

import (
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
)

const maxInlineTextBytes = 64 * 1024

type deliverableItemSpec struct {
	Name string
	Kind string
	Path string
	Root string
}

// CollectDeliverables copies declared (from benchmark prism.toml `[deliverables]`) or
// auto-detected deliverables from `<workspaceDir>` / `<logsDir>` into `<trialDir>/deliverables/`
// so they can be previewed safely via `/previews/{trial_id}/...` and compared in the Blind Arena.
func CollectDeliverables(
	trialDir string,
	workspaceDir string,
	logsDir string,
	jobID string,
	trialID string,
	benchAsset *domain.Asset,
) ([]domain.Deliverable, error) {
	delivRoot := filepath.Join(trialDir, "deliverables")
	if err := os.MkdirAll(delivRoot, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir deliverables dir: %w", err)
	}

	specs := extractDeliverableSpecs(benchAsset)
	var collected []domain.Deliverable
	now := time.Now().UTC()

	if len(specs) > 0 {
		for _, item := range specs {
			relPath := cleanRelDeliverablePath(item.Path)
			if relPath == "" {
				continue
			}
			srcEntry := filepath.Join(workspaceDir, filepath.FromSlash(relPath))
			info, err := os.Stat(srcEntry)
			if err != nil {
				continue
			}

			// For web_preview, copy root directory tree (or parent dir of path) so sibling CSS/JS/images load in iframe!
			if item.Kind == "web_preview" {
				srcRootRel := cleanRelDeliverablePath(item.Root)
				if srcRootRel == "" {
					parent := filepath.ToSlash(filepath.Dir(relPath))
					if parent == "." {
						srcRootRel = ""
					} else {
						srcRootRel = parent
					}
				}
				srcRoot := workspaceDir
				if srcRootRel != "" {
					srcRoot = filepath.Join(workspaceDir, filepath.FromSlash(srcRootRel))
				}
				dstRoot := delivRoot
				if srcRootRel != "" {
					dstRoot = filepath.Join(delivRoot, filepath.FromSlash(srcRootRel))
				}
				_ = copyDirTree(srcRoot, dstRoot)
			} else if info.IsDir() {
				_ = copyDirTree(srcEntry, filepath.Join(delivRoot, filepath.FromSlash(relPath)))
			} else {
				_ = copySingleFile(srcEntry, filepath.Join(delivRoot, filepath.FromSlash(relPath)))
			}

			dstEntry := filepath.Join(delivRoot, filepath.FromSlash(relPath))
			dstInfo, statErr := os.Stat(dstEntry)
			if statErr != nil || dstInfo.IsDir() {
				continue
			}
			name := item.Name
			if name == "" {
				name = filepath.Base(relPath)
			}
			collected = append(collected, buildDeliverableRecord(jobID, trialID, name, item.Kind, relPath, dstEntry, dstInfo.Size(), now))
		}
	} else {
		// Fallback discovery when `[deliverables]` is not declared in prism.toml
		if info, err := os.Stat(filepath.Join(workspaceDir, "index.html")); err == nil && !info.IsDir() {
			_ = copyDirTree(workspaceDir, delivRoot)
			dst := filepath.Join(delivRoot, "index.html")
			if dInfo, derr := os.Stat(dst); derr == nil {
				collected = append(collected, buildDeliverableRecord(jobID, trialID, "index.html", "web_preview", "index.html", dst, dInfo.Size(), now))
			}
		}
		for _, mdName := range []string{"output.md", "report.md"} {
			src := filepath.Join(workspaceDir, mdName)
			if info, err := os.Stat(src); err == nil && !info.IsDir() {
				dst := filepath.Join(delivRoot, mdName)
				if copySingleFile(src, dst) == nil {
					collected = append(collected, buildDeliverableRecord(jobID, trialID, mdName, "markdown", mdName, dst, info.Size(), now))
				}
			}
		}
	}

	// Always attach non-empty harness stdout log as agent_output.txt if present
	for _, logName := range []string{"harness_stdout.log", "harness.log"} {
		srcLog := filepath.Join(logsDir, logName)
		if info, err := os.Stat(srcLog); err == nil && !info.IsDir() && info.Size() > 0 {
			dst := filepath.Join(delivRoot, "agent_output.txt")
			if copySingleFile(srcLog, dst) == nil {
				collected = append(collected, buildDeliverableRecord(jobID, trialID, "agent_output.txt", "text", "agent_output.txt", dst, info.Size(), now))
			}
			break
		}
	}

	return collected, nil
}

func extractDeliverableSpecs(benchAsset *domain.Asset) []deliverableItemSpec {
	if benchAsset == nil || benchAsset.Spec == nil {
		return nil
	}
	prismTOML, ok := asMap(benchAsset.Spec["prism_toml"])
	if !ok {
		return nil
	}
	delivMap, ok := asMap(prismTOML["deliverables"])
	if !ok {
		return nil
	}
	rawItems, ok := delivMap["items"].([]any)
	if !ok {
		return nil
	}
	var out []deliverableItemSpec
	for _, raw := range rawItems {
		m, ok := asMap(raw)
		if !ok {
			continue
		}
		p := strings.TrimSpace(getString(m, "path"))
		if p == "" {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(getString(m, "kind")))
		if kind == "" {
			kind = inferDeliverableKind(p)
		}
		out = append(out, deliverableItemSpec{
			Name: strings.TrimSpace(getString(m, "name")),
			Kind: kind,
			Path: p,
			Root: strings.TrimSpace(getString(m, "root")),
		})
	}
	return out
}

func buildDeliverableRecord(jobID, trialID, name, kind, relPath, hostPath string, size int64, now time.Time) domain.Deliverable {
	relSlash := filepath.ToSlash(relPath)
	mimeType := detectMIME(hostPath, kind)
	inlineText := ""
	if isInlineTextKind(kind) && size > 0 && size <= maxInlineTextBytes {
		if b, err := os.ReadFile(hostPath); err == nil {
			inlineText = string(b)
		}
	}
	return domain.Deliverable{
		ID:         "dlv_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		TrialID:    trialID,
		JobID:      jobID,
		Name:       name,
		Kind:       kind,
		Path:       relSlash,
		MIME:       mimeType,
		SizeBytes:  size,
		PreviewURL: "/previews/" + trialID + "/" + relSlash,
		InlineText: inlineText,
		CreatedAt:  now,
	}
}

func inferDeliverableKind(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html", ".htm":
		return "web_preview"
	case ".md", ".markdown":
		return "markdown"
	case ".txt", ".log":
		return "text"
	case ".diff", ".patch":
		return "diff"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return "image"
	case ".go", ".py", ".js", ".ts", ".tsx", ".jsx", ".rs", ".c", ".cpp", ".h", ".css", ".json", ".yaml", ".yml", ".toml", ".sh":
		return "code"
	default:
		return "file"
	}
}

func isInlineTextKind(kind string) bool {
	switch kind {
	case "text", "markdown", "code", "diff":
		return true
	default:
		return false
	}
}

func detectMIME(path, kind string) string {
	if ext := filepath.Ext(path); ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	switch kind {
	case "web_preview":
		return "text/html; charset=utf-8"
	case "markdown":
		return "text/markdown; charset=utf-8"
	case "text", "code", "diff":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func cleanRelDeliverablePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(p))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return cleaned
}

func copySingleFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func copyDirTree(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil || rel == "." {
			return nil
		}
		// Skip hidden VCS/internal dirs and symlinks
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstRoot, rel), 0o755)
		}
		return copySingleFile(path, filepath.Join(dstRoot, rel))
	})
}
