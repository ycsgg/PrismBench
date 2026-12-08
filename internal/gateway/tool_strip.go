package gateway

import "strings"

// DefaultBuiltinToolPatterns matches server-side cloud tools offered by model providers
// (Anthropic web_search_20250305, OpenAI web_search_preview, code_interpreter, etc.).
var DefaultBuiltinToolPatterns = []string{
	"web_search*",
	"web_fetch*",
	"code_interpreter*",
	"file_search*",
	"computer_use*",
	"google_search*",
	"url_context*",
}

// ToolStripper removes configured server-side/built-in tools before requests are sent upstream.
type ToolStripper struct {
	enabled   bool
	patterns  []string
	allowlist []string
}

// NewToolStripper creates a ToolStripper from configuration.
func NewToolStripper(cfg ToolStripConfig) *ToolStripper {
	ts := &ToolStripper{
		enabled:   cfg.Enabled,
		allowlist: append([]string(nil), cfg.Allowlist...),
	}
	if cfg.DefaultBuiltins {
		ts.patterns = append(ts.patterns, DefaultBuiltinToolPatterns...)
	}
	ts.patterns = append(ts.patterns, cfg.Patterns...)
	return ts
}

// ShouldStrip reports whether a tool with the given name and type should be stripped.
func (t *ToolStripper) ShouldStrip(name, typ string) bool {
	if !t.enabled || len(t.patterns) == 0 {
		return false
	}
	for _, allow := range t.allowlist {
		if (name != "" && matchGlob(allow, name)) || (typ != "" && matchGlob(allow, typ)) {
			return false
		}
	}
	for _, pat := range t.patterns {
		if (name != "" && matchGlob(pat, name)) || (typ != "" && typ != "function" && matchGlob(pat, typ)) {
			return true
		}
	}
	return false
}

// StripIR removes matching tools from a canonical Request IR and returns the stripped tool labels.
func (t *ToolStripper) StripIR(req *Request) []string {
	if !t.enabled || req == nil {
		return nil
	}
	var stripped []string
	seen := map[string]bool{}
	record := func(label string) {
		if label == "" || seen[label] {
			return
		}
		seen[label] = true
		stripped = append(stripped, label)
	}

	if req.HasWebSearchOptions && t.ShouldStrip("web_search", "web_search_options") {
		req.HasWebSearchOptions = false
		record("web_search_options")
	}

	if len(req.Tools) > 0 {
		kept := make([]Tool, 0, len(req.Tools))
		for _, tool := range req.Tools {
			if t.ShouldStrip(tool.Name, tool.Type) {
				label := tool.Name
				if label == "" {
					label = tool.Type
				}
				record(label)
				continue
			}
			kept = append(kept, tool)
		}
		req.Tools = kept
	}

	// If tool_choice forced a stripped tool, reset tool_choice to "auto".
	if strings.HasPrefix(req.ToolChoice, "name:") {
		chosen := strings.TrimPrefix(req.ToolChoice, "name:")
		if seen[chosen] {
			req.ToolChoice = "auto"
		}
	}
	return stripped
}

// StripRawMap removes matching tools directly from a pass-through JSON request map.
func (t *ToolStripper) StripRawMap(raw map[string]any) []string {
	if !t.enabled || raw == nil {
		return nil
	}
	var stripped []string
	seen := map[string]bool{}
	record := func(label string) {
		if label == "" || seen[label] {
			return
		}
		seen[label] = true
		stripped = append(stripped, label)
	}

	if _, hasWSO := raw["web_search_options"]; hasWSO {
		if t.ShouldStrip("web_search", "web_search_options") {
			delete(raw, "web_search_options")
			record("web_search_options")
		}
	}

	if rawTools, ok := raw["tools"].([]any); ok && len(rawTools) > 0 {
		kept := make([]any, 0, len(rawTools))
		for _, item := range rawTools {
			m, ok := item.(map[string]any)
			if !ok {
				kept = append(kept, item)
				continue
			}
			typ, _ := m["type"].(string)
			name, _ := m["name"].(string)
			if fn, ok := m["function"].(map[string]any); ok {
				if fnName, _ := fn["name"].(string); fnName != "" {
					name = fnName
				}
			}
			if t.ShouldStrip(name, typ) {
				label := name
				if label == "" {
					label = typ
				}
				record(label)
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(raw, "tools")
			delete(raw, "tool_choice")
		} else {
			raw["tools"] = kept
		}
	}
	return stripped
}
