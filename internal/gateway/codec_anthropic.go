package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ---- Anthropic Messages Codec ----------------------------------------------
// Distilled from yetone/magpie/internal/gateway/anthropic.go.

const (
	defaultAnthropicMaxTokens = 16384
	anthropicIDMark           = "pb_"
)

var safeAnthropicIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// anthropicOutID guarantees a tool_use ID satisfies Anthropic's [A-Za-z0-9_-]+ constraint
// using reversible base64url encoding (magpie pattern).
func anthropicOutID(id string) string {
	if id == "" {
		return "toolu_" + shortID()
	}
	if safeAnthropicIDRe.MatchString(id) && !strings.HasPrefix(id, anthropicIDMark) {
		return id
	}
	return anthropicIDMark + base64.RawURLEncoding.EncodeToString([]byte(id))
}

func anthropicInID(id string) string {
	if !strings.HasPrefix(id, anthropicIDMark) || !safeAnthropicIDRe.MatchString(id) {
		return id
	}
	raw, err := base64.RawURLEncoding.DecodeString(id[len(anthropicIDMark):])
	if err != nil || len(raw) == 0 || !utf8.Valid(raw) {
		return id
	}
	return string(raw)
}

type anthropicBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	Source *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type,omitempty"`
		Data      string `json:"data,omitempty"`
		URL       string `json:"url,omitempty"`
	} `json:"source,omitempty"`
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name,omitempty"`
	Input        json.RawMessage   `json:"input,omitempty"`
	ToolUseID    string            `json:"tool_use_id,omitempty"`
	Content      json.RawMessage   `json:"content,omitempty"`
	IsError      bool              `json:"is_error,omitempty"`
	Thinking     string            `json:"thinking,omitempty"`
	Signature    string            `json:"signature,omitempty"`
	CacheControl map[string]string `json:"cache_control,omitempty"`
}

// MarshalJSON ensures thinking blocks always emit "thinking" and "signature" fields even when empty.
func (b anthropicBlock) MarshalJSON() ([]byte, error) {
	type plain anthropicBlock
	if b.Type != "thinking" {
		return json.Marshal(plain(b))
	}
	return json.Marshal(struct {
		plain
		Thinking  string `json:"thinking"`
		Signature string `json:"signature"`
	}{plain(b), b.Thinking, b.Signature})
}

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicRequest struct {
	Model    string          `json:"model"`
	System   json.RawMessage `json:"system,omitempty"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools      []json.RawMessage `json:"tools,omitempty"`
	ToolChoice *struct {
		Type                   string `json:"type"`
		Name                   string `json:"name,omitempty"`
		DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
	} `json:"tool_choice,omitempty"`
	MaxTokens     int      `json:"max_tokens"`
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"top_p,omitempty"`
	StopSequences []string `json:"stop_sequences,omitempty"`
	Stream        bool     `json:"stream,omitempty"`
	Thinking      *struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens,omitempty"`
	} `json:"thinking,omitempty"`
	OutputConfig *struct {
		Effort string `json:"effort,omitempty"`
	} `json:"output_config,omitempty"`
}

