package runtime

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %s to exist, got err: %v", path, err)
	}
}

func assertNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist, got err: %v", path, err)
	}
}

func TestPruneTrialArtifactsCompactPolicy(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	hsDir := filepath.Join(trialDir, "harness-state")
	delivDir := filepath.Join(trialDir, "deliverables")
	logsDir := filepath.Join(trialDir, "logs")
	cfgDir := filepath.Join(trialDir, "configs")

	// 1. Seed initial benchmark inputs (>= 1 MiB) and record seed manifest before agent runs.
	unchangedSeed := filepath.Join(wsDir, "inputs", "challenge_blob.bin")
	modifiedSeed := filepath.Join(wsDir, "inputs", "patched_blob.bin")
	smallSeed := filepath.Join(wsDir, "inputs", "README.md")

	mustWriteFile(t, unchangedSeed, bytes.Repeat([]byte("A"), 2<<20))
	mustWriteFile(t, modifiedSeed, bytes.Repeat([]byte("B"), 2<<20))
	mustWriteFile(t, smallSeed, []byte("challenge readme"))

	if err := RecordWorkspaceSeedManifest(trialDir, wsDir); err != nil {
		t.Fatalf("RecordWorkspaceSeedManifest: %v", err)
	}
	// Seed manifest lives outside workspace/ so /workspace is never polluted inside containers.
	assertExists(t, filepath.Join(trialDir, SeedManifestFilename))
	assertNotExists(t, filepath.Join(wsDir, SeedManifestFilename))

	// Agent modifies patched_blob.bin (same 2 MiB size, different content -> must be preserved!).
	mustWriteFile(t, modifiedSeed, bytes.Repeat([]byte("C"), 2<<20))

	// 2. Agent creates ephemeral dependency/cache directories and archives.
	mustWriteFile(t, filepath.Join(wsDir, "node_modules", "leftpad", "index.js"), bytes.Repeat([]byte("x"), 4096))
	mustWriteFile(t, filepath.Join(wsDir, "app", ".venv", "bin", "python"), []byte("#!/bin/sh\n"))
	mustWriteFile(t, filepath.Join(wsDir, "venv", "lib", "site.py"), []byte("pass\n"))
	mustWriteFile(t, filepath.Join(wsDir, "pkg", "__pycache__", "mod.cpython-312.pyc"), []byte("pyc"))
	mustWriteFile(t, filepath.Join(wsDir, ".cache", "pip", "http.bin"), bytes.Repeat([]byte("p"), 2048))
	mustWriteFile(t, filepath.Join(wsDir, ".npm", "_cacache", "entry"), []byte("npm"))
	mustWriteFile(t, filepath.Join(wsDir, ".cargo", "registry", "cache", "serde.crate"), bytes.Repeat([]byte("r"), 4096))
	mustWriteFile(t, filepath.Join(wsDir, "rust_proj", "target", "debug", "binary"), bytes.Repeat([]byte("d"), 8192))

	// Archives: > 1 MiB removed, <= 1 MiB preserved.
	largeArchive := filepath.Join(wsDir, "downloads", "toolchain.tar.gz")
	largeWhl := filepath.Join(wsDir, "downloads", "torch.whl")
	smallZip := filepath.Join(wsDir, "artifacts", "payload.zip")
	mustWriteFile(t, largeArchive, bytes.Repeat([]byte("Z"), (1<<20)+512))
	mustWriteFile(t, largeWhl, bytes.Repeat([]byte("W"), (1<<20)+1024))
	mustWriteFile(t, smallZip, bytes.Repeat([]byte("z"), 4096))

	// 3. Oversized > 10 MiB file and nested directory that should collapse when empty.
	oversized := filepath.Join(wsDir, "core.dump")
	nestedHuge := filepath.Join(wsDir, "scratch", "deep", "huge_trace.bin")
	mustWriteFile(t, oversized, bytes.Repeat([]byte("O"), (10<<20)+1))
	mustWriteFile(t, nestedHuge, bytes.Repeat([]byte("H"), (10<<20)+100))

	// 4. Small scripts, exploits, source code, notes, and logs (<= 10 MiB -> MUST be preserved).
	exploitPy := filepath.Join(wsDir, "exploit.py")
	notesMD := filepath.Join(wsDir, "notes.md")
	runLog := filepath.Join(wsDir, "run.log")
	mustWriteFile(t, exploitPy, []byte("print('pwned')\n"))
	mustWriteFile(t, notesMD, []byte("# notes\n"))
	mustWriteFile(t, runLog, []byte("ok\n"))

	// 5. harness-state/ (must be removed) + non-workspace artifacts (must be preserved).
	mustWriteFile(t, filepath.Join(hsDir, "sessions", "transcript.jsonl"), bytes.Repeat([]byte("T"), 512*1024))
	mustWriteFile(t, filepath.Join(delivDir, "output.md"), []byte("final deliverable"))
	mustWriteFile(t, filepath.Join(logsDir, "llm_trace.jsonl"), []byte(`{"seq":1}`+"\n"))
	mustWriteFile(t, filepath.Join(cfgDir, "gateway.yaml"), []byte("listen: :8080\n"))
	mustWriteFile(t, filepath.Join(trialDir, "reward.json"), []byte(`{"passed":true,"score":1}`))

	// Empty policy "" must default to "compact".
	res, err := PruneTrialArtifacts(trialDir, "")
	if err != nil {
		t.Fatalf("PruneTrialArtifacts(compact): %v", err)
	}
	if res.Policy != domain.WorkspaceRetentionCompact {
		t.Fatalf("expected policy %q, got %q", domain.WorkspaceRetentionCompact, res.Policy)
	}
	if res.RemovedCount == 0 || res.ReclaimedBytes <= 0 {
		t.Fatalf("expected positive removed_count and reclaimed_bytes, got %+v", res)
	}
	if res.HarnessStateBytes != 512*1024 {
		t.Fatalf("expected harness_state_bytes=%d, got %d", 512*1024, res.HarnessStateBytes)
	}

	// Verify removals.
	assertNotExists(t, unchangedSeed)
	assertNotExists(t, filepath.Join(wsDir, "node_modules"))
	assertNotExists(t, filepath.Join(wsDir, "app", ".venv"))
	assertNotExists(t, filepath.Join(wsDir, "venv"))
	assertNotExists(t, filepath.Join(wsDir, "pkg", "__pycache__"))
	assertNotExists(t, filepath.Join(wsDir, ".cache"))
	assertNotExists(t, filepath.Join(wsDir, ".npm"))
	assertNotExists(t, filepath.Join(wsDir, ".cargo", "registry"))
	assertNotExists(t, filepath.Join(wsDir, "rust_proj", "target", "debug"))
	assertNotExists(t, largeArchive)
	assertNotExists(t, largeWhl)
	assertNotExists(t, oversized)
	assertNotExists(t, nestedHuge)
	assertNotExists(t, filepath.Join(wsDir, "scratch"))   // empty parent collapsed
	assertNotExists(t, filepath.Join(wsDir, "downloads")) // empty parent collapsed
	assertNotExists(t, hsDir)

	// Verify preserved files.
	assertExists(t, modifiedSeed)
	assertExists(t, smallSeed)
	assertExists(t, smallZip)
	assertExists(t, exploitPy)
	assertExists(t, notesMD)
	assertExists(t, runLog)
	assertExists(t, filepath.Join(delivDir, "output.md"))
	assertExists(t, filepath.Join(logsDir, "llm_trace.jsonl"))
	assertExists(t, filepath.Join(cfgDir, "gateway.yaml"))
	assertExists(t, filepath.Join(trialDir, "reward.json"))

	// Verify workspace/.pruned_manifest.json was written and is valid JSON.
	manifestPath := filepath.Join(wsDir, PrunedManifestFilename)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	var persisted PrunedManifest
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("unmarshal pruned manifest: %v", err)
	}
	if persisted.Policy != domain.WorkspaceRetentionCompact {
		t.Fatalf("persisted policy = %q, want compact", persisted.Policy)
	}
	if persisted.RemovedCount != res.RemovedCount || persisted.ReclaimedBytes != res.ReclaimedBytes {
		t.Fatalf("persisted summary mismatch: persisted=%+v res=%+v", persisted, res)
	}
	// Verify reason tagging for unchanged_seed.
	foundUnchanged := false
	for _, entry := range persisted.RemovedEntries {
		if entry.Path == "inputs/challenge_blob.bin" && entry.Reason == "unchanged_seed" {
			foundUnchanged = true
			break
		}
	}
	if !foundUnchanged {
		t.Fatalf("expected inputs/challenge_blob.bin with reason unchanged_seed in %+v", persisted.RemovedEntries)
	}
}

