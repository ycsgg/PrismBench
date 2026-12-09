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

// Engine selects the implementation strategy for time_cutoff and content_guard.
// Strictly "rule" (default) or "llm" — NO hybrid mode.
type Engine string

const (
	EngineRule Engine = "rule"
	EngineLLM  Engine = "llm"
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
	ListenAddr  string            `yaml:"listen_addr" json:"listen_addr"`
	TrialID     string            `yaml:"trial_id" json:"trial_id"`
	Mode        Mode              `yaml:"mode" json:"mode"`
	TracePath   string            `yaml:"trace_path" json:"trace_path"`
	CACertOut   string            `yaml:"ca_cert_out" json:"ca_cert_out"`
	CacheDir    string            `yaml:"cache_dir" json:"cache_dir"`
	TargetHosts []string          `yaml:"target_hosts,omitempty" json:"target_hosts,omitempty"`
	ReviewerLLM ReviewerLLMConfig `yaml:"reviewer_llm,omitempty" json:"reviewer_llm,omitempty"`
	Modules     ModulesConfig     `yaml:"modules" json:"modules"`

	// Test/programmatic hooks (ignored by YAML/JSON serialization).
	UpstreamTransport     http.RoundTripper                                                 `yaml:"-" json:"-"`
	DialContext           func(ctx context.Context, network, addr string) (net.Conn, error) `yaml:"-" json:"-"`
	ReviewerLLMHTTPClient *http.Client                                                      `yaml:"-" json:"-"`
	Now                   func() time.Time                                                  `yaml:"-" json:"-"`
}