func parseAnthropicRequest(body []byte) (*Request, error) {
	var a anthropicRequest
	if err := json.Unmarshal(body, &a); err != nil {
		return nil, fmt.Errorf("invalid anthropic request: %w", err)
	}
	req := &Request{
		Model:       a.Model,
		System:      extractStringOrTextBlocks(a.System),
		MaxTokens:   a.MaxTokens,
		Temperature: a.Temperature,
		TopP:        a.TopP,
		Stop:        a.StopSequences,
		Stream:      a.Stream,
	}
	if a.Thinking != nil && (a.Thinking.Type == "enabled" || a.Thinking.Type == "adaptive") {
		req.Thinking = true
		req.ThinkingBudget = a.Thinking.BudgetTokens
	}
	if a.OutputConfig != nil && a.OutputConfig.Effort != "" {
		req.Effort = strings.ToLower(strings.TrimSpace(a.OutputConfig.Effort))
		req.Thinking = true
	}

	for _, m := range a.Messages {
		msg := Message{Role: m.Role}
		var s string
		if json.Unmarshal(m.Content, &s) == nil {
			if s != "" {
				msg.Parts = append(msg.Parts, Part{Kind: PartText, Text: s})
			}
		} else {
			var blocks []anthropicBlock
			if err := json.Unmarshal(m.Content, &blocks); err != nil {
				return nil, fmt.Errorf("invalid anthropic message content: %w", err)
			}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					msg.Parts = append(msg.Parts, Part{Kind: PartText, Text: b.Text})
				case "thinking":
					msg.Parts = append(msg.Parts, Part{Kind: PartThinking, Text: b.Thinking, Signature: b.Signature})
				case "image":
					if b.Source != nil {
						msg.Parts = append(msg.Parts, Part{
							Kind:      PartImage,
							MediaType: b.Source.MediaType,
							Data:      b.Source.Data,
							URL:       b.Source.URL,
						})
					}
				case "tool_use":
					args := b.Input
					if len(args) == 0 {
						args = json.RawMessage("{}")
					}
					msg.Parts = append(msg.Parts, Part{
						Kind: PartToolCall,
						ID:   anthropicInID(b.ID),
						Name: b.Name,
						Args: args,
					})
				case "tool_result":
					msg.Parts = append(msg.Parts, Part{
						Kind:    PartToolResult,
						CallID:  anthropicInID(b.ToolUseID),
						Text:    extractStringOrTextBlocks(b.Content),
						IsError: b.IsError,
					})
				}
			}
		}
		req.Messages = append(req.Messages, msg)
	}

	for _, raw := range a.Tools {
		var t struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
		}
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		typ := t.Type
		if typ == "" {
			typ = "function"
		}
		req.Tools = append(req.Tools, Tool{
			Type:        typ,
			Name:        t.Name,
			Description: t.Description,
			Schema:      t.InputSchema,
			Raw:         raw,
		})
	}

	if a.ToolChoice != nil {
		if a.ToolChoice.DisableParallelToolUse {
			f := false
			req.ParallelToolCalls = &f
		}
		switch a.ToolChoice.Type {
		case "auto":
			req.ToolChoice = "auto"
		case "none":
			req.ToolChoice = "none"
		case "any":
			req.ToolChoice = "required"
		case "tool":
			if a.ToolChoice.Name != "" {
				req.ToolChoice = "name:" + a.ToolChoice.Name
			}
		}
	}

	return req, nil
}

