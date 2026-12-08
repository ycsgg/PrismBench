package runtime

import (
	"fmt"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// NetDockConfig is the standalone YAML config contract consumed by prismbench/netdock-proxy.
// Kept local to internal/runtime to avoid tight coupling to internal/netdock internals.
type NetDockConfig struct {
	ListenAddr string         `yaml:"listen_addr"`
	TrialID    string         `yaml:"trial_id"`
	Mode       string         `yaml:"mode"` // filtered_egress | full
	TracePath  string         `yaml:"trace_path"`
	CACertOut  string         `yaml:"ca_cert_out"`
	CacheDir   string         `yaml:"cache_dir"`
	Modules    NetDockModules `yaml:"modules"`
}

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
	Before  string `yaml:"before,omitempty"`
}

type ContentGuardConfig struct {
	Enabled          bool     `yaml:"enabled"`
	SilentDropStatus int      `yaml:"silent_drop_status,omitempty"`
	Fingerprints     []string `yaml:"fingerprints,omitempty"`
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
				cfg.Modules.TimeCutoff = TimeCutoffConfig{
					Enabled: getBool(tc, "enabled"),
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
				cfg.Modules.ContentGuard = ContentGuardConfig{
					Enabled:          getBool(cg, "enabled"),
					SilentDropStatus: status,
					Fingerprints:     fps,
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

// ApplyNetModuleOverrides applies per-experiment boolean overrides from experiment.extra.net_modules
// (configured directly in Experiment Builder) onto a resolved NetDockConfig.
func ApplyNetModuleOverrides(cfg *NetDockConfig, extra map[string]any) {
	if cfg == nil || extra == nil {
		return
	}
	overrides, ok := asMap(extra["net_modules"])
	if !ok {
		return
	}
	if b, ok := overrides["domain_url_filter"].(bool); ok {
		cfg.Modules.DomainURLFilter.Enabled = b
	}
	if b, ok := overrides["time_cutoff"].(bool); ok {
		cfg.Modules.TimeCutoff.Enabled = b
	}
	if b, ok := overrides["content_guard"].(bool); ok {
		cfg.Modules.ContentGuard.Enabled = b
	}
	if b, ok := overrides["snapshot_cache"].(bool); ok {
		cfg.Modules.SnapshotCache.Enabled = b
	}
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
