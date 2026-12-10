package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

const (
	// DefaultCompactMaxFileBytes is the maximum size of a single retained file in workspace/ under compact policy (10 MiB).
	DefaultCompactMaxFileBytes int64 = 10 << 20
	// SeedManifestMinFileBytes is the minimum file size recorded in .prism_seed_manifest.json (1 MiB).
	SeedManifestMinFileBytes int64 = 1 << 20
	// CompactArchiveMinBytes is the minimum size for archive files removed under compact policy (1 MiB).
	CompactArchiveMinBytes int64 = 1 << 20
	// MaxPrunedManifestEntries caps the number of removed_entries stored in .pruned_manifest.json.
	MaxPrunedManifestEntries = 200

	// SeedManifestFilename stores the inventory of large initial benchmark files recorded before harness launch.
	SeedManifestFilename = ".prism_seed_manifest.json"
	// PrunedManifestFilename stores the post-terminal retention pruning summary inside workspace/.
	PrunedManifestFilename = ".pruned_manifest.json"
)

// SeedFileEntry records one initial large benchmark file captured at workspace initialization.
type SeedFileEntry struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	ModTimeNS int64  `json:"mod_time_ns"`
	SHA256    string `json:"sha256,omitempty"`
}

// WorkspaceSeedManifest captures the initial large benchmark inputs seeded into workspace/.
type WorkspaceSeedManifest struct {
	RecordedAt   time.Time       `json:"recorded_at"`
	MinFileBytes int64           `json:"min_file_bytes"`
	Files        []SeedFileEntry `json:"files"`
}

