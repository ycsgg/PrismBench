package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecommendProtocolForModel(t *testing.T) {
	allSupported := []string{
		string(ProtocolOpenAIChat),
		string(ProtocolOpenAIResponses),
		string(ProtocolAnthropicMessages),
	}

	cases := []struct {
		name      string
		model     string
		supported []string
		want      string
	}{
		// Anthropic family
		{"claude sonnet", "claude-sonnet-4-6", allSupported, string(ProtocolAnthropicMessages)},
		{"claude prefixed", "anthropic/claude-3-7-sonnet", allSupported, string(ProtocolAnthropicMessages)},
		{"claude fallback chat", "claude-opus-4-6", []string{"openai_chat", "openai_responses"}, string(ProtocolOpenAIChat)},
		{"claude fallback responses", "claude-opus-4-6", []string{"openai_responses"}, string(ProtocolOpenAIResponses)},

		// OpenAI family
		{"gpt-6-sol", "gpt-6-sol", allSupported, string(ProtocolOpenAIResponses)},
		{"gpt-5-codex", "gpt-5-codex", allSupported, string(ProtocolOpenAIResponses)},
		{"codex-mini", "codex-mini-latest", allSupported, string(ProtocolOpenAIResponses)},
		{"openai slash", "openai/custom-model", allSupported, string(ProtocolOpenAIResponses)},
		{"o1 exact", "o1", allSupported, string(ProtocolOpenAIResponses)},
		{"o1-mini", "o1-mini", allSupported, string(ProtocolOpenAIResponses)},
		{"o3 exact", "o3", allSupported, string(ProtocolOpenAIResponses)},
		{"o3-mini", "o3-mini", allSupported, string(ProtocolOpenAIResponses)},
		{"o4-mini-high", "o4-mini-high", allSupported, string(ProtocolOpenAIResponses)},
		{"openai/o3", "openai/o3", allSupported, string(ProtocolOpenAIResponses)},
		{"azure:o4-mini", "azure:o4-mini", allSupported, string(ProtocolOpenAIResponses)},
		{"openai fallback chat", "gpt-6-sol", []string{"openai_chat", "anthropic_messages"}, string(ProtocolOpenAIChat)},

		// Boundary-safe non-OpenAI names containing o1/o3/o4 substrings
		{"pro1 not o1", "pro1", allSupported, string(ProtocolOpenAIChat)},
		{"pro3 not o3", "pro3", allSupported, string(ProtocolOpenAIChat)},
		{"gemini-2.5-pro1 not o1", "gemini-2.5-pro1", allSupported, string(ProtocolOpenAIChat)},
		{"gemini-pro3 not o3", "gemini-pro3", allSupported, string(ProtocolOpenAIChat)},
		{"foo4 not o4", "foo4", allSupported, string(ProtocolOpenAIChat)},
		{"o300 not o3", "o300", allSupported, string(ProtocolOpenAIChat)},

		// Google & other families
		{"gemini-4-hydrogen", "gemini-4-hydrogen", allSupported, string(ProtocolOpenAIChat)},
		{"google/gemini-2.5-pro", "google/gemini-2.5-pro", allSupported, string(ProtocolOpenAIChat)},
		{"deepseek-r1", "deepseek-r1", allSupported, string(ProtocolOpenAIChat)},
		{"google fallback responses", "gemini-4-hydrogen", []string{"openai_responses", "anthropic_messages"}, string(ProtocolOpenAIResponses)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := recommendProtocolForModel(tc.model, tc.supported)
			if got != tc.want {
				t.Fatalf("recommendProtocolForModel(%q, %v) = %q, want %q", tc.model, tc.supported, got, tc.want)
			}
		})
	}
}