func buildAnthropicRequest(req *Request, upstreamModel string) ([]byte, error) {
	model := upstreamModel
	if model == "" {
		model = req.Model
	}

	// Build alternating user/assistant messages; merge consecutive same-role messages.
	var msgs []anthropicMessage
	appendMsg := func(role string, blocks []anthropicBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content = append(msgs[n-1].Content, blocks...)
			return
		}
		msgs = append(msgs, anthropicMessage{Role: role, Content: blocks})
	}

	for _, m := range req.Messages {
		role := m.Role
		if role == "system" || role == "developer" {
			role = "user"
		}
		var blocks []anthropicBlock
		for _, p := range m.Parts {
			switch p.Kind {
			case PartText:
				if p.Text != "" {
					txt := p.Text
					if m.Role == "system" || m.Role == "developer" {
						txt = "<system-reminder>\n" + txt + "\n</system-reminder>"
					}
					blocks = append(blocks, anthropicBlock{Type: "text", Text: txt})
				}
			case PartThinking:
				// Anthropic requires a cryptographic signature on every replayed
				// thinking block; never emit an unsigned thinking block (magpie pattern).
				if role == "assistant" && p.Signature != "" {
					blocks = append(blocks, anthropicBlock{
						Type:      "thinking",
						Thinking:  p.Text,
						Signature: p.Signature,
					})
				}
			case PartImage:
				if p.Data != "" {
					mt := p.MediaType
					if mt == "" {
						mt = "image/png"
					}
					blocks = append(blocks, anthropicBlock{
						Type: "image",
						Source: &struct {
							Type      string `json:"type"`
							MediaType string `json:"media_type,omitempty"`
							Data      string `json:"data,omitempty"`
							URL       string `json:"url,omitempty"`
						}{Type: "base64", MediaType: mt, Data: p.Data},
					})
				} else if p.URL != "" {
					blocks = append(blocks, anthropicBlock{
						Type: "image",
						Source: &struct {
							Type      string `json:"type"`
							MediaType string `json:"media_type,omitempty"`
							Data      string `json:"data,omitempty"`
							URL       string `json:"url,omitempty"`
						}{Type: "url", URL: p.URL},
					})
				}
			case PartToolCall:
				blocks = append(blocks, anthropicBlock{
					Type:  "tool_use",
					ID:    anthropicOutID(p.ID),
					Name:  p.Name,
					Input: argsOf(p),
				})
			case PartToolResult:
				c, _ := json.Marshal(p.Text)
				blocks = append(blocks, anthropicBlock{
					Type:      "tool_result",
					ToolUseID: anthropicOutID(p.CallID),
					Content:   c,
					IsError:   p.IsError,
				})
			}
		}
		appendMsg(role, blocks)
	}

	msgs = pairAnthropicToolBlocks(msgs)
	if len(msgs) == 0 {
		msgs = []anthropicMessage{{Role: "user", Content: []anthropicBlock{{Type: "text", Text: " "}}}}
	}
	applyAnthropicMessageCacheBreakpoint(msgs)

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}

	out := map[string]any{
		"model":      model,
		"messages":   msgs,
		"max_tokens": maxTokens,
		"stream":     req.Stream,
	}
	if strings.TrimSpace(req.System) != "" {
		out["system"] = []anthropicBlock{{
			Type:         "text",
			Text:         req.System,
			CacheControl: map[string]string{"type": "ephemeral"},
		}}
	}
	if req.Thinking && canEnableAnthropicThinking(msgs) {
		budget := req.ThinkingBudget
		if budget <= 0 {
			switch req.Effort {
			case "low":
				budget = 2048
			case "medium":
				budget = 8192
			case "high", "xhigh", "max":
				budget = 16384
			default:
				budget = 4096
			}
		}
		if maxTokens <= budget {
			maxTokens = budget + 2048
			out["max_tokens"] = maxTokens
		}
		out["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
	} else {
		if req.Temperature != nil {
			out["temperature"] = *req.Temperature
		}
		if req.TopP != nil {
			out["top_p"] = *req.TopP
		}
	}
	if len(req.Stop) > 0 {
		out["stop_sequences"] = req.Stop
	}

	flatTools := flattenFunctionTools(req.Tools)
	var tools []map[string]any
	for _, t := range flatTools {
		tools = append(tools, map[string]any{
			"name":         t.Name,
			"description":  t.Description,
			"input_schema": t.Schema,
		})
	}
	if len(tools) > 0 {
		tools[len(tools)-1]["cache_control"] = map[string]string{"type": "ephemeral"}
		out["tools"] = tools
	}

	if req.ToolChoice != "" && len(tools) > 0 {
		var tc map[string]any
		switch {
		case req.ToolChoice == "none":
			tc = map[string]any{"type": "none"}
		case req.ToolChoice == "auto":
			tc = map[string]any{"type": "auto"}
		case req.ToolChoice == "required":
			tc = map[string]any{"type": "any"}
		case strings.HasPrefix(req.ToolChoice, "name:"):
			tc = map[string]any{"type": "tool", "name": strings.TrimPrefix(req.ToolChoice, "name:")}
		}
		if tc != nil {
			if req.ParallelToolCalls != nil && !*req.ParallelToolCalls && tc["type"] != "none" {
				tc["disable_parallel_tool_use"] = true
			}
			out["tool_choice"] = tc
		}
	}

	return json.Marshal(out)
}

