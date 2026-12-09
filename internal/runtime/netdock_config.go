package runtime

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// NetDockConfig is the standalone YAML config contract consumed by prismbench/netdock-proxy.
// Kept local to internal/runtime to avoid tight coupling to internal/netdock internals.
type NetDockConfig struct {
	ListenAddr  string             `yaml:"listen_addr"`
	TrialID     string             `yaml:"trial_id"`
	Mode        string             `yaml:"mode"` // filtered_egress | full
	TracePath   string             `yaml:"trace_path"`
	CACertOut   string             `yaml:"ca_cert_out"`
	CacheDir    string             `yaml:"cache_dir"`
	TargetHosts []string           `yaml:"target_hosts,omitempty"`
	ReviewerLLM *ReviewerLLMConfig `yaml:"reviewer_llm,omitempty"`
	Modules     NetDockModules     `yaml:"modules"`
}

// ReviewerLLMConfig configures the shared small-model backend used when
// time_cutoff and/or content_guard selects engine="llm".
type ReviewerLLMConfig struct {
	ModelAssetID    string `yaml:"model_asset_id,omitempty"`
	BaseURL         string `yaml:"base_url,omitempty"`
	APIKey          string `yaml:"api_key,omitempty"`
	APIKeyEnv       string `yaml:"api_key_env,omitempty"`
	Model           string `yaml:"model,omitempty"`
	ReasoningEffort string `yaml:"reasoning_effort,omitempty"`
	MaxInputChars   int    `yaml:"max_input_chars,omitempty"`
	TimeoutMS       int    `yaml:"timeout_ms,omitempty"`
	FailOpen        *bool  `yaml:"fail_open,omitempty"`
}

// NetDockModules defines the 4 orthogonal toggleable modules under filtered_egress.
type NetDockModules struct {
	DomainURLFilter DomainURLFilterConfig `yaml:"domain_url_filter"`
	TimeCutoff      TimeCutoffConfig      `yaml:"time_cutoff"`
	ContentGuard    ContentGuardConfig    `yaml:"content_guard"`
	SnapshotCache   SnapshotCacheConfig   `yaml:"snapshot_cache"`
}

type DomainURLFilterConfig struct {
	Enabled          bool     `yaml:"enabled"`
	AllowDomains     []string `yaml:"allow_domains,omitempty"`
	BlockDomains     []string `yaml:"block_domains,omitempty"`
	BlockURLPatterns []string `yaml:"block_url_patterns,omitempty"`
}

type TimeCutoffConfig struct {
	Enabled bool   `yaml:"enabled"`
	Engine  string `yaml:"engine,omitempty"` // "rule" (default) | "llm"
	Before  string `yaml:"before,omitempty"`
}

type ContentGuardConfig struct {
	Enabled          bool     `yaml:"enabled"`
	Engine           string   `yaml:"engine,omitempty"` // "rule" (default) | "llm"
	SilentDropStatus int      `yaml:"silent_drop_status,omitempty"`
	Fingerprints     []string `yaml:"fingerprints,omitempty"`  // used when engine == "rule"
	TaskContext      string   `yaml:"task_context,omitempty"`  // used when engine == "llm"
	ReviewPrompt     string   `yaml:"review_prompt,omitempty"` // optional task-specific LLM review policy
}

type SnapshotCacheConfig struct {
	Enabled        bool   `yaml:"enabled"`
	Mode           string `yaml:"mode,omitempty"`
	CacheNamespace string `yaml:"cache_namespace,omitempty"`
}

