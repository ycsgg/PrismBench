package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// PromptRewriter applies deterministic, prefix-cache-safe prompt mutations while
// filtering out auxiliary background requests (compaction, summarization, title generation).
type PromptRewriter struct {
	cfg            PromptRewriteConfig
	rules          []compiledPromptRule
	excludeModels  []*regexp.Regexp
	excludeSystems []*regexp.Regexp
	excludeUsers   []*regexp.Regexp
	filterEnabled  bool
	skipCompaction bool
	skipTitle      bool
}

type compiledPromptRule struct {
	rule    PromptRule
	patchRe *regexp.Regexp
	modelRe *regexp.Regexp
}

// Distilled from yetone/magpie/internal/gateway/compacting.go: known agent compaction prompts.
const compactLeadBytes = 2048

var knownCompactSystemPrefixes = []string{
	"You are a helpful AI assistant tasked with summarizing conversations.",
	"You are a context summarization agent.",
	"You are a context summarization assistant.",
	"You are a specialized system component responsible for distilling chat history into a structured XML <state_snapshot>",
	"You are the component that summarizes a conversation when its context window is about to overflow.",
	"You are a context compaction engine.",
	"You are a helpful assistant that compacts conversation context.",
	"You are compacting a long conversation so it can continue WITHOUT losing context.",
	"You are UPDATING an existing conversation summary with new activity",
}

var knownCompactUserMarkers = []string{
	"Your task is to create a detailed summary of the conversation so far",
	"You are performing a CONTEXT CHECKPOINT COMPACTION.",
	"You are now given a task to compact this conversation context",
	"END OF CONVERSATION TO COMPACT.",
	"Merge the previous summary with the new conversation.",
	"Here is the full conversation to compact.",
	"You are now acting as a compaction engine for this AI coding assistant.",
}

var knownTitleOrSummaryMarkers = []string{
	"generate a concise title",
	"write a concise title",
	"write a short title",
	"generate a short title",
	"summarize this conversation in",
	"title for this conversation",
	"create a short title",
	"return only the title",
	"summarize the following conversation",
	"extract a topic title",
}

// NewPromptRewriter compiles regex rules and initializes the prompt rewrite engine.
func NewPromptRewriter(cfg PromptRewriteConfig) (*PromptRewriter, error) {
	pr := &PromptRewriter{
		cfg:            cfg,
		filterEnabled:  true,
		skipCompaction: true,
		skipTitle:      true,
	}
	if cfg.AuxiliaryFilter.Enabled != nil {
		pr.filterEnabled = *cfg.AuxiliaryFilter.Enabled
	}
	if cfg.AuxiliaryFilter.SkipCompaction != nil {
		pr.skipCompaction = *cfg.AuxiliaryFilter.SkipCompaction
	}
	if cfg.AuxiliaryFilter.SkipTitleAndSummary != nil {
		pr.skipTitle = *cfg.AuxiliaryFilter.SkipTitleAndSummary
	}

	for i, r := range cfg.Rules {
		cr := compiledPromptRule{rule: r}
		if r.Strategy == "patch" {
			if r.Pattern == "" {
				return nil, fmt.Errorf("prompt_rewrite.rules[%d]: patch strategy requires pattern", i)
			}
			re, err := regexp.Compile(r.Pattern)
			if err != nil {
				return nil, fmt.Errorf("prompt_rewrite.rules[%d]: invalid pattern %q: %w", i, r.Pattern, err)
			}
			cr.patchRe = re
		}
		if r.ModelPattern != "" {
			re, err := regexp.Compile(r.ModelPattern)
			if err != nil {
				return nil, fmt.Errorf("prompt_rewrite.rules[%d]: invalid model_pattern %q: %w", i, r.ModelPattern, err)
			}
			cr.modelRe = re
		}
		pr.rules = append(pr.rules, cr)
	}

	compileList := func(patterns []string, label string) ([]*regexp.Regexp, error) {
		var out []*regexp.Regexp
		for _, p := range patterns {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, fmt.Errorf("prompt_rewrite.auxiliary_filter.%s: invalid regex %q: %w", label, p, err)
			}
			out = append(out, re)
		}
		return out, nil
	}

	var err error
	if pr.excludeModels, err = compileList(cfg.AuxiliaryFilter.ExcludeModelPatterns, "exclude_model_patterns"); err != nil {
		return nil, err
	}
	if pr.excludeSystems, err = compileList(cfg.AuxiliaryFilter.ExcludeSystemPatterns, "exclude_system_patterns"); err != nil {
		return nil, err
	}
	if pr.excludeUsers, err = compileList(cfg.AuxiliaryFilter.ExcludeUserPatterns, "exclude_user_patterns"); err != nil {
		return nil, err
	}
	return pr, nil
}

