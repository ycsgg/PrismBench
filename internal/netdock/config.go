package netdock

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Mode represents the NetDock egress sidecar operating mode.
// Note: "offline" never launches the sidecar.
type Mode string

const (
	ModeFilteredEgress Mode = "filtered_egress"
	ModeFull           Mode = "full"
)

// CacheMode controls VCR snapshot cache behavior.
type CacheMode string

const (
	CacheModeRecordOrReplay CacheMode = "record_or_replay"
	CacheModeReplayOnly     CacheMode = "replay_only"
	CacheModeRecordOnly     CacheMode = "record_only"
)

// Config defines the shared YAML/JSON configuration for NetDock Egress Sidecar.
type Config struct {
	ListenAddr string        `yaml:"listen_addr" json:"listen_addr"`
	TrialID    string        `yaml:"trial_id" json:"trial_id"`
	Mode       Mode          `yaml:"mode" json:"mode"`
	TracePath  string        `yaml:"trace_path" json:"trace_path"`
	CACertOut  string        `yaml:"ca_cert_out" json:"ca_cert_out"`
	CacheDir   string        `yaml:"cache_dir" json:"cache_dir"`
	Modules    ModulesConfig `yaml:"modules" json:"modules"`

	// Test/programmatic hooks (ignored by YAML/JSON serialization).
	UpstreamTransport  http.RoundTripper                                                 `yaml:"-" json:"-"`
	DialContext        func(ctx context.Context, network, addr string) (net.Conn, error) `yaml:"-" json:"-"`
	LLMGuardHTTPClient *http.Client                                                      `yaml:"-" json:"-"`
	Now                func() time.Time                                                  `yaml:"-" json:"-"`
}

// ModulesConfig holds the 5 completely independent toggleable modules under filtered_egress.
type ModulesConfig struct {
	DomainURLFilter DomainURLFilterConfig `yaml:"domain_url_filter" json:"domain_url_filter"`
	TimeCutoff      TimeCutoffConfig      `yaml:"time_cutoff" json:"time_cutoff"`
	ContentGuard    ContentGuardConfig    `yaml:"content_guard" json:"content_guard"`
	SnapshotCache   SnapshotCacheConfig   `yaml:"snapshot_cache" json:"snapshot_cache"`
	LLMGuard        LLMGuardConfig        `yaml:"llm_guard" json:"llm_guard"`
}

// DomainURLFilterConfig controls domain allowlist/blocklist and URL pattern blocking.
type DomainURLFilterConfig struct {
	Enabled          bool     `yaml:"enabled" json:"enabled"`
	AllowDomains     []string `yaml:"allow_domains" json:"allow_domains"`
	BlockDomains     []string `yaml:"block_domains" json:"block_domains"`
	BlockURLPatterns []string `yaml:"block_url_patterns" json:"block_url_patterns"`
}

// TimeCutoffConfig controls generic search query before:YYYY-MM-DD injection and
// standard publish-metadata cutoff filtering (defaults to OFF).
type TimeCutoffConfig struct {
	Enabled       bool   `yaml:"enabled" json:"enabled"`
	Before        string `yaml:"before" json:"before"`
	DefaultBefore string `yaml:"default_before,omitempty" json:"default_before,omitempty"`
	DateHeader    string `yaml:"date_header,omitempty" json:"date_header,omitempty"`
}

// EffectiveBefore returns the configured cutoff date string (YYYY-MM-DD).
func (c TimeCutoffConfig) EffectiveBefore() string {
	if s := strings.TrimSpace(c.Before); s != "" {
		return s
	}
	return strings.TrimSpace(c.DefaultBefore)
}

// ContentGuardConfig controls deterministic silent body fingerprint matching over HTTP/HTTPS MITM.
type ContentGuardConfig struct {
	Enabled          bool     `yaml:"enabled" json:"enabled"`
	SilentDropStatus int      `yaml:"silent_drop_status" json:"silent_drop_status"`
	Fingerprints     []string `yaml:"fingerprints" json:"fingerprints"`
	MaxInspectBytes  int64    `yaml:"max_inspect_bytes,omitempty" json:"max_inspect_bytes,omitempty"`
}

// SnapshotCacheConfig controls VCR record/replay snapshotting.
type SnapshotCacheConfig struct {
	Enabled        bool      `yaml:"enabled" json:"enabled"`
	Mode           CacheMode `yaml:"mode" json:"mode"`
	CacheNamespace string    `yaml:"cache_namespace" json:"cache_namespace"`
	MaxBodyBytes   int64     `yaml:"max_body_bytes,omitempty" json:"max_body_bytes,omitempty"`
}

