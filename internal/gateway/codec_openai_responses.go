package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ---- OpenAI Responses API Codec --------------------------------------------
// Distilled from yetone/magpie/internal/gateway/responses.go.

type responsesText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responsesArgs string

func (a *responsesArgs) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*a = responsesArgs(s)
	} else if strings.TrimSpace(string(b)) != "null" {
		*a = responsesArgs(b)
	}
	return nil
}

type responsesItem struct {
	Type      string          `json:"type,omitempty"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	ID        string          `json:"id,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments responsesArgs   `json:"arguments,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Status    string          `json:"status,omitempty"`
	Summary   []responsesText `json:"summary,omitempty"`
}

type responsesRequest struct {
	Model             string            `json:"model"`
	Instructions      string            `json:"instructions,omitempty"`
	Input             json.RawMessage   `json:"input"`
	Tools             []json.RawMessage `json:"tools,omitempty"`
	ToolChoice        json.RawMessage   `json:"tool_choice,omitempty"`
	MaxOutputTokens   int               `json:"max_output_tokens,omitempty"`
	Temperature       *float64          `json:"temperature,omitempty"`
	TopP              *float64          `json:"top_p,omitempty"`
	Stream            bool              `json:"stream,omitempty"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls,omitempty"`
	Reasoning         *struct {
		Effort  string `json:"effort,omitempty"`
		Summary string `json:"summary,omitempty"`
	} `json:"reasoning,omitempty"`
}

func parseOpenAIResponsesRequest(body []byte) (*Request, error) {
	var q responsesRequest
	if err := json.Unmarshal(body, &q); err != nil {
		return nil, fmt.Errorf("invalid openai responses request: %w", err)
	}
	req := &Request{
		Model:             q.Model,
		System:            q.Instructions,
		MaxTokens:         q.MaxOutputTokens,
		Temperature:       q.Temperature,
		TopP:              q.TopP,
		Stream:            q.Stream,
		ParallelToolCalls: q.ParallelToolCalls,
	}
	if q.Reasoning != nil {
		req.Effort = strings.ToLower(strings.TrimSpace(q.Reasoning.Effort))
		if req.Effort != "none" {
			req.Thinking = true
		}
	}

	var sys []string
	if q.Instructions != "" {
		sys = append(sys, q.Instructions)
	}

	// Input can be a plain string or an array of Responses items.
	var inputStr string
	trimmed := strings.TrimSpace(string(q.Input))
	if trimmed != "" && !strings.HasPrefix(trimmed, "[") && json.Unmarshal(q.Input, &inputStr) == nil {
		if inputStr != "" {
			req.Messages = append(req.Messages, Message{
				Role:  "user",
				Parts: []Part{{Kind: PartText, Text: inputStr}},
			})
		}
	} else if trimmed != "" {
		var items []responsesItem
		if err := json.Unmarshal(q.Input, &items); err != nil {
			return nil, fmt.Errorf("invalid responses input: %w", err)
		}
		replied := false
		appendAssistantPart := func(p Part) {
			if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "assistant" {
				req.Messages[n-1].Parts = append(req.Messages[n-1].Parts, p)
				return
			}
			req.Messages = append(req.Messages, Message{Role: "assistant", Parts: []Part{p}})
		}
		for _, it := range items {
			if it.Role == "assistant" || it.Type == "function_call" || it.Type == "reasoning" {
				replied = true
			}
			switch {
			case it.Type == "message" || (it.Type == "" && it.Role != ""):
				parts := parseResponsesContentParts(it.Content)
				if it.Role == "system" || it.Role == "developer" {
					txt := joinTextParts(parts)
					if !replied {
						if txt != "" {
							sys = append(sys, txt)
						}
					} else if txt != "" {
						req.Messages = append(req.Messages, Message{
							Role:  it.Role,
							Parts: []Part{{Kind: PartText, Text: txt}},
						})
					}
					continue
				}
				role := "user"
				if it.Role == "assistant" {
					role = "assistant"
				}
				req.Messages = append(req.Messages, Message{Role: role, Parts: parts})
			case it.Type == "reasoning":
				var sumParts []string
				for _, s := range it.Summary {
					if s.Text != "" {
						sumParts = append(sumParts, s.Text)
					}
				}
				if len(sumParts) > 0 {
					appendAssistantPart(Part{Kind: PartThinking, Text: strings.Join(sumParts, "\n")})
				}
			case it.Type == "function_call":
				appendAssistantPart(Part{
					Kind: PartToolCall,
					ID:   firstNonEmpty(it.CallID, it.ID),
					Name: it.Name,
					Args: parseArgs(string(it.Arguments)),
				})
			case it.Type == "function_call_output":
				replied = true
				outText := extractStringOrTextBlocks(it.Output)
				req.Messages = append(req.Messages, Message{
					Role: "user",
					Parts: []Part{{
						Kind:   PartToolResult,
						CallID: firstNonEmpty(it.CallID, it.ID),
						Text:   outText,
					}},
				})
			}
		}
	}
	req.System = strings.Join(sys, "\n\n")

	// Tools
	for _, raw := range q.Tools {
		var t struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      *bool           `json:"strict"`
		}
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		name := t.Name
		if name == "" {
			name = t.Type
		}
		req.Tools = append(req.Tools, Tool{
			Type:        firstNonEmpty(t.Type, "function"),
			Name:        name,
			Description: t.Description,
			Schema:      t.Parameters,
			Strict:      t.Strict != nil && *t.Strict,
			Raw:         raw,
		})
	}

	// ToolChoice
	if len(q.ToolChoice) > 0 {
		var tcStr string
		if json.Unmarshal(q.ToolChoice, &tcStr) == nil {
			req.ToolChoice = tcStr
		} else {
			var tcObj struct {
				Type string `json:"type"`
				Name string `json:"name"`
			}
			if json.Unmarshal(q.ToolChoice, &tcObj) == nil && tcObj.Name != "" {
				req.ToolChoice = "name:" + tcObj.Name
			}
		}
	}

	return req, nil
}

