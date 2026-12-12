package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

type assistantModelEndpoint struct {
	AssetID         string
	Protocol        gateway.Protocol
	EndpointURL     string
	APIKey          string
	UpstreamModel   string
	MaxOutputTokens int
	Headers         map[string]string
}

type assistantTurnCallbacks struct {
	OnThinkingDelta func(delta string)
	OnTextDelta     func(delta string)
}

type assistantLLMResponse struct {
	Content   string
	Reasoning string
	ToolCalls []domain.AssistantToolCall
}

func resolveAssistantModelEndpoint(asset *domain.Asset) (*assistantModelEndpoint, error) {
	if asset == nil || asset.Kind != domain.AssetKindModel {
		return nil, fmt.Errorf("valid model asset is required")
	}
	spec := asset.Spec
	if spec == nil {
		spec = map[string]any{}
	}

	strVal := func(k string) string {
		if v, ok := spec[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}

	protoRaw := strings.ToLower(strVal("protocol"))
	proto := gateway.ProtocolOpenAIChat
	switch protoRaw {
	case "anthropic", "anthropic_messages":
		proto = gateway.ProtocolAnthropicMessages
	case "openai_responses":
		// Use OpenAI Chat Completions path for broad tool-calling SSE compatibility
		proto = gateway.ProtocolOpenAIChat
	default:
		proto = gateway.ProtocolOpenAIChat
	}

	baseURL := rewriteDockerHostToLocalhost(strVal("base_url"))
	explicitBase := baseURL != ""
	if baseURL == "" {
		if proto == gateway.ProtocolAnthropicMessages {
			baseURL = "https://api.anthropic.com"
		} else {
			baseURL = "https://api.openai.com/v1"
		}
	}

	endpointURL := buildAssistantEndpointURL(baseURL, proto)

	apiKey := ""
	if raw := strVal("api_key"); raw != "" {
		apiKey = os.ExpandEnv(raw)
	} else if envName := strVal("api_key_env"); envName != "" {
		apiKey = os.Getenv(envName)
	} else if !explicitBase {
		if proto == gateway.ProtocolAnthropicMessages {
			apiKey = os.Getenv("ANTHROPIC_API_KEY")
		} else {
			apiKey = os.Getenv("OPENAI_API_KEY")
		}
	}

	upstreamModel := nonEmptyOr(strVal("upstream_model"), nonEmptyOr(strVal("model"), asset.ID))

	maxOut := 0
	if v, ok := spec["max_output_tokens"]; ok {
		switch n := v.(type) {
		case int:
			maxOut = n
		case int64:
			maxOut = int(n)
		case float64:
			maxOut = int(n)
		}
	}

	headers := map[string]string{}
	if rawHdrs, ok := spec["headers"].(map[string]any); ok {
		for k, v := range rawHdrs {
			if sv, ok := v.(string); ok && strings.TrimSpace(k) != "" && strings.TrimSpace(sv) != "" {
				headers[strings.TrimSpace(k)] = os.ExpandEnv(strings.TrimSpace(sv))
			}
		}
	}

	return &assistantModelEndpoint{
		AssetID:         asset.ID,
		Protocol:        proto,
		EndpointURL:     endpointURL,
		APIKey:          apiKey,
		UpstreamModel:   upstreamModel,
		MaxOutputTokens: maxOut,
		Headers:         headers,
	}, nil
}

func rewriteDockerHostToLocalhost(raw string) string {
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

func buildAssistantEndpointURL(baseURL string, proto gateway.Protocol) string {
	base := strings.TrimRight(baseURL, "/")
	if proto == gateway.ProtocolAnthropicMessages {
		if strings.HasSuffix(base, "/v1/messages") || strings.HasSuffix(base, "/messages") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/messages"
		}
		return base + "/v1/messages"
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

func (s *Server) assistantHTTPClient() *http.Client {
	if s.probeClient != nil {
		return s.probeClient
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

var errEmptyAssistantStream = errors.New("upstream LLM returned an empty response with no text or tool calls")

func isRetryableAssistantLLMError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errEmptyAssistantStream) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, code := range []string{"http 408", "http 429", "http 500", "http 502", "http 503", "http 504", "http 520", "http 522", "http 524"} {
		if strings.Contains(msg, code) {
			return true
		}
	}
	for _, pat := range []string{
		"connection reset",
		"broken pipe",
		"unexpected eof",
		"eof",
		"timeout",
		"temporarily unavailable",
		"overloaded",
		"rate limit",
		"try again",
		"bad gateway",
		"service unavailable",
	} {
		if strings.Contains(msg, pat) {
			return true
		}
	}
	return false
}

// streamAssistantTurnWithRetry wraps streamAssistantTurn with bounded exponential backoff
// retries for transient upstream failures (5xx, 429, broken streams, empty responses)
// as long as no visible text has been emitted to the client yet.
func (s *Server) streamAssistantTurnWithRetry(
	ctx context.Context,
	sessionID string,
	step int,
	ep *assistantModelEndpoint,
	systemPrompt string,
	history []domain.AssistantMessage,
	tools []assistantToolSpec,
	cb assistantTurnCallbacks,
) (*assistantLLMResponse, error) {
	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		emittedText := false
		wrappedCB := assistantTurnCallbacks{
			OnThinkingDelta: cb.OnThinkingDelta,
			OnTextDelta: func(delta string) {
				if delta != "" {
					emittedText = true
				}
				if cb.OnTextDelta != nil {
					cb.OnTextDelta(delta)
				}
			},
		}
		resp, err := s.streamAssistantTurn(ctx, ep, systemPrompt, history, tools, wrappedCB)
		if err == nil && resp != nil &&
			strings.TrimSpace(resp.Content) == "" &&
			len(resp.ToolCalls) == 0 {
			err = errEmptyAssistantStream
		}
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if emittedText || ctx.Err() != nil || !isRetryableAssistantLLMError(err) || attempt == maxAttempts {
			return nil, err
		}
		backoff := time.Duration(attempt) * time.Second
		log.Printf("assistant session=%s step=%d attempt=%d/%d transient llm error (retrying in %s): %v",
			sessionID, step, attempt, maxAttempts, backoff, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
	}
	return nil, lastErr
}

// sanitizeAssistantHistoryForLLM repairs broken tool_call / tool_result sequences
// (for example, when a previous turn was aborted mid-tool-execution or across a server reload)
// so upstream OpenAI/Anthropic APIs never reject the session with HTTP 400.
func sanitizeAssistantHistoryForLLM(history []domain.AssistantMessage) []domain.AssistantMessage {
	if len(history) == 0 {
		return history
	}
	out := make([]domain.AssistantMessage, 0, len(history))
	for i := 0; i < len(history); i++ {
		m := history[i]
		switch m.Role {
		case "assistant":
			out = append(out, m)
			if len(m.ToolCalls) == 0 {
				continue
			}
			expected := make(map[string]struct{}, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				if tc.ID != "" {
					expected[tc.ID] = struct{}{}
				}
			}
			seen := make(map[string]bool, len(m.ToolCalls))
			for i+1 < len(history) && history[i+1].Role == "tool" {
				i++
				tm := history[i]
				if _, ok := expected[tm.ToolCallID]; ok && !seen[tm.ToolCallID] {
					seen[tm.ToolCallID] = true
					out = append(out, tm)
				}
			}
			for _, tc := range m.ToolCalls {
				if tc.ID != "" && !seen[tc.ID] {
					out = append(out, domain.AssistantMessage{
						Role:       "tool",
						ToolCallID: tc.ID,
						ToolName:   tc.Name,
						ToolOK:     false,
						Content:    `{"error":"tool execution was interrupted before completion"}`,
					})
				}
			}
		case "tool":
			// Orphaned tool message not immediately following a matching assistant tool_calls turn.
			continue
		default:
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) streamAssistantTurn(
	ctx context.Context,
	ep *assistantModelEndpoint,
	systemPrompt string,
	history []domain.AssistantMessage,
	tools []assistantToolSpec,
	cb assistantTurnCallbacks,
) (*assistantLLMResponse, error) {
	cleanHistory := sanitizeAssistantHistoryForLLM(history)
	if ep.Protocol == gateway.ProtocolAnthropicMessages {
		return s.streamAnthropicTurn(ctx, ep, systemPrompt, cleanHistory, tools, cb)
	}
	return s.streamOpenAIChatTurn(ctx, ep, systemPrompt, cleanHistory, tools, cb)
}

func (s *Server) streamOpenAIChatTurn(
	ctx context.Context,
	ep *assistantModelEndpoint,
	systemPrompt string,
	history []domain.AssistantMessage,
	tools []assistantToolSpec,
	cb assistantTurnCallbacks,
) (*assistantLLMResponse, error) {
	msgs := make([]map[string]any, 0, len(history)+1)
	msgs = append(msgs, map[string]any{
		"role":    "system",
		"content": systemPrompt,
	})
	for _, m := range history {
		switch m.Role {
		case "user":
			msgs = append(msgs, map[string]any{
				"role":    "user",
				"content": m.Content,
			})
		case "assistant":
			entry := map[string]any{
				"role": "assistant",
			}
			if m.Content != "" || len(m.ToolCalls) == 0 {
				entry["content"] = m.Content
			} else {
				entry["content"] = nil
			}
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args := tc.Arguments
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					tcs = append(tcs, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": args,
						},
					})
				}
				entry["tool_calls"] = tcs
			}
			msgs = append(msgs, entry)
		case "tool":
			msgs = append(msgs, map[string]any{
				"role":         "tool",
				"tool_call_id": m.ToolCallID,
				"content":      m.Content,
			})
		}
	}

	openAITools := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		openAITools = append(openAITools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.InputSchema,
			},
		})
	}

	reqPayload := map[string]any{
		"model":    ep.UpstreamModel,
		"messages": msgs,
		"stream":   true,
	}
	if len(openAITools) > 0 {
		reqPayload["tools"] = openAITools
		reqPayload["tool_choice"] = "auto"
	}
	if ep.MaxOutputTokens > 0 {
		reqPayload["max_tokens"] = ep.MaxOutputTokens
	}

	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.EndpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if ep.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+ep.APIKey)
	}
	for k, v := range ep.Headers {
		req.Header.Set(k, v)
	}

	resp, err := s.assistantHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("upstream LLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	// Fallback if upstream ignored stream:true and returned application/json
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		return parseNonStreamingOpenAIResponse(resp.Body, cb)
	}

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	type accToolCall struct {
		id   string
		name string
		args strings.Builder
	}
	toolCallsByIdx := map[int]*accToolCall{}

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if data == "[DONE]" {
				break
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
						Reasoning        string `json:"reasoning"`
						ToolCalls        []struct {
							Index    int    `json:"index"`
							ID       string `json:"id"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(data), &chunk) == nil && len(chunk.Choices) > 0 {
				d := chunk.Choices[0].Delta
				if r := d.ReasoningContent; r != "" {
					reasoningBuf.WriteString(r)
					if cb.OnThinkingDelta != nil {
						cb.OnThinkingDelta(r)
					}
				} else if r := d.Reasoning; r != "" {
					reasoningBuf.WriteString(r)
					if cb.OnThinkingDelta != nil {
						cb.OnThinkingDelta(r)
					}
				}
				if d.Content != "" {
					contentBuf.WriteString(d.Content)
					if cb.OnTextDelta != nil {
						cb.OnTextDelta(d.Content)
					}
				}
				for _, tc := range d.ToolCalls {
					acc, ok := toolCallsByIdx[tc.Index]
					if !ok {
						acc = &accToolCall{}
						toolCallsByIdx[tc.Index] = acc
					}
					if tc.ID != "" {
						acc.id = tc.ID
					}
					if tc.Function.Name != "" {
						acc.name += tc.Function.Name
					}
					if tc.Function.Arguments != "" {
						acc.args.WriteString(tc.Function.Arguments)
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, readErr
		}
	}

	indices := make([]int, 0, len(toolCallsByIdx))
	for idx := range toolCallsByIdx {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	outCalls := make([]domain.AssistantToolCall, 0, len(indices))
	for _, idx := range indices {
		acc := toolCallsByIdx[idx]
		if strings.TrimSpace(acc.name) == "" {
			continue
		}
		id := acc.id
		if id == "" {
			id = fmt.Sprintf("call_%s", shortRandHex(8))
		}
		argsStr := strings.TrimSpace(acc.args.String())
		if argsStr == "" {
			argsStr = "{}"
		}
		outCalls = append(outCalls, domain.AssistantToolCall{
			ID:        id,
			Name:      strings.TrimSpace(acc.name),
			Arguments: argsStr,
		})
	}

	return &assistantLLMResponse{
		Content:   contentBuf.String(),
		Reasoning: reasoningBuf.String(),
		ToolCalls: outCalls,
	}, nil
}

func parseNonStreamingOpenAIResponse(body io.Reader, cb assistantTurnCallbacks) (*assistantLLMResponse, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 8<<20))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode non-streaming openai response: %w", err)
	}
	if len(doc.Choices) == 0 {
		return &assistantLLMResponse{}, nil
	}
	m := doc.Choices[0].Message
	if m.ReasoningContent != "" && cb.OnThinkingDelta != nil {
		cb.OnThinkingDelta(m.ReasoningContent)
	}
	if m.Content != "" && cb.OnTextDelta != nil {
		cb.OnTextDelta(m.Content)
	}
	tcs := make([]domain.AssistantToolCall, 0, len(m.ToolCalls))
	for _, tc := range m.ToolCalls {
		argsStr := strings.TrimSpace(tc.Function.Arguments)
		if argsStr == "" {
			argsStr = "{}"
		}
		tcs = append(tcs, domain.AssistantToolCall{
			ID:        nonEmptyOr(tc.ID, "call_"+shortRandHex(8)),
			Name:      tc.Function.Name,
			Arguments: argsStr,
		})
	}
	return &assistantLLMResponse{
		Content:   m.Content,
		Reasoning: m.ReasoningContent,
		ToolCalls: tcs,
	}, nil
}

func (s *Server) streamAnthropicTurn(
	ctx context.Context,
	ep *assistantModelEndpoint,
	systemPrompt string,
	history []domain.AssistantMessage,
	tools []assistantToolSpec,
	cb assistantTurnCallbacks,
) (*assistantLLMResponse, error) {
	// Group consecutive tool results into a single Anthropic user message with tool_result blocks
	msgs := make([]map[string]any, 0, len(history))
	for i := 0; i < len(history); i++ {
		m := history[i]
		switch m.Role {
		case "user":
			msgs = append(msgs, map[string]any{
				"role":    "user",
				"content": m.Content,
			})
		case "assistant":
			blocks := make([]map[string]any, 0, len(m.ToolCalls)+1)
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				inputObj := map[string]any{}
				_ = json.Unmarshal([]byte(tc.Arguments), &inputObj)
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": inputObj,
				})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, map[string]any{"type": "text", "text": ""})
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		case "tool":
			blocks := []map[string]any{}
			for i < len(history) && history[i].Role == "tool" {
				tm := history[i]
				blocks = append(blocks, map[string]any{
					"type":        "tool_result",
					"tool_use_id": tm.ToolCallID,
					"content":     tm.Content,
					"is_error":    !tm.ToolOK,
				})
				i++
			}
			i--
			msgs = append(msgs, map[string]any{"role": "user", "content": blocks})
		}
	}

	anthTools := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		anthTools = append(anthTools, map[string]any{
			"name":         t.Name,
			"description":  t.Description,
			"input_schema": t.InputSchema,
		})
	}

	maxTok := ep.MaxOutputTokens
	if maxTok <= 0 {
		maxTok = 16384
	}
	reqPayload := map[string]any{
		"model":      ep.UpstreamModel,
		"max_tokens": maxTok,
		"system":     systemPrompt,
		"messages":   msgs,
		"stream":     true,
	}
	if len(anthTools) > 0 {
		reqPayload["tools"] = anthTools
	}

	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.EndpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("anthropic-version", "2023-06-01")
	if ep.APIKey != "" {
		req.Header.Set("x-api-key", ep.APIKey)
	}
	for k, v := range ep.Headers {
		req.Header.Set(k, v)
	}

	resp, err := s.assistantHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("upstream Anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	type accBlock struct {
		blockType string
		id        string
		name      string
		args      strings.Builder
	}
	blocks := map[int]*accBlock{}

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			var ev struct {
				Type         string `json:"type"`
				Index        int    `json:"index"`
				ContentBlock *struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"content_block"`
				Delta *struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil {
				switch ev.Type {
				case "content_block_start":
					if ev.ContentBlock != nil {
						blocks[ev.Index] = &accBlock{
							blockType: ev.ContentBlock.Type,
							id:        ev.ContentBlock.ID,
							name:      ev.ContentBlock.Name,
						}
					}
				case "content_block_delta":
					if ev.Delta != nil {
						switch ev.Delta.Type {
						case "text_delta":
							contentBuf.WriteString(ev.Delta.Text)
							if cb.OnTextDelta != nil {
								cb.OnTextDelta(ev.Delta.Text)
							}
						case "thinking_delta":
							reasoningBuf.WriteString(ev.Delta.Thinking)
							if cb.OnThinkingDelta != nil {
								cb.OnThinkingDelta(ev.Delta.Thinking)
							}
						case "input_json_delta":
							if blk, ok := blocks[ev.Index]; ok {
								blk.args.WriteString(ev.Delta.PartialJSON)
							}
						}
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, readErr
		}
	}

	indices := make([]int, 0, len(blocks))
	for idx := range blocks {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	outCalls := make([]domain.AssistantToolCall, 0)
	for _, idx := range indices {
		blk := blocks[idx]
		if blk.blockType != "tool_use" || blk.name == "" {
			continue
		}
		argsStr := strings.TrimSpace(blk.args.String())
		if argsStr == "" {
			argsStr = "{}"
		}
		outCalls = append(outCalls, domain.AssistantToolCall{
			ID:        nonEmptyOr(blk.id, "toolu_"+shortRandHex(8)),
			Name:      blk.name,
			Arguments: argsStr,
		})
	}

	return &assistantLLMResponse{
		Content:   contentBuf.String(),
		Reasoning: reasoningBuf.String(),
		ToolCalls: outCalls,
	}, nil
}
