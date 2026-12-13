package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// DiscoverModelsRequest configures a live provider /models discovery query.
type DiscoverModelsRequest struct {
	BaseURL   string `json:"base_url"`
	APIKey    string `json:"api_key,omitempty"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
}

// DiscoveredModel describes one upstream model returned by GET /models.
type DiscoveredModel struct {
	ID          string `json:"id"`
	OwnedBy     string `json:"owned_by,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
}

// DiscoverModelsResponse is returned by POST /api/v1/models/discover.
type DiscoverModelsResponse struct {
	OK        bool              `json:"ok"`
	Models    []DiscoveredModel `json:"models"`
	LatencyMS int64             `json:"latency_ms"`
	Error     string            `json:"error,omitempty"`
}

// ProbeRequest configures a live connectivity & protocol auto-detection probe.
type ProbeRequest struct {
	BaseURL       string `json:"base_url"`
	APIKey        string `json:"api_key,omitempty"`
	APIKeyEnv     string `json:"api_key_env,omitempty"`
	UpstreamModel string `json:"upstream_model"`
	Protocol      string `json:"protocol,omitempty"` // "auto" | "openai_chat" | "openai_responses" | "anthropic_messages"
}

// ProtocolProbeResult summarizes the probe result for a single wire protocol.
type ProtocolProbeResult struct {
	Protocol     Protocol `json:"protocol"`
	Supported    bool     `json:"supported"`
	StatusCode   int      `json:"status_code,omitempty"`
	TTFTMS       int64    `json:"ttft_ms,omitempty"`
	LatencyMS    int64    `json:"latency_ms"`
	HasReasoning bool     `json:"has_reasoning"`
	Error        string   `json:"error,omitempty"`
}

// ProbeResponse is returned by POST /api/v1/models/probe.
type ProbeResponse struct {
	OK                  bool                  `json:"ok"`
	RecommendedProtocol string                `json:"recommended_protocol,omitempty"`
	SupportedProtocols  []string              `json:"supported_protocols"`
	Results             []ProtocolProbeResult `json:"results"`
}

func resolveProbeAPIKey(apiKey, apiKeyEnv string) string {
	if strings.TrimSpace(apiKey) != "" {
		return os.ExpandEnv(strings.TrimSpace(apiKey))
	}
	if strings.TrimSpace(apiKeyEnv) != "" {
		return os.Getenv(strings.TrimSpace(apiKeyEnv))
	}
	return ""
}

func rewriteDockerHostForHostProbe(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	if strings.EqualFold(u.Hostname(), "host.docker.internal") {
		if port := u.Port(); port != "" {
			u.Host = "127.0.0.1:" + port
		} else {
			u.Host = "127.0.0.1"
		}
		return u.String()
	}
	return trimmed
}

func normalizeModelsEndpointURL(baseURL string) string {
	base := strings.TrimRight(rewriteDockerHostForHostProbe(baseURL), "/")
	if base == "" {
		return ""
	}
	if strings.HasSuffix(base, "/models") {
		return base
	}
	u, err := url.Parse(base)
	if err == nil {
		p := strings.TrimRight(u.Path, "/")
		if p == "" {
			return base + "/v1/models"
		}
	}
	return base + "/models"
}