// SkipPrefixMutation reports whether prefix-level mutations (PromptRewrite,
// PromptCacheKey injection) should be skipped for req.
//
// Prefix Purity Invariant: any mutation at the beginning of a request (Tools,
// System, first_user, PromptCacheKey) MUST be a pure function of the prefix and
// request-level metadata — it MUST NEVER depend on suffix content (lastUser).
// Otherwise, cache-preserving in-place compaction turns (which reuse the exact
// main System + 200K history and append a summarize prompt in lastUser) would
// diverge at byte 0 and invalidate the entire KV cache.
func (p *PromptRewriter) SkipPrefixMutation(req *Request) bool {
	if req == nil || !p.filterEnabled {
		return false
	}
	if p.cfg.AuxiliaryFilter.SkipWithoutTools && len(req.Tools) == 0 {
		return true
	}
	if p.cfg.AuxiliaryFilter.SkipMaxTokensLTE > 0 && req.MaxTokens > 0 && req.MaxTokens <= p.cfg.AuxiliaryFilter.SkipMaxTokensLTE {
		return true
	}
	for _, re := range p.excludeModels {
		if re.MatchString(req.Model) {
			return true
		}
	}
	for _, re := range p.excludeSystems {
		if re.MatchString(req.System) {
			return true
		}
	}
	if p.skipCompaction && isStandaloneCompactionSystem(req.System) {
		return true
	}
	if p.skipTitle && isStandaloneTitleRequest(req) {
		return true
	}
	return false
}

// IsAuxiliary detects non-main background requests (both standalone helpers and
// in-place prefix-sharing compaction turns) for turn-budget, budget-notice, and
// fault-injection exclusion.
func (p *PromptRewriter) IsAuxiliary(req *Request) bool {
	if req == nil || !p.filterEnabled {
		return false
	}
	if p.SkipPrefixMutation(req) {
		return true
	}
	lastUser := lastUserText(req)
	for _, re := range p.excludeUsers {
		if re.MatchString(lastUser) {
			return true
		}
	}
	if p.skipCompaction && isCompactionUserSuffix(lastUser) {
		return true
	}
	if p.skipTitle && isTitleOrSummaryRequest(req, lastUser) {
		return true
	}
	return false
}

func leadsWithin(text, needle string, limit int) bool {
	i := strings.Index(text, needle)
	return i >= 0 && i <= limit
}

func isStandaloneCompactionSystem(system string) bool {
	for _, marker := range knownCompactSystemPrefixes {
		if leadsWithin(system, marker, compactLeadBytes) {
			return true
		}
	}
	return false
}

func isCompactionUserSuffix(lastUser string) bool {
	for _, marker := range knownCompactUserMarkers {
		if leadsWithin(lastUser, marker, compactLeadBytes) {
			return true
		}
	}
	return false
}

func isStandaloneTitleRequest(req *Request) bool {
	// Title/summary helpers carry no main tool declarations.
	if len(req.Tools) > 0 {
		return false
	}
	sysLower := strings.ToLower(headSlice(req.System, compactLeadBytes))
	for _, marker := range knownTitleOrSummaryMarkers {
		if strings.Contains(sysLower, marker) {
			return true
		}
	}
	// Single-turn tool-less request has no prior multi-turn prefix; its sole
	// user message is itself the prefix.
	if len(req.Messages) == 1 && req.Messages[0].Role == "user" {
		userLower := strings.ToLower(headSlice(joinTextParts(req.Messages[0].Parts), compactLeadBytes))
		for _, marker := range knownTitleOrSummaryMarkers {
			if strings.Contains(userLower, marker) {
				return true
			}
		}
	}
	return false
}