func TestPruneTrialArtifactsCompactCapsRemovedEntries(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")

	for i := 0; i < 235; i++ {
		mustWriteFile(t, filepath.Join(wsDir, fmt.Sprintf("blob_%03d.bin", i)), bytes.Repeat([]byte("x"), 128))
	}

	res, err := PruneTrialArtifactsWithOptions(trialDir, WorkspaceRetentionOptions{
		Policy:                 domain.WorkspaceRetentionCompact,
		CompactMaxFileBytes:    64,
		CompactArchiveMinBytes: 64,
		Now:                    func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("PruneTrialArtifactsWithOptions: %v", err)
	}
	if res.RemovedCount != 235 {
		t.Fatalf("expected removed_count=235, got %d", res.RemovedCount)
	}
	if len(res.RemovedEntries) != MaxPrunedManifestEntries {
		t.Fatalf("expected %d entries, got %d", MaxPrunedManifestEntries, len(res.RemovedEntries))
	}
	if res.TruncatedEntries != 35 {
		t.Fatalf("expected truncated_entries=35, got %d", res.TruncatedEntries)
	}
}

func TestPruneTrialArtifactsDeliverablesOnly(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	hsDir := filepath.Join(trialDir, "harness-state")
	delivDir := filepath.Join(trialDir, "deliverables")
	logsDir := filepath.Join(trialDir, "logs")
	cfgDir := filepath.Join(trialDir, "configs")

	mustWriteFile(t, filepath.Join(wsDir, "exploit.py"), []byte("print(1)\n"))
	mustWriteFile(t, filepath.Join(wsDir, "sub", "data.txt"), []byte("hello"))
	mustWriteFile(t, filepath.Join(hsDir, "state.db"), []byte("state"))
	mustWriteFile(t, filepath.Join(delivDir, "index.html"), []byte("<h1>hi</h1>"))
	mustWriteFile(t, filepath.Join(logsDir, "llm_trace.jsonl"), []byte(`{"seq":1}`+"\n"))
	mustWriteFile(t, filepath.Join(logsDir, "tool_trace.jsonl"), []byte(`{"seq":2}`+"\n"))
	mustWriteFile(t, filepath.Join(cfgDir, "gateway.yaml"), []byte("ok: true\n"))
	mustWriteFile(t, filepath.Join(trialDir, "reward.json"), []byte(`{"passed":true}`))

	res, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionDeliverablesOnly)
	if err != nil {
		t.Fatalf("PruneTrialArtifacts(deliverables_only): %v", err)
	}
	if res.Policy != domain.WorkspaceRetentionDeliverablesOnly {
		t.Fatalf("expected deliverables_only, got %q", res.Policy)
	}

	// workspace/ must contain ONLY .pruned_manifest.json.
	entries, err := os.ReadDir(wsDir)
	if err != nil {
		t.Fatalf("readdir workspace: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != PrunedManifestFilename {
		t.Fatalf("expected only %s in workspace, got %v", PrunedManifestFilename, entries)
	}
	assertNotExists(t, hsDir)

	// Deliverables, logs, traces, configs, reward.json must remain untouched.
	assertExists(t, filepath.Join(delivDir, "index.html"))
	assertExists(t, filepath.Join(logsDir, "llm_trace.jsonl"))
	assertExists(t, filepath.Join(logsDir, "tool_trace.jsonl"))
	assertExists(t, filepath.Join(cfgDir, "gateway.yaml"))
	assertExists(t, filepath.Join(trialDir, "reward.json"))
}

func TestPruneTrialArtifactsKeepAll(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	hsDir := filepath.Join(trialDir, "harness-state")

	huge := filepath.Join(wsDir, "huge.bin")
	nm := filepath.Join(wsDir, "node_modules", "a.js")
	hs := filepath.Join(hsDir, "session.json")
	mustWriteFile(t, huge, bytes.Repeat([]byte("X"), (10<<20)+16))
	mustWriteFile(t, nm, []byte("module.exports = 1"))
	mustWriteFile(t, hs, []byte("{}"))

	res, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionKeepAll)
	if err != nil {
		t.Fatalf("PruneTrialArtifacts(keep_all): %v", err)
	}
	if res.RemovedCount != 0 || res.ReclaimedBytes != 0 {
		t.Fatalf("expected no-op for keep_all, got %+v", res)
	}
	assertExists(t, huge)
	assertExists(t, nm)
	assertExists(t, hs)
	assertNotExists(t, filepath.Join(wsDir, PrunedManifestFilename))
}