func parseResponsesContentParts(raw json.RawMessage) []Part {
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
		ImageURL string `json:"image_url"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var parts []Part
	for _, it := range items {
		switch it.Type {
		case "input_text", "output_text", "text":
			if it.Text != "" {
				parts = append(parts, Part{Kind: PartText, Text: it.Text})
			}
		case "input_image":
			if it.ImageURL != "" {
				parts = append(parts, parseDataOrHTTPImage(it.ImageURL))
			}
		}
	}
	return parts
}

func buildOpenAIResponsesRequest(req *Request, upstreamModel string) ([]byte, error) {
	model := upstreamModel
	if model == "" {
		model = req.Model
	}
	input := []any{}
	for _, m := range req.Messages {
		switch m.Role {
		case "system", "developer":
			txt := joinTextParts(m.Parts)
			if txt != "" {
				input = append(input, map[string]any{
					"type": "message",
					"role": m.Role,
					"content": []map[string]any{{
						"type": "input_text",
						"text": txt,
					}},
				})
			}
		case "assistant":
			var msgContent []map[string]any
			flushMsg := func() {
				if len(msgContent) == 0 {
					return
				}
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": msgContent,
				})
				msgContent = nil
			}
			for _, p := range m.Parts {
				switch p.Kind {
				case PartThinking:
					if p.Text != "" {
						flushMsg()
						input = append(input, map[string]any{
							"type":    "reasoning",
							"summary": []map[string]any{{"type": "summary_text", "text": p.Text}},
						})
					}
				case PartText:
					if p.Text != "" {
						msgContent = append(msgContent, map[string]any{
							"type": "output_text",
							"text": p.Text,
						})
					}
				case PartToolCall:
					flushMsg()
					id := p.ID
					if id == "" {
						id = "call_" + shortID()
					}
					input = append(input, map[string]any{
						"type":      "function_call",
						"call_id":   id,
						"name":      p.Name,
						"arguments": argsString(p),
					})
				}
			}
			flushMsg()
		default: // user
			var userContent []map[string]any
			flushUser := func() {
				if len(userContent) == 0 {
					return
				}
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": userContent,
				})
				userContent = nil
			}
			for _, p := range m.Parts {
				switch p.Kind {
				case PartToolResult:
					flushUser()
					input = append(input, map[string]any{
						"type":    "function_call_output",
						"call_id": p.CallID,
						"output":  p.Text,
					})
				case PartText:
					if p.Text != "" {
						userContent = append(userContent, map[string]any{
							"type": "input_text",
							"text": p.Text,
						})
					}
				case PartImage:
					imgURL := p.URL
					if imgURL == "" && p.Data != "" {
						mt := firstNonEmpty(p.MediaType, "image/png")
						imgURL = "data:" + mt + ";base64," + p.Data
					}
					if imgURL != "" {
						userContent = append(userContent, map[string]any{
							"type":      "input_image",
							"image_url": imgURL,
						})
					}
				}
			}
			flushUser()
		}
	}

	out := map[string]any{
		"model":  model,
		"input":  input,
		"stream": req.Stream,
		"store":  false,
	}
	if req.System != "" {
		out["instructions"] = req.System
	}
	if req.MaxTokens > 0 {
		out["max_output_tokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if req.ParallelToolCalls != nil {
		out["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if req.Thinking || (req.Effort != "" && req.Effort != "none") {
		effort := req.Effort
		if effort == "" {
			effort = "medium"
		}
		out["reasoning"] = map[string]any{"effort": effort, "summary": "auto"}
	}

	if len(req.Tools) > 0 {
		var tools []any
		for _, t := range req.Tools {
			if t.Type != "" && t.Type != "function" {
				if len(t.Raw) > 0 {
					tools = append(tools, t.Raw)
				}
				continue
			}
			schema := t.Schema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			toolObj := map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters":  schema,
			}
			if t.Strict {
				toolObj["strict"] = true
			}
			tools = append(tools, toolObj)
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
				"type": "function",
				"name": strings.TrimPrefix(req.ToolChoice, "name:"),
			}
		}
	}

	return json.Marshal(out)
}

type responsesUsageWire struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details,omitempty"`
}

