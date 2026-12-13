package gateway

import (
	"encoding/json"
	"strings"
)

// Canonical Intermediate Representation (IR) distilled from yetone/magpie's
// internal/gateway/ir.go for clean OpenAI Chat <-> OpenAI Responses <-> Anthropic Messages translation.

// PartKind identifies the type of a message content block.
type PartKind string

const (
	PartText       PartKind = "text"
	PartThinking   PartKind = "thinking"
	PartToolCall   PartKind = "tool_call"
	PartToolResult PartKind = "tool_result"
	PartImage      PartKind = "image"
)

// Part is a single normalized content block inside a Message or Result.
type Part struct {
	Kind PartKind
	Text string // text, thinking text, or tool_result output

	// Thinking metadata
	Signature string

	// Image metadata
	MediaType string
	Data      string // base64
	URL       string

	// ToolCall metadata
	ID   string
	Name string
	Args json.RawMessage // always a JSON object when normalized

	// ToolResult metadata
	CallID  string
	IsError bool
}

// Message is one normalized conversation turn.
type Message struct {
	Role  string // "user" | "assistant" | "system" | "developer"
	Parts []Part
}

// Tool is a normalized tool definition.
type Tool struct {
	Type        string          // "function" or server tool type (e.g. "web_search_20250305", "web_search_preview")
	Name        string          // tool function or built-in name
	Description string          // tool description
	Schema      json.RawMessage // JSON Schema for tool arguments
	Strict      bool            // strict schema enforcement if requested
	Raw         json.RawMessage // original JSON object for non-function tools
}

// Request is the canonical IR of an inbound LLM request.
type Request struct {
	Model               string
	System              string
	Messages            []Message
	Tools               []Tool
	ToolChoice          string // "" | "auto" | "none" | "required" | "name:<tool>"
	MaxTokens           int
	Temperature         *float64
	TopP                *float64
	Stop                []string
	Stream              bool
	Effort              string // low | medium | high | max
	Thinking            bool
	ThinkingBudget      int
	ParallelToolCalls   *bool
	HasWebSearchOptions bool
	PromptCacheKey      string
}

// Usage tracks normalized token counts across OpenAI and Anthropic conventions.
//
// Accounting rule (distilled from magpie):
// - UncachedInput holds prompt tokens NOT read from or written to cache.
// - CacheRead holds cached prompt read tokens (OpenAI cached_tokens / Anthropic cache_read_input_tokens).
// - CacheWrite holds prompt cache write tokens (Anthropic cache_creation_input_tokens).
// - TotalInput() = UncachedInput + CacheRead + CacheWrite (OpenAI prompt_tokens / input_tokens).
type Usage struct {
	UncachedInput int `json:"uncached_input"`
	CacheRead     int `json:"cache_read"`
	CacheWrite    int `json:"cache_write"`
	CacheWrite1h  int `json:"cache_write_1h,omitempty"`
	Output        int `json:"output"`
	Reasoning     int `json:"reasoning,omitempty"`
}

// TotalInput returns total prompt input tokens (OpenAI convention).
func (u Usage) TotalInput() int {
	return u.UncachedInput + u.CacheRead + u.CacheWrite + u.CacheWrite1h
}

// Total returns total input + output tokens.
func (u Usage) Total() int {
	return u.TotalInput() + u.Output
}

// Merge updates u with non-zero fields from v.
func (u *Usage) Merge(v Usage) {
	if v.UncachedInput > 0 {
		u.UncachedInput = v.UncachedInput
	}
	if v.CacheRead > 0 {
		u.CacheRead = v.CacheRead
	}
	if v.CacheWrite > 0 {
		u.CacheWrite = v.CacheWrite
	}
	if v.CacheWrite1h > 0 {
		u.CacheWrite1h = v.CacheWrite1h
	}
	if v.Output > 0 {
		u.Output = v.Output
	}
	if v.Reasoning > 0 {
		u.Reasoning = v.Reasoning
	}
}

// EventKind identifies a normalized streaming event.
type EventKind int

const (
	EvStart EventKind = iota
	EvText
	EvThink
	EvSig
	EvToolStart
	EvToolArgs
	EvStop
	EvUsage
	EvError
)

// Event is one normalized delta in a streaming reply.
type Event struct {
	Kind   EventKind
	MsgID  string
	Model  string
	Text   string
	ID     string
	Name   string
	Stop   string // "stop" | "length" | "tool" | "filter"
	Usage  Usage
	Status int
}

// Result is a complete normalized LLM reply (used for non-streaming and trace aggregation).
type Result struct {
	ID    string
	Model string
	Parts []Part
	Stop  string // "stop" | "length" | "tool" | "filter"
	Usage Usage
	Error string
}

// Collector assembles a canonical Result from a stream of Events.
type Collector struct {
	res    Result
	args   strings.Builder
	text   strings.Builder
	textAt int
}

func (c *Collector) last(k PartKind) *Part {
	if n := len(c.res.Parts); n > 0 && c.res.Parts[n-1].Kind == k {
		return &c.res.Parts[n-1]
	}
	return nil
}