// pairAnthropicToolBlocks ensures every assistant tool_use has a matching tool_result in the
// immediately following user message, and turns orphaned tool_results into text blocks (magpie pattern).
func pairAnthropicToolBlocks(msgs []anthropicMessage) []anthropicMessage {
	out := make([]anthropicMessage, 0, len(msgs))
	var pending []string
	open := map[string]bool{}
	answered := map[string]bool{}

	synthetic := func(id string) anthropicBlock {
		c, _ := json.Marshal("Tool execution was interrupted before a result was returned.")
		return anthropicBlock{Type: "tool_result", ToolUseID: id, Content: c, IsError: true}
	}
	closePending := func() {
		var missing []anthropicBlock
		for _, id := range pending {
			if !answered[id] {
				missing = append(missing, synthetic(id))
			}
		}
		if len(missing) > 0 {
			out = append(out, anthropicMessage{Role: "user", Content: missing})
		}
		pending = nil
		open = map[string]bool{}
		answered = map[string]bool{}
	}

	for _, m := range msgs {
		if m.Role == "assistant" {
			closePending()
			for _, b := range m.Content {
				if b.Type == "tool_use" {
					pending = append(pending, b.ID)
					open[b.ID] = true
				}
			}
			out = append(out, m)
			continue
		}
		var kept, rest []anthropicBlock
		for _, b := range m.Content {
			if b.Type != "tool_result" {
				rest = append(rest, b)
				continue
			}
			if !open[b.ToolUseID] {
				txt := extractStringOrTextBlocks(b.Content)
				if txt == "" {
					txt = "Tool result received."
				}
				rest = append(rest, anthropicBlock{Type: "text", Text: txt})
				continue
			}
			if answered[b.ToolUseID] {
				continue
			}
			answered[b.ToolUseID] = true
			kept = append(kept, b)
		}
		for _, id := range pending {
			if !answered[id] {
				kept = append(kept, synthetic(id))
			}
		}
		out = append(out, anthropicMessage{Role: "user", Content: append(kept, rest...)})
		pending = nil
		open = map[string]bool{}
		answered = map[string]bool{}
	}
	closePending()
	return out
}

// isAnthropicCacheableBlock reports whether b may carry an Anthropic
// cache_control marker (thinking/redacted_thinking and whitespace-only text
// blocks are rejected by Anthropic when marked).
func isAnthropicCacheableBlock(b anthropicBlock) bool {
	switch b.Type {
	case "text":
		return strings.TrimSpace(b.Text) != ""
	case "tool_result", "tool_use", "image":
		return true
	default:
		return false
	}
}

// applyAnthropicMessageCacheBreakpoint marks the last cacheable content block
// in msgs with ephemeral cache_control (scanning in reverse so thinking blocks
// and whitespace-only fallback text blocks are skipped safely).
func applyAnthropicMessageCacheBreakpoint(msgs []anthropicMessage) {
	for i := len(msgs) - 1; i >= 0; i-- {
		c := msgs[i].Content
		for j := len(c) - 1; j >= 0; j-- {
			if isAnthropicCacheableBlock(c[j]) {
				c[j].CacheControl = map[string]string{"type": "ephemeral"}
				return
			}
		}
	}
}

// canEnableAnthropicThinking checks Anthropic's multi-turn extended thinking
// invariant: every assistant message after the last real non-tool-result user
// message must start with a thinking or redacted_thinking block. If a prior
// assistant message in the active tool loop has no signed thinking block (e.g.
// translated from OpenAI Responses/Chat), omitting thinking for this turn avoids
// 400 errors on Claude 3.7/4.0/4.5 while keeping Claude 4.6 behavior identical.
func canEnableAnthropicThinking(msgs []anthropicMessage) bool {
	lastRealUser := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" {
			continue
		}
		hasToolResult := false
		for _, b := range msgs[i].Content {
			if b.Type == "tool_result" {
				hasToolResult = true
				break
			}
		}
		if !hasToolResult {
			lastRealUser = i
			break
		}
	}
	for i := lastRealUser + 1; i < len(msgs); i++ {
		if msgs[i].Role != "assistant" {
			continue
		}
		if len(msgs[i].Content) == 0 {
			return false
		}
		first := msgs[i].Content[0].Type
		if first != "thinking" && first != "redacted_thinking" {
			return false
		}
	}
	return true
}