func TestProbeProtocolsFamilyRecommendationPreservesOrder(t *testing.T) {
	mockProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case "/v1/responses":
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n")
		case "/v1/messages":
			_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":1}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockProvider.Close()

	for _, tc := range []struct {
		model string
		want  string
	}{
		{"claude-sonnet-4-6", "anthropic_messages"},
		{"gpt-6-sol", "openai_responses"},
		{"gemini-4-hydrogen", "openai_chat"},
	} {
		res := ProbeProtocols(context.Background(), mockProvider.Client(), ProbeRequest{
			BaseURL:       mockProvider.URL + "/v1",
			UpstreamModel: tc.model,
			Protocol:      "auto",
		})
		if !res.OK {
			t.Fatalf("probe %s failed: %+v", tc.model, res)
		}
		if res.RecommendedProtocol != tc.want {
			t.Fatalf("probe %s RecommendedProtocol = %q, want %q", tc.model, res.RecommendedProtocol, tc.want)
		}
		wantOrder := []string{"openai_chat", "openai_responses", "anthropic_messages"}
		if len(res.SupportedProtocols) != 3 ||
			res.SupportedProtocols[0] != wantOrder[0] ||
			res.SupportedProtocols[1] != wantOrder[1] ||
			res.SupportedProtocols[2] != wantOrder[2] {
			t.Fatalf("probe %s SupportedProtocols order changed: got %v, want %v", tc.model, res.SupportedProtocols, wantOrder)
		}
	}
}