func (c *Collector) grow(i int, s string) {
	if c.textAt != i+1 {
		c.flush()
		c.text.WriteString(c.res.Parts[i].Text)
		c.textAt = i + 1
	}
	c.text.WriteString(s)
}

func (c *Collector) flush() {
	if c.textAt > 0 {
		c.res.Parts[c.textAt-1].Text = c.text.String()
		c.text.Reset()
		c.textAt = 0
	}
}

func (c *Collector) closeTool() {
	if p := c.last(PartToolCall); p != nil && p.Args == nil {
		s := strings.TrimSpace(c.args.String())
		if s == "" {
			s = "{}"
		}
		p.Args = parseArgs(s)
		c.args.Reset()
	}
}

// Add incorporates one Event into the collector.
func (c *Collector) Add(ev Event) {
	switch ev.Kind {
	case EvStart:
		if ev.MsgID != "" {
			c.res.ID = ev.MsgID
		}
		if ev.Model != "" {
			c.res.Model = ev.Model
		}
		c.res.Usage.Merge(ev.Usage)
	case EvText:
		if ev.Text == "" {
			return
		}
		if p := c.last(PartText); p != nil {
			c.grow(len(c.res.Parts)-1, ev.Text)
		} else {
			c.flush()
			c.closeTool()
			c.res.Parts = append(c.res.Parts, Part{Kind: PartText, Text: ev.Text})
		}
	case EvThink:
		if ev.Text == "" {
			return
		}
		if p := c.last(PartThinking); p != nil {
			c.grow(len(c.res.Parts)-1, ev.Text)
		} else {
			c.flush()
			c.closeTool()
			c.res.Parts = append(c.res.Parts, Part{Kind: PartThinking, Text: ev.Text})
		}
	case EvSig:
		if ev.Text == "" {
			return
		}
		if p := c.last(PartThinking); p != nil {
			p.Signature += ev.Text
		} else {
			c.flush()
			c.closeTool()
			c.res.Parts = append(c.res.Parts, Part{Kind: PartThinking, Signature: ev.Text})
		}
	case EvToolStart:
		c.flush()
		c.closeTool()
		c.res.Parts = append(c.res.Parts, Part{Kind: PartToolCall, ID: ev.ID, Name: ev.Name})
	case EvToolArgs:
		c.args.WriteString(ev.Text)
	case EvStop:
		c.flush()
		c.closeTool()
		if ev.Stop != "" {
			c.res.Stop = ev.Stop
		}
	case EvUsage:
		c.res.Usage.Merge(ev.Usage)
		if ev.Model != "" {
			c.res.Model = ev.Model
		}
	case EvError:
		c.res.Error = ev.Text
	}
}

// Finish finalizes and returns the assembled Result.
func (c *Collector) Finish() Result {
	c.flush()
	c.closeTool()
	if c.res.Stop == "" || c.res.Stop == "stop" {
		c.res.Stop = "stop"
		for _, p := range c.res.Parts {
			if p.Kind == PartToolCall {
				c.res.Stop = "tool"
				break
			}
		}
	}
	return c.res
}

// argsOf returns a tool call's arguments as valid JSON object bytes, never empty.
func argsOf(p Part) json.RawMessage {
	if len(p.Args) == 0 || strings.TrimSpace(string(p.Args)) == "" {
		return json.RawMessage("{}")
	}
	return p.Args
}

func argsString(p Part) string {
	return string(argsOf(p))
}

// parseArgs parses a tool call's argument string into a JSON object,
// wrapping non-JSON strings safely so nothing is lost.
func parseArgs(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) && strings.HasPrefix(s, "{") {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(map[string]string{"input": s})
	return b
}

// extractStringOrTextBlocks extracts plain text from either a JSON string or
// an array of `{type: "text", text: "..."}` blocks.
func extractStringOrTextBlocks(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// flattenFunctionTools normalizes cross-protocol tool definitions into plain
// function tools:
//   - "function" (or empty type) tools with non-empty names are kept
//   - OpenAI Responses "namespace" tools (Codex CLI v0.174+) are flattened into
//     their member function tools
//   - foreign non-function server tools (e.g. Anthropic web_search_20250305,
//     OpenAI web_search_preview) are dropped cleanly (same-protocol requests
//     use passThrough and preserve vendor server tools verbatim)
func flattenFunctionTools(rawTools []Tool) []Tool {
	if len(rawTools) == 0 {
		return nil
	}
	out := make([]Tool, 0, len(rawTools))
	addFn := func(name, desc string, schema json.RawMessage, strict bool) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if len(schema) == 0 || strings.TrimSpace(string(schema)) == "" || strings.TrimSpace(string(schema)) == "null" {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, Tool{
			Type:        "function",
			Name:        name,
			Description: desc,
			Schema:      schema,
			Strict:      strict,
		})
	}
	for _, t := range rawTools {
		if t.Type == "namespace" && len(t.Raw) > 0 {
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
						addFn(sub.Name, sub.Description, sub.Parameters, sub.Strict)
					}
				}
			}
			continue
		}
		if t.Type != "" && t.Type != "function" {
			continue
		}
		addFn(t.Name, t.Description, t.Schema, t.Strict)
	}
	return out
}
