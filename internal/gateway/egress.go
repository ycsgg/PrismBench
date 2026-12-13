package gateway

import (
	"fmt"
	"net/http"
	"strings"
)

// Layer C — Self-Contained Family Egress Drivers.
// EgressDriver owns the outbound provider-family wire contract: endpoint URL,
// authentication headers, pass-through/translated request preparation (including
// family cache breakpoints, thinking/reasoning, role mapping, tool flattening,
// and max_tokens clamping), response decoding, and SSE stream decoding.
type EgressDriver interface {
	Protocol() Protocol
	EndpointURL(baseURL string) string
	ApplyAuthHeaders(upReq *http.Request, clientHdr http.Header, upstream UpstreamConfig, passThrough bool)
	PreparePassThrough(ex *Exchange)
	PrepareRequest(ex *Exchange)
	EncodeRequest(req *Request, upstreamModel string) ([]byte, error)
	DecodeResponse(body []byte) (*Result, error)
	NewStreamDecoder() StreamDecoder
}

var (
	anthropicDriver       EgressDriver = AnthropicDriver{}
	openAIResponsesDriver EgressDriver = OpenAIResponsesDriver{}
	openAIChatDriver      EgressDriver = OpenAIChatDriver{}
)

func egressDriverFor(proto Protocol) (EgressDriver, error) {
	switch proto {
	case ProtocolAnthropicMessages:
		return anthropicDriver, nil
	case ProtocolOpenAIResponses:
		return openAIResponsesDriver, nil
	case ProtocolOpenAIChat:
		return openAIChatDriver, nil
	default:
		return nil, fmt.Errorf("unsupported outbound protocol %q", proto)
	}
}

// ---- Anthropic Messages Family Egress Driver -------------------------------

// AnthropicDriver owns the Anthropic Messages egress contract: 3-breakpoint
// ephemeral prompt caching, signed extended thinking + multi-turn guard,
// developer/system role mapping, tool pairing & flattening, and cache_write_1h usage.
type AnthropicDriver struct{}

func (AnthropicDriver) Protocol() Protocol { return ProtocolAnthropicMessages }

func (AnthropicDriver) EndpointURL(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/messages") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

func (AnthropicDriver) ApplyAuthHeaders(upReq *http.Request, clientHdr http.Header, upstream UpstreamConfig, passThrough bool) {
	if apiKey := upstream.ResolvedAPIKey(); apiKey != "" {
		upReq.Header.Set("x-api-key", apiKey)
	}
	ver := upstream.AnthropicVersion
	if passThrough {
		if cv := clientHdr.Get("anthropic-version"); cv != "" {
			ver = cv
		}
		if beta := clientHdr.Get("anthropic-beta"); beta != "" {
			upReq.Header.Set("anthropic-beta", beta)
		}
	}
	upReq.Header.Set("anthropic-version", ver)
	for k, v := range upstream.Headers {
		upReq.Header.Set(k, v)
	}
}

func (AnthropicDriver) PreparePassThrough(ex *Exchange) {
	if ex.Upstream.Model != "" {
		ex.RawMap["model"] = ex.Upstream.Model
	}
	if ex.Upstream.MaxOutputTokens > 0 {
		if existing, ok := ex.RawMap["max_tokens"].(float64); ok {
			if int(existing) <= 0 || int(existing) > ex.Upstream.MaxOutputTokens {
				ex.RawMap["max_tokens"] = ex.Upstream.MaxOutputTokens
			}
		} else {
			ex.RawMap["max_tokens"] = ex.Upstream.MaxOutputTokens
		}
	}
}

func (AnthropicDriver) PrepareRequest(ex *Exchange) {
	if ex.Upstream.MaxOutputTokens > 0 {
		if ex.Req.MaxTokens <= 0 || ex.Req.MaxTokens > ex.Upstream.MaxOutputTokens {
			ex.Req.MaxTokens = ex.Upstream.MaxOutputTokens
		}
	}
}

func (AnthropicDriver) EncodeRequest(req *Request, upstreamModel string) ([]byte, error) {
	return buildAnthropicRequest(req, upstreamModel)
}

func (AnthropicDriver) DecodeResponse(body []byte) (*Result, error) {
	return parseAnthropicResponse(body)
}

func (AnthropicDriver) NewStreamDecoder() StreamDecoder {
	return newAnthropicStreamDecoder()
}

// ---- OpenAI Responses Family Egress Driver ---------------------------------

// OpenAIResponsesDriver owns the OpenAI Responses egress contract:
// prompt_cache_key injection, reasoning.effort + summary, max_output_tokens clamp,
// namespace tool flattening, and non-leaking cross-family reasoning translation.
type OpenAIResponsesDriver struct{}

func (OpenAIResponsesDriver) Protocol() Protocol { return ProtocolOpenAIResponses }

func (OpenAIResponsesDriver) EndpointURL(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/responses") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/responses"
	}
	return base + "/v1/responses"
}

func (OpenAIResponsesDriver) ApplyAuthHeaders(upReq *http.Request, _ http.Header, upstream UpstreamConfig, _ bool) {
	if apiKey := upstream.ResolvedAPIKey(); apiKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, v := range upstream.Headers {
		upReq.Header.Set(k, v)
	}
}