func TestAnthropicThreeBreakpointCachingAndEdgeCases(t *testing.T) {
	// 1. Standard 3 breakpoints: tools[last], system, and last cacheable message block.
	req := &Request{
		Model:  "claude-sonnet-4-6",
		System: "You are a helpful coding agent.",
		Messages: []Message{
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "List files"}}},
			{Role: "assistant", Parts: []Part{
				{Kind: PartThinking, Text: "let me inspect", Signature: "sig_ok"},
				{Kind: PartToolCall, ID: "call_1", Name: "shell", Args: json.RawMessage(`{"cmd":"ls"}`)},
			}},
			{Role: "user", Parts: []Part{
				{Kind: PartToolResult, CallID: "call_1", Text: "README.md"},
				{Kind: PartText, Text: "   "}, // whitespace-only text must NOT receive cache_control
			}},
		},
		Tools: []Tool{
			{Type: "function", Name: "read_file", Description: "read", Schema: json.RawMessage(`{"type":"object"}`)},
			{
				Type: "namespace",
				Name: "mcp_ops",
				Raw:  json.RawMessage(`{"type":"namespace","name":"mcp_ops","tools":[{"type":"function","name":"shell","description":"run shell","parameters":{"type":"object"}}]}`),
			},
			{Type: "web_search_preview", Name: "web_search_preview", Raw: json.RawMessage(`{"type":"web_search_preview"}`)},
		},
		ToolChoice: "auto",
	}

	raw, err := buildAnthropicRequest(req, "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("buildAnthropicRequest: %v", err)
	}
	var out struct {
		System []struct {
			Text         string            `json:"text"`
			CacheControl map[string]string `json:"cache_control"`
		} `json:"system"`
		Tools []struct {
			Name         string            `json:"name"`
			CacheControl map[string]string `json:"cache_control"`
		} `json:"tools"`
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type         string            `json:"type"`
				Text         string            `json:"text"`
				CacheControl map[string]string `json:"cache_control"`
			} `json:"content"`
		} `json:"messages"`
		ToolChoice map[string]any `json:"tool_choice"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Breakpoint 1: tools flattened (read_file + shell; web_search_preview dropped) and ONLY last tool marked.
	if len(out.Tools) != 2 || out.Tools[0].Name != "read_file" || out.Tools[1].Name != "shell" {
		t.Fatalf("unexpected flattened tools: %+v", out.Tools)
	}
	if out.Tools[0].CacheControl != nil {
		t.Fatalf("expected tools[0] to have no cache_control, got %+v", out.Tools[0].CacheControl)
	}
	if out.Tools[1].CacheControl["type"] != "ephemeral" {
		t.Fatalf("expected tools[last] cache_control=ephemeral, got %+v", out.Tools[1].CacheControl)
	}

	// Breakpoint 2: system marked.
	if len(out.System) != 1 || out.System[0].CacheControl["type"] != "ephemeral" {
		t.Fatalf("expected system cache_control=ephemeral, got %+v", out.System)
	}

	// Breakpoint 3: reverse scan skips trailing whitespace-only text and marks tool_result instead.
	lastMsg := out.Messages[len(out.Messages)-1]
	if len(lastMsg.Content) != 2 {
		t.Fatalf("unexpected last message content: %+v", lastMsg.Content)
	}
	if lastMsg.Content[1].Type != "text" || lastMsg.Content[1].CacheControl != nil {
		t.Fatalf("whitespace-only text block must not be marked: %+v", lastMsg.Content[1])
	}
	if lastMsg.Content[0].Type != "tool_result" || lastMsg.Content[0].CacheControl["type"] != "ephemeral" {
		t.Fatalf("expected tool_result to receive message cache breakpoint, got %+v", lastMsg.Content[0])
	}

	// 2. Whitespace-only system & empty messages fallback (" ") must NOT get cache_control.
	emptyReq := &Request{
		Model:      "claude-sonnet-4-6",
		System:     "   \n\t  ",
		Tools:      []Tool{{Type: "web_search_preview", Raw: json.RawMessage(`{"type":"web_search_preview"}`)}},
		ToolChoice: "required",
	}
	rawEmpty, err := buildAnthropicRequest(emptyReq, "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("buildAnthropicRequest empty: %v", err)
	}
	var outEmpty map[string]any
	_ = json.Unmarshal(rawEmpty, &outEmpty)
	if _, exists := outEmpty["system"]; exists {
		t.Fatalf("expected whitespace-only system to be omitted, got %v", outEmpty["system"])
	}
	if _, exists := outEmpty["tools"]; exists {
		t.Fatalf("expected foreign-only tools to be dropped, got %v", outEmpty["tools"])
	}
	if _, exists := outEmpty["tool_choice"]; exists {
		t.Fatalf("expected tool_choice to be omitted when no tools remain, got %v", outEmpty["tool_choice"])
	}
	if strings.Contains(string(rawEmpty), `"cache_control"`) {
		t.Fatalf("fallback whitespace message must not receive cache_control: %s", string(rawEmpty))
	}
}

func TestAnthropicThinkingSignatureAndCanEnableGuard(t *testing.T) {
	// Case 1: Unsigned thinking block from Responses/Chat must NOT be emitted;
	// and since the assistant message in the active tool loop has no signed thinking,
	// top-level "thinking" must be omitted to avoid 400 on Claude 3.7/4.0/4.5.
	reqToolLoopUnsigned := &Request{
		Model:    "claude-sonnet-4-5",
		Thinking: true,
		Effort:   "xhigh",
		Messages: []Message{
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "Fix bug"}}},
			{Role: "assistant", Parts: []Part{
				{Kind: PartThinking, Text: "unsigned summary from responses"},
				{Kind: PartToolCall, ID: "call_1", Name: "shell", Args: json.RawMessage(`{"cmd":"ls"}`)},
			}},
			{Role: "user", Parts: []Part{{Kind: PartToolResult, CallID: "call_1", Text: "app.go"}}},
			{Role: "developer", Parts: []Part{{Kind: PartText, Text: "mid-turn reminder"}}},
		},
		Tools: []Tool{{Type: "function", Name: "shell"}},
	}
	b1, err := buildAnthropicRequest(reqToolLoopUnsigned, "claude-sonnet-4-5")
	if err != nil {
		t.Fatalf("buildAnthropicRequest: %v", err)
	}
	if strings.Contains(string(b1), `"type":"thinking"`) {
		t.Fatalf("unsigned thinking block leaked into Anthropic request: %s", string(b1))
	}
	var m1 map[string]any
	_ = json.Unmarshal(b1, &m1)
	if _, hasThinking := m1["thinking"]; hasThinking {
		t.Fatalf("expected top-level thinking to be omitted when active tool-loop assistant lacks signed thinking: %s", string(b1))
	}

	// Case 2: Signed thinking block in active tool loop -> preserved AND thinking enabled with xhigh budget.
	reqToolLoopSigned := &Request{
		Model:    "claude-sonnet-4-5",
		Thinking: true,
		Effort:   "xhigh",
		Messages: []Message{
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "Fix bug"}}},
			{Role: "assistant", Parts: []Part{
				{Kind: PartThinking, Text: "signed reasoning", Signature: "sig_valid_123"},
				{Kind: PartToolCall, ID: "call_1", Name: "shell", Args: json.RawMessage(`{"cmd":"ls"}`)},
			}},
			{Role: "user", Parts: []Part{{Kind: PartToolResult, CallID: "call_1", Text: "app.go"}}},
		},
		Tools: []Tool{{Type: "function", Name: "shell"}},
	}
	b2, err := buildAnthropicRequest(reqToolLoopSigned, "claude-sonnet-4-5")
	if err != nil {
		t.Fatalf("buildAnthropicRequest: %v", err)
	}
	var m2 map[string]any
	_ = json.Unmarshal(b2, &m2)
	th, ok := m2["thinking"].(map[string]any)
	if !ok || th["type"] != "enabled" || int(th["budget_tokens"].(float64)) != 16384 {
		t.Fatalf("expected thinking enabled with xhigh budget=16384, got %+v", m2["thinking"])
	}
	if !strings.Contains(string(b2), `"signature":"sig_valid_123"`) {
		t.Fatalf("expected signed thinking block to be preserved: %s", string(b2))
	}

	// Case 3: Prior completed turn without thinking + NEW real user message -> thinking enabled!
	reqNewUserTurn := &Request{
		Model:    "claude-sonnet-4-5",
		Thinking: true,
		Effort:   "high",
		Messages: []Message{
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "Hello"}}},
			{Role: "assistant", Parts: []Part{{Kind: PartText, Text: "Hi!"}}},
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "Now solve this hard problem"}}},
		},
	}
	b3, err := buildAnthropicRequest(reqNewUserTurn, "claude-sonnet-4-5")
	if err != nil {
		t.Fatalf("buildAnthropicRequest: %v", err)
	}
	var m3 map[string]any
	_ = json.Unmarshal(b3, &m3)
	if _, ok := m3["thinking"].(map[string]any); !ok {
		t.Fatalf("expected thinking enabled on fresh real user turn: %s", string(b3))
	}
}

func TestAnthropicUsageThinkingTokens(t *testing.T) {
	body := []byte(`{
		"id": "msg_th1",
		"model": "claude-sonnet-4-6",
		"stop_reason": "end_turn",
		"content": [{"type": "text", "text": "42"}],
		"usage": {
			"input_tokens": 100,
			"output_tokens": 250,
			"cache_read_input_tokens": 800,
			"output_tokens_details": {"thinking_tokens": 190}
		}
	}`)
	res, err := parseAnthropicResponse(body)
	if err != nil {
		t.Fatalf("parseAnthropicResponse: %v", err)
	}
	if res.Usage.Reasoning != 190 || res.Usage.CacheRead != 800 || res.Usage.Output != 250 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}

	dec := newAnthropicStreamDecoder()
	var col Collector
	_ = dec.Decode("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":300,"output_tokens_details":{"thinking_tokens":210}}}`, col.Add)
	streamRes := col.Finish()
	if streamRes.Usage.Reasoning != 210 || streamRes.Usage.Output != 300 {
		t.Fatalf("unexpected streamed usage: %+v", streamRes.Usage)
	}
}