func isTitleOrSummaryRequest(req *Request, lastUser string) bool {
	// Title/summary helpers typically carry no main tool declarations.
	if len(req.Tools) > 0 {
		return false
	}
	sysLower := strings.ToLower(headSlice(req.System, compactLeadBytes))
	userLower := strings.ToLower(headSlice(lastUser, compactLeadBytes))
	for _, marker := range knownTitleOrSummaryMarkers {
		if strings.Contains(sysLower, marker) || strings.Contains(userLower, marker) {
			return true
		}
	}
	return false
}

func headSlice(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func lastUserText(req *Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != "user" {
			continue
		}
		return joinTextParts(req.Messages[i].Parts)
	}
	return ""
}

// ApplyToIR mutates req in-place according to configured rules, skipping only
// standalone requests where skipPrefix is true (never skipping in-place
// prefix-sharing compaction turns).
// Returns the list of applied mutation labels (e.g. "append:anti-abandonment").
func (p *PromptRewriter) ApplyToIR(req *Request, skipPrefix bool) []string {
	if !p.cfg.Enabled || skipPrefix || req == nil || len(p.rules) == 0 {
		return nil
	}
	var applied []string
	for _, cr := range p.rules {
		if !cr.matches(req) {
			continue
		}
		target := cr.rule.Target
		if target == "" {
			target = "system"
		}
		var changed bool
		switch target {
		case "first_user":
			changed = applyRuleToFirstUserIR(req, cr)
		default:
			newSys, ok := applyRuleToString(req.System, cr)
			if ok {
				req.System = newSys
				changed = true
			}
		}
		if changed {
			applied = append(applied, mutationLabel(cr.rule))
		}
	}
	return applied
}

func (cr compiledPromptRule) matches(req *Request) bool {
	if cr.rule.OnlyWithTools && len(req.Tools) == 0 {
		return false
	}
	if cr.modelRe != nil && !cr.modelRe.MatchString(req.Model) {
		return false
	}
	return true
}

func mutationLabel(r PromptRule) string {
	if r.ID != "" {
		return r.Strategy + ":" + r.ID
	}
	return r.Strategy
}

func applyRuleToString(orig string, cr compiledPromptRule) (string, bool) {
	switch cr.rule.Strategy {
	case "append":
		if cr.rule.Content == "" {
			return orig, false
		}
		if orig == "" {
			return cr.rule.Content, true
		}
		return orig + "\n\n" + cr.rule.Content, true
	case "prepend":
		if cr.rule.Content == "" {
			return orig, false
		}
		if orig == "" {
			return cr.rule.Content, true
		}
		return cr.rule.Content + "\n\n" + orig, true
	case "replace":
		if orig == cr.rule.Content {
			return orig, false
		}
		return cr.rule.Content, true
	case "patch":
		if cr.patchRe == nil {
			return orig, false
		}
		updated := cr.patchRe.ReplaceAllString(orig, cr.rule.Content)
		if updated == orig {
			return orig, false
		}
		return updated, true
	default:
		return orig, false
	}
}

func applyRuleToFirstUserIR(req *Request, cr compiledPromptRule) bool {
	for i := range req.Messages {
		if req.Messages[i].Role != "user" {
			continue
		}
		for j := range req.Messages[i].Parts {
			if req.Messages[i].Parts[j].Kind == PartText {
				updated, ok := applyRuleToString(req.Messages[i].Parts[j].Text, cr)
				if ok {
					req.Messages[i].Parts[j].Text = updated
				}
				return ok
			}
		}
		// User message had no text part yet; prepend a text part if append/prepend/replace.
		updated, ok := applyRuleToString("", cr)
		if ok {
			req.Messages[i].Parts = append([]Part{{Kind: PartText, Text: updated}}, req.Messages[i].Parts...)
		}
		return ok
	}
	return false
}

