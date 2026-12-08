package gateway

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ---- OpenAI Chat Completions Codec -----------------------------------------

type chatToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type chatRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role             string          `json:"role"`
		Content          json.RawMessage `json:"content"`
		ReasoningContent string          `json:"reasoning_content,omitempty"`
		Reasoning        string          `json:"reasoning,omitempty"`
		ToolCalls        []chatToolCall  `json:"tool_calls,omitempty"`
		ToolCallID       string          `json:"tool_call_id,omitempty"`
	} `json:"messages"`
	Tools               []json.RawMessage `json:"tools,omitempty"`
	ToolChoice          json.RawMessage   `json:"tool_choice,omitempty"`
	WebSearchOptions    json.RawMessage   `json:"web_search_options,omitempty"`
	MaxTokens           int               `json:"max_tokens,omitempty"`
	MaxCompletionTokens int               `json:"max_completion_tokens,omitempty"`
	Temperature         *float64          `json:"temperature,omitempty"`
	TopP                *float64          `json:"top_p,omitempty"`
	Stop                json.RawMessage   `json:"stop,omitempty"`
	Stream              bool              `json:"stream,omitempty"`
	ReasoningEffort     string            `json:"reasoning_effort,omitempty"`
	ParallelToolCalls   *bool             `json:"parallel_tool_calls,omitempty"`
}