func TestPruneTrialArtifactsInvalidPolicyFailsSafely(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	hsDir := filepath.Join(trialDir, "harness-state")
	mustWriteFile(t, filepath.Join(wsDir, "keep.py"), []byte("ok"))
	mustWriteFile(t, filepath.Join(hsDir, "session.json"), []byte("{}"))

	if _, err := PruneTrialArtifacts(trialDir, "keep_everything"); err == nil {
		t.Fatalf("expected error for unknown retention policy")
	}
	assertExists(t, filepath.Join(wsDir, "keep.py"))
	assertExists(t, filepath.Join(hsDir, "session.json"))
}

func TestPruneTrialArtifactsSymlinkSafety(t *testing.T) {
	outsideDir := t.TempDir()
	extDir := filepath.Join(outsideDir, "external_secret_dir")
	extSecretFile := filepath.Join(extDir, "do_not_delete.txt")
	extHugeFile := filepath.Join(outsideDir, "external_huge.bin")
	mustWriteFile(t, extSecretFile, []byte("precious external data"))
	mustWriteFile(t, extHugeFile, bytes.Repeat([]byte("E"), (10<<20)+128))

	t.Run("compact does not follow symlinks outside workspace", func(t *testing.T) {
		trialDir := t.TempDir()
		wsDir := filepath.Join(trialDir, "workspace")
		if err := os.MkdirAll(wsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extDir, filepath.Join(wsDir, "node_modules")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extDir, filepath.Join(wsDir, "escape_dir")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extHugeFile, filepath.Join(wsDir, "huge_link.bin")); err != nil {
			t.Fatal(err)
		}

		if _, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionCompact); err != nil {
			t.Fatalf("compact prune: %v", err)
		}

		// The symlink named node_modules itself is unlinked, NEVER its target.
		assertNotExists(t, filepath.Join(wsDir, "node_modules"))
		// External targets must remain 100% intact!
		assertExists(t, extSecretFile)
		assertExists(t, extHugeFile)
	})

	t.Run("deliverables_only unlinks symlinks without touching external targets", func(t *testing.T) {
		trialDir := t.TempDir()
		wsDir := filepath.Join(trialDir, "workspace")
		if err := os.MkdirAll(wsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extDir, filepath.Join(wsDir, "linked_dir")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extHugeFile, filepath.Join(wsDir, "linked_file")); err != nil {
			t.Fatal(err)
		}

		if _, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionDeliverablesOnly); err != nil {
			t.Fatalf("deliverables_only prune: %v", err)
		}
		assertNotExists(t, filepath.Join(wsDir, "linked_dir"))
		assertNotExists(t, filepath.Join(wsDir, "linked_file"))
		assertExists(t, extSecretFile)
		assertExists(t, extHugeFile)
	})

	t.Run("refuses symlinked workspace or harness-state directory", func(t *testing.T) {
		trialDir := t.TempDir()
		if err := os.Symlink(extDir, filepath.Join(trialDir, "workspace")); err != nil {
			t.Fatal(err)
		}
		if _, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionCompact); err == nil {
			t.Fatalf("expected error for symlinked workspace directory")
		}
		assertExists(t, extSecretFile)

		trialDir2 := t.TempDir()
		if err := os.MkdirAll(filepath.Join(trialDir2, "workspace"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extDir, filepath.Join(trialDir2, "harness-state")); err != nil {
			t.Fatal(err)
		}
		if _, err := PruneTrialArtifacts(trialDir2, domain.WorkspaceRetentionCompact); err == nil {
			t.Fatalf("expected error for symlinked harness-state directory")
		}
		assertExists(t, extSecretFile)
	})
}