type anthropicCacheCreationWire struct {
	Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
}

type anthropicOutputTokensDetailsWire struct {
	ThinkingTokens int `json:"thinking_tokens"`
}

type anthropicUsageWire struct {
	InputTokens              int                               `json:"input_tokens"`
	OutputTokens             int                               `json:"output_tokens"`
	CacheReadInputTokens     int                               `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int                               `json:"cache_creation_input_tokens"`
	CacheCreation            *anthropicCacheCreationWire       `json:"cache_creation,omitempty"`
	OutputTokensDetails      *anthropicOutputTokensDetailsWire `json:"output_tokens_details,omitempty"`
}

func (u anthropicUsageWire) toUsage() Usage {
	cw5m := u.CacheCreationInputTokens
	cw1h := 0
	if u.CacheCreation != nil && (u.CacheCreation.Ephemeral5mInputTokens > 0 || u.CacheCreation.Ephemeral1hInputTokens > 0) {
		cw5m = u.CacheCreation.Ephemeral5mInputTokens
		cw1h = u.CacheCreation.Ephemeral1hInputTokens
		if rem := u.CacheCreationInputTokens - (cw5m + cw1h); rem > 0 {
			cw5m += rem
		}
	}
	reasoning := 0
	if u.OutputTokensDetails != nil {
		reasoning = u.OutputTokensDetails.ThinkingTokens
	}
	return Usage{
		UncachedInput: u.InputTokens,
		CacheRead:     u.CacheReadInputTokens,
		CacheWrite:    cw5m,
		CacheWrite1h:  cw1h,
		Output:        u.OutputTokens,
		Reasoning:     reasoning,
	}
}

func (u Usage) toAnthropicWire() map[string]any {
	res := map[string]any{
		"input_tokens":  u.UncachedInput,
		"output_tokens": u.Output,
	}
	if u.CacheRead > 0 {
		res["cache_read_input_tokens"] = u.CacheRead
	}
	totalCW := u.CacheWrite + u.CacheWrite1h
	if totalCW > 0 {
		res["cache_creation_input_tokens"] = totalCW
	}
	if u.CacheWrite1h > 0 {
		res["cache_creation"] = map[string]any{
			"ephemeral_5m_input_tokens": u.CacheWrite,
			"ephemeral_1h_input_tokens": u.CacheWrite1h,
		}
	}
	return res
}

func parseAnthropicResponse(body []byte) (*Result, error) {
	var resp struct {
		ID         string             `json:"id"`
		Model      string             `json:"model"`
		Content    []anthropicBlock   `json:"content"`
		StopReason string             `json:"stop_reason"`
		Usage      anthropicUsageWire `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse anthropic response: %w", err)
	}
	res := &Result{
		ID:    resp.ID,
		Model: resp.Model,
		Stop:  stopFromAnthropic(resp.StopReason),
		Usage: resp.Usage.toUsage(),
	}
	for _, b := range resp.Content {
		switch b.Type {
		case "text":
			res.Parts = append(res.Parts, Part{Kind: PartText, Text: b.Text})
		case "thinking":
			res.Parts = append(res.Parts, Part{Kind: PartThinking, Text: b.Thinking, Signature: b.Signature})
		case "tool_use":
			args := b.Input
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			res.Parts = append(res.Parts, Part{
				Kind: PartToolCall,
				ID:   anthropicInID(b.ID),
				Name: b.Name,
				Args: args,
			})
		}
	}
	return res, nil
}

func renderAnthropicResponse(res *Result, model string) []byte {
	content := []any{}
	for _, p := range res.Parts {
		switch p.Kind {
		case PartThinking:
			content = append(content, map[string]any{
				"type":      "thinking",
				"thinking":  p.Text,
				"signature": p.Signature,
			})
		case PartText:
			content = append(content, map[string]any{
				"type": "text",
				"text": p.Text,
			})
		case PartToolCall:
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    anthropicOutID(p.ID),
				"name":  p.Name,
				"input": argsOf(p),
			})
		}
	}
	id := anthropicMsgID(res.ID)
	if res.Model != "" {
		model = res.Model
	}
	b, _ := json.Marshal(map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       content,
		"stop_reason":   stopToAnthropic(res.Stop),
		"stop_sequence": nil,
		"usage":         res.Usage.toAnthropicWire(),
	})
	return b
}