func TestOpenAIChatDeveloperNormalizationAndToolChoiceGuard(t *testing.T) {
	req := &Request{
		Model:  "gemini-4-hydrogen",
		System: "Top system",
		Messages: []Message{
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "hi"}}},
			{Role: "assistant", Parts: []Part{{Kind: PartText, Text: "hello"}}},
			{Role: "developer", Parts: []Part{{Kind: PartText, Text: "mid-turn instructions"}}},
			{Role: "user", Parts: []Part{{Kind: PartText, Text: "continue"}}},
		},
		Tools: []Tool{
			{Type: "web_search_20250305", Name: "web_search", Raw: json.RawMessage(`{"type":"web_search_20250305","name":"web_search"}`)},
		},
		ToolChoice: "required",
	}
	raw, err := buildOpenAIChatRequest(req, "gemini-4-hydrogen")
	if err != nil {
		t.Fatalf("buildOpenAIChatRequest: %v", err)
	}
	var out struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Tools      []any `json:"tools"`
		ToolChoice any   `json:"tool_choice"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Messages) != 5 || out.Messages[3].Role != "system" || out.Messages[3].Content != "mid-turn instructions" {
		t.Fatalf("expected mid-conversation developer normalized to system, got %+v", out.Messages)
	}
	if len(out.Tools) != 0 {
		t.Fatalf("expected foreign server tool dropped, got %+v", out.Tools)
	}
	if out.ToolChoice != nil {
		t.Fatalf("expected tool_choice omitted when no function tools remain, got %+v", out.ToolChoice)
	}
}

func TestOpenAIResponsesPromptCacheKeyToolFilteringAndNoSignatureLeak(t *testing.T) {
	// 1. Parse + build round-trip of prompt_cache_key.
	inBody := []byte(`{"model":"gpt-6-sol","input":"hi","prompt_cache_key":"codex-session-99"}`)
	parsed, err := parseOpenAIResponsesRequest(inBody)
	if err != nil {
		t.Fatalf("parseOpenAIResponsesRequest: %v", err)
	}
	if parsed.PromptCacheKey != "codex-session-99" {
		t.Fatalf("PromptCacheKey = %q, want codex-session-99", parsed.PromptCacheKey)
	}
	built, err := buildOpenAIResponsesRequest(parsed, "gpt-6-sol")
	if err != nil {
		t.Fatalf("buildOpenAIResponsesRequest: %v", err)
	}
	if !strings.Contains(string(built), `"prompt_cache_key":"codex-session-99"`) {
		t.Fatalf("expected prompt_cache_key emitted, got %s", string(built))
	}

	// 2. End-to-end Anthropic -> OpenAI Responses via gateway.Server:
	//    - injects prompt_cache_key = trialID for non-auxiliary, non-default trials
	//    - drops Anthropic server tools & guards tool_choice
	//    - does NOT leak Anthropic thinking signature into encrypted_content
	var captured []map[string]any
	mockResponses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		captured = append(captured, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "resp_1",
			"object": "response",
			"status": "completed",
			"model":  "gpt-6-sol",
			"output": []map[string]any{{
				"type":    "message",
				"role":    "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "ok"}},
			}},
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 5},
		})
	}))
	defer mockResponses.Close()

	gw, err := NewServer(&Config{
		Upstream: UpstreamConfig{
			Protocol: ProtocolOpenAIResponses,
			BaseURL:  mockResponses.URL,
			Model:    "gpt-6-sol",
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	anthReq := `{
		"model": "claude-sonnet-4-6",
		"max_tokens": 256,
		"system": "You are Claude Code.",
		"messages": [
			{"role": "user", "content": "Hello"},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "internal thought", "signature": "anthropic_sig_secret"},
				{"type": "text", "text": "Hi"}
			]},
			{"role": "user", "content": "Next"}
		],
		"tools": [
			{"type": "web_search_20250305", "name": "web_search", "max_uses": 5}
		],
		"tool_choice": {"type": "auto"}
	}`

	// Request 1: explicit trialID -> prompt_cache_key injected, foreign tool & tool_choice dropped, no signature leak.
	resp1 := postJSON(t, gwSrv.URL+"/v1/messages", anthReq, map[string]string{"X-Prism-Trial-ID": "trial-abc-123"})
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp1.Body)
		t.Fatalf("status=%d body=%s", resp1.StatusCode, string(b))
	}

	// Request 2: default trialID -> prompt_cache_key NOT injected.
	resp2 := postJSON(t, gwSrv.URL+"/v1/messages", anthReq, nil)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("status=%d body=%s", resp2.StatusCode, string(b))
	}

	if len(captured) != 2 {
		t.Fatalf("expected 2 captured requests, got %d", len(captured))
	}
	if captured[0]["prompt_cache_key"] != "trial-abc-123" {
		t.Fatalf("expected prompt_cache_key=trial-abc-123, got %v", captured[0]["prompt_cache_key"])
	}
	if _, exists := captured[0]["tools"]; exists {
		t.Fatalf("expected Anthropic web_search_20250305 dropped, got %v", captured[0]["tools"])
	}
	if _, exists := captured[0]["tool_choice"]; exists {
		t.Fatalf("expected tool_choice dropped when no function tools remain, got %v", captured[0]["tool_choice"])
	}
	rawCap0, _ := json.Marshal(captured[0])
	if strings.Contains(string(rawCap0), "anthropic_sig_secret") || strings.Contains(string(rawCap0), "encrypted_content") {
		t.Fatalf("Anthropic thinking signature leaked into Responses request: %s", string(rawCap0))
	}
	if _, exists := captured[1]["prompt_cache_key"]; exists {
		t.Fatalf("expected no prompt_cache_key for default trial, got %v", captured[1]["prompt_cache_key"])
	}
}