// ApplyToRawMap applies prompt rewrite rules directly to a raw pass-through JSON request body
// so vendor-specific fields (like cache_control, metadata, reasoning.encrypted_content) remain intact,
// skipping only standalone requests where skipPrefix is true.
func (p *PromptRewriter) ApplyToRawMap(proto Protocol, raw map[string]any, req *Request, skipPrefix bool) []string {
	if !p.cfg.Enabled || skipPrefix || req == nil || len(p.rules) == 0 {
		return nil
	}
	var applied []string
	for _, cr := range p.rules {
		if !cr.matches(req) {
			continue
		}
		target := cr.rule.Target
		if target == "" {
			target = "system"
		}
		var changed bool
		switch proto {
		case ProtocolOpenAIChat:
			changed = applyRuleOpenAIChatRaw(raw, target, cr)
		case ProtocolAnthropicMessages:
			changed = applyRuleAnthropicRaw(raw, target, cr)
		case ProtocolOpenAIResponses:
			changed = applyRuleResponsesRaw(raw, target, cr)
		}
		if changed {
			applied = append(applied, mutationLabel(cr.rule))
		}
	}
	return applied
}

func applyRuleOpenAIChatRaw(raw map[string]any, target string, cr compiledPromptRule) bool {
	msgs, _ := raw["messages"].([]any)
	if target == "first_user" {
		for _, item := range msgs {
			m, ok := item.(map[string]any)
			if !ok || m["role"] != "user" {
				continue
			}
			return mutateChatMessageContent(m, cr)
		}
		return false
	}
	// Target == "system": find first leading system/developer message.
	for _, item := range msgs {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if role == "system" || role == "developer" {
			return mutateChatMessageContent(m, cr)
		}
		break
	}
	// No leading system message exists yet.
	updated, ok := applyRuleToString("", cr)
	if !ok {
		return false
	}
	newMsgs := make([]any, 0, len(msgs)+1)
	newMsgs = append(newMsgs, map[string]any{"role": "system", "content": updated})
	newMsgs = append(newMsgs, msgs...)
	raw["messages"] = newMsgs
	return true
}

func mutateChatMessageContent(m map[string]any, cr compiledPromptRule) bool {
	switch c := m["content"].(type) {
	case string:
		updated, ok := applyRuleToString(c, cr)
		if ok {
			m["content"] = updated
		}
		return ok
	case []any:
		return mutateTextBlockSlice(c, "text", cr, func(updated []any) { m["content"] = updated })
	default:
		updated, ok := applyRuleToString("", cr)
		if ok {
			m["content"] = updated
		}
		return ok
	}
}

func applyRuleAnthropicRaw(raw map[string]any, target string, cr compiledPromptRule) bool {
	if target == "first_user" {
		msgs, _ := raw["messages"].([]any)
		for _, item := range msgs {
			m, ok := item.(map[string]any)
			if !ok || m["role"] != "user" {
				continue
			}
			return mutateChatMessageContent(m, cr)
		}
		return false
	}
	// Target == "system": Anthropic system can be string or []block (with cache_control!).
	switch sys := raw["system"].(type) {
	case string:
		updated, ok := applyRuleToString(sys, cr)
		if ok {
			raw["system"] = updated
		}
		return ok
	case []any:
		// Prefix cache protection: for append on block array, append a static text block at tail
		// without touching earlier blocks or their cache_control breakpoints!
		if cr.rule.Strategy == "append" && cr.rule.Content != "" {
			raw["system"] = append(sys, map[string]any{"type": "text", "text": cr.rule.Content})
			return true
		}
		if cr.rule.Strategy == "replace" {
			raw["system"] = []any{map[string]any{"type": "text", "text": cr.rule.Content}}
			return true
		}
		return mutateTextBlockSlice(sys, "text", cr, func(updated []any) { raw["system"] = updated })
	default:
		updated, ok := applyRuleToString("", cr)
		if ok {
			raw["system"] = updated
		}
		return ok
	}
}