// LLMGuardConfig controls the optional, independent small-model semantic reviewer
// (default OFF). Uses an OpenAI-compatible chat completions endpoint.
type LLMGuardConfig struct {
	Enabled          bool   `yaml:"enabled" json:"enabled"`
	BaseURL          string `yaml:"base_url" json:"base_url"`
	APIKey           string `yaml:"api_key" json:"api_key"`
	APIKeyEnv        string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Model            string `yaml:"model" json:"model"`
	TaskContext      string `yaml:"task_context" json:"task_context"`
	TimeCutoffBefore string `yaml:"time_cutoff_before" json:"time_cutoff_before"`
	CheckSpoiler     *bool  `yaml:"check_spoiler,omitempty" json:"check_spoiler,omitempty"`
	CheckTimeCutoff  bool   `yaml:"check_time_cutoff" json:"check_time_cutoff"`
	MaxInputChars    int    `yaml:"max_input_chars" json:"max_input_chars"`
	TimeoutMS        int    `yaml:"timeout_ms" json:"timeout_ms"`
	FailOpen         *bool  `yaml:"fail_open,omitempty" json:"fail_open,omitempty"`
	SilentDropStatus int    `yaml:"silent_drop_status" json:"silent_drop_status"`
	ReasoningEffort  string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	MaxTokens        int    `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
}

// EffectiveCheckSpoiler returns whether spoiler review is enabled (defaults to true).
func (c LLMGuardConfig) EffectiveCheckSpoiler() bool {
	if c.CheckSpoiler == nil {
		return true
	}
	return *c.CheckSpoiler
}

// EffectiveFailOpen returns whether reviewer timeouts/errors allow traffic (defaults to true).
func (c LLMGuardConfig) EffectiveFailOpen() bool {
	if c.FailOpen == nil {
		return true
	}
	return *c.FailOpen
}

// EffectiveAPIKey returns the resolved API key from api_key or api_key_env.
func (c LLMGuardConfig) EffectiveAPIKey() string {
	if k := strings.TrimSpace(c.APIKey); k != "" {
		return k
	}
	if env := strings.TrimSpace(c.APIKeyEnv); env != "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	return ""
}

// BoolPtr is a convenience helper for constructing optional *bool config fields.
func BoolPtr(v bool) *bool { return &v }

// LoadConfig loads a YAML (or JSON) configuration file from disk.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	return &cfg, nil
}

// Normalize applies defaults and validates the configuration.
func (c *Config) Normalize() error {
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = ":8081"
	}
	if strings.TrimSpace(string(c.Mode)) == "" {
		c.Mode = ModeFilteredEgress
	}
	switch c.Mode {
	case ModeFilteredEgress, ModeFull:
	default:
		return fmt.Errorf("unsupported netdock mode %q (expected %q or %q)", c.Mode, ModeFilteredEgress, ModeFull)
	}

	if c.Modules.ContentGuard.SilentDropStatus <= 0 {
		c.Modules.ContentGuard.SilentDropStatus = http.StatusNotFound
	}
	if c.Modules.ContentGuard.MaxInspectBytes <= 0 {
		c.Modules.ContentGuard.MaxInspectBytes = 4 << 20 // 4 MiB
	}

	if c.Modules.TimeCutoff.DateHeader == "" {
		c.Modules.TimeCutoff.DateHeader = "X-Published-At"
	}

	if c.Modules.SnapshotCache.Enabled {
		if c.Modules.SnapshotCache.Mode == "" {
			c.Modules.SnapshotCache.Mode = CacheModeRecordOrReplay
		}
		switch c.Modules.SnapshotCache.Mode {
		case CacheModeRecordOrReplay, CacheModeReplayOnly, CacheModeRecordOnly:
		default:
			return fmt.Errorf("unsupported snapshot_cache mode %q", c.Modules.SnapshotCache.Mode)
		}
		if strings.TrimSpace(c.Modules.SnapshotCache.CacheNamespace) == "" {
			c.Modules.SnapshotCache.CacheNamespace = "default"
		}
		if c.Modules.SnapshotCache.MaxBodyBytes <= 0 {
			c.Modules.SnapshotCache.MaxBodyBytes = 16 << 20 // 16 MiB
		}
		if strings.TrimSpace(c.CacheDir) == "" {
			return fmt.Errorf("cache_dir is required when snapshot_cache is enabled")
		}
	}

	if c.Modules.LLMGuard.Enabled {
		if strings.TrimSpace(c.Modules.LLMGuard.BaseURL) == "" {
			return fmt.Errorf("llm_guard.base_url is required when llm_guard is enabled")
		}
		if strings.TrimSpace(c.Modules.LLMGuard.Model) == "" {
			return fmt.Errorf("llm_guard.model is required when llm_guard is enabled")
		}
		if c.Modules.LLMGuard.MaxInputChars <= 0 {
			c.Modules.LLMGuard.MaxInputChars = 6000
		}
		if c.Modules.LLMGuard.TimeoutMS <= 0 {
			c.Modules.LLMGuard.TimeoutMS = 8000
		}
		if c.Modules.LLMGuard.SilentDropStatus <= 0 {
			c.Modules.LLMGuard.SilentDropStatus = http.StatusNotFound
		}
		if c.Modules.LLMGuard.MaxTokens <= 0 {
			c.Modules.LLMGuard.MaxTokens = 512
		}
	}

	if c.Now == nil {
		c.Now = time.Now
	}
	return nil
}

// NeedsMITM reports whether HTTPS CONNECT tunnels should be MITM'd using the ephemeral CA.
func (c *Config) NeedsMITM() bool {
	if c.Mode == ModeFull {
		return c.Modules.SnapshotCache.Enabled
	}
	// filtered_egress mode: MITM if any HTTPS-inspecting module is enabled.
	if c.Modules.ContentGuard.Enabled || c.Modules.SnapshotCache.Enabled || c.Modules.TimeCutoff.Enabled || c.Modules.LLMGuard.Enabled {
		return true
	}
	if c.Modules.DomainURLFilter.Enabled && len(c.Modules.DomainURLFilter.BlockURLPatterns) > 0 {
		return true
	}
	return false
}