func parseOpenAIChatRequest(body []byte) (*Request, error) {
	var c chatRequest
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, fmt.Errorf("invalid openai chat request: %w", err)
	}
	req := &Request{
		Model:               c.Model,
		MaxTokens:           c.MaxCompletionTokens,
		Temperature:         c.Temperature,
		TopP:                c.TopP,
		Stream:              c.Stream,
		Effort:              strings.ToLower(strings.TrimSpace(c.ReasoningEffort)),
		ParallelToolCalls:   c.ParallelToolCalls,
		HasWebSearchOptions: len(c.WebSearchOptions) > 0 && strings.TrimSpace(string(c.WebSearchOptions)) != "null",
	}
	if req.MaxTokens == 0 {
		req.MaxTokens = c.MaxTokens
	}
	if req.Effort != "" && req.Effort != "none" {
		req.Thinking = true
	}

	// Stop sequences can be a single string or an array of strings.
	var stopStr string
	if len(c.Stop) > 0 {
		if json.Unmarshal(c.Stop, &stopStr) == nil && stopStr != "" {
			req.Stop = []string{stopStr}
		} else {
			_ = json.Unmarshal(c.Stop, &req.Stop)
		}
	}

	var sys []string
	replied := false
	for _, m := range c.Messages {
		switch m.Role {
		case "system", "developer":
			txt := extractStringOrTextBlocks(m.Content)
			if !replied {
				if txt != "" {
					sys = append(sys, txt)
				}
			} else if txt != "" {
				// Keep mid-conversation system/developer messages in place to preserve prefix cache.
				req.Messages = append(req.Messages, Message{
					Role:  m.Role,
					Parts: []Part{{Kind: PartText, Text: txt}},
				})
			}
		case "user":
			req.Messages = append(req.Messages, Message{
				Role:  "user",
				Parts: parseChatContentParts(m.Content),
			})
		case "assistant":
			replied = true
			msg := Message{Role: "assistant"}
			if think := firstNonEmpty(m.ReasoningContent, m.Reasoning); think != "" {
				msg.Parts = append(msg.Parts, Part{Kind: PartThinking, Text: think})
			}
			msg.Parts = append(msg.Parts, parseChatContentParts(m.Content)...)
			for _, tc := range m.ToolCalls {
				msg.Parts = append(msg.Parts, Part{
					Kind: PartToolCall,
					ID:   tc.ID,
					Name: tc.Function.Name,
					Args: parseArgs(tc.Function.Arguments),
				})
			}
			req.Messages = append(req.Messages, msg)
		case "tool":
			replied = true
			txt := extractStringOrTextBlocks(m.Content)
			req.Messages = append(req.Messages, Message{
				Role: "user",
				Parts: []Part{{
					Kind:   PartToolResult,
					CallID: m.ToolCallID,
					Text:   txt,
				}},
			})
		}
	}
	req.System = strings.Join(sys, "\n\n")

	// Tools
	for _, raw := range c.Tools {
		var t struct {
			Type     string `json:"type"`
			Name     string `json:"name"`
			Function *struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
				Strict      *bool           `json:"strict"`
			} `json:"function"`
		}
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		if t.Function != nil && (t.Type == "" || t.Type == "function") {
			req.Tools = append(req.Tools, Tool{
				Type:        "function",
				Name:        t.Function.Name,
				Description: t.Function.Description,
				Schema:      t.Function.Parameters,
				Strict:      t.Function.Strict != nil && *t.Function.Strict,
				Raw:         raw,
			})
		} else {
			name := t.Name
			if name == "" {
				name = t.Type
			}
			req.Tools = append(req.Tools, Tool{
				Type: t.Type,
				Name: name,
				Raw:  raw,
			})
		}
	}

	// ToolChoice
	if len(c.ToolChoice) > 0 {
		var tcStr string
		if json.Unmarshal(c.ToolChoice, &tcStr) == nil {
			req.ToolChoice = tcStr
		} else {
			var tcObj struct {
				Type     string `json:"type"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			if json.Unmarshal(c.ToolChoice, &tcObj) == nil && tcObj.Function.Name != "" {
				req.ToolChoice = "name:" + tcObj.Function.Name
			}
		}
	}

	return req, nil
}

func parseChatContentParts(raw json.RawMessage) []Part {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil
		}
		return []Part{{Kind: PartText, Text: s}}
	}
	var items []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var parts []Part
	for _, it := range items {
		switch it.Type {
		case "text":
			if it.Text != "" {
				parts = append(parts, Part{Kind: PartText, Text: it.Text})
			}
		case "image_url":
			if it.ImageURL != nil && it.ImageURL.URL != "" {
				parts = append(parts, parseDataOrHTTPImage(it.ImageURL.URL))
			}
		}
	}
	return parts
}

func parseDataOrHTTPImage(u string) Part {
	if strings.HasPrefix(u, "data:") {
		if comma := strings.IndexByte(u, ','); comma > 5 {
			meta := u[5:comma]
			data := u[comma+1:]
			mt := strings.TrimSuffix(meta, ";base64")
			if mt == "" {
				mt = "image/png"
			}
			return Part{Kind: PartImage, MediaType: mt, Data: data}
		}
	}
	return Part{Kind: PartImage, URL: u}
}

func buildOpenAIChatRequest(req *Request, upstreamModel string) ([]byte, error) {
	model := upstreamModel
	if model == "" {
		model = req.Model
	}
	var msgs []map[string]any
	if req.System != "" {
		msgs = append(msgs, map[string]any{
			"role":    "system",
			"content": req.System,
		})
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "system", "developer":
			txt := joinTextParts(m.Parts)
			if txt != "" {
				msgs = append(msgs, map[string]any{"role": m.Role, "content": txt})
			}
		case "assistant":
			msg := map[string]any{"role": "assistant"}
			var textParts []string
			var thinkParts []string
			var toolCalls []map[string]any
			for _, p := range m.Parts {
				switch p.Kind {
				case PartText:
					if p.Text != "" {
						textParts = append(textParts, p.Text)
					}
				case PartThinking:
					if p.Text != "" {
						thinkParts = append(thinkParts, p.Text)
					}
				case PartToolCall:
					id := p.ID
					if id == "" {
						id = "call_" + shortID()
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   id,
						"type": "function",
						"function": map[string]any{
							"name":      p.Name,
							"arguments": argsString(p),
						},
					})
				}
			}
			if len(textParts) > 0 {
				msg["content"] = strings.Join(textParts, "\n")
			} else if len(toolCalls) > 0 {
				msg["content"] = nil
			} else {
				msg["content"] = ""
			}
			if len(thinkParts) > 0 {
				msg["reasoning_content"] = strings.Join(thinkParts, "\n")
			}
			if len(toolCalls) > 0 {
				msg["tool_calls"] = toolCalls
			}
			msgs = append(msgs, msg)
		default: // user (may contain tool_result parts + user text/images)
			var userContent []map[string]any
			var textOnly []string
			hasNonText := false
			for _, p := range m.Parts {
				switch p.Kind {
				case PartToolResult:
					msgs = append(msgs, map[string]any{
						"role":         "tool",
						"tool_call_id": p.CallID,
						"content":      p.Text,
					})
				case PartText:
					if p.Text != "" {
						textOnly = append(textOnly, p.Text)
						userContent = append(userContent, map[string]any{"type": "text", "text": p.Text})
					}
				case PartImage:
					hasNonText = true
					imgURL := p.URL
					if imgURL == "" && p.Data != "" {
						mt := p.MediaType
						if mt == "" {
							mt = "image/png"
						}
						imgURL = "data:" + mt + ";base64," + p.Data
					}
					if imgURL != "" {
						userContent = append(userContent, map[string]any{
							"type":      "image_url",
							"image_url": map[string]any{"url": imgURL},
						})
					}
				}
			}
			if hasNonText && len(userContent) > 0 {
				msgs = append(msgs, map[string]any{"role": "user", "content": userContent})
			} else if len(textOnly) > 0 {
				msgs = append(msgs, map[string]any{"role": "user", "content": strings.Join(textOnly, "\n")})
			}
		}
	}

	out := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   req.Stream,
	}
	if req.Stream {
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.MaxTokens > 0 {
		out["max_tokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		out["stop"] = req.Stop
	}
	if req.Effort != "" && req.Effort != "none" {
		out["reasoning_effort"] = req.Effort
	}
	if req.ParallelToolCalls != nil {
		out["parallel_tool_calls"] = *req.ParallelToolCalls
	}

	if len(req.Tools) > 0 {
		var tools []any
		appendFunctionTool := func(name, desc string, schema json.RawMessage, strict bool) {
			if strings.TrimSpace(name) == "" {
				return
			}
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			fn := map[string]any{
				"name":        name,
				"description": desc,
				"parameters":  schema,
			}
			if strict {
				fn["strict"] = true
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		for _, t := range req.Tools {
			if t.Type == "namespace" && len(t.Raw) > 0 {
				// Flatten OpenAI Responses API namespace tools (used by Codex CLI v0.174+)
				// into standard OpenAI Chat function tools.
				var ns struct {
					Tools []struct {
						Type        string          `json:"type"`
						Name        string          `json:"name"`
						Description string          `json:"description"`
						Parameters  json.RawMessage `json:"parameters"`
						Strict      bool            `json:"strict"`
					} `json:"tools"`
				}
				if json.Unmarshal(t.Raw, &ns) == nil {
					for _, sub := range ns.Tools {
						if sub.Type == "" || sub.Type == "function" {
							appendFunctionTool(sub.Name, sub.Description, sub.Parameters, sub.Strict)
						}
					}
				}
				continue
			}
			if t.Type != "" && t.Type != "function" {
				// OpenAI Chat Completions only accepts type="function"; drop non-function tools safely.
				continue
			}
			appendFunctionTool(t.Name, t.Description, t.Schema, t.Strict)
		}
		if len(tools) > 0 {
			out["tools"] = tools
		}
	}

	if req.ToolChoice != "" {
		switch {
		case req.ToolChoice == "auto" || req.ToolChoice == "none" || req.ToolChoice == "required":
			out["tool_choice"] = req.ToolChoice
		case strings.HasPrefix(req.ToolChoice, "name:"):
			out["tool_choice"] = map[string]any{
				"type":     "function",
				"function": map[string]any{"name": strings.TrimPrefix(req.ToolChoice, "name:")},
			}
		}
	}

	return json.Marshal(out)
}

type chatUsageWire struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
	PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
	CachedTokens             int `json:"cached_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

func (u chatUsageWire) toUsage() Usage {
	out := Usage{Output: u.CompletionTokens}
	if u.PromptTokensDetails != nil {
		out.CacheRead = u.PromptTokensDetails.CachedTokens
		out.CacheWrite = u.PromptTokensDetails.CacheWriteTokens
	}
	if out.CacheRead == 0 {
		out.CacheRead = firstNonZero(u.PromptCacheHitTokens, u.CachedTokens, u.CacheReadInputTokens)
	}
	if out.CacheWrite == 0 {
		out.CacheWrite = u.CacheCreationInputTokens
	}
	if u.PromptTokens >= out.CacheRead+out.CacheWrite {
		out.UncachedInput = u.PromptTokens - out.CacheRead - out.CacheWrite
	} else {
		// Relay reported Anthropic-style uncached input in prompt_tokens.
		out.UncachedInput = u.PromptTokens
	}
	if u.CompletionTokensDetails != nil {
		out.Reasoning = u.CompletionTokensDetails.ReasoningTokens
	}
	return out
}

func (u Usage) toOpenAIChatWire() map[string]any {
	in := u.TotalInput()
	res := map[string]any{
		"prompt_tokens":     in,
		"completion_tokens": u.Output,
		"total_tokens":      in + u.Output,
		"prompt_tokens_details": map[string]any{
			"cached_tokens": u.CacheRead,
		},
	}
	if u.Reasoning > 0 {
		res["completion_tokens_details"] = map[string]any{
			"reasoning_tokens": u.Reasoning,
		}
	}
	return res
}

func parseOpenAIChatResponse(body []byte) (*Result, error) {
	var resp struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Index   int `json:"index"`
			Message struct {
				Role             string         `json:"role"`
				Content          string         `json:"content"`
				ReasoningContent string         `json:"reasoning_content"`
				Reasoning        string         `json:"reasoning"`
				ToolCalls        []chatToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *chatUsageWire `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse openai chat response: %w", err)
	}
	res := &Result{ID: resp.ID, Model: resp.Model}
	if len(resp.Choices) > 0 {
		ch := resp.Choices[0]
		if think := firstNonEmpty(ch.Message.ReasoningContent, ch.Message.Reasoning); think != "" {
			res.Parts = append(res.Parts, Part{Kind: PartThinking, Text: think})
		}
		if ch.Message.Content != "" {
			res.Parts = append(res.Parts, Part{Kind: PartText, Text: ch.Message.Content})
		}
		for _, tc := range ch.Message.ToolCalls {
			res.Parts = append(res.Parts, Part{
				Kind: PartToolCall,
				ID:   tc.ID,
				Name: tc.Function.Name,
				Args: parseArgs(tc.Function.Arguments),
			})
		}
		res.Stop = stopFromChat(ch.FinishReason)
	}
	if resp.Usage != nil {
		res.Usage = resp.Usage.toUsage()
	}
	return res, nil
}

func renderOpenAIChatResponse(res *Result, model string) []byte {
	msg := map[string]any{"role": "assistant", "content": nil}
	var textBuf strings.Builder
	var thinkBuf strings.Builder
	var calls []map[string]any
	for _, p := range res.Parts {
		switch p.Kind {
		case PartText:
			textBuf.WriteString(p.Text)
		case PartThinking:
			thinkBuf.WriteString(p.Text)
		case PartToolCall:
			id := p.ID
			if id == "" {
				id = "call_" + shortID()
			}
			calls = append(calls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      p.Name,
					"arguments": argsString(p),
				},
			})
		}
	}
	if textBuf.Len() > 0 {
		msg["content"] = textBuf.String()
	}
	if thinkBuf.Len() > 0 {
		msg["reasoning_content"] = thinkBuf.String()
	}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	id := res.ID
	if id == "" {
		id = "chatcmpl-" + shortID()
	} else if !strings.HasPrefix(id, "chatcmpl-") {
		id = "chatcmpl-" + id
	}
	if res.Model != "" {
		model = res.Model
	}
	b, _ := json.Marshal(map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": stopToChat(res.Stop),
		}},
		"usage": res.Usage.toOpenAIChatWire(),
	})
	return b
}

func stopFromChat(s string) string {
	switch s {
	case "length":
		return "length"
	case "tool_calls", "function_call":
		return "tool"
	case "content_filter":
		return "filter"
	default:
		return "stop"
	}
}

func stopToChat(s string) string {
	switch s {
	case "length":
		return "length"
	case "tool":
		return "tool_calls"
	case "filter":
		return "content_filter"
	default:
		return "stop"
	}
}

// ---- OpenAI Chat Stream Decoder & Encoder ----------------------------------

type heldChatCall struct {
	index int
	id    string
	name  string
	args  strings.Builder
}

type openAIChatStreamDecoder struct {
	started   bool
	toolIdx   int
	toolID    string
	toolWhole jsonWhole
	toolDone  bool
	held      []*heldChatCall
}

func newOpenAIChatStreamDecoder() *openAIChatStreamDecoder {
	return &openAIChatStreamDecoder{toolIdx: -1}
}

func (d *openAIChatStreamDecoder) Decode(_ string, data string, emit func(Event)) error {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		d.Flush(emit)
		return nil
	}
	var chunk struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Index int `json:"index"`
			Delta struct {
				Role             string         `json:"role"`
				Content          string         `json:"content"`
				ReasoningContent string         `json:"reasoning_content"`
				Reasoning        string         `json:"reasoning"`
				ToolCalls        []chatToolCall `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage *chatUsageWire `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil
	}
	if chunk.Error != nil && chunk.Error.Message != "" {
		emit(Event{Kind: EvError, Text: chunk.Error.Message})
		return nil
	}
	if !d.started && (chunk.ID != "" || chunk.Model != "") {
		d.started = true
		emit(Event{Kind: EvStart, MsgID: chunk.ID, Model: chunk.Model})
	}
	if len(chunk.Choices) > 0 {
		ch := chunk.Choices[0]
		if think := firstNonEmpty(ch.Delta.ReasoningContent, ch.Delta.Reasoning); think != "" {
			emit(Event{Kind: EvThink, Text: think})
		}
		if ch.Delta.Content != "" {
			emit(Event{Kind: EvText, Text: ch.Delta.Content})
		}
		for i, tc := range ch.Delta.ToolCalls {
			idx := i
			if tc.Index != nil {
				idx = *tc.Index
			}
			d.handleToolFragment(idx, tc, emit)
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			d.Flush(emit)
			emit(Event{Kind: EvStop, Stop: stopFromChat(*ch.FinishReason)})
		}
	}
	if chunk.Usage != nil {
		emit(Event{Kind: EvUsage, Usage: chunk.Usage.toUsage(), Model: chunk.Model})
	}
	return nil
}

func (d *openAIChatStreamDecoder) handleToolFragment(idx int, tc chatToolCall, emit func(Event)) {
	args := tc.Function.Arguments
	newID := func(id string) bool { return tc.ID != "" && tc.ID != id }

	for i := len(d.held) - 1; i >= 0; i-- {
		h := d.held[i]
		if h.index == idx {
			if newID(h.id) {
				break
			}
			h.args.WriteString(args)
			return
		}
	}
	if d.toolIdx >= 0 && idx == d.toolIdx && !newID(d.toolID) {
		if args != "" {
			d.toolDone = d.toolWhole.feed(args)
			emit(Event{Kind: EvToolArgs, Text: args})
		}
		return
	}
	// Hold concurrent interleaved tool calls until the active call completes (magpie pattern).
	if d.toolIdx >= 0 && (!d.toolDone || len(d.held) > 0) {
		h := &heldChatCall{index: idx, id: tc.ID, name: tc.Function.Name}
		h.args.WriteString(args)
		d.held = append(d.held, h)
		return
	}
	d.toolIdx = idx
	d.toolID = tc.ID
	d.toolWhole = jsonWhole{}
	d.toolDone = false
	emit(Event{Kind: EvToolStart, ID: tc.ID, Name: tc.Function.Name})
	if args != "" {
		d.toolDone = d.toolWhole.feed(args)
		emit(Event{Kind: EvToolArgs, Text: args})
	}
}

func (d *openAIChatStreamDecoder) Flush(emit func(Event)) {
	if len(d.held) == 0 {
		return
	}
	slices.SortStableFunc(d.held, func(a, b *heldChatCall) int { return a.index - b.index })
	for _, h := range d.held {
		emit(Event{Kind: EvToolStart, ID: h.id, Name: h.name})
		if h.args.Len() > 0 {
			emit(Event{Kind: EvToolArgs, Text: h.args.String()})
		}
	}
	d.held = nil
	d.toolIdx = -1
	d.toolID = ""
	d.toolWhole = jsonWhole{}
	d.toolDone = false
}

type openAIChatStreamEncoder struct {
	w       *sseWriter
	model   string
	id      string
	created int64
	started bool
	toolIdx int
	col     Collector
}

func newOpenAIChatStreamEncoder(w *sseWriter, model string) *openAIChatStreamEncoder {
	return &openAIChatStreamEncoder{
		w:       w,
		model:   model,
		created: time.Now().Unix(),
		toolIdx: -1,
	}
}

func (e *openAIChatStreamEncoder) chunk(delta map[string]any, finish any, usage any) {
	choices := []map[string]any{}
	if delta != nil || finish != nil {
		if delta == nil {
			delta = map[string]any{}
		}
		choices = append(choices, map[string]any{
			"index":         0,
			"delta":         delta,
			"finish_reason": finish,
		})
	}
	payload := map[string]any{
		"id":      e.id,
		"object":  "chat.completion.chunk",
		"created": e.created,
		"model":   e.model,
		"choices": choices,
	}
	if usage != nil {
		payload["usage"] = usage
	}
	e.w.WriteEvent("", payload)
}

func (e *openAIChatStreamEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started = true
	e.id = ev.MsgID
	if e.id == "" {
		e.id = "chatcmpl-" + shortID()
	} else if !strings.HasPrefix(e.id, "chatcmpl-") {
		e.id = "chatcmpl-" + e.id
	}
	if ev.Model != "" {
		e.model = ev.Model
	}
	e.chunk(map[string]any{"role": "assistant", "content": ""}, nil, nil)
}

func (e *openAIChatStreamEncoder) Emit(ev Event) {
	if ev.Kind != EvStart && !e.started {
		e.start(Event{})
	}
	switch ev.Kind {
	case EvStart:
		e.start(ev)
	case EvText:
		if ev.Text != "" {
			e.chunk(map[string]any{"content": ev.Text}, nil, nil)
		}
	case EvThink:
		if ev.Text != "" {
			e.chunk(map[string]any{"reasoning_content": ev.Text}, nil, nil)
		}
	case EvToolStart:
		e.toolIdx++
		id := ev.ID
		if id == "" {
			id = "call_" + shortID()
		}
		e.chunk(map[string]any{
			"tool_calls": []map[string]any{{
				"index": e.toolIdx,
				"id":    id,
				"type":  "function",
				"function": map[string]any{
					"name":      ev.Name,
					"arguments": "",
				},
			}},
		}, nil, nil)
	case EvToolArgs:
		if e.toolIdx >= 0 && ev.Text != "" {
			e.chunk(map[string]any{
				"tool_calls": []map[string]any{{
					"index": e.toolIdx,
					"function": map[string]any{
						"arguments": ev.Text,
					},
				}},
			}, nil, nil)
		}
	case EvError:
		e.w.WriteEvent("", map[string]any{
			"error": map[string]any{
				"message": ev.Text,
				"type":    "server_error",
			},
		})
	}
	e.col.Add(ev)
}

func (e *openAIChatStreamEncoder) Finish() {
	if !e.started {
		e.start(Event{})
	}
	res := e.col.Finish()
	e.chunk(nil, stopToChat(res.Stop), nil)
	e.chunk(nil, nil, res.Usage.toOpenAIChatWire())
	e.w.WriteEvent("", "[DONE]")
}

// ---- Shared tiny helpers ---------------------------------------------------

func shortID() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

func joinTextParts(parts []Part) string {
	var out []string
	for _, p := range parts {
		if p.Kind == PartText && p.Text != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}