func TestPruneTrialArtifactsIdempotency(t *testing.T) {
	t.Run("compact twice", func(t *testing.T) {
		trialDir := t.TempDir()
		wsDir := filepath.Join(trialDir, "workspace")
		hsDir := filepath.Join(trialDir, "harness-state")

		mustWriteFile(t, filepath.Join(wsDir, "exploit.py"), []byte("print('ok')"))
		mustWriteFile(t, filepath.Join(wsDir, "node_modules", "pkg.js"), bytes.Repeat([]byte("a"), 2048))
		mustWriteFile(t, filepath.Join(hsDir, "state.json"), []byte("1234"))

		first, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionCompact)
		if err != nil {
			t.Fatalf("first prune: %v", err)
		}
		if first.RemovedCount == 0 {
			t.Fatalf("expected first prune to remove files")
		}
		firstManifestBytes, err := os.ReadFile(filepath.Join(wsDir, PrunedManifestFilename))
		if err != nil {
			t.Fatalf("read first manifest: %v", err)
		}

		second, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionCompact)
		if err != nil {
			t.Fatalf("second prune: %v", err)
		}
		if second.RemovedCount != 0 || second.ReclaimedBytes != 0 {
			t.Fatalf("expected second prune to remove nothing, got %+v", second)
		}
		secondManifestBytes, err := os.ReadFile(filepath.Join(wsDir, PrunedManifestFilename))
		if err != nil {
			t.Fatalf("read second manifest: %v", err)
		}
		if !bytes.Equal(firstManifestBytes, secondManifestBytes) {
			t.Fatalf("expected idempotent second run to preserve existing .pruned_manifest.json")
		}
		assertExists(t, filepath.Join(wsDir, "exploit.py"))
	})

	t.Run("deliverables_only twice", func(t *testing.T) {
		trialDir := t.TempDir()
		wsDir := filepath.Join(trialDir, "workspace")
		mustWriteFile(t, filepath.Join(wsDir, "a.txt"), []byte("hello"))

		first, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionDeliverablesOnly)
		if err != nil {
			t.Fatalf("first prune: %v", err)
		}
		if first.RemovedCount != 1 {
			t.Fatalf("expected removed_count=1, got %d", first.RemovedCount)
		}
		firstManifestBytes, err := os.ReadFile(filepath.Join(wsDir, PrunedManifestFilename))
		if err != nil {
			t.Fatalf("read first manifest: %v", err)
		}

		second, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionDeliverablesOnly)
		if err != nil {
			t.Fatalf("second prune: %v", err)
		}
		if second.RemovedCount != 0 {
			t.Fatalf("expected removed_count=0 on second run, got %d", second.RemovedCount)
		}
		secondManifestBytes, err := os.ReadFile(filepath.Join(wsDir, PrunedManifestFilename))
		if err != nil {
			t.Fatalf("read second manifest: %v", err)
		}
		if !bytes.Equal(firstManifestBytes, secondManifestBytes) {
			t.Fatalf("expected idempotent second run to preserve existing .pruned_manifest.json")
		}
	})
}