func anthropicMsgID(id string) string {
	if id == "" {
		return "msg_" + shortID()
	}
	if strings.HasPrefix(id, "msg_") {
		return id
	}
	return "msg_" + strings.TrimPrefix(id, "chatcmpl-")
}

func stopFromAnthropic(s string) string {
	switch s {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool"
	case "refusal":
		return "filter"
	default:
		return "stop"
	}
}

func stopToAnthropic(s string) string {
	switch s {
	case "length":
		return "max_tokens"
	case "tool":
		return "tool_use"
	case "filter":
		return "refusal"
	default:
		return "end_turn"
	}
}

// ---- Anthropic Stream Decoder & Encoder ------------------------------------

type anthropicStreamDecoder struct {
	serverBlocks map[int]bool
	wholeInput   map[int]bool
}

func newAnthropicStreamDecoder() *anthropicStreamDecoder {
	return &anthropicStreamDecoder{
		serverBlocks: map[int]bool{},
		wholeInput:   map[int]bool{},
	}
}

func (d *anthropicStreamDecoder) Decode(_ string, data string, emit func(Event)) error {
	var ev struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			ID    string             `json:"id"`
			Model string             `json:"model"`
			Usage anthropicUsageWire `json:"usage"`
		} `json:"message"`
		ContentBlock struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Signature string          `json:"signature"`
			Input     json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage anthropicUsageWire `json:"usage"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		return nil
	}

	switch ev.Type {
	case "message_start":
		emit(Event{
			Kind:  EvStart,
			MsgID: ev.Message.ID,
			Model: ev.Message.Model,
			Usage: ev.Message.Usage.toUsage(),
		})
	case "content_block_start":
		d.serverBlocks[ev.Index] = ev.ContentBlock.Type == "server_tool_use"
		d.wholeInput[ev.Index] = false
		if d.serverBlocks[ev.Index] {
			return nil
		}
		switch ev.ContentBlock.Type {
		case "text":
			if ev.ContentBlock.Text != "" {
				emit(Event{Kind: EvText, Text: ev.ContentBlock.Text})
			}
		case "thinking":
			if ev.ContentBlock.Thinking != "" {
				emit(Event{Kind: EvThink, Text: ev.ContentBlock.Thinking})
			}
			if ev.ContentBlock.Signature != "" {
				emit(Event{Kind: EvSig, Text: ev.ContentBlock.Signature})
			}
		case "tool_use":
			emit(Event{Kind: EvToolStart, ID: anthropicInID(ev.ContentBlock.ID), Name: ev.ContentBlock.Name})
			var m map[string]any
			if len(ev.ContentBlock.Input) > 0 && json.Unmarshal(ev.ContentBlock.Input, &m) == nil && len(m) > 0 {
				d.wholeInput[ev.Index] = true
				emit(Event{Kind: EvToolArgs, Text: string(ev.ContentBlock.Input)})
			}
		}
	case "content_block_delta":
		if d.serverBlocks[ev.Index] {
			return nil
		}
		switch ev.Delta.Type {
		case "text_delta":
			emit(Event{Kind: EvText, Text: ev.Delta.Text})
		case "thinking_delta":
			emit(Event{Kind: EvThink, Text: ev.Delta.Thinking})
		case "signature_delta":
			emit(Event{Kind: EvSig, Text: ev.Delta.Signature})
		case "input_json_delta":
			if !d.wholeInput[ev.Index] {
				emit(Event{Kind: EvToolArgs, Text: ev.Delta.PartialJSON})
			}
		}
	case "message_delta":
		if ev.Delta.StopReason != "" {
			emit(Event{Kind: EvStop, Stop: stopFromAnthropic(ev.Delta.StopReason)})
		}
		emit(Event{Kind: EvUsage, Usage: ev.Usage.toUsage()})
	case "error":
		emit(Event{Kind: EvError, Text: firstNonEmpty(ev.Error.Message, ev.Error.Type, "upstream error")})
	}
	return nil
}

func (d *anthropicStreamDecoder) Flush(_ func(Event)) {}

type anthropicStreamEncoder struct {
	w       *sseWriter
	model   string
	id      string
	index   int
	open    PartKind
	hasArgs bool
	started bool
	col     Collector
}

func newAnthropicStreamEncoder(w *sseWriter, model string) *anthropicStreamEncoder {
	return &anthropicStreamEncoder{w: w, model: model}
}

func (e *anthropicStreamEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started = true
	e.id = anthropicMsgID(ev.MsgID)
	if ev.Model != "" {
		e.model = ev.Model
	}
	e.w.WriteEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            e.id,
			"type":          "message",
			"role":          "assistant",
			"model":         e.model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         ev.Usage.toAnthropicWire(),
		},
	})
}

func (e *anthropicStreamEncoder) closeBlock() {
	if e.open == "" {
		return
	}
	if e.open == PartToolCall && !e.hasArgs {
		e.w.WriteEvent("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.index,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"},
		})
	}
	e.w.WriteEvent("content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": e.index,
	})
	e.index++
	e.open = ""
	e.hasArgs = false
}

func (e *anthropicStreamEncoder) openBlock(k PartKind, block map[string]any) {
	if e.open == k && k != PartToolCall {
		return
	}
	e.closeBlock()
	e.w.WriteEvent("content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         e.index,
		"content_block": block,
	})
	e.open = k
}

func (e *anthropicStreamEncoder) delta(d map[string]any) {
	e.w.WriteEvent("content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": e.index,
		"delta": d,
	})
}

func (e *anthropicStreamEncoder) Emit(ev Event) {
	if ev.Kind != EvStart && !e.started {
		e.start(Event{})
	}
	switch ev.Kind {
	case EvStart:
		e.start(ev)
	case EvText:
		if ev.Text == "" {
			return
		}
		e.openBlock(PartText, map[string]any{"type": "text", "text": ""})
		e.delta(map[string]any{"type": "text_delta", "text": ev.Text})
	case EvThink:
		if ev.Text == "" {
			return
		}
		e.openBlock(PartThinking, map[string]any{"type": "thinking", "thinking": "", "signature": ""})
		e.delta(map[string]any{"type": "thinking_delta", "thinking": ev.Text})
	case EvSig:
		if ev.Text == "" {
			return
		}
		if e.open != PartThinking {
			e.openBlock(PartThinking, map[string]any{"type": "thinking", "thinking": "", "signature": ""})
		}
		e.delta(map[string]any{"type": "signature_delta", "signature": ev.Text})
	case EvToolStart:
		e.openBlock(PartToolCall, map[string]any{
			"type":  "tool_use",
			"id":    anthropicOutID(ev.ID),
			"name":  ev.Name,
			"input": map[string]any{},
		})
	case EvToolArgs:
		if e.open == PartToolCall && ev.Text != "" {
			e.hasArgs = true
			e.delta(map[string]any{"type": "input_json_delta", "partial_json": ev.Text})
		}
	case EvError:
		e.closeBlock()
		errType, errMsg := normalizeAnthropicError(0, "api_error", ev.Text)
		e.w.WriteEvent("error", map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    errType,
				"message": errMsg,
			},
		})
	}
	e.col.Add(ev)
}

func (e *anthropicStreamEncoder) Finish() {
	if !e.started {
		e.start(Event{})
	}
	e.closeBlock()
	res := e.col.Finish()
	e.w.WriteEvent("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   stopToAnthropic(res.Stop),
			"stop_sequence": nil,
		},
		"usage": res.Usage.toAnthropicWire(),
	})
	e.w.WriteEvent("message_stop", map[string]any{"type": "message_stop"})
}