// PrunedEntry describes a single file, symlink, or directory removed by workspace retention pruning.
type PrunedEntry struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`   // "file" | "dir" | "symlink"
	Reason    string `json:"reason"` // "unchanged_seed" | "ephemeral_dir" | "ephemeral_archive" | "oversized_file" | "deliverables_only" | "harness_state"
	SizeBytes int64  `json:"size_bytes"`
}

// PrunedManifest summarizes post-terminal workspace/ and harness-state/ cleanup written to workspace/.pruned_manifest.json.
type PrunedManifest struct {
	Policy            string        `json:"policy"`
	PrunedAt          time.Time     `json:"pruned_at"`
	RemovedCount      int           `json:"removed_count"`
	ReclaimedBytes    int64         `json:"reclaimed_bytes"`
	RemovedEntries    []PrunedEntry `json:"removed_entries"`
	TruncatedEntries  int           `json:"truncated_entries,omitempty"`
	HarnessStateBytes int64         `json:"harness_state_bytes,omitempty"`
}

// WorkspaceRetentionOptions customizes terminal retention pruning thresholds and clock.
type WorkspaceRetentionOptions struct {
	Policy                 string
	CompactMaxFileBytes    int64
	CompactArchiveMinBytes int64
	Now                    func() time.Time
}

// NormalizeWorkspaceRetentionPolicy validates and normalizes a retention policy string.
// Empty strings default to domain.WorkspaceRetentionCompact ("compact").
// Unrecognized non-empty values return an error so callers never prune accidentally on a typo.
func NormalizeWorkspaceRetentionPolicy(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", domain.WorkspaceRetentionCompact:
		return domain.WorkspaceRetentionCompact, nil
	case domain.WorkspaceRetentionDeliverablesOnly:
		return domain.WorkspaceRetentionDeliverablesOnly, nil
	case domain.WorkspaceRetentionKeepAll:
		return domain.WorkspaceRetentionKeepAll, nil
	default:
		return "", fmt.Errorf("unknown workspace retention policy %q", raw)
	}
}

// ResolveWorkspaceRetentionPolicy extracts the configured retention policy from a Job,
// checking Manifest.WorkspaceRetention, Manifest.Extra["workspace_retention"], and
// Job.Extra["workspace_retention"], defaulting to "compact" when unset.
func ResolveWorkspaceRetentionPolicy(job *domain.Job) string {
	var raw string
	if job != nil {
		if job.Manifest != nil {
			if s := strings.TrimSpace(job.Manifest.WorkspaceRetention); s != "" {
				raw = s
			} else if job.Manifest.Extra != nil {
				if s, ok := job.Manifest.Extra["workspace_retention"].(string); ok && strings.TrimSpace(s) != "" {
					raw = s
				}
			}
		}
		if raw == "" && job.Extra != nil {
			if s, ok := job.Extra["workspace_retention"].(string); ok && strings.TrimSpace(s) != "" {
				raw = s
			}
		}
	}
	if raw == "" {
		return domain.WorkspaceRetentionCompact
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

// RecordWorkspaceSeedManifest snapshots all regular files >= SeedManifestMinFileBytes (1 MiB)
// currently present in workspaceDir before the Harness starts. The manifest is written to
// <trialDir>/.prism_seed_manifest.json (or <workspaceDir>/.prism_seed_manifest.json when trialDir
// is empty) so it does not pollute /workspace inside the agent container. Symlinks are never followed.
func RecordWorkspaceSeedManifest(trialDir, workspaceDir string) error {
	return RecordWorkspaceSeedManifestWithMinBytes(trialDir, workspaceDir, SeedManifestMinFileBytes)
}

// RecordWorkspaceSeedManifestWithMinBytes is like RecordWorkspaceSeedManifest with a custom size threshold.
func RecordWorkspaceSeedManifestWithMinBytes(trialDir, workspaceDir string, minBytes int64) error {
	if strings.TrimSpace(workspaceDir) == "" {
		return fmt.Errorf("workspace dir is empty")
	}
	if minBytes <= 0 {
		minBytes = SeedManifestMinFileBytes
	}
	absWS, err := filepath.Abs(workspaceDir)
	if err != nil {
		return fmt.Errorf("resolve workspace dir: %w", err)
	}
	wsInfo, err := os.Lstat(absWS)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat workspace dir: %w", err)
	}
	if wsInfo.Mode()&os.ModeSymlink != 0 || !wsInfo.IsDir() {
		return fmt.Errorf("refusing to snapshot non-directory or symlinked workspace %q", absWS)
	}

	var entries []SeedFileEntry
	if err := walkRegularFilesNoSymlinks(absWS, absWS, "", func(relSlash, absPath string, info os.FileInfo) error {
		if relSlash == SeedManifestFilename || relSlash == PrunedManifestFilename {
			return nil
		}
		if info.Size() < minBytes {
			return nil
		}
		sum, hashErr := sha256File(absPath)
		if hashErr != nil {
			return nil
		}
		entries = append(entries, SeedFileEntry{
			Path:      relSlash,
			SizeBytes: info.Size(),
			ModTimeNS: info.ModTime().UnixNano(),
			SHA256:    sum,
		})
		return nil
	}); err != nil {
		return err
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	manifest := WorkspaceSeedManifest{
		RecordedAt:   time.Now().UTC(),
		MinFileBytes: minBytes,
		Files:        entries,
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal seed manifest: %w", err)
	}

	dstDir := absWS
	if strings.TrimSpace(trialDir) != "" {
		absTrial, err := filepath.Abs(trialDir)
		if err != nil {
			return fmt.Errorf("resolve trial dir: %w", err)
		}
		dstDir = absTrial
	}
	dstPath := filepath.Join(dstDir, SeedManifestFilename)
	if err := os.WriteFile(dstPath, raw, 0o644); err != nil {
		return fmt.Errorf("write seed manifest %q: %w", dstPath, err)
	}
	return nil
}

// PruneTrialArtifacts applies the specified retention policy to a terminal trial directory's
// workspace/ and harness-state/ directories.
// MUST ONLY be invoked on terminal trials (completed, failed, cancelled) AFTER grading and
// deliverable extraction have completed — NEVER on paused / cold-swapped trials.
func PruneTrialArtifacts(trialDir, policy string) (*PrunedManifest, error) {
	return PruneTrialArtifactsWithOptions(trialDir, WorkspaceRetentionOptions{
		Policy:                 policy,
		CompactMaxFileBytes:    DefaultCompactMaxFileBytes,
		CompactArchiveMinBytes: CompactArchiveMinBytes,
	})
}

// PruneTrialArtifactsWithOptions applies terminal retention pruning with custom thresholds.
func PruneTrialArtifactsWithOptions(trialDir string, opts WorkspaceRetentionOptions) (*PrunedManifest, error) {
	policy, err := NormalizeWorkspaceRetentionPolicy(opts.Policy)
	if err != nil {
		return nil, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	if policy == domain.WorkspaceRetentionKeepAll {
		return &PrunedManifest{
			Policy:         policy,
			PrunedAt:       now,
			RemovedEntries: []PrunedEntry{},
		}, nil
	}

	if strings.TrimSpace(trialDir) == "" {
		return nil, fmt.Errorf("trial dir is empty")
	}
	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return nil, fmt.Errorf("resolve trial dir: %w", err)
	}
	tdInfo, err := os.Lstat(absTrialDir)
	if err != nil {
		if os.IsNotExist(err) {
			return &PrunedManifest{
				Policy:         policy,
				PrunedAt:       now,
				RemovedEntries: []PrunedEntry{},
			}, nil
		}
		return nil, fmt.Errorf("stat trial dir: %w", err)
	}
	if tdInfo.Mode()&os.ModeSymlink != 0 || !tdInfo.IsDir() {
		return nil, fmt.Errorf("refusing to prune non-directory or symlinked trial dir %q", absTrialDir)
	}

	maxFileBytes := opts.CompactMaxFileBytes
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultCompactMaxFileBytes
	}
	archiveMinBytes := opts.CompactArchiveMinBytes
	if archiveMinBytes <= 0 {
		archiveMinBytes = CompactArchiveMinBytes
	}

	workspaceDir := filepath.Join(absTrialDir, "workspace")
	harnessStateDir := filepath.Join(absTrialDir, "harness-state")

	wsExists, err := verifyRealDirOrAbsent(workspaceDir, "workspace")
	if err != nil {
		return nil, err
	}
	hsExists, err := verifyRealDirOrAbsent(harnessStateDir, "harness-state")
	if err != nil {
		return nil, err
	}

	var (
		removedEntries    []PrunedEntry
		removedCount      int
		reclaimedBytes    int64
		harnessStateBytes int64
	)

	if wsExists {
		switch policy {
		case domain.WorkspaceRetentionCompact:
			seedMap := loadSeedManifestMap(absTrialDir, workspaceDir)
			if err := pruneWorkspaceCompact(
				workspaceDir,
				workspaceDir,
				"",
				seedMap,
				maxFileBytes,
				archiveMinBytes,
				&removedEntries,
				&removedCount,
				&reclaimedBytes,
			); err != nil {
				return nil, err
			}
			// Remove any legacy in-workspace seed manifest file if present.
			inWSSeed := filepath.Join(workspaceDir, SeedManifestFilename)
			if fi, lerr := os.Lstat(inWSSeed); lerr == nil && !fi.IsDir() {
				_ = os.Remove(inWSSeed)
			}
			_ = removeEmptySubdirs(workspaceDir, workspaceDir)

		case domain.WorkspaceRetentionDeliverablesOnly:
			if err := pruneWorkspaceDeliverablesOnly(
				workspaceDir,
				&removedEntries,
				&removedCount,
				&reclaimedBytes,
			); err != nil {
				return nil, err
			}
		}
	}

	// Remove harness-state/ on all terminal compact and deliverables_only trials.
	if hsExists {
		cnt, bytes, rmErr := safeRemoveTree(absTrialDir, harnessStateDir)
		if rmErr != nil {
			return nil, fmt.Errorf("remove harness-state: %w", rmErr)
		}
		if cnt == 0 {
			cnt = 1
		}
		harnessStateBytes = bytes
		removedCount += cnt
		reclaimedBytes += bytes
		removedEntries = append(removedEntries, PrunedEntry{
			Path:      "harness-state",
			Kind:      "dir",
			Reason:    "harness_state",
			SizeBytes: bytes,
		})
	}

	sort.Slice(removedEntries, func(i, j int) bool {
		if removedEntries[i].SizeBytes != removedEntries[j].SizeBytes {
			return removedEntries[i].SizeBytes > removedEntries[j].SizeBytes
		}
		return removedEntries[i].Path < removedEntries[j].Path
	})

	truncated := 0
	if len(removedEntries) > MaxPrunedManifestEntries {
		truncated = len(removedEntries) - MaxPrunedManifestEntries
		removedEntries = removedEntries[:MaxPrunedManifestEntries]
	}
	if removedEntries == nil {
		removedEntries = []PrunedEntry{}
	}

	result := &PrunedManifest{
		Policy:            policy,
		PrunedAt:          now,
		RemovedCount:      removedCount,
		ReclaimedBytes:    reclaimedBytes,
		RemovedEntries:    removedEntries,
		TruncatedEntries:  truncated,
		HarnessStateBytes: harnessStateBytes,
	}

	if wsExists {
		manifestPath := filepath.Join(workspaceDir, PrunedManifestFilename)
		// Preserve an existing .pruned_manifest.json on idempotent re-runs when nothing new was pruned.
		if existing := readExistingPrunedManifest(manifestPath); existing != nil && existing.Policy == policy && removedCount == 0 {
			return result, nil
		}
		raw, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("marshal pruned manifest: %w", err)
		}
		if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
			return nil, fmt.Errorf("write pruned manifest: %w", err)
		}
	}

	return result, nil
}

func pruneWorkspaceCompact(
	wsRootAbs string,
	curDirAbs string,
	relDir string,
	seedMap map[string]SeedFileEntry,
	maxFileBytes int64,
	archiveMinBytes int64,
	removedEntries *[]PrunedEntry,
	removedCount *int,
	reclaimedBytes *int64,
) error {
	dirEntries, err := os.ReadDir(curDirAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	for _, de := range dirEntries {
		name := de.Name()
		childRel := name
		if relDir != "" {
			childRel = relDir + "/" + name
		}
		childAbs := filepath.Join(curDirAbs, name)
		if !isPathStrictlyWithin(wsRootAbs, childAbs) {
			continue
		}

		mode := de.Type()

		// Symlinks: NEVER follow or traverse! Unlink only if matched as an ephemeral dir name.
		if mode&os.ModeSymlink != 0 {
			if isEphemeralDirRel(childRel, name) {
				if rmErr := os.Remove(childAbs); rmErr == nil {
					*removedCount++
					*removedEntries = append(*removedEntries, PrunedEntry{
						Path:      childRel,
						Kind:      "symlink",
						Reason:    "ephemeral_dir",
						SizeBytes: 0,
					})
				}
			}
			continue
		}

		if mode.IsDir() {
			if isEphemeralDirRel(childRel, name) {
				cnt, bytes, rmErr := safeRemoveTree(wsRootAbs, childAbs)
				if rmErr != nil {
					return fmt.Errorf("remove ephemeral dir %q: %w", childRel, rmErr)
				}
				if cnt == 0 {
					cnt = 1
				}
				*removedCount += cnt
				*reclaimedBytes += bytes
				*removedEntries = append(*removedEntries, PrunedEntry{
					Path:      childRel,
					Kind:      "dir",
					Reason:    "ephemeral_dir",
					SizeBytes: bytes,
				})
				continue
			}
			if err := pruneWorkspaceCompact(
				wsRootAbs,
				childAbs,
				childRel,
				seedMap,
				maxFileBytes,
				archiveMinBytes,
				removedEntries,
				removedCount,
				reclaimedBytes,
			); err != nil {
				return err
			}
			continue
		}

		if childRel == PrunedManifestFilename || childRel == SeedManifestFilename {
			continue
		}

		// Use Lstat to verify regular file (never follow symlinks).
		info, lerr := os.Lstat(childAbs)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}

		reason := ""
		if seedEntry, ok := seedMap[childRel]; ok && isUnchangedSeedFile(childAbs, info, seedEntry) {
			reason = "unchanged_seed"
		} else if isEphemeralArchive(name) && info.Size() > archiveMinBytes {
			reason = "ephemeral_archive"
		} else if info.Size() > maxFileBytes {
			reason = "oversized_file"
		}
		if reason == "" {
			continue
		}

		if rmErr := removeFileWithChmodFallback(childAbs); rmErr != nil {
			return fmt.Errorf("remove %q: %w", childRel, rmErr)
		}
		*removedCount++
		*reclaimedBytes += info.Size()
		*removedEntries = append(*removedEntries, PrunedEntry{
			Path:      childRel,
			Kind:      "file",
			Reason:    reason,
			SizeBytes: info.Size(),
		})
	}
	return nil
}

func pruneWorkspaceDeliverablesOnly(
	wsRootAbs string,
	removedEntries *[]PrunedEntry,
	removedCount *int,
	reclaimedBytes *int64,
) error {
	dirEntries, err := os.ReadDir(wsRootAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, de := range dirEntries {
		name := de.Name()
		if name == PrunedManifestFilename {
			continue
		}
		childAbs := filepath.Join(wsRootAbs, name)
		if !isPathStrictlyWithin(wsRootAbs, childAbs) {
			continue
		}
		fi, lerr := os.Lstat(childAbs)
		if lerr != nil {
			continue
		}
		kind := "file"
		if fi.Mode()&os.ModeSymlink != 0 {
			kind = "symlink"
		} else if fi.IsDir() {
			kind = "dir"
		}
		cnt, bytes, rmErr := safeRemoveTree(wsRootAbs, childAbs)
		if rmErr != nil {
			return fmt.Errorf("remove workspace entry %q: %w", name, rmErr)
		}
		if cnt == 0 {
			cnt = 1
		}
		*removedCount += cnt
		*reclaimedBytes += bytes
		*removedEntries = append(*removedEntries, PrunedEntry{
			Path:      name,
			Kind:      kind,
			Reason:    "deliverables_only",
			SizeBytes: bytes,
		})
	}
	return nil
}

// safeRemoveTree recursively deletes targetAbs strictly inside rootAbs without EVER following symlinks.
// Returns (removedFileOrSymlinkCount, reclaimedRegularFileBytes, error).
func safeRemoveTree(rootAbs, targetAbs string) (int, int64, error) {
	if !isPathStrictlyWithin(rootAbs, targetAbs) {
		return 0, 0, fmt.Errorf("refusing to remove path %q outside root %q", targetAbs, rootAbs)
	}
	fi, err := os.Lstat(targetAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}

	// Symlink: unlink the symlink itself, NEVER inspect or touch its target!
	if fi.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(targetAbs); err != nil && !os.IsNotExist(err) {
			return 0, 0, err
		}
		return 1, 0, nil
	}

	// Regular file or special non-dir node
	if !fi.IsDir() {
		var sz int64
		if fi.Mode().IsRegular() {
			sz = fi.Size()
		}
		if err := removeFileWithChmodFallback(targetAbs); err != nil && !os.IsNotExist(err) {
			return 0, 0, err
		}
		return 1, sz, nil
	}

	// Real directory: ensure readable/writable if container left read-only perms (e.g. .cargo/registry, go mod cache).
	if fi.Mode().Perm()&0o700 != 0o700 {
		_ = os.Chmod(targetAbs, fi.Mode().Perm()|0o700)
	}
	children, err := os.ReadDir(targetAbs)
	if err != nil {
		return 0, 0, err
	}
	totalCount := 0
	var totalBytes int64
	for _, child := range children {
		cCnt, cBytes, cErr := safeRemoveTree(rootAbs, filepath.Join(targetAbs, child.Name()))
		if cErr != nil {
			return totalCount, totalBytes, cErr
		}
		totalCount += cCnt
		totalBytes += cBytes
	}
	if err := os.Remove(targetAbs); err != nil && !os.IsNotExist(err) {
		return totalCount, totalBytes, err
	}
	return totalCount, totalBytes, nil
}

// removeEmptySubdirs removes empty subdirectories under rootAbs bottom-up without removing rootAbs itself
// and without following symlinks.
func removeEmptySubdirs(rootAbs, curDirAbs string) error {
	entries, err := os.ReadDir(curDirAbs)
	if err != nil {
		return nil
	}
	for _, de := range entries {
		if de.Type()&os.ModeSymlink != 0 || !de.Type().IsDir() {
			continue
		}
		childAbs := filepath.Join(curDirAbs, de.Name())
		if !isPathStrictlyWithin(rootAbs, childAbs) {
			continue
		}
		_ = removeEmptySubdirs(rootAbs, childAbs)
	}
	if curDirAbs == rootAbs {
		return nil
	}
	remaining, err := os.ReadDir(curDirAbs)
	if err == nil && len(remaining) == 0 {
		_ = os.Remove(curDirAbs)
	}
	return nil
}

func walkRegularFilesNoSymlinks(rootAbs, curDirAbs, relDir string, fn func(relSlash, absPath string, info os.FileInfo) error) error {
	entries, err := os.ReadDir(curDirAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, de := range entries {
		name := de.Name()
		childRel := name
		if relDir != "" {
			childRel = relDir + "/" + name
		}
		childAbs := filepath.Join(curDirAbs, name)
		if !isPathStrictlyWithin(rootAbs, childAbs) {
			continue
		}
		mode := de.Type()
		if mode&os.ModeSymlink != 0 {
			continue
		}
		if mode.IsDir() {
			if err := walkRegularFilesNoSymlinks(rootAbs, childAbs, childRel, fn); err != nil {
				return err
			}
			continue
		}
		info, lerr := os.Lstat(childAbs)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if err := fn(childRel, childAbs, info); err != nil {
			return err
		}
	}
	return nil
}

func verifyRealDirOrAbsent(dirAbs, label string) (bool, error) {
	fi, err := os.Lstat(dirAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("stat %s dir: %w", label, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("refusing to traverse symlinked %s directory %q", label, dirAbs)
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s path %q is not a directory", label, dirAbs)
	}
	return true, nil
}

func isPathStrictlyWithin(rootAbs, targetAbs string) bool {
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func isEphemeralDirRel(relSlash, baseName string) bool {
	switch baseName {
	case "node_modules", ".venv", "venv", "__pycache__", ".cache", ".npm":
		return true
	}
	if relSlash == ".cargo/registry" || strings.HasSuffix(relSlash, "/.cargo/registry") {
		return true
	}
	if relSlash == "target/debug" || strings.HasSuffix(relSlash, "/target/debug") {
		return true
	}
	return false
}

func isEphemeralArchive(name string) bool {
	lower := strings.ToLower(name)
	for _, suffix := range []string{
		".tar",
		".tar.gz",
		".tgz",
		".tar.xz",
		".zip",
		".deb",
		".rpm",
		".whl",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func loadSeedManifestMap(trialDirAbs, workspaceDirAbs string) map[string]SeedFileEntry {
	out := map[string]SeedFileEntry{}
	candidates := []string{
		filepath.Join(trialDirAbs, SeedManifestFilename),
		filepath.Join(workspaceDirAbs, SeedManifestFilename),
	}
	for _, p := range candidates {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m WorkspaceSeedManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		for _, entry := range m.Files {
			cleanRel := filepath.ToSlash(filepath.Clean(entry.Path))
			cleanRel = strings.TrimPrefix(cleanRel, "/")
			if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
				continue
			}
			out[cleanRel] = entry
		}
		return out
	}
	return out
}

func isUnchangedSeedFile(absPath string, info os.FileInfo, seed SeedFileEntry) bool {
	if info.Size() != seed.SizeBytes {
		return false
	}
	if seed.SHA256 != "" {
		sum, err := sha256File(absPath)
		if err != nil {
			return false
		}
		return strings.EqualFold(sum, seed.SHA256)
	}
	return info.ModTime().UnixNano() == seed.ModTimeNS
}

func sha256File(absPath string) (string, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func removeFileWithChmodFallback(absPath string) error {
	err := os.Remove(absPath)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	_ = os.Chmod(absPath, 0o600)
	_ = os.Chmod(filepath.Dir(absPath), 0o700)
	return os.Remove(absPath)
}

func readExistingPrunedManifest(path string) *PrunedManifest {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m PrunedManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return &m
}