// ReviewerLLMConfig configures the shared OpenAI-compatible small-model backend
// used whenever time_cutoff and/or content_guard selects engine="llm".
type ReviewerLLMConfig struct {
	BaseURL         string `yaml:"base_url" json:"base_url"`
	APIKey          string `yaml:"api_key" json:"api_key"`
	APIKeyEnv       string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Model           string `yaml:"model" json:"model"`
	ReasoningEffort string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	MaxInputChars   int    `yaml:"max_input_chars,omitempty" json:"max_input_chars,omitempty"`
	TimeoutMS       int    `yaml:"timeout_ms,omitempty" json:"timeout_ms,omitempty"`
	FailOpen        *bool  `yaml:"fail_open,omitempty" json:"fail_open,omitempty"`
	MaxTokens       int    `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
}

// EffectiveFailOpen returns whether reviewer timeouts/errors allow traffic (defaults to true).
func (c ReviewerLLMConfig) EffectiveFailOpen() bool {
	if c.FailOpen == nil {
		return true
	}
	return *c.FailOpen
}

// EffectiveAPIKey returns the resolved API key from api_key or api_key_env.
func (c ReviewerLLMConfig) EffectiveAPIKey() string {
	if k := strings.TrimSpace(c.APIKey); k != "" {
		return k
	}
	if env := strings.TrimSpace(c.APIKeyEnv); env != "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	return ""
}

// ModulesConfig holds the 4 completely orthogonal toggleable modules under filtered_egress.
type ModulesConfig struct {
	DomainURLFilter DomainURLFilterConfig `yaml:"domain_url_filter" json:"domain_url_filter"`
	TimeCutoff      TimeCutoffConfig      `yaml:"time_cutoff" json:"time_cutoff"`
	ContentGuard    ContentGuardConfig    `yaml:"content_guard" json:"content_guard"`
	SnapshotCache   SnapshotCacheConfig   `yaml:"snapshot_cache" json:"snapshot_cache"`
}

// DomainURLFilterConfig controls domain allowlist/blocklist and URL pattern blocking.
type DomainURLFilterConfig struct {
	Enabled          bool     `yaml:"enabled" json:"enabled"`
	AllowDomains     []string `yaml:"allow_domains" json:"allow_domains"`
	BlockDomains     []string `yaml:"block_domains" json:"block_domains"`
	BlockURLPatterns []string `yaml:"block_url_patterns" json:"block_url_patterns"`
}

// TimeCutoffConfig controls time cutoff filtering using either engine="rule" (default) or engine="llm".
type TimeCutoffConfig struct {
	Enabled       bool   `yaml:"enabled" json:"enabled"`
	Engine        Engine `yaml:"engine,omitempty" json:"engine,omitempty"`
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

// ContentGuardConfig controls anti-spoiler inspection using either engine="rule" (default) or engine="llm".
type ContentGuardConfig struct {
	Enabled          bool     `yaml:"enabled" json:"enabled"`
	Engine           Engine   `yaml:"engine,omitempty" json:"engine,omitempty"`
	SilentDropStatus int      `yaml:"silent_drop_status" json:"silent_drop_status"`
	Fingerprints     []string `yaml:"fingerprints" json:"fingerprints"`             // used when engine == "rule"
	TaskContext      string   `yaml:"task_context,omitempty" json:"task_context"`   // used when engine == "llm"
	ReviewPrompt     string   `yaml:"review_prompt,omitempty" json:"review_prompt"` // optional task-specific LLM review instructions
	MaxInspectBytes  int64    `yaml:"max_inspect_bytes,omitempty" json:"max_inspect_bytes,omitempty"`
}

// SnapshotCacheConfig controls VCR record/replay snapshotting.
type SnapshotCacheConfig struct {
	Enabled        bool      `yaml:"enabled" json:"enabled"`
	Mode           CacheMode `yaml:"mode" json:"mode"`
	CacheNamespace string    `yaml:"cache_namespace" json:"cache_namespace"`
	MaxBodyBytes   int64     `yaml:"max_body_bytes,omitempty" json:"max_body_bytes,omitempty"`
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

func normalizeEngine(moduleName string, raw Engine) (Engine, error) {
	norm := Engine(strings.ToLower(strings.TrimSpace(string(raw))))
	if norm == "" {
		return EngineRule, nil
	}
	switch norm {
	case EngineRule, EngineLLM:
		return norm, nil
	default:
		return "", fmt.Errorf("invalid %s.engine %q (expected %q or %q)", moduleName, raw, EngineRule, EngineLLM)
	}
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

	tcEngine, err := normalizeEngine("time_cutoff", c.Modules.TimeCutoff.Engine)
	if err != nil {
		return err
	}
	c.Modules.TimeCutoff.Engine = tcEngine

	cgEngine, err := normalizeEngine("content_guard", c.Modules.ContentGuard.Engine)
	if err != nil {
		return err
	}
	c.Modules.ContentGuard.Engine = cgEngine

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

	if c.UsesLLMReviewer() {
		if strings.TrimSpace(c.ReviewerLLM.BaseURL) == "" {
			return fmt.Errorf("reviewer_llm.base_url is required when time_cutoff or content_guard uses engine=%q", EngineLLM)
		}
		if strings.TrimSpace(c.ReviewerLLM.Model) == "" {
			return fmt.Errorf("reviewer_llm.model is required when time_cutoff or content_guard uses engine=%q", EngineLLM)
		}
	}
	if c.ReviewerLLM.MaxInputChars <= 0 {
		c.ReviewerLLM.MaxInputChars = 6000
	}
	if c.ReviewerLLM.TimeoutMS <= 0 {
		c.ReviewerLLM.TimeoutMS = 8000
	}
	if c.ReviewerLLM.MaxTokens <= 0 {
		c.ReviewerLLM.MaxTokens = 512
	}

	if c.Now == nil {
		c.Now = time.Now
	}
	return nil
}

// UsesLLMReviewer reports whether any active module in filtered_egress mode requires the shared reviewer_llm.
func (c *Config) UsesLLMReviewer() bool {
	if c.Mode != ModeFilteredEgress {
		return false
	}
	return (c.Modules.TimeCutoff.Enabled && c.Modules.TimeCutoff.Engine == EngineLLM) ||
		(c.Modules.ContentGuard.Enabled && c.Modules.ContentGuard.Engine == EngineLLM)
}

// NeedsMITM reports whether HTTPS CONNECT tunnels should be MITM'd using the ephemeral CA.
func (c *Config) NeedsMITM() bool {
	if c.Mode == ModeFull {
		return c.Modules.SnapshotCache.Enabled
	}
	// filtered_egress mode: MITM if any HTTPS-inspecting module is enabled.
	if c.Modules.ContentGuard.Enabled || c.Modules.SnapshotCache.Enabled || c.Modules.TimeCutoff.Enabled {
		return true
	}
	if c.Modules.DomainURLFilter.Enabled && len(c.Modules.DomainURLFilter.BlockURLPatterns) > 0 {
		return true
	}
	return false
}