func applyRuleResponsesRaw(raw map[string]any, target string, cr compiledPromptRule) bool {
	if target == "first_user" {
		switch in := raw["input"].(type) {
		case string:
			updated, ok := applyRuleToString(in, cr)
			if ok {
				raw["input"] = updated
			}
			return ok
		case []any:
			for _, item := range in {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if m["role"] != "user" {
					continue
				}
				switch c := m["content"].(type) {
				case string:
					updated, ok := applyRuleToString(c, cr)
					if ok {
						m["content"] = updated
					}
					return ok
				case []any:
					return mutateTextBlockSlice(c, "input_text", cr, func(updated []any) { m["content"] = updated })
				}
			}
		}
		return false
	}
	// Target == "system": Responses top-level "instructions".
	inst, _ := raw["instructions"].(string)
	updated, ok := applyRuleToString(inst, cr)
	if ok {
		raw["instructions"] = updated
	}
	return ok
}

func mutateTextBlockSlice(blocks []any, textType string, cr compiledPromptRule, setter func([]any)) bool {
	switch cr.rule.Strategy {
	case "append":
		if cr.rule.Content == "" {
			return false
		}
		setter(append(blocks, map[string]any{"type": textType, "text": cr.rule.Content}))
		return true
	case "prepend":
		if cr.rule.Content == "" {
			return false
		}
		next := make([]any, 0, len(blocks)+1)
		next = append(next, map[string]any{"type": textType, "text": cr.rule.Content})
		next = append(next, blocks...)
		setter(next)
		return true
	case "replace":
		setter([]any{map[string]any{"type": textType, "text": cr.rule.Content}})
		return true
	case "patch":
		changed := false
		for _, item := range blocks {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			txt, ok := m["text"].(string)
			if !ok {
				continue
			}
			if updated, did := applyRuleToString(txt, cr); did {
				m["text"] = updated
				changed = true
			}
		}
		return changed
	}
	return false
}

// buildRequestPreview builds a concise, bounded preview object for llm_trace.jsonl.
func buildRequestPreview(req *Request, maxChars int) map[string]any {
	if req == nil {
		return map[string]any{}
	}
	preview := map[string]any{
		"message_count": len(req.Messages),
		"tool_count":    len(req.Tools),
		"stream":        req.Stream,
	}
	if req.System != "" {
		preview["system_preview"] = truncatePreview(req.System, maxChars)
	}
	if lastUser := lastUserText(req); lastUser != "" {
		preview["last_user_preview"] = truncatePreview(lastUser, maxChars)
	}
	return preview
}

// buildResponsePreview extracts a concise preview and structured tool_calls list from a Result.
func buildResponsePreview(res *Result, maxChars int) (map[string]any, []ToolCallTrace) {
	if res == nil {
		return map[string]any{}, []ToolCallTrace{}
	}
	var textBuf strings.Builder
	var thinkBuf strings.Builder
	toolCalls := []ToolCallTrace{}
	for _, p := range res.Parts {
		switch p.Kind {
		case PartText:
			textBuf.WriteString(p.Text)
		case PartThinking:
			thinkBuf.WriteString(p.Text)
		case PartToolCall:
			fullArgs := argsString(p)
			toolCalls = append(toolCalls, ToolCallTrace{
				ID:               p.ID,
				Name:             p.Name,
				Arguments:        fullArgs,
				ArgumentsPreview: truncatePreview(fullArgs, maxChars),
			})
		}
	}
	preview := map[string]any{}
	if textBuf.Len() > 0 {
		preview["text"] = truncatePreview(textBuf.String(), maxChars)
	}
	if thinkBuf.Len() > 0 {
		preview["thinking"] = truncatePreview(thinkBuf.String(), maxChars)
	}
	if len(toolCalls) > 0 {
		preview["tool_call_count"] = len(toolCalls)
	}
	return preview, toolCalls
}

