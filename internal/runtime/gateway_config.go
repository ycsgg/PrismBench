package runtime

import (
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

// BuildGatewayConfig constructs a single-model Model Gateway Sidecar config.
// Kept as a clean wrapper over BuildMultiSlotGatewayConfig for backward compatibility.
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
	slotModels := map[string]*domain.Asset{"primary": modelAsset}
	slotModelIDs := map[string]string{"primary": modelID}
	return BuildMultiSlotGatewayConfig(job, trial, slotModels, slotModelIDs, promptAssets, netMode)
}

// BuildMultiSlotGatewayConfig constructs a Model Gateway Sidecar config supporting
// multi-model role routing (`Routes["slot/<name>"]`), per-slot pricing, stacked prompt
// rewrite rules, tool stripping, and budget enforcement.
// Returns the config plus deduplicated host secret env vars passed EXCLUSIVELY to Model Gateway.
func BuildMultiSlotGatewayConfig(
	job *domain.Job,
	trial *domain.Trial,
	slotModels map[string]*domain.Asset,
	slotModelIDs map[string]string,
	promptAssets []*domain.Asset,
	netMode string,
) (*gateway.Config, []string, error) {
	return BuildMultiSlotGatewayConfigWithOpts(job, trial, slotModels, slotModelIDs, promptAssets, netMode, true)
}

// BuildMultiSlotGatewayConfigWithOpts constructs a Model Gateway config for either Docker sidecar
// execution (rewriteLoopback=true -> 127.0.0.1 rewritten to host.docker.internal) or in-process
// host execution (rewriteLoopback=false -> keeps 127.0.0.1/localhost untouched).
func BuildMultiSlotGatewayConfigWithOpts(
	job *domain.Job,
	trial *domain.Trial,
	slotModels map[string]*domain.Asset,
	slotModelIDs map[string]string,
	promptAssets []*domain.Asset,
	netMode string,
	rewriteLoopback bool,
) (*gateway.Config, []string, error) {
	slotNames := orderedSlotKeys(slotModels, slotModelIDs)
	if len(slotNames) == 0 {
		slotNames = []string{"primary"}
	}

	routes := map[string]gateway.UpstreamConfig{}
	pricing := map[string]gateway.ModelPricing{}
	var models []gateway.ModelInfo
	var allStripPatterns []string
	secretEnvMap := map[string]string{}

	var primaryUpstream gateway.UpstreamConfig
	hasPrimary := false
	isSingleSlot := len(slotNames) == 1

	for _, slot := range slotNames {
		asset := slotModels[slot]
		modelID := slotModelIDs[slot]
		if modelID == "" && asset != nil {
			modelID = asset.ID
		}
		if modelID == "" && trial != nil {
			modelID = trial.Axes[domain.AssetKindModel]
		}

		upstream, mp, provider, secretName, secretVal, stripTools, err := resolveSlotUpstream(modelID, asset, isSingleSlot, rewriteLoopback)
		if err != nil {
			return nil, nil, fmt.Errorf("slot %q (%s): %w", slot, modelID, err)
		}
		// For in-process host execution, inject resolved secret value directly when inline APIKey
		// was empty (e.g. sourced from PRISM_UPSTREAM_API_KEY fallback) so gateway auth matches sidecar.
		if !rewriteLoopback && upstream.APIKey == "" && secretVal != "" {
			upstream.APIKey = secretVal
		}

		alias := "slot/" + slot
		routes[alias] = upstream
		if modelID != "" {
			if _, exists := routes[modelID]; !exists {
				routes[modelID] = upstream
			}
		}

		models = append(models, gateway.ModelInfo{ID: alias, OwnedBy: provider})
		if modelID != "" && modelID != alias {
			models = append(models, gateway.ModelInfo{ID: modelID, OwnedBy: provider})
		}

		if mp != nil {
			pricing[alias] = *mp
			if modelID != "" {
				pricing[modelID] = *mp
			}
			if upstream.Model != "" {
				pricing[upstream.Model] = *mp
			}
		}

		if secretName != "" && secretVal != "" {
			secretEnvMap[secretName] = secretVal
		}
		allStripPatterns = mergeUniqueStrings(allStripPatterns, stripTools)

		if slot == "primary" || !hasPrimary {
			primaryUpstream = upstream
			if slot == "primary" {
				hasPrimary = true
			}
		}
	}

	// Deterministic sorted secret env slice
	secretKeys := make([]string, 0, len(secretEnvMap))
	for k := range secretEnvMap {
		secretKeys = append(secretKeys, k)
	}
	sort.Strings(secretKeys)
	var secretEnv []string
	for _, k := range secretKeys {
		secretEnv = append(secretEnv, k+"="+secretEnvMap[k])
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

	stripEnabled := netMode == "" || netMode == "offline" || netMode == "filtered_egress" || len(allStripPatterns) > 0
	toolStrip := gateway.ToolStripConfig{
		Enabled:         stripEnabled,
		DefaultBuiltins: stripEnabled,
		Patterns:        allStripPatterns,
	}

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
		if strings.TrimSpace(trial.Budget.TokenAccounting) != "" {
			budget.TokenAccounting = strings.TrimSpace(trial.Budget.TokenAccounting)
		}
		if trial.Budget.MaxCost > 0 {
			budget.MaxCost = trial.Budget.MaxCost
		}
		if trial.Budget.MaxCostUSD > 0 {
			budget.MaxCostUSD = trial.Budget.MaxCostUSD
		}
		if trial.Budget.WallTimeoutSec > 0 {
			budget.WallTimeoutSec = trial.Budget.WallTimeoutSec
		}
		if trial.Budget.BudgetNotices {
			budget.BudgetNotices = true
		}
		if len(trial.Budget.BudgetNoticePcts) > 0 {
			budget.BudgetNoticePcts = append([]int(nil), trial.Budget.BudgetNoticePcts...)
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
		Upstream:       primaryUpstream,
		Routes:         routes,
		Models:         models,
		Pricing:        pricing,
		PromptRewrite: gateway.PromptRewriteConfig{
			Enabled: len(rules) > 0,
			Rules:   rules,
		},
		ToolStrip: toolStrip,
		Budget: gateway.BudgetConfig{
			MaxTurns:         budget.MaxTurns,
			MaxTokens:        budget.MaxTokens,
			TokenAccounting:  budget.TokenAccounting,
			MaxCost:          budget.MaxCost,
			MaxCostUSD:       budget.MaxCostUSD,
			WallTimeoutSec:   budget.WallTimeoutSec,
			BudgetNotices:    budget.BudgetNotices,
			BudgetNoticePcts: append([]int(nil), budget.BudgetNoticePcts...),
		},
	}

	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, nil, fmt.Errorf("validate generated gateway config: %w", err)
	}
	return cfg, secretEnv, nil
}