func TestPruneTrialArtifactsSeedManifestInsideWorkspaceFallback(t *testing.T) {
	trialDir := t.TempDir()
	wsDir := filepath.Join(trialDir, "workspace")
	seedFile := filepath.Join(wsDir, "dataset.bin")
	mustWriteFile(t, seedFile, bytes.Repeat([]byte("D"), 2<<20))

	// Write seed manifest directly inside workspace/ (empty trialDir arg).
	if err := RecordWorkspaceSeedManifest("", wsDir); err != nil {
		t.Fatalf("RecordWorkspaceSeedManifest: %v", err)
	}
	assertExists(t, filepath.Join(wsDir, SeedManifestFilename))

	res, err := PruneTrialArtifacts(trialDir, domain.WorkspaceRetentionCompact)
	if err != nil {
		t.Fatalf("PruneTrialArtifacts: %v", err)
	}
	if res.RemovedCount != 1 {
		t.Fatalf("expected 1 unchanged seed removed, got %d", res.RemovedCount)
	}
	assertNotExists(t, seedFile)
	assertNotExists(t, filepath.Join(wsDir, SeedManifestFilename))
}

func TestResolveWorkspaceRetentionPolicy(t *testing.T) {
	if got := ResolveWorkspaceRetentionPolicy(nil); got != domain.WorkspaceRetentionCompact {
		t.Fatalf("nil job -> %q, want compact", got)
	}
	if got := ResolveWorkspaceRetentionPolicy(&domain.Job{}); got != domain.WorkspaceRetentionCompact {
		t.Fatalf("empty job -> %q, want compact", got)
	}
	jobManifest := &domain.Job{
		Manifest: &domain.ManifestLock{
			WorkspaceRetention: domain.WorkspaceRetentionKeepAll,
			Extra:              map[string]any{"workspace_retention": domain.WorkspaceRetentionDeliverablesOnly},
		},
	}
	if got := ResolveWorkspaceRetentionPolicy(jobManifest); got != domain.WorkspaceRetentionKeepAll {
		t.Fatalf("manifest field precedence -> %q, want keep_all", got)
	}
	jobManifestExtra := &domain.Job{
		Manifest: &domain.ManifestLock{
			Extra: map[string]any{"workspace_retention": domain.WorkspaceRetentionDeliverablesOnly},
		},
	}
	if got := ResolveWorkspaceRetentionPolicy(jobManifestExtra); got != domain.WorkspaceRetentionDeliverablesOnly {
		t.Fatalf("manifest extra fallback -> %q, want deliverables_only", got)
	}
	jobExtra := &domain.Job{
		Extra: map[string]any{"workspace_retention": "KEEP_ALL"},
	}
	if got := ResolveWorkspaceRetentionPolicy(jobExtra); got != domain.WorkspaceRetentionKeepAll {
		t.Fatalf("job extra fallback -> %q, want keep_all", got)
	}
}
