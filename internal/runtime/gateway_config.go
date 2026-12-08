package runtime

import (
	"fmt"
	"os"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

// BuildGatewayConfig constructs a Model Gateway Sidecar config from resolved model,
// stacked prompt assets, net mode, and trial budget. It also returns the list of
// secret host env vars (e.g. "ANTHROPIC_API_KEY=...") to pass EXCLUSIVELY into the
// Model Gateway container (never into the Harness container).
func BuildGatewayConfig(
	job *domain.Job,
	trial *domain.Trial,
	modelAsset *domain.Asset,
	promptAssets []*domain.Asset,
	netMode string,
) (*gateway.Config, []string, error) {
	modelID := ""
	if trial != nil {
		modelID = trial.Axes[domain.AssetKindModel]
	}
	if modelID == "" && modelAsset != nil {
		modelID = modelAsset.ID
	}

	var spec map[string]any
	if modelAsset != nil {
		spec = modelAsset.Spec
	}

	provider := strings.ToLower(strings.TrimSpace(getString(spec, "provider")))
	protoStr := strings.ToLower(strings.TrimSpace(getString(spec, "upstream_protocol")))
	if envProto := strings.TrimSpace(os.Getenv("PRISM_UPSTREAM_PROTOCOL")); envProto != "" {
		protoStr = envProto
	}
	if protoStr == "" {
		switch {
		case provider == "anthropic" || strings.Contains(strings.ToLower(modelID), "claude"):
			protoStr = string(gateway.ProtocolAnthropicMessages)
		case strings.Contains(strings.ToLower(modelID), "codex"):
			protoStr = string(gateway.ProtocolOpenAIResponses)
		default:
			protoStr = string(gateway.ProtocolOpenAIChat)
		}
	}
	proto := gateway.Protocol(protoStr)
	if !proto.Valid() {
		return nil, nil, fmt.Errorf("unsupported upstream protocol %q for model %q", protoStr, modelID)
	}

	upstreamModel := getString(spec, "upstream_model")
	if upstreamModel == "" {
		upstreamModel = modelID
	}
	if envModel := strings.TrimSpace(os.Getenv("PRISM_UPSTREAM_MODEL")); envModel != "" {
		upstreamModel = envModel
	}

	baseURL := getString(spec, "base_url")
	if baseURL == "" {
		baseURL = getString(spec, "upstream_base_url")
	}
	if envURL := strings.TrimSpace(os.Getenv("PRISM_UPSTREAM_URL")); envURL != "" {
		baseURL = envURL
	}
	if baseURL == "" {
		switch proto {
		case gateway.ProtocolAnthropicMessages:
			baseURL = "https://api.anthropic.com"
		default:
			baseURL = "https://api.openai.com/v1"
		}
	}

	apiKeyEnv := getString(spec, "api_key_env")
	if apiKeyEnv == "" {
		if proto == gateway.ProtocolAnthropicMessages || provider == "anthropic" {
			apiKeyEnv = "ANTHROPIC_API_KEY"
		} else {
			apiKeyEnv = "OPENAI_API_KEY"
		}
	}

	var secretEnv []string
	if val := os.Getenv(apiKeyEnv); val != "" {
		secretEnv = append(secretEnv, apiKeyEnv+"="+val)
	} else if fallback := os.Getenv("PRISM_UPSTREAM_API_KEY"); fallback != "" {
		secretEnv = append(secretEnv, apiKeyEnv+"="+fallback)
	}

	// Build Pricing map from model asset spec
	pricing := map[string]gateway.ModelPricing{}
	if pMap, ok := asMap(spec["pricing_per_1m_usd"]); ok {
		mp := gateway.ModelPricing{
			InputPerMillion:       getFloat(pMap, "input"),
			OutputPerMillion:      getFloat(pMap, "output"),
			CachedInputPerMillion: getFloat(pMap, "cached_input"),
			CacheWritePerMillion:  getFloat(pMap, "cache_write"),
		}
		if modelID != "" {
			pricing[modelID] = mp
		}
		if upstreamModel != "" {
			pricing[upstreamModel] = mp
		}
	}

	// Build stacked PromptRewrite rules in mounted order
	var rules []gateway.PromptRule
	for _, pa := range promptAssets {
		if pa == nil || pa.Spec == nil {
			continue
		}
		strategy := strings.ToLower(strings.TrimSpace(getString(pa.Spec, "strategy")))
		if strategy == "" || strategy == "none" {
			continue
		}
		target := getString(pa.Spec, "target")
		if target == "" {
			target = "system"
		}
		onlyWithTools := false
		if tf, ok := asMap(pa.Spec["target_filter"]); ok {
			onlyWithTools = getBool(tf, "require_tools")
		}
		rules = append(rules, gateway.PromptRule{
			ID:            pa.ID,
			Strategy:      strategy,
			Target:        target,
			Content:       getString(pa.Spec, "content"),
			Pattern:       getString(pa.Spec, "pattern"),
			OnlyWithTools: onlyWithTools,
		})
	}

	// Build ToolStrip config (enabled by default for offline/filtered to block cloud web_search)
	stripPatterns := getStringSlice(spec, "strip_server_tools")
	stripEnabled := netMode == "" || netMode == "offline" || netMode == "filtered_egress" || len(stripPatterns) > 0
	toolStrip := gateway.ToolStripConfig{
		Enabled:         stripEnabled,
		DefaultBuiltins: stripEnabled,
		Patterns:        stripPatterns,
	}

	// Resolve budget (trial overrides job manifest)
	budget := domain.BudgetPolicy{}
	if job != nil && job.Manifest != nil {
		budget = job.Manifest.Budget
	}
	if trial != nil {
		if trial.Budget.MaxTurns > 0 {
			budget.MaxTurns = trial.Budget.MaxTurns
		}
		if trial.Budget.MaxTokens > 0 {
			budget.MaxTokens = trial.Budget.MaxTokens
		}
		if trial.Budget.MaxCostUSD > 0 {
			budget.MaxCostUSD = trial.Budget.MaxCostUSD
		}
		if trial.Budget.WallTimeoutSec > 0 {
			budget.WallTimeoutSec = trial.Budget.WallTimeoutSec
		}
	}

	trialID := "default"
	if trial != nil && trial.ID != "" {
		trialID = trial.ID
	}

	cfg := &gateway.Config{
		ListenAddr:     "0.0.0.0:8080",
		DefaultTrialID: trialID,
		TracePath:      "/logs/llm_trace.jsonl",
		Upstream: gateway.UpstreamConfig{
			Protocol:  proto,
			BaseURL:   baseURL,
			APIKeyEnv: apiKeyEnv,
			Model:     upstreamModel,
		},
		Models: []gateway.ModelInfo{
			{ID: modelID, OwnedBy: provider},
		},
		Pricing: pricing,
		PromptRewrite: gateway.PromptRewriteConfig{
			Enabled: len(rules) > 0,
			Rules:   rules,
		},
		ToolStrip: toolStrip,
		Budget: gateway.BudgetConfig{
			MaxTurns:       budget.MaxTurns,
			MaxTokens:      budget.MaxTokens,
			MaxCostUSD:     budget.MaxCostUSD,
			WallTimeoutSec: budget.WallTimeoutSec,
		},
	}

	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, nil, fmt.Errorf("validate generated gateway config: %w", err)
	}
	return cfg, secretEnv, nil
}