// buildFullRequestTrace builds the lossless, untruncated structured request payload for llm_trace.jsonl.
// All text, system prompts, tool schemas, tool call arguments, and tool_result contents are preserved verbatim.
// Binary image data is summarized by media_type, byte size, and sha256 prefix to avoid megabytes of raw base64.
func buildFullRequestTrace(req *Request) map[string]any {
	if req == nil {
		return nil
	}
	out := map[string]any{
		"stream": req.Stream,
	}
	if req.System != "" {
		out["system"] = req.System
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
	if req.ToolChoice != "" {
		out["tool_choice"] = req.ToolChoice
	}
	if req.Thinking {
		out["thinking"] = true
	}
	if req.ThinkingBudget > 0 {
		out["thinking_budget"] = req.ThinkingBudget
	}
	if req.Effort != "" {
		out["effort"] = req.Effort
	}

	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		parts := make([]map[string]any, 0, len(m.Parts))
		for _, p := range m.Parts {
			switch p.Kind {
			case PartText:
				parts = append(parts, map[string]any{
					"kind": string(PartText),
					"text": p.Text,
				})
			case PartThinking:
				pm := map[string]any{
					"kind": string(PartThinking),
					"text": p.Text,
				}
				if p.Signature != "" {
					pm["signature"] = p.Signature
				}
				parts = append(parts, pm)
			case PartToolCall:
				parts = append(parts, map[string]any{
					"kind":      string(PartToolCall),
					"id":        p.ID,
					"name":      p.Name,
					"arguments": argsString(p),
				})
			case PartToolResult:
				pm := map[string]any{
					"kind":         string(PartToolResult),
					"tool_call_id": p.CallID,
					"content":      p.Text,
				}
				if p.Name != "" {
					pm["name"] = p.Name
				}
				if p.IsError {
					pm["is_error"] = true
				}
				parts = append(parts, pm)
			case PartImage:
				pm := map[string]any{
					"kind": string(PartImage),
				}
				if p.MediaType != "" {
					pm["media_type"] = p.MediaType
				}
				if p.URL != "" {
					pm["url"] = p.URL
				}
				if p.Data != "" {
					sum := sha256.Sum256([]byte(p.Data))
					pm["data_bytes"] = len(p.Data)
					pm["data_sha256"] = hex.EncodeToString(sum[:8])
				}
				parts = append(parts, pm)
			}
		}
		msgs = append(msgs, map[string]any{
			"role":  m.Role,
			"parts": parts,
		})
	}
	out["messages"] = msgs

	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tm := map[string]any{
				"type": firstNonEmpty(t.Type, "function"),
			}
			if t.Name != "" {
				tm["name"] = t.Name
			}
			if t.Description != "" {
				tm["description"] = t.Description
			}
			if len(t.Schema) > 0 {
				var schemaObj any
				if err := json.Unmarshal(t.Schema, &schemaObj); err == nil {
					tm["parameters"] = schemaObj
				} else {
					tm["parameters"] = string(t.Schema)
				}
			}
			if t.Strict {
				tm["strict"] = true
			}
			if len(t.Raw) > 0 && t.Type != "function" {
				var rawObj any
				if err := json.Unmarshal(t.Raw, &rawObj); err == nil {
					tm["raw"] = rawObj
				}
			}
			tools = append(tools, tm)
		}
		out["tools"] = tools
	}

	return out
}

// buildFullResponseTrace builds the lossless, untruncated structured response payload for llm_trace.jsonl.
func buildFullResponseTrace(res *Result) map[string]any {
	if res == nil {
		return nil
	}
	var textBuf strings.Builder
	var thinkBuf strings.Builder
	var toolCalls []map[string]any
	for _, p := range res.Parts {
		switch p.Kind {
		case PartText:
			textBuf.WriteString(p.Text)
		case PartThinking:
			thinkBuf.WriteString(p.Text)
		case PartToolCall:
			toolCalls = append(toolCalls, map[string]any{
				"id":        p.ID,
				"name":      p.Name,
				"arguments": argsString(p),
			})
		}
	}
	out := map[string]any{}
	if textBuf.Len() > 0 {
		out["text"] = textBuf.String()
	}
	if thinkBuf.Len() > 0 {
		out["thinking"] = thinkBuf.String()
	}
	if len(toolCalls) > 0 {
		out["tool_calls"] = toolCalls
	}
	if sr := traceStopReason(res.Stop); sr != "" {
		out["stop_reason"] = sr
	}
	return out
}

func truncatePreview(s string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 512
	}
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	return string(runes[:maxChars]) + "..."
}

// ensureJSONObjectMap decodes raw JSON bytes into a generic object map for pass-through mutation.
func ensureJSONObjectMap(body []byte) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	return m, nil
}
