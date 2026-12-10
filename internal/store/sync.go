package store

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

// SyncSummary reports how many declarative assets were synced from the workspace.
type SyncSummary struct {
	AssetsLoaded int      `json:"assets_loaded"`
	TasksLoaded  int      `json:"tasks_loaded"`
	Warnings     []string `json:"warnings,omitempty"`
}

// folderKindAliases maps directory names under adapters/ to canonical asset kinds.
// Unknown directory names are accepted as open kinds (singularized if needed).
var folderKindAliases = map[string]string{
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
	"benchmarks":      domain.AssetKindBenchmark,
}

// SyncWorkspaceAssets scans declarative YAML assets in <workspaceDir>/adapters/
// and Harbor-compatible benchmark tasks in <workspaceDir>/examples/tasks/ (plus optional
// <workspaceDir>/benchmarks/) and upserts them into the SQLite store.
func SyncWorkspaceAssets(ctx context.Context, st *Store, workspaceDir string) (*SyncSummary, error) {
	summary := &SyncSummary{}
	if workspaceDir == "" {
		return summary, nil
	}
	absWorkspace, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, err
	}

	// 1. Scan adapters/**/*.yaml and adapters/**/*.yml
	adaptersDir := filepath.Join(absWorkspace, "adapters")
	if info, err := os.Stat(adaptersDir); err == nil && info.IsDir() {
		err := filepath.WalkDir(adaptersDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if ext != ".yaml" && ext != ".yml" {
				return nil
			}
			asset, err := loadYAMLAsset(absWorkspace, adaptersDir, path)
			if err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("skip %s: %v", path, err))
				return nil
			}
			if err := st.UpsertAsset(ctx, asset); err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("upsert %s/%s: %v", asset.Kind, asset.ID, err))
				return nil
			}
			summary.AssetsLoaded++
			return nil
		})
		if err != nil {
			return summary, fmt.Errorf("walk adapters dir: %w", err)
		}
	}

	// 2. Scan Harbor tasks in examples/tasks/ and benchmarks/
	taskRoots := []string{
		filepath.Join(absWorkspace, "examples", "tasks"),
		filepath.Join(absWorkspace, "benchmarks"),
	}
	for _, root := range taskRoots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			taskDir := filepath.Join(root, entry.Name())
			if _, err := os.Stat(filepath.Join(taskDir, "task.toml")); err != nil {
				continue
			}
			ht, err := domain.LoadHarborTask(taskDir)
			if err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("skip task %s: %v", taskDir, err))
				continue
			}
			rel, _ := filepath.Rel(absWorkspace, taskDir)
			asset := ht.ToAsset(filepath.ToSlash(rel))
			if err := st.UpsertAsset(ctx, asset); err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("upsert benchmark %s: %v", asset.ID, err))
				continue
			}
			summary.TasksLoaded++
		}
	}

	return summary, nil
}

// LoadWorkspaceResolver builds an in-memory MapResolver directly from workspace files
// (useful for standalone CLI `prism compile` without requiring a running SQLite server).
func LoadWorkspaceResolver(workspaceDir string) (map[string]map[string]*domain.Asset, []string, error) {
	assets := map[string]map[string]*domain.Asset{}
	var warnings []string
	if workspaceDir == "" {
		return assets, warnings, nil
	}
	absWorkspace, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, nil, err
	}
	put := func(a *domain.Asset) {
		if assets[a.Kind] == nil {
			assets[a.Kind] = map[string]*domain.Asset{}
		}
		assets[a.Kind][a.ID] = a
	}

	adaptersDir := filepath.Join(absWorkspace, "adapters")
	if info, err := os.Stat(adaptersDir); err == nil && info.IsDir() {
		_ = filepath.WalkDir(adaptersDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if ext != ".yaml" && ext != ".yml" {
				return nil
			}
			a, err := loadYAMLAsset(absWorkspace, adaptersDir, path)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("skip %s: %v", path, err))
				return nil
			}
			put(a)
			return nil
		})
	}

	for _, root := range []string{
		filepath.Join(absWorkspace, "examples", "tasks"),
		filepath.Join(absWorkspace, "benchmarks"),
	} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			taskDir := filepath.Join(root, entry.Name())
			if _, err := os.Stat(filepath.Join(taskDir, "task.toml")); err != nil {
				continue
			}
			ht, err := domain.LoadHarborTask(taskDir)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("skip task %s: %v", taskDir, err))
				continue
			}
			rel, _ := filepath.Rel(absWorkspace, taskDir)
			put(ht.ToAsset(filepath.ToSlash(rel)))
		}
	}

	return assets, warnings, nil
}

func loadYAMLAsset(workspaceDir, adaptersDir, filePath string) (*domain.Asset, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	var a domain.Asset
	if err := yaml.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.ID == "" {
		base := filepath.Base(filePath)
		a.ID = strings.TrimSuffix(base, filepath.Ext(base))
	}
	if a.Kind == "" {
		relToAdapters, _ := filepath.Rel(adaptersDir, filePath)
		parts := strings.Split(filepath.ToSlash(relToAdapters), "/")
		if len(parts) > 1 {
			folder := parts[0]
			if mapped, ok := folderKindAliases[folder]; ok {
				a.Kind = mapped
			} else {
				a.Kind = strings.TrimSuffix(folder, "s")
			}
		} else {
			a.Kind = "custom"
		}
	}
	if a.Name == "" {
		a.Name = a.ID
	}
	if a.Kind == domain.AssetKindHarnessPreset && a.Spec != nil {
		if rawParams, ok := a.Spec["params"].(map[string]any); ok {
			norm := domain.NormalizeHarnessParamValues(rawParams)
			normalizedAny := make(map[string]any, len(norm))
			for k, v := range norm {
				normalizedAny[k] = v
			}
			a.Spec["params"] = normalizedAny
		}
	}
	rel, _ := filepath.Rel(workspaceDir, filePath)
	a.SourcePath = filepath.ToSlash(rel)
	a.SHA256 = domain.SHA256Hex(raw)
	if info, err := os.Stat(filePath); err == nil {
		a.UpdatedAt = info.ModTime().UTC()
	} else {
		a.UpdatedAt = time.Now().UTC()
	}
	return &a, nil
}