// DiscoverModels queries GET <base_url>/models supporting both OpenAI Bearer auth
// and Anthropic x-api-key fallback.
func DiscoverModels(ctx context.Context, client *http.Client, req DiscoverModelsRequest) DiscoverModelsResponse {
	start := time.Now()
	out := DiscoverModelsResponse{Models: []DiscoveredModel{}}
	targetURL := normalizeModelsEndpointURL(req.BaseURL)
	if targetURL == "" {
		out.Error = "base_url is required"
		return out
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	apiKey := resolveProbeAPIKey(req.APIKey, req.APIKeyEnv)
	doFetch := func(useAnthropicAuth bool) (*http.Response, []byte, error) {
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, nil, err
		}
		httpReq.Header.Set("Accept", "application/json")
		if apiKey != "" {
			if useAnthropicAuth {
				httpReq.Header.Set("x-api-key", apiKey)
				httpReq.Header.Set("anthropic-version", "2023-06-01")
			} else {
				httpReq.Header.Set("Authorization", "Bearer "+apiKey)
			}
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return resp, body, nil
	}

	resp, body, err := doFetch(false)
	if err != nil {
		out.LatencyMS = max(time.Since(start).Milliseconds(), 1)
		out.Error = err.Error()
		return out
	}
	if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && apiKey != "" {
		if resp2, body2, err2 := doFetch(true); err2 == nil {
			resp, body = resp2, body2
		}
	}

	out.LatencyMS = max(time.Since(start).Milliseconds(), 1)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out.Error = extractUpstreamErrorMessage(body, resp.StatusCode)
		return out
	}

	var parsed struct {
		Data []struct {
			ID          string `json:"id"`
			OwnedBy     string `json:"owned_by"`
			DisplayName string `json:"display_name"`
			Created     any    `json:"created"`
		} `json:"data"`
		Models []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			OwnedBy     string `json:"owned_by"`
			DisplayName string `json:"display_name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		out.Error = fmt.Sprintf("invalid models JSON response: %v", err)
		return out
	}

	seen := map[string]bool{}
	for _, m := range parsed.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out.Models = append(out.Models, DiscoveredModel{
			ID:          id,
			OwnedBy:     strings.TrimSpace(m.OwnedBy),
			DisplayName: strings.TrimSpace(m.DisplayName),
		})
	}
	for _, m := range parsed.Models {
		id := strings.TrimSpace(firstNonEmpty(m.ID, m.Name))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out.Models = append(out.Models, DiscoveredModel{
			ID:          id,
			OwnedBy:     strings.TrimSpace(m.OwnedBy),
			DisplayName: strings.TrimSpace(m.DisplayName),
		})
	}
	out.OK = true
	return out
}

// ProbeProtocols probes a provider endpoint across one or all 3 supported LLM wire protocols
// in parallel using lightweight streaming requests (supporting stream-only backends).
func ProbeProtocols(ctx context.Context, client *http.Client, req ProbeRequest) ProbeResponse {
	out := ProbeResponse{
		SupportedProtocols: []string{},
		Results:            []ProtocolProbeResult{},
	}
	baseURL := rewriteDockerHostForHostProbe(req.BaseURL)
	model := strings.TrimSpace(req.UpstreamModel)
	if baseURL == "" || model == "" {
		out.Results = []ProtocolProbeResult{{
			Protocol: Protocol(req.Protocol),
			Error:    "base_url and upstream_model are required",
		}}
		return out
	}
	if client == nil {
		client = &http.Client{}
	}

	var protos []Protocol
	reqProto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if reqProto == "" || reqProto == "auto" {
		protos = []Protocol{
			ProtocolOpenAIChat,
			ProtocolOpenAIResponses,
			ProtocolAnthropicMessages,
		}
	} else {
		p := Protocol(reqProto)
		if !p.Valid() {
			out.Results = []ProtocolProbeResult{{
				Protocol: p,
				Error:    fmt.Sprintf("unsupported protocol %q", reqProto),
			}}
			return out
		}
		protos = []Protocol{p}
	}

	apiKey := resolveProbeAPIKey(req.APIKey, req.APIKeyEnv)
	results := make([]ProtocolProbeResult, len(protos))
	var wg sync.WaitGroup
	for i, p := range protos {
		wg.Add(1)
		go func(idx int, proto Protocol) {
			defer wg.Done()
			results[idx] = probeSingleProtocol(ctx, client, baseURL, apiKey, model, proto)
		}(i, p)
	}
	wg.Wait()

	out.Results = results
	for _, r := range results {
		if r.Supported {
			out.SupportedProtocols = append(out.SupportedProtocols, string(r.Protocol))
		}
	}
	if len(out.SupportedProtocols) > 0 {
		out.OK = true
		out.RecommendedProtocol = recommendProtocolForModel(model, out.SupportedProtocols)
	}
	return out
}

var openAIReasoningSeriesRe = regexp.MustCompile(`(?i)(?:^|[/\-_:.])o[134](?:$|[/\-_:.])`)

// recommendProtocolForModel selects the preferred wire protocol for a model family
// from the protocols actually verified as supported by the upstream probe.
func recommendProtocolForModel(model string, supported []string) string {
	if len(supported) == 0 {
		return ""
	}
	has := make(map[string]bool, len(supported))
	for _, p := range supported {
		has[p] = true
	}
	m := strings.ToLower(strings.TrimSpace(model))
	var pref []Protocol
	switch {
	case strings.Contains(m, "claude") || strings.Contains(m, "anthropic"):
		pref = []Protocol{ProtocolAnthropicMessages, ProtocolOpenAIChat, ProtocolOpenAIResponses}
	case strings.Contains(m, "gpt") || strings.Contains(m, "codex") || strings.Contains(m, "openai/") || openAIReasoningSeriesRe.MatchString(m):
		pref = []Protocol{ProtocolOpenAIResponses, ProtocolOpenAIChat, ProtocolAnthropicMessages}
	default:
		// Google (gemini / google/) and all other model families prefer openai_chat.
		pref = []Protocol{ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages}
	}
	for _, p := range pref {
		if has[string(p)] {
			return string(p)
		}
	}
	return supported[0]
}

func probeSingleProtocol(ctx context.Context, client *http.Client, baseURL, apiKey, model string, proto Protocol) ProtocolProbeResult {
	start := time.Now()
	res := ProtocolProbeResult{Protocol: proto}

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var payload map[string]any
	switch proto {
	case ProtocolOpenAIChat:
		payload = map[string]any{
			"model":      model,
			"stream":     true,
			"max_tokens": 64,
			"messages":   []map[string]any{{"role": "user", "content": "Reply OK"}},
		}
	case ProtocolOpenAIResponses:
		payload = map[string]any{
			"model":             model,
			"stream":            true,
			"max_output_tokens": 64,
			"input":             "Reply OK",
		}
	case ProtocolAnthropicMessages:
		payload = map[string]any{
			"model":      model,
			"stream":     true,
			"max_tokens": 64,
			"messages":   []map[string]any{{"role": "user", "content": "Reply OK"}},
		}
	}

	bodyBytes, _ := json.Marshal(payload)
	endpoint := upstreamEndpointURL(baseURL, proto)
	httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		res.LatencyMS = max(time.Since(start).Milliseconds(), 1)
		res.Error = err.Error()
		return res
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	if apiKey != "" {
		if proto == ProtocolAnthropicMessages {
			httpReq.Header.Set("x-api-key", apiKey)
			httpReq.Header.Set("anthropic-version", "2023-06-01")
		} else {
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		res.LatencyMS = max(time.Since(start).Milliseconds(), 1)
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()

	res.StatusCode = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		res.LatencyMS = max(time.Since(start).Milliseconds(), 1)
		res.Error = extractUpstreamErrorMessage(errBody, resp.StatusCode)
		return res
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		dec := newStreamDecoder(proto)
		var col Collector
		var ttftMS int64
		sawValidEvent := false
		hasReasoning := false
		var streamErr string

		emit := func(ev Event) {
			if ev.Kind == EvError {
				if streamErr == "" {
					streamErr = firstNonEmpty(ev.Text, "upstream stream error")
				}
				return
			}
			if ev.Kind == EvThink {
				hasReasoning = true
			}
			if ev.Usage.Reasoning > 0 {
				hasReasoning = true
			}
			if isContentEvent(ev.Kind) {
				sawValidEvent = true
				if ttftMS == 0 {
					ttftMS = max(time.Since(start).Milliseconds(), 1)
				}
			}
			if ev.Kind == EvStart || ev.Kind == EvStop || ev.Kind == EvUsage {
				sawValidEvent = true
			}
			col.Add(ev)
		}

		readErr := readSSE(resp.Body, func(evName, data string) error {
			return dec.Decode(evName, data, emit)
		})
		dec.Flush(emit)
		parsed := col.Finish()
		if parsed.Usage.Reasoning > 0 {
			hasReasoning = true
		}
		res.LatencyMS = max(time.Since(start).Milliseconds(), 1)
		res.TTFTMS = ttftMS
		res.HasReasoning = hasReasoning
		if streamErr != "" {
			res.Error = streamErr
			return res
		}
		if readErr != nil && !sawValidEvent {
			res.Error = readErr.Error()
			return res
		}
		if !sawValidEvent {
			res.Error = "empty SSE stream"
			return res
		}
		res.Supported = true
		return res
	}

	// Non-streaming JSON fallback (some providers return JSON even when stream: true)
	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	res.LatencyMS = max(time.Since(start).Milliseconds(), 1)
	res.TTFTMS = res.LatencyMS
	if err != nil {
		res.Error = err.Error()
		return res
	}
	parsed, parseErr := parseOutboundResponse(proto, rawBody)
	if parseErr != nil {
		res.Error = fmt.Sprintf("invalid %s JSON response: %v", proto, parseErr)
		return res
	}
	if parsed.Usage.Reasoning > 0 {
		res.HasReasoning = true
	}
	for _, p := range parsed.Parts {
		if p.Kind == PartThinking {
			res.HasReasoning = true
		}
	}
	res.Supported = true
	return res
}