func resolveSlotUpstream(
	modelID string,
	modelAsset *domain.Asset,
	allowEnvModelOverride bool,
	rewriteLoopback bool,
) (
	upstream gateway.UpstreamConfig,
	pricing *gateway.ModelPricing,
	provider string,
	secretEnvName string,
	secretEnvVal string,
	stripPatterns []string,
	err error,
) {
	var spec map[string]any
	if modelAsset != nil {
		spec = modelAsset.Spec
	}

	provider = strings.ToLower(strings.TrimSpace(getString(spec, "provider")))
	protoStr := strings.ToLower(strings.TrimSpace(getString(spec, "upstream_protocol")))
	if envProto := strings.TrimSpace(os.Getenv("PRISM_UPSTREAM_PROTOCOL")); envProto != "" && allowEnvModelOverride {
		protoStr = envProto
	}
	if protoStr == "" {
		protoStr = domain.InferClientProtocol(provider)
		if protoStr == string(gateway.ProtocolOpenAIChat) {
			protoStr = domain.InferClientProtocol(modelID)
		}
	}
	proto := gateway.Protocol(protoStr)
	if !proto.Valid() {
		return upstream, nil, provider, "", "", nil, fmt.Errorf("unsupported upstream protocol %q", protoStr)
	}

	upstreamModel := getString(spec, "upstream_model")
	if upstreamModel == "" {
		upstreamModel = modelID
	}
	if envModel := strings.TrimSpace(os.Getenv("PRISM_UPSTREAM_MODEL")); envModel != "" && allowEnvModelOverride {
		upstreamModel = envModel
	}

	baseURL := getString(spec, "base_url")
	if baseURL == "" {
		baseURL = getString(spec, "upstream_base_url")
	}
	if envURL := strings.TrimSpace(os.Getenv("PRISM_UPSTREAM_URL")); envURL != "" && allowEnvModelOverride {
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
	if rewriteLoopback {
		baseURL = rewriteLoopbackForDocker(baseURL)
	}

	inlineAPIKey := getString(spec, "api_key")
	apiKeyEnv := getString(spec, "api_key_env")
	if inlineAPIKey == "" && apiKeyEnv == "" {
		if proto == gateway.ProtocolAnthropicMessages || provider == "anthropic" {
			apiKeyEnv = "ANTHROPIC_API_KEY"
		} else {
			apiKeyEnv = "OPENAI_API_KEY"
		}
	}

	if apiKeyEnv != "" {
		if val := os.Getenv(apiKeyEnv); val != "" {
			secretEnvName = apiKeyEnv
			secretEnvVal = val
		} else if fallback := os.Getenv("PRISM_UPSTREAM_API_KEY"); fallback != "" {
			secretEnvName = apiKeyEnv
			secretEnvVal = fallback
		}
	}

	if pMap, ok := asMap(spec["pricing"]); ok {
		mp := parseModelPricingMap(pMap)
		pricing = &mp
	} else if pMap, ok := asMap(spec["pricing_per_1m_usd"]); ok {
		mp := gateway.ModelPricing{
			Currency:              "USD",
			PerTokens:             1_000_000,
			Input:                 getFloat(pMap, "input"),
			Output:                getFloat(pMap, "output"),
			CacheRead:             getFloat(pMap, "cached_input"),
			CacheWrite:            getFloat(pMap, "cache_write"),
			InputPerMillion:       getFloat(pMap, "input"),
			OutputPerMillion:      getFloat(pMap, "output"),
			CachedInputPerMillion: getFloat(pMap, "cached_input"),
			CacheWritePerMillion:  getFloat(pMap, "cache_write"),
		}.Normalize()
		pricing = &mp
	}

	stripPatterns = getStringSlice(spec, "strip_server_tools")
	maxConcurrency := getInt(spec, "max_concurrency")
	maxOutputTokens := getInt(spec, "max_output_tokens")

	upstream = gateway.UpstreamConfig{
		Protocol:        proto,
		BaseURL:         baseURL,
		APIKey:          inlineAPIKey,
		APIKeyEnv:       apiKeyEnv,
		Model:           upstreamModel,
		MaxConcurrency:  maxConcurrency,
		MaxOutputTokens: maxOutputTokens,
	}
	return upstream, pricing, provider, secretEnvName, secretEnvVal, stripPatterns, nil
}

// rewriteLoopbackForDocker rewrites 127.0.0.1 / localhost hostnames to host.docker.internal
// so user-entered loopback URLs (e.g. http://127.0.0.1:3425/v1) work transparently from
// both host probes and Docker model-gateway sidecar containers.
func rewriteLoopbackForDocker(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return trimmed
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return trimmed
	}
	port := u.Port()
	if port != "" {
		u.Host = "host.docker.internal:" + port
	} else {
		u.Host = "host.docker.internal"
	}
	return u.String()
}