func (u responsesUsageWire) toUsage() Usage {
	out := Usage{Output: u.OutputTokens}
	if u.InputTokensDetails != nil {
		out.CacheRead = u.InputTokensDetails.CachedTokens
	}
	if u.InputTokens >= out.CacheRead {
		out.UncachedInput = u.InputTokens - out.CacheRead
	} else {
		out.UncachedInput = u.InputTokens
	}
	if u.OutputTokensDetails != nil {
		out.Reasoning = u.OutputTokensDetails.ReasoningTokens
	}
	return out
}

func (u Usage) toOpenAIResponsesWire() map[string]any {
	in := u.TotalInput()
	return map[string]any{
		"input_tokens":  in,
		"output_tokens": u.Output,
		"total_tokens":  in + u.Output,
		"input_tokens_details": map[string]any{
			"cached_tokens": u.CacheRead,
		},
		"output_tokens_details": map[string]any{
			"reasoning_tokens": u.Reasoning,
		},
	}
}

func parseOpenAIResponsesResponse(body []byte) (*Result, error) {
	var resp struct {
		ID                string            `json:"id"`
		Model             string            `json:"model"`
		Status            string            `json:"status"`
		Output            []responsesItem   `json:"output"`
		Usage             *responsesUsageWire `json:"usage"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse openai responses body: %w", err)
	}
	res := &Result{ID: resp.ID, Model: resp.Model}
	hasToolCall := false
	for _, it := range resp.Output {
		switch it.Type {
		case "reasoning":
			var sum []string
			for _, s := range it.Summary {
				if s.Text != "" {
					sum = append(sum, s.Text)
				}
			}
			if len(sum) > 0 {
				res.Parts = append(res.Parts, Part{Kind: PartThinking, Text: strings.Join(sum, "\n")})
			}
		case "message":
			res.Parts = append(res.Parts, parseResponsesContentParts(it.Content)...)
		case "function_call":
			hasToolCall = true
			res.Parts = append(res.Parts, Part{
				Kind: PartToolCall,
				ID:   firstNonEmpty(it.CallID, it.ID),
				Name: it.Name,
				Args: parseArgs(string(it.Arguments)),
			})
		}
	}
	switch {
	case resp.Status == "incomplete":
		res.Stop = "length"
		if resp.IncompleteDetails != nil && resp.IncompleteDetails.Reason == "content_filter" {
			res.Stop = "filter"
		}
	case hasToolCall:
		res.Stop = "tool"
	default:
		res.Stop = "stop"
	}
	if resp.Usage != nil {
		res.Usage = resp.Usage.toUsage()
	}
	return res, nil
}

func renderOpenAIResponsesResponse(res *Result, model string) []byte {
	output := []any{}
	var outputText strings.Builder
	for _, p := range res.Parts {
		switch p.Kind {
		case PartThinking:
			if p.Text != "" {
				output = append(output, map[string]any{
					"id":      "rs_" + shortID(),
					"type":    "reasoning",
					"status":  "completed",
					"summary": []map[string]any{{"type": "summary_text", "text": p.Text}},
				})
			}
		case PartText:
			outputText.WriteString(p.Text)
			output = append(output, map[string]any{
				"id":     "msg_" + shortID(),
				"type":   "message",
				"role":   "assistant",
				"status": "completed",
				"content": []map[string]any{{
					"type":        "output_text",
					"text":        p.Text,
					"annotations": []any{},
				}},
			})
		case PartToolCall:
			callID := p.ID
			if callID == "" {
				callID = "call_" + shortID()
			}
			output = append(output, map[string]any{
				"id":        "fc_" + shortID(),
				"type":      "function_call",
				"status":    "completed",
				"call_id":   callID,
				"name":      p.Name,
				"arguments": argsString(p),
			})
		}
	}
	id := res.ID
	if id == "" {
		id = "resp_" + shortID()
	} else if !strings.HasPrefix(id, "resp_") {
		id = "resp_" + id
	}
	if res.Model != "" {
		model = res.Model
	}
	status := "completed"
	var incompleteDetails any
	if res.Stop == "length" {
		status = "incomplete"
		incompleteDetails = map[string]any{"reason": "max_output_tokens"}
	} else if res.Stop == "filter" {
		status = "incomplete"
		incompleteDetails = map[string]any{"reason": "content_filter"}
	}
	b, _ := json.Marshal(map[string]any{
		"id":                  id,
		"object":              "response",
		"created_at":          time.Now().Unix(),
		"status":              status,
		"model":               model,
		"output":              output,
		"output_text":         outputText.String(),
		"incomplete_details":  incompleteDetails,
		"usage":               res.Usage.toOpenAIResponsesWire(),
		"parallel_tool_calls": true,
		"tool_choice":         "auto",
		"tools":               []any{},
	})
	return b
}

// ---- OpenAI Responses Stream Decoder & Encoder -----------------------------

type openAIResponsesStreamDecoder struct {
	started     bool
	called      bool
	openCall    bool
	sentArgs    strings.Builder
	fullArgs    string
}

func newOpenAIResponsesStreamDecoder() *openAIResponsesStreamDecoder {
	return &openAIResponsesStreamDecoder{}
}

func (d *openAIResponsesStreamDecoder) endCall(emit func(Event)) {
	if !d.openCall {
		return
	}
	d.openCall = false
	sent := d.sentArgs.String()
	if d.fullArgs != "" && strings.HasPrefix(d.fullArgs, sent) && len(d.fullArgs) > len(sent) {
		emit(Event{Kind: EvToolArgs, Text: d.fullArgs[len(sent):]})
	} else if sent == "" && d.fullArgs != "" {
		emit(Event{Kind: EvToolArgs, Text: d.fullArgs})
	}
	d.sentArgs.Reset()
	d.fullArgs = ""
}

func (d *openAIResponsesStreamDecoder) Decode(_ string, data string, emit func(Event)) error {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		d.Flush(emit)
		return nil
	}
	var ev struct {
		Type      string        `json:"type"`
		Delta     string        `json:"delta"`
		Arguments string        `json:"arguments"`
		Item      responsesItem `json:"item"`
		Response  struct {
			ID                string             `json:"id"`
			Model             string             `json:"model"`
			Status            string             `json:"status"`
			Usage             *responsesUsageWire `json:"usage"`
			IncompleteDetails *struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Output []responsesItem `json:"output"`
		} `json:"response"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
		return nil
	}

	switch ev.Type {
	case "response.created":
		if !d.started {
			d.started = true
			emit(Event{Kind: EvStart, MsgID: ev.Response.ID, Model: ev.Response.Model})
		}
	case "response.output_item.added":
		d.endCall(emit)
		if ev.Item.Type == "function_call" {
			d.called = true
			d.openCall = true
			d.sentArgs.Reset()
			d.fullArgs = string(ev.Item.Arguments)
			emit(Event{Kind: EvToolStart, ID: firstNonEmpty(ev.Item.CallID, ev.Item.ID), Name: ev.Item.Name})
		}
	case "response.output_text.delta":
		d.endCall(emit)
		if ev.Delta != "" {
			emit(Event{Kind: EvText, Text: ev.Delta})
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		d.endCall(emit)
		if ev.Delta != "" {
			emit(Event{Kind: EvThink, Text: ev.Delta})
		}
	case "response.function_call_arguments.delta":
		if ev.Delta != "" {
			d.sentArgs.WriteString(ev.Delta)
			emit(Event{Kind: EvToolArgs, Text: ev.Delta})
		}
	case "response.function_call_arguments.done":
		if ev.Arguments != "" {
			d.fullArgs = ev.Arguments
		}
		d.endCall(emit)
	case "response.output_item.done":
		if ev.Item.Type == "function_call" {
			if ev.Item.Arguments != "" {
				d.fullArgs = string(ev.Item.Arguments)
			}
			d.endCall(emit)
		}
	case "response.completed", "response.incomplete", "response.failed":
		d.endCall(emit)
		if ev.Type == "response.failed" || ev.Response.Status == "failed" || ev.Response.Error != nil {
			msg := "upstream response failed"
			if ev.Response.Error != nil && ev.Response.Error.Message != "" {
				msg = ev.Response.Error.Message
			}
			emit(Event{Kind: EvError, Text: msg})
			return nil
		}
		stop := "stop"
		if ev.Response.Status == "incomplete" {
			stop = "length"
			if ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason == "content_filter" {
				stop = "filter"
			}
		} else if d.called {
			stop = "tool"
		} else {
			for _, it := range ev.Response.Output {
				if it.Type == "function_call" {
					stop = "tool"
					break
				}
			}
		}
		emit(Event{Kind: EvStop, Stop: stop})
		if ev.Response.Usage != nil {
			emit(Event{Kind: EvUsage, Usage: ev.Response.Usage.toUsage(), Model: ev.Response.Model})
		}
	case "error":
		d.endCall(emit)
		msg := ev.Message
		if ev.Error != nil && ev.Error.Message != "" {
			msg = ev.Error.Message
		}
		emit(Event{Kind: EvError, Text: firstNonEmpty(msg, "upstream error")})
	}
	return nil
}

func (d *openAIResponsesStreamDecoder) Flush(emit func(Event)) {
	d.endCall(emit)
}

type openAIResponsesStreamEncoder struct {
	w       *sseWriter
	model   string
	id      string
	created int64
	seq     int
	started bool
	itemIdx int
	open    PartKind
	itemID  string
	call    Part
	buf     strings.Builder
	output  []any
	col     Collector
}

func newOpenAIResponsesStreamEncoder(w *sseWriter, model string) *openAIResponsesStreamEncoder {
	return &openAIResponsesStreamEncoder{
		w:       w,
		model:   model,
		created: time.Now().Unix(),
		itemIdx: -1,
		output:  []any{},
	}
}

func (e *openAIResponsesStreamEncoder) write(typ string, fields map[string]any) {
	fields["type"] = typ
	fields["sequence_number"] = e.seq
	e.seq++
	e.w.WriteEvent(typ, fields)
}

func (e *openAIResponsesStreamEncoder) responseEnvelope(status string, extra map[string]any) map[string]any {
	out := map[string]any{
		"id":                  e.id,
		"object":              "response",
		"created_at":          e.created,
		"status":              status,
		"model":               e.model,
		"output":              e.output,
		"parallel_tool_calls": true,
		"tool_choice":         "auto",
		"tools":               []any{},
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func (e *openAIResponsesStreamEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started = true
	e.id = ev.MsgID
	if e.id == "" {
		e.id = "resp_" + shortID()
	} else if !strings.HasPrefix(e.id, "resp_") {
		e.id = "resp_" + e.id
	}
	if ev.Model != "" {
		e.model = ev.Model
	}
	e.write("response.created", map[string]any{"response": e.responseEnvelope("in_progress", nil)})
	e.write("response.in_progress", map[string]any{"response": e.responseEnvelope("in_progress", nil)})
}

func (e *openAIResponsesStreamEncoder) closeItem() {
	if e.open == "" {
		return
	}
	var item map[string]any
	switch e.open {
	case PartText:
		t := e.buf.String()
		e.write("response.output_text.done", map[string]any{
			"item_id":       e.itemID,
			"output_index":  e.itemIdx,
			"content_index": 0,
			"text":          t,
		})
		part := map[string]any{"type": "output_text", "text": t, "annotations": []any{}}
		e.write("response.content_part.done", map[string]any{
			"item_id":       e.itemID,
			"output_index":  e.itemIdx,
			"content_index": 0,
			"part":          part,
		})
		item = map[string]any{
			"id":      e.itemID,
			"type":    "message",
			"role":    "assistant",
			"status":  "completed",
			"content": []map[string]any{part},
		}
	case PartThinking:
		t := e.buf.String()
		e.write("response.reasoning_summary_text.done", map[string]any{
			"item_id":       e.itemID,
			"output_index":  e.itemIdx,
			"summary_index": 0,
			"text":          t,
		})
		part := map[string]any{"type": "summary_text", "text": t}
		e.write("response.reasoning_summary_part.done", map[string]any{
			"item_id":       e.itemID,
			"output_index":  e.itemIdx,
			"summary_index": 0,
			"part":          part,
		})
		item = map[string]any{
			"id":      e.itemID,
			"type":    "reasoning",
			"status":  "completed",
			"summary": []map[string]any{part},
		}
	case PartToolCall:
		args := strings.TrimSpace(e.buf.String())
		if args == "" {
			args = "{}"
		}
		e.write("response.function_call_arguments.done", map[string]any{
			"item_id":      e.itemID,
			"output_index": e.itemIdx,
			"call_id":      e.call.ID,
			"name":         e.call.Name,
			"arguments":    args,
		})
		item = map[string]any{
			"id":        e.itemID,
			"type":      "function_call",
			"status":    "completed",
			"call_id":   e.call.ID,
			"name":      e.call.Name,
			"arguments": args,
		}
	}
	e.write("response.output_item.done", map[string]any{
		"output_index": e.itemIdx,
		"item":         item,
	})
	e.output = append(e.output, item)
	e.open = ""
	e.buf.Reset()
}

func (e *openAIResponsesStreamEncoder) openItem(k PartKind, prefix string, item map[string]any) {
	e.closeItem()
	e.itemIdx++
	e.open = k
	e.itemID = prefix + shortID()
	item["id"] = e.itemID
	item["status"] = "in_progress"
	e.write("response.output_item.added", map[string]any{
		"output_index": e.itemIdx,
		"item":         item,
	})
}

func (e *openAIResponsesStreamEncoder) Emit(ev Event) {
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
		if e.open != PartText {
			e.openItem(PartText, "msg_", map[string]any{
				"type":    "message",
				"role":    "assistant",
				"content": []any{},
			})
			e.write("response.content_part.added", map[string]any{
				"item_id":       e.itemID,
				"output_index":  e.itemIdx,
				"content_index": 0,
				"part":          map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			})
		}
		e.buf.WriteString(ev.Text)
		e.write("response.output_text.delta", map[string]any{
			"item_id":       e.itemID,
			"output_index":  e.itemIdx,
			"content_index": 0,
			"delta":         ev.Text,
		})
	case EvThink:
		if ev.Text == "" {
			return
		}
		if e.open != PartThinking {
			e.openItem(PartThinking, "rs_", map[string]any{
				"type":    "reasoning",
				"summary": []any{},
			})
			e.write("response.reasoning_summary_part.added", map[string]any{
				"item_id":       e.itemID,
				"output_index":  e.itemIdx,
				"summary_index": 0,
				"part":          map[string]any{"type": "summary_text", "text": ""},
			})
		}
		e.buf.WriteString(ev.Text)
		e.write("response.reasoning_summary_text.delta", map[string]any{
			"item_id":       e.itemID,
			"output_index":  e.itemIdx,
			"summary_index": 0,
			"delta":         ev.Text,
		})
	case EvToolStart:
		callID := ev.ID
		if callID == "" {
			callID = "call_" + shortID()
		}
		e.openItem(PartToolCall, "fc_", map[string]any{
			"type":      "function_call",
			"call_id":   callID,
			"name":      ev.Name,
			"arguments": "",
		})
		e.call = Part{Kind: PartToolCall, ID: callID, Name: ev.Name}
	case EvToolArgs:
		if e.open == PartToolCall && ev.Text != "" {
			e.buf.WriteString(ev.Text)
			e.write("response.function_call_arguments.delta", map[string]any{
				"item_id":      e.itemID,
				"output_index": e.itemIdx,
				"delta":        ev.Text,
			})
		}
	case EvError:
		e.closeItem()
		e.write("response.failed", map[string]any{
			"response": e.responseEnvelope("failed", map[string]any{
				"error": map[string]any{
					"code":    "server_error",
					"message": ev.Text,
				},
			}),
		})
	}
	e.col.Add(ev)
}

func (e *openAIResponsesStreamEncoder) Finish() {
	if !e.started {
		e.start(Event{})
	}
	e.closeItem()
	res := e.col.Finish()
	status, typ := "completed", "response.completed"
	extra := map[string]any{
		"usage":              res.Usage.toOpenAIResponsesWire(),
		"incomplete_details": nil,
	}
	if res.Stop == "length" || res.Stop == "filter" {
		status, typ = "incomplete", "response.incomplete"
		reason := "max_output_tokens"
		if res.Stop == "filter" {
			reason = "content_filter"
		}
		extra["incomplete_details"] = map[string]any{"reason": reason}
	}
	e.write(typ, map[string]any{
		"response": e.responseEnvelope(status, extra),
	})
}