func (OpenAIResponsesDriver) PreparePassThrough(ex *Exchange) {
	if ex.Upstream.Model != "" {
		ex.RawMap["model"] = ex.Upstream.Model
	}
	if ex.Upstream.MaxOutputTokens > 0 {
		if existing, ok := ex.RawMap["max_output_tokens"].(float64); ok {
			if int(existing) <= 0 || int(existing) > ex.Upstream.MaxOutputTokens {
				ex.RawMap["max_output_tokens"] = ex.Upstream.MaxOutputTokens
			}
		}
	}
}

func (OpenAIResponsesDriver) PrepareRequest(ex *Exchange) {
	if ex.Upstream.MaxOutputTokens > 0 {
		if ex.Req.MaxTokens <= 0 || ex.Req.MaxTokens > ex.Upstream.MaxOutputTokens {
			ex.Req.MaxTokens = ex.Upstream.MaxOutputTokens
		}
	}
	if !ex.SkipPrefixMutation && ex.Req.PromptCacheKey == "" && ex.TrialID != "" && ex.TrialID != "default" {
		ex.Req.PromptCacheKey = ex.TrialID
	}
}

func (OpenAIResponsesDriver) EncodeRequest(req *Request, upstreamModel string) ([]byte, error) {
	return buildOpenAIResponsesRequest(req, upstreamModel)
}

func (OpenAIResponsesDriver) DecodeResponse(body []byte) (*Result, error) {
	return parseOpenAIResponsesResponse(body)
}

func (OpenAIResponsesDriver) NewStreamDecoder() StreamDecoder {
	return newOpenAIResponsesStreamDecoder()
}

// ---- OpenAI Chat Completions Family Egress Driver --------------------------

// OpenAIChatDriver owns the OpenAI Chat Completions egress contract:
// stream_options.include_usage injection, reasoning_content / reasoning_effort,
// mid-conversation developer->system normalization, tool flattening, and max_tokens clamp.
type OpenAIChatDriver struct{}

func (OpenAIChatDriver) Protocol() Protocol { return ProtocolOpenAIChat }

func (OpenAIChatDriver) EndpointURL(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

func (OpenAIChatDriver) ApplyAuthHeaders(upReq *http.Request, _ http.Header, upstream UpstreamConfig, _ bool) {
	if apiKey := upstream.ResolvedAPIKey(); apiKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, v := range upstream.Headers {
		upReq.Header.Set(k, v)
	}
}

func (OpenAIChatDriver) PreparePassThrough(ex *Exchange) {
	if ex.Upstream.Model != "" {
		ex.RawMap["model"] = ex.Upstream.Model
	}
	if ex.Upstream.MaxOutputTokens > 0 {
		if existing, ok := ex.RawMap["max_tokens"].(float64); ok {
			if int(existing) <= 0 || int(existing) > ex.Upstream.MaxOutputTokens {
				ex.RawMap["max_tokens"] = ex.Upstream.MaxOutputTokens
			}
		}
	}
	if ex.Req != nil && ex.Req.Stream {
		ensureChatStreamIncludeUsage(ex.RawMap)
	}
}

func (OpenAIChatDriver) PrepareRequest(ex *Exchange) {
	if ex.Upstream.MaxOutputTokens > 0 {
		if ex.Req.MaxTokens <= 0 || ex.Req.MaxTokens > ex.Upstream.MaxOutputTokens {
			ex.Req.MaxTokens = ex.Upstream.MaxOutputTokens
		}
	}
}

func (OpenAIChatDriver) EncodeRequest(req *Request, upstreamModel string) ([]byte, error) {
	return buildOpenAIChatRequest(req, upstreamModel)
}

func (OpenAIChatDriver) DecodeResponse(body []byte) (*Result, error) {
	return parseOpenAIChatResponse(body)
}

func (OpenAIChatDriver) NewStreamDecoder() StreamDecoder {
	return newOpenAIChatStreamDecoder()
}

func ensureChatStreamIncludeUsage(rawMap map[string]any) {
	so, ok := rawMap["stream_options"].(map[string]any)
	if !ok || so == nil {
		rawMap["stream_options"] = map[string]any{"include_usage": true}
		return
	}
	if _, exists := so["include_usage"]; !exists {
		so["include_usage"] = true
	}
}

// ---- Internal Compatibility Helpers (probe.go & unit tests) ----------------

func upstreamEndpointURL(baseURL string, proto Protocol) string {
	drv, err := egressDriverFor(proto)
	if err != nil {
		return strings.TrimRight(baseURL, "/")
	}
	return drv.EndpointURL(baseURL)
}

func parseOutboundResponse(proto Protocol, body []byte) (*Result, error) {
	drv, err := egressDriverFor(proto)
	if err != nil {
		return nil, err
	}
	return drv.DecodeResponse(body)
}

func newStreamDecoder(proto Protocol) StreamDecoder {
	drv, err := egressDriverFor(proto)
	if err != nil {
		return newOpenAIChatStreamDecoder()
	}
	return drv.NewStreamDecoder()
}