func parseModelPricingMap(pMap map[string]any) gateway.ModelPricing {
	perTokens := int64(getInt(pMap, "per_tokens"))
	if perTokens <= 0 {
		perTokens = 1_000_000
	}
	cacheRead := getFloat(pMap, "cache_read")
	if cacheRead == 0 {
		cacheRead = getFloat(pMap, "cached_input")
	}
	mp := gateway.ModelPricing{
		Currency:              getString(pMap, "currency"),
		PerTokens:             perTokens,
		Input:                 getFloat(pMap, "input"),
		Output:                getFloat(pMap, "output"),
		CacheRead:             cacheRead,
		CacheWrite:            getFloat(pMap, "cache_write"),
		CacheWrite1h:          getFloat(pMap, "cache_write_1h"),
		InputPerMillion:       getFloat(pMap, "input_per_million"),
		OutputPerMillion:      getFloat(pMap, "output_per_million"),
		CachedInputPerMillion: getFloat(pMap, "cached_input_per_million"),
		CacheWritePerMillion:  getFloat(pMap, "cache_write_per_million"),
	}
	if rawTiers, ok := pMap["tiers"].([]any); ok {
		for _, item := range rawTiers {
			if tm, ok := asMap(item); ok {
				mp.Tiers = append(mp.Tiers, gateway.PriceTier{
					Above:        getInt(tm, "above"),
					Input:        getFloat(tm, "input"),
					Output:       getFloat(tm, "output"),
					CacheRead:    getFloat(tm, "cache_read"),
					CacheWrite:   getFloat(tm, "cache_write"),
					CacheWrite1h: getFloat(tm, "cache_write_1h"),
				})
			}
		}
	}
	return mp.Normalize()
}

func orderedSlotKeys(a map[string]*domain.Asset, b map[string]string) []string {
	seen := map[string]bool{}
	var out, rest []string
	add := func(k string) {
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		if k == "primary" {
			out = append(out, k)
		} else {
			rest = append(rest, k)
		}
	}
	for k := range a {
		add(k)
	}
	for k := range b {
		add(k)
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func gatewayHasConcurrencyLimit(cfg *gateway.Config) bool {
	if cfg == nil {
		return false
	}
	if cfg.Upstream.MaxConcurrency > 0 {
		return true
	}
	for _, r := range cfg.Routes {
		if r.MaxConcurrency > 0 {
			return true
		}
	}
	return false
}
