package runtime

import (
	"context"
	"os"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/netdock"
)

// BuildNetDockConfig constructs a netdock.Config from a resolved net_profile asset and
// optional Harbor benchmark asset (merging prism.toml spoiler_guard metadata when requested).
// Returns (nil, false) when the trial runs offline (no NetDock sidecar attached).
func BuildNetDockConfig(trial *domain.Trial, netProfile *domain.Asset, benchmark *domain.Asset) (*netdock.Config, bool) {
	mode := ""
	egressSidecar := false

	if netProfile != nil && netProfile.Spec != nil {
		mode = strings.ToLower(strings.TrimSpace(getString(netProfile.Spec, "mode")))
		if b, ok := netProfile.Spec["egress_sidecar"].(bool); ok {
			egressSidecar = b
		} else {
			egressSidecar = mode != "" && mode != "offline"
		}
	} else if trial != nil {
		// Fallback inference if net_profile wasn't registered in SQLite
		axisVal := strings.ToLower(strings.TrimSpace(trial.Axes[domain.AssetKindNetProfile]))
		if axisVal != "" && axisVal != "offline" {
			egressSidecar = true
			if strings.Contains(axisVal, "full") {
				mode = string(netdock.ModeFull)
			} else {
				mode = string(netdock.ModeFilteredEgress)
			}
		}
	}

	if !egressSidecar || mode == "" || mode == "offline" {
		return nil, false
	}

	trialID := ""
	if trial != nil {
		trialID = trial.ID
	}
	cfg := &netdock.Config{
		ListenAddr: ":8081",
		TrialID:    trialID,
		Mode:       netdock.Mode(mode),
		TracePath:  "/logs/net_trace.jsonl",
		CACertOut:  "/ca/netdock-ca.crt",
		CacheDir:   "/cache",
	}

	var spoilerGuard map[string]any
	if benchmark != nil && benchmark.Spec != nil {
		if prismTOML, ok := asMap(benchmark.Spec["prism_toml"]); ok {
			if sg, ok := asMap(prismTOML["spoiler_guard"]); ok {
				spoilerGuard = sg
			}
		}
	}

	if netProfile != nil && netProfile.Spec != nil {
		if rllm, ok := asMap(netProfile.Spec["reviewer_llm"]); ok {
			mergeReviewerLLMConfig(cfg, rllm)
		}

		if mods, ok := asMap(netProfile.Spec["modules"]); ok {
			if duf, ok := asMap(mods["domain_url_filter"]); ok {
				cfg.Modules.DomainURLFilter = netdock.DomainURLFilterConfig{
					Enabled:          getBool(duf, "enabled"),
					AllowDomains:     getStringSlice(duf, "allow_domains"),
					BlockDomains:     getStringSlice(duf, "block_domains"),
					BlockURLPatterns: getStringSlice(duf, "block_url_patterns"),
				}
				if cfg.Modules.DomainURLFilter.Enabled && spoilerGuard != nil {
					cfg.Modules.DomainURLFilter.BlockDomains = mergeUniqueStrings(
						cfg.Modules.DomainURLFilter.BlockDomains,
						getStringSlice(spoilerGuard, "blocked_domains"),
					)
					cfg.Modules.DomainURLFilter.BlockURLPatterns = mergeUniqueStrings(
						cfg.Modules.DomainURLFilter.BlockURLPatterns,
						getStringSlice(spoilerGuard, "blocked_url_patterns"),
					)
				}
			}

			if tc, ok := asMap(mods["time_cutoff"]); ok {
				before := getString(tc, "before")
				if before == "" {
					before = getString(tc, "default_before")
				}
				if getBool(tc, "inherit_from_task") && spoilerGuard != nil {
					if taskCutoff := getString(spoilerGuard, "time_cutoff"); taskCutoff != "" {
						before = taskCutoff
					}
				}
				cfg.Modules.TimeCutoff = netdock.TimeCutoffConfig{
					Enabled: getBool(tc, "enabled"),
					Engine:  normalizeNetEngine(getString(tc, "engine")),
					Before:  before,
				}
			}

			if cg, ok := asMap(mods["content_guard"]); ok {
				status := getInt(cg, "silent_drop_status")
				if status <= 0 {
					status = 404
				}
				fps := getStringSlice(cg, "fingerprints")
				if getBool(cg, "inherit_fingerprints_from_task") && spoilerGuard != nil {
					fps = mergeUniqueStrings(fps, getStringSlice(spoilerGuard, "fingerprints"))
				}
				taskCtx := strings.TrimSpace(getString(cg, "task_context"))
				if taskCtx == "" && spoilerGuard != nil {
					taskCtx = strings.TrimSpace(getString(spoilerGuard, "task_context"))
				}
				if taskCtx == "" && benchmark != nil {
					taskCtx = strings.TrimSpace(benchmark.Name)
				}
				reviewPrompt := strings.TrimSpace(getString(cg, "review_prompt"))
				if spoilerGuard != nil {
					taskReviewPrompt := strings.TrimSpace(getString(spoilerGuard, "review_prompt"))
					if taskReviewPrompt != "" {
						if reviewPrompt == "" {
							reviewPrompt = taskReviewPrompt
						} else if !strings.Contains(reviewPrompt, taskReviewPrompt) {
							reviewPrompt = reviewPrompt + "\n\n" + taskReviewPrompt
						}
					}
				}
				cfg.Modules.ContentGuard = netdock.ContentGuardConfig{
					Enabled:          getBool(cg, "enabled"),
					Engine:           normalizeNetEngine(getString(cg, "engine")),
					SilentDropStatus: status,
					Fingerprints:     fps,
					TaskContext:      taskCtx,
					ReviewPrompt:     reviewPrompt,
				}
			}

			if sc, ok := asMap(mods["snapshot_cache"]); ok {
				cacheMode := netdock.CacheMode(getString(sc, "mode"))
				if cacheMode == "" {
					cacheMode = netdock.CacheModeRecordOrReplay
				}
				cfg.Modules.SnapshotCache = netdock.SnapshotCacheConfig{
					Enabled:        getBool(sc, "enabled"),
					Mode:           cacheMode,
					CacheNamespace: getString(sc, "cache_namespace"),
				}
			}
		}
	}

	return cfg, true
}

