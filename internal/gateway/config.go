package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Protocol identifies an LLM wire API protocol supported by the gateway.
type Protocol string

const (
	ProtocolOpenAIChat        Protocol = "openai_chat"
	ProtocolOpenAIResponses   Protocol = "openai_responses"
	ProtocolAnthropicMessages Protocol = "anthropic_messages"
)

// Valid reports whether p is a supported protocol.
func (p Protocol) Valid() bool {
	switch p {
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages:
		return true
	}
	return false
}

// Config is the top-level configuration for the PrismBench Model Gateway Sidecar.
type Config struct {
	ListenAddr      string                    `yaml:"listen_addr" json:"listen_addr"`
	DefaultTrialID  string                    `yaml:"default_trial_id" json:"default_trial_id"`
	TracePath       string                    `yaml:"trace_path" json:"trace_path"`
	TraceDir        string                    `yaml:"trace_dir" json:"trace_dir"`
	PreviewMaxChars int                       `yaml:"preview_max_chars" json:"preview_max_chars"`
	Upstream        UpstreamConfig            `yaml:"upstream" json:"upstream"`
	Routes          map[string]UpstreamConfig `yaml:"routes" json:"routes"`
	Models          []ModelInfo               `yaml:"models" json:"models"`
	Pricing         map[string]ModelPricing   `yaml:"pricing" json:"pricing"`
	PromptRewrite   PromptRewriteConfig       `yaml:"prompt_rewrite" json:"prompt_rewrite"`
	ToolStrip       ToolStripConfig           `yaml:"tool_strip" json:"tool_strip"`
	Budget          BudgetConfig              `yaml:"budget" json:"budget"`
	FaultInjection  FaultInjectionConfig      `yaml:"fault_injection" json:"fault_injection"`
	Extra           map[string]any            `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// UpstreamConfig defines an outbound LLM provider endpoint.
type UpstreamConfig struct {
	Protocol         Protocol          `yaml:"protocol" json:"protocol"`
	BaseURL          string            `yaml:"base_url" json:"base_url"`
	APIKey           string            `yaml:"api_key" json:"api_key"`
	APIKeyEnv        string            `yaml:"api_key_env" json:"api_key_env"`
	Model            string            `yaml:"model" json:"model"`
	AnthropicVersion string            `yaml:"anthropic_version" json:"anthropic_version"`
	Headers          map[string]string `yaml:"headers" json:"headers"`
	TimeoutSec       int               `yaml:"timeout_sec" json:"timeout_sec"`
}

// ResolvedAPIKey returns the effective API key, expanding environment variables if needed.
func (u UpstreamConfig) ResolvedAPIKey() string {
	if u.APIKey != "" {
		return os.ExpandEnv(u.APIKey)
	}
	if u.APIKeyEnv != "" {
		return os.Getenv(u.APIKeyEnv)
	}
	return ""
}

// ModelInfo describes a model advertised by GET /v1/models.
type ModelInfo struct {
	ID      string `yaml:"id" json:"id"`
	OwnedBy string `yaml:"owned_by" json:"owned_by"`
}

// ModelPricing defines token pricing in USD per 1,000,000 tokens.
type ModelPricing struct {
	InputPerMillion       float64 `yaml:"input_per_million" json:"input_per_million"`
	OutputPerMillion      float64 `yaml:"output_per_million" json:"output_per_million"`
	CachedInputPerMillion float64 `yaml:"cached_input_per_million" json:"cached_input_per_million"`
	CacheWritePerMillion  float64 `yaml:"cache_write_per_million" json:"cache_write_per_million"`
}

// PromptRewriteConfig controls gateway-side prompt mutation.
type PromptRewriteConfig struct {
	Enabled         bool                  `yaml:"enabled" json:"enabled"`
	Rules           []PromptRule          `yaml:"rules" json:"rules"`
	AuxiliaryFilter AuxiliaryFilterConfig `yaml:"auxiliary_filter" json:"auxiliary_filter"`
}

// PromptRule describes a single deterministic prompt rewrite rule.
type PromptRule struct {
	ID            string `yaml:"id" json:"id"`
	Strategy      string `yaml:"strategy" json:"strategy"` // append | prepend | patch | replace
	Target        string `yaml:"target" json:"target"`     // system (default) | first_user
	Content       string `yaml:"content" json:"content"`
	Pattern       string `yaml:"pattern" json:"pattern"` // regex for patch
	OnlyWithTools bool   `yaml:"only_with_tools" json:"only_with_tools"`
	ModelPattern  string `yaml:"model_pattern" json:"model_pattern"`
}

// AuxiliaryFilterConfig controls detection of non-main background requests
// (compaction, summarization, title generation) so prompt rewrites don't corrupt them.
type AuxiliaryFilterConfig struct {
	Enabled               *bool    `yaml:"enabled" json:"enabled"`
	SkipWithoutTools      bool     `yaml:"skip_without_tools" json:"skip_without_tools"`
	SkipCompaction        *bool    `yaml:"skip_compaction" json:"skip_compaction"`
	SkipTitleAndSummary   *bool    `yaml:"skip_title_and_summary" json:"skip_title_and_summary"`
	SkipMaxTokensLTE      int      `yaml:"skip_max_tokens_lte" json:"skip_max_tokens_lte"`
	ExcludeModelPatterns  []string `yaml:"exclude_model_patterns" json:"exclude_model_patterns"`
	ExcludeSystemPatterns []string `yaml:"exclude_system_patterns" json:"exclude_system_patterns"`
	ExcludeUserPatterns   []string `yaml:"exclude_user_patterns" json:"exclude_user_patterns"`
}

// ToolStripConfig controls server-side cloud tool stripping.
type ToolStripConfig struct {
	Enabled         bool     `yaml:"enabled" json:"enabled"`
	DefaultBuiltins bool     `yaml:"default_builtins" json:"default_builtins"`
	Patterns        []string `yaml:"patterns" json:"patterns"`
	Allowlist       []string `yaml:"allowlist" json:"allowlist"`
}

// BudgetConfig defines hard per-trial resource limits.
type BudgetConfig struct {
	MaxTurns            int     `yaml:"max_turns" json:"max_turns"`
	MaxTokens           int     `yaml:"max_tokens" json:"max_tokens"`
	MaxCostUSD          float64 `yaml:"max_cost_usd" json:"max_cost_usd"`
	WallTimeoutSec      int     `yaml:"wall_timeout_sec" json:"wall_timeout_sec"`
	CountAuxiliaryTurns bool    `yaml:"count_auxiliary_turns" json:"count_auxiliary_turns"`
}

// FaultInjectionConfig configures optional fault injection for Harness robustness ablations.
type FaultInjectionConfig struct {
	Enabled bool        `yaml:"enabled" json:"enabled"`
	Seed    int64       `yaml:"seed" json:"seed"`
	Rules   []FaultRule `yaml:"rules" json:"rules"`
}

// FaultRule defines a single injectable fault.
type FaultRule struct {
	Type                string  `yaml:"type" json:"type"` // http_429 | http_502 | latency | stream_truncate
	Probability         float64 `yaml:"probability" json:"probability"`
	EveryN              int     `yaml:"every_n" json:"every_n"`
	OnTurns             []int   `yaml:"on_turns" json:"on_turns"`
	LatencyMs           int     `yaml:"latency_ms" json:"latency_ms"`
	TruncateAfterEvents int     `yaml:"truncate_after_events" json:"truncate_after_events"`
	RetryAfterSec       int     `yaml:"retry_after_sec" json:"retry_after_sec"`
	Message             string  `yaml:"message" json:"message"`
	SkipAuxiliary       *bool   `yaml:"skip_auxiliary" json:"skip_auxiliary"`
}

// LoadConfig loads gateway configuration from a YAML or JSON file and applies defaults.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg := &Config{}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".json" {
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse json config %q: %w", path, err)
		}
	} else {
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse yaml config %q: %w", path, err)
		}
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ApplyDefaults populates sensible defaults on cfg.
func (c *Config) ApplyDefaults() {
	if c.ListenAddr == "" {
		c.ListenAddr = "127.0.0.1:8080"
	}
	if c.DefaultTrialID == "" {
		c.DefaultTrialID = "default"
	}
	if c.PreviewMaxChars <= 0 {
		c.PreviewMaxChars = 512
	}
	c.Upstream.applyDefaults()
	for k, u := range c.Routes {
		u.applyDefaults()
		c.Routes[k] = u
	}
}

func (u *UpstreamConfig) applyDefaults() {
	if u.Protocol == "" {
		u.Protocol = ProtocolOpenAIChat
	}
	if u.AnthropicVersion == "" {
		u.AnthropicVersion = "2023-06-01"
	}
	if u.TimeoutSec <= 0 {
		u.TimeoutSec = 300
	}
	u.BaseURL = strings.TrimRight(os.ExpandEnv(u.BaseURL), "/")
}

// Validate checks that required fields are coherent.
func (c *Config) Validate() error {
	if !c.Upstream.Protocol.Valid() {
		return fmt.Errorf("invalid upstream.protocol %q", c.Upstream.Protocol)
	}
	if c.Upstream.BaseURL == "" && len(c.Routes) == 0 {
		return fmt.Errorf("upstream.base_url or routes must be configured")
	}
	for name, r := range c.Routes {
		if !r.Protocol.Valid() {
			return fmt.Errorf("invalid routes[%q].protocol %q", name, r.Protocol)
		}
		if r.BaseURL == "" {
			return fmt.Errorf("routes[%q].base_url is required", name)
		}
	}
	return nil
}

// ResolveUpstream picks the upstream configuration for a requested model.
func (c *Config) ResolveUpstream(model string) UpstreamConfig {
	if len(c.Routes) > 0 {
		if u, ok := c.Routes[model]; ok {
			return u
		}
		// Prefix/wildcard match (e.g., "claude-*" or "claude-")
		for pattern, u := range c.Routes {
			if matchGlob(pattern, model) {
				return u
			}
		}
	}
	return c.Upstream
}

// matchGlob matches a simple '*' wildcard pattern case-insensitively.
func matchGlob(pattern, s string) bool {
	p := strings.ToLower(pattern)
	v := strings.ToLower(s)
	if p == "*" {
		return true
	}
	if !strings.Contains(p, "*") {
		return p == v
	}
	parts := strings.Split(p, "*")
	if !strings.HasPrefix(v, parts[0]) {
		return false
	}
	v = v[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(v, parts[i])
		if idx < 0 {
			return false
		}
		v = v[idx+len(parts[i]):]
	}
	return strings.HasSuffix(v, parts[len(parts)-1])
}
