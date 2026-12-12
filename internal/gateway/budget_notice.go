package gateway

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

var defaultBudgetNoticePcts = []int{80, 90, 95}

func normalizeBudgetNoticePcts(raw []int) []int {
	if len(raw) == 0 {
		return defaultBudgetNoticePcts
	}
	seen := make(map[int]bool, len(raw))
	out := make([]int, 0, len(raw))
	for _, p := range raw {
		if p < 1 || p > 99 || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		return defaultBudgetNoticePcts
	}
	sort.Ints(out)
	return out
}

// NextNotice checks whether any opt-in budget countdown threshold has been crossed for trialID
// on this turn. Each milestone fires at most once per trial so prompts stay clean and prefix
// caches remain intact. Returns empty values when BudgetNotices is disabled (default) or on
// auxiliary requests (compaction/title/summary).
func (b *BudgetTracker) NextNotice(trialID string, isAuxiliary bool) ([]string, string) {
	if !b.cfg.BudgetNotices || isAuxiliary {
		return nil, ""
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	st := b.trials[trialID]
	if st == nil {
		return nil, ""
	}
	if st.firedNotices == nil {
		st.firedNotices = make(map[string]bool)
	}

	now := b.nowFn()
	var tags []string
	var lines []string

	// 1. Wall-clock countdown milestones (configurable percentages, default 80%, 90%, 95%).
	// Evaluate highest threshold first so a jump across multiple thresholds emits only the most
	// urgent notice and marks all lower thresholds as consumed.
	if b.cfg.WallTimeoutSec > 0 {
		total := time.Duration(b.cfg.WallTimeoutSec) * time.Second
		elapsed := now.Sub(st.startedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		rem := total - elapsed
		if rem < 0 {
			rem = 0
		}
		pcts := normalizeBudgetNoticePcts(b.cfg.BudgetNoticePcts)
		frac := float64(elapsed) / float64(total)

		for i := len(pcts) - 1; i >= 0; i-- {
			pct := pcts[i]
			key := fmt.Sprintf("time_%d", pct)
			if frac >= float64(pct)/100.0 && !st.firedNotices[key] {
				for j := 0; j <= i; j++ {
					st.firedNotices[fmt.Sprintf("time_%d", pcts[j])] = true
				}
				tags = append(tags, key)
				var guidance string
				switch {
				case pct >= 95 || (i == len(pcts)-1 && pct >= 90):
					guidance = "Wall-clock time nearly exhausted. Stop starting new iterations, ensure your solution builds cleanly, and wrap up immediately so the evaluator can grade your work."
				case pct >= 90:
					guidance = "Avoid major new refactors; focus on verifying correctness, keeping the build green, and preparing to finish cleanly."
				default:
					guidance = "Begin converging your implementation and keep /workspace in a clean, buildable state."
				}
				lines = append(lines, fmt.Sprintf(
					"[Budget Notice] %d%% (%s/%s) of your wall-clock budget has elapsed (~%s remaining). %s",
					pct, formatShortDuration(elapsed), formatShortDuration(total), formatShortDuration(rem), guidance,
				))
				break
			}
		}
	}

	// 2. Turn budget milestone (90%).
	if b.cfg.MaxTurns > 0 && !st.firedNotices["turns_90"] {
		if st.turns < b.cfg.MaxTurns && float64(st.turns)/float64(b.cfg.MaxTurns) >= 0.90 {
			st.firedNotices["turns_90"] = true
			remTurns := b.cfg.MaxTurns - st.turns
			tags = append(tags, "turns_90")
			lines = append(lines, fmt.Sprintf(
				"[Budget Notice] %d/%d turns used (%d turns remaining). Verify your build/tests and wrap up cleanly.",
				st.turns, b.cfg.MaxTurns, remTurns,
			))
		}
	}

	// 3. Token budget milestone (90%, respecting token_accounting mode).
	if b.cfg.MaxTokens > 0 && !st.firedNotices["tokens_90"] {
		counted := st.inputTokens + st.outputTokens
		if strings.EqualFold(strings.TrimSpace(b.cfg.TokenAccounting), "billable") {
			uncached := st.inputTokens - st.cachedTokens
			if uncached < 0 {
				uncached = 0
			}
			counted = uncached + st.outputTokens
		}
		if counted < b.cfg.MaxTokens && float64(counted)/float64(b.cfg.MaxTokens) >= 0.90 {
			st.firedNotices["tokens_90"] = true
			pct := int(math.Round(100.0 * float64(counted) / float64(b.cfg.MaxTokens)))
			tags = append(tags, "tokens_90")
			lines = append(lines, fmt.Sprintf(
				"[Budget Notice] ~%d%% of token budget used (%d/%d tokens). Begin wrapping up cleanly.",
				pct, counted, b.cfg.MaxTokens,
			))
		}
	}

	if len(lines) == 0 {
		return nil, ""
	}
	return tags, strings.Join(lines, "\n")
}

func formatShortDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int(math.Round(d.Seconds()))
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	mins := totalSec / 60
	secs := totalSec % 60
	if secs == 0 || mins >= 10 {
		return fmt.Sprintf("%dm", int(math.Round(d.Minutes())))
	}
	return fmt.Sprintf("%dm%ds", mins, secs)
}

// injectNoticeIntoRawMap appends a budget notice strictly at the tail of the outbound request
// payload (never mutating system prompts, instructions, or earlier history) so upstream prompt
// KV-cache prefixes remain 100% intact.
func injectNoticeIntoRawMap(proto Protocol, rawMap map[string]any, notice string) bool {
	if rawMap == nil || strings.TrimSpace(notice) == "" {
		return false
	}
	switch proto {
	case ProtocolAnthropicMessages:
		return appendTailAnthropicRaw(rawMap, notice)
	case ProtocolOpenAIChat:
		return appendTailOpenAIChatRaw(rawMap, notice)
	case ProtocolOpenAIResponses:
		return appendTailOpenAIResponsesRaw(rawMap, notice)
	default:
		return false
	}
}

func appendTailAnthropicRaw(rawMap map[string]any, notice string) bool {
	msgs, ok := rawMap["messages"].([]any)
	if !ok || len(msgs) == 0 {
		rawMap["messages"] = []any{
			map[string]any{
				"role":    "user",
				"content": []any{map[string]any{"type": "text", "text": notice}},
			},
		}
		return true
	}
	lastIdx := len(msgs) - 1
	lastMsg, ok := msgs[lastIdx].(map[string]any)
	if !ok {
		return false
	}
	role, _ := lastMsg["role"].(string)
	if role != "user" {
		msgs = append(msgs, map[string]any{
			"role":    "user",
			"content": []any{map[string]any{"type": "text", "text": notice}},
		})
		rawMap["messages"] = msgs
		return true
	}
	switch c := lastMsg["content"].(type) {
	case string:
		lastMsg["content"] = c + "\n\n" + notice
		return true
	case []any:
		lastMsg["content"] = append(c, map[string]any{"type": "text", "text": notice})
		return true
	default:
		lastMsg["content"] = []any{map[string]any{"type": "text", "text": notice}}
		return true
	}
}

func appendTailOpenAIChatRaw(rawMap map[string]any, notice string) bool {
	msgs, ok := rawMap["messages"].([]any)
	if !ok || len(msgs) == 0 {
		rawMap["messages"] = []any{
			map[string]any{"role": "user", "content": notice},
		}
		return true
	}
	lastIdx := len(msgs) - 1
	lastMsg, ok := msgs[lastIdx].(map[string]any)
	if !ok {
		return false
	}
	role, _ := lastMsg["role"].(string)
	if role != "user" && role != "tool" {
		msgs = append(msgs, map[string]any{"role": "user", "content": notice})
		rawMap["messages"] = msgs
		return true
	}
	switch c := lastMsg["content"].(type) {
	case string:
		lastMsg["content"] = c + "\n\n" + notice
		return true
	case []any:
		lastMsg["content"] = append(c, map[string]any{"type": "text", "text": notice})
		return true
	default:
		lastMsg["content"] = notice
		return true
	}
}

func appendTailOpenAIResponsesRaw(rawMap map[string]any, notice string) bool {
	switch inp := rawMap["input"].(type) {
	case string:
		rawMap["input"] = inp + "\n\n" + notice
		return true
	case []any:
		if len(inp) > 0 {
			if last, ok := inp[len(inp)-1].(map[string]any); ok {
				role, _ := last["role"].(string)
				typ, _ := last["type"].(string)
				if role == "user" && (typ == "" || typ == "message") {
					switch c := last["content"].(type) {
					case string:
						last["content"] = c + "\n\n" + notice
						return true
					case []any:
						last["content"] = append(c, map[string]any{"type": "input_text", "text": notice})
						return true
					}
				}
			}
		}
		// Append a clean trailing user message item (e.g. after function_call_output) without
		// mutating any prior items in the prefix.
		inp = append(inp, map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{
				map[string]any{"type": "input_text", "text": notice},
			},
		})
		rawMap["input"] = inp
		return true
	default:
		rawMap["input"] = notice
		return true
	}
}

// injectNoticeIntoIR appends a budget notice strictly at the tail of req.Messages (never
// modifying req.System or earlier turns).
func injectNoticeIntoIR(req *Request, notice string) bool {
	if req == nil || strings.TrimSpace(notice) == "" {
		return false
	}
	if len(req.Messages) > 0 {
		last := &req.Messages[len(req.Messages)-1]
		if last.Role == "user" {
			last.Parts = append(last.Parts, Part{Kind: PartText, Text: notice})
			return true
		}
	}
	req.Messages = append(req.Messages, Message{
		Role:  "user",
		Parts: []Part{{Kind: PartText, Text: notice}},
	})
	return true
}