// ApplyNetModuleOverrides applies per-experiment overrides from experiment.extra.net_modules
// (and optional experiment.extra.reviewer_llm) onto a resolved netdock.Config.
func ApplyNetModuleOverrides(cfg *netdock.Config, extra map[string]any) {
	if cfg == nil || extra == nil {
		return
	}
	if overrides, ok := asMap(extra["net_modules"]); ok {
		if b, ok := overrides["domain_url_filter"].(bool); ok {
			cfg.Modules.DomainURLFilter.Enabled = b
		}
		if b, ok := overrides["time_cutoff"].(bool); ok {
			cfg.Modules.TimeCutoff.Enabled = b
		}
		if eng := normalizeNetEngine(getString(overrides, "time_cutoff_engine")); eng != "" {
			cfg.Modules.TimeCutoff.Engine = eng
		}
		if b, ok := overrides["content_guard"].(bool); ok {
			cfg.Modules.ContentGuard.Enabled = b
		}
		if eng := normalizeNetEngine(getString(overrides, "content_guard_engine")); eng != "" {
			cfg.Modules.ContentGuard.Engine = eng
		}
		if b, ok := overrides["snapshot_cache"].(bool); ok {
			cfg.Modules.SnapshotCache.Enabled = b
		}
		if rllm, ok := asMap(overrides["reviewer_llm"]); ok {
			mergeReviewerLLMConfig(cfg, rllm)
		}
	}
	if rllm, ok := asMap(extra["reviewer_llm"]); ok {
		mergeReviewerLLMConfig(cfg, rllm)
	}
}