// BuildNetDockConfig constructs a NetDockConfig from a resolved net_profile asset and
// optional Harbor benchmark asset (merging prism.toml spoiler_guard metadata when requested).
// Returns (nil, false) when the trial runs offline (no NetDock sidecar attached).
func BuildNetDockConfig(trial *domain.Trial, netProfile *domain.Asset, benchmark *domain.Asset) (*NetDockConfig, bool) {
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
				mode = "full"
			} else {
				mode = "filtered_egress"
			}
		}
	}

	if !egressSidecar || mode == "" || mode == "offline" {
		return nil, false
	}

	cfg := &NetDockConfig{
		ListenAddr: ":8081",
		TrialID:    trial.ID,
		Mode:       mode,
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
			cfg.ReviewerLLM = parseReviewerLLMConfig(rllm)
		}

		if mods, ok := asMap(netProfile.Spec["modules"]); ok {
			if duf, ok := asMap(mods["domain_url_filter"]); ok {
				cfg.Modules.DomainURLFilter = DomainURLFilterConfig{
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
				engine := normalizeNetEngine(getString(tc, "engine"))
				cfg.Modules.TimeCutoff = TimeCutoffConfig{
					Enabled: getBool(tc, "enabled"),
					Engine:  engine,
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
				engine := normalizeNetEngine(getString(cg, "engine"))
				cfg.Modules.ContentGuard = ContentGuardConfig{
					Enabled:          getBool(cg, "enabled"),
					Engine:           engine,
					SilentDropStatus: status,
					Fingerprints:     fps,
					TaskContext:      taskCtx,
					ReviewPrompt:     reviewPrompt,
				}
			}

			if sc, ok := asMap(mods["snapshot_cache"]); ok {
				cfg.Modules.SnapshotCache = SnapshotCacheConfig{
					Enabled:        getBool(sc, "enabled"),
					Mode:           getString(sc, "mode"),
					CacheNamespace: getString(sc, "cache_namespace"),
				}
				if cfg.Modules.SnapshotCache.Mode == "" {
					cfg.Modules.SnapshotCache.Mode = "record_or_replay"
				}
			}
		}
	}

	return cfg, true
}

// ApplyNetModuleOverrides applies per-experiment overrides from experiment.extra.net_modules
// (and optional experiment.extra.reviewer_llm) onto a resolved NetDockConfig.
func ApplyNetModuleOverrides(cfg *NetDockConfig, extra map[string]any) {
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

func normalizeNetEngine(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "rule":
		return "rule"
	case "llm":
		return "llm"
	default:
		return ""
	}
}

func parseReviewerLLMConfig(m map[string]any) *ReviewerLLMConfig {
	out := &ReviewerLLMConfig{
		ModelAssetID:    getString(m, "model_asset_id"),
		BaseURL:         getString(m, "base_url"),
		APIKey:          getString(m, "api_key"),
		APIKeyEnv:       getString(m, "api_key_env"),
		Model:           getString(m, "model"),
		ReasoningEffort: getString(m, "reasoning_effort"),
		MaxInputChars:   getInt(m, "max_input_chars"),
		TimeoutMS:       getInt(m, "timeout_ms"),
	}
	if b, ok := m["fail_open"].(bool); ok {
		out.FailOpen = &b
	}
	return out
}

func mergeReviewerLLMConfig(cfg *NetDockConfig, m map[string]any) {
	if cfg.ReviewerLLM == nil {
		cfg.ReviewerLLM = &ReviewerLLMConfig{}
	}
	if s := getString(m, "model_asset_id"); s != "" {
		cfg.ReviewerLLM.ModelAssetID = s
	}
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
	if b, ok := m["fail_open"].(bool); ok {
		cfg.ReviewerLLM.FailOpen = &b
	}
}

// ResolveReviewerLLMAsset populates missing base_url, api_key, api_key_env, and model fields
// on cfg.ReviewerLLM from a registered Model asset when `model_asset_id` is configured.
// Returns any host secret env vars to pass into the NetDock container.
func ResolveReviewerLLMAsset(
	ctx context.Context,
	cfg *NetDockConfig,
	lookup func(ctx context.Context, kind, id string) (*domain.Asset, error),
) []string {
	if cfg == nil || cfg.ReviewerLLM == nil {
		return nil
	}
	rllm := cfg.ReviewerLLM
	if rllm.ModelAssetID != "" && lookup != nil {
		if asset, err := lookup(ctx, domain.AssetKindModel, rllm.ModelAssetID); err == nil && asset != nil && asset.Spec != nil {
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

func asMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	return nil, false
}

func getString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func getBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	if b, ok := m[key].(bool); ok {
		return b
	}
	return false
}

func getInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func getFloat(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}

func getStringSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	switch s := raw.(type) {
	case []string:
		out := make([]string, len(s))
		copy(out, s)
		return out
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			} else if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	default:
		return nil
	}
}

func mergeUniqueStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			t := strings.TrimSpace(item)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}