// ResolveReviewerModelAssetID extracts the effective reviewer_llm.model_asset_id across
// net_profile spec and experiment-level overrides.
func ResolveReviewerModelAssetID(netProfile *domain.Asset, extra map[string]any) string {
	var id string
	if netProfile != nil && netProfile.Spec != nil {
		if rllm, ok := asMap(netProfile.Spec["reviewer_llm"]); ok {
			if s := getString(rllm, "model_asset_id"); s != "" {
				id = s
			}
		}
	}
	if extra != nil {
		if overrides, ok := asMap(extra["net_modules"]); ok {
			if rllm, ok := asMap(overrides["reviewer_llm"]); ok {
				if s := getString(rllm, "model_asset_id"); s != "" {
					id = s
				}
			}
		}
		if rllm, ok := asMap(extra["reviewer_llm"]); ok {
			if s := getString(rllm, "model_asset_id"); s != "" {
				id = s
			}
		}
	}
	return id
}

func normalizeNetEngine(raw string) netdock.Engine {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(netdock.EngineRule):
		return netdock.EngineRule
	case string(netdock.EngineLLM):
		return netdock.EngineLLM
	default:
		return ""
	}
}

func mergeReviewerLLMConfig(cfg *netdock.Config, m map[string]any) {
	if s := getString(m, "base_url"); s != "" {
		cfg.ReviewerLLM.BaseURL = s
	}
	if s := getString(m, "api_key"); s != "" {
		cfg.ReviewerLLM.APIKey = s
	}
	if s := getString(m, "api_key_env"); s != "" {
		cfg.ReviewerLLM.APIKeyEnv = s
	}
	if s := getString(m, "model"); s != "" {
		cfg.ReviewerLLM.Model = s
	}
	if s := getString(m, "reasoning_effort"); s != "" {
		cfg.ReviewerLLM.ReasoningEffort = s
	}
	if n := getInt(m, "max_input_chars"); n > 0 {
		cfg.ReviewerLLM.MaxInputChars = n
	}
	if n := getInt(m, "timeout_ms"); n > 0 {
		cfg.ReviewerLLM.TimeoutMS = n
	}
	if n := getInt(m, "max_tokens"); n > 0 {
		cfg.ReviewerLLM.MaxTokens = n
	}
	if b, ok := m["fail_open"].(bool); ok {
		cfg.ReviewerLLM.FailOpen = netdock.BoolPtr(b)
	}
}

// ResolveReviewerLLMAsset populates missing base_url, api_key, api_key_env, and model fields
// on cfg.ReviewerLLM from a registered Model asset when `modelAssetID` is configured.
// Returns any host secret env vars to pass into the NetDock container.
func ResolveReviewerLLMAsset(
	ctx context.Context,
	cfg *netdock.Config,
	modelAssetID string,
	lookup func(ctx context.Context, kind, id string) (*domain.Asset, error),
) []string {
	if cfg == nil {
		return nil
	}
	rllm := &cfg.ReviewerLLM
	if modelAssetID != "" && lookup != nil {
		if asset, err := lookup(ctx, domain.AssetKindModel, modelAssetID); err == nil && asset != nil && asset.Spec != nil {
			if rllm.BaseURL == "" {
				rllm.BaseURL = getString(asset.Spec, "base_url")
				if rllm.BaseURL == "" {
					rllm.BaseURL = getString(asset.Spec, "upstream_base_url")
				}
			}
			if rllm.APIKey == "" {
				rllm.APIKey = getString(asset.Spec, "api_key")
			}
			if rllm.APIKeyEnv == "" {
				rllm.APIKeyEnv = getString(asset.Spec, "api_key_env")
			}
			if rllm.Model == "" {
				rllm.Model = getString(asset.Spec, "upstream_model")
				if rllm.Model == "" {
					rllm.Model = asset.ID
				}
			}
		}
	}
	var env []string
	if rllm.APIKeyEnv != "" {
		if val := os.Getenv(rllm.APIKeyEnv); val != "" {
			env = append(env, rllm.APIKeyEnv+"="+val)
		}
	}
	return env
}
