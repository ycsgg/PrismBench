package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBudgetNoticesDefaultDisabled(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	bt := NewBudgetTracker(BudgetConfig{
		WallTimeoutSec: 3600,
		MaxTurns:       10,
		MaxTokens:      10000,
		// BudgetNotices omitted -> defaults to false
	})
	bt.nowFn = func() time.Time { return now }

	if _, tripped, _ := bt.CheckAndBegin("tr_1", false); tripped != "" {
		t.Fatalf("unexpected trip: %s", tripped)
	}
	now = now.Add(59 * time.Minute)
	if tags, msg := bt.NextNotice("tr_1", false); len(tags) != 0 || msg != "" {
		t.Fatalf("expected no notice when BudgetNotices is false, got tags=%v msg=%q", tags, msg)
	}
}

func TestBudgetNoticesThresholdsFireOnceAndSkipAuxiliary(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	bt := NewBudgetTracker(BudgetConfig{
		WallTimeoutSec:  3600, // 60m
		MaxTurns:        20,
		MaxTokens:       10000,
		TokenAccounting: "billable",
		BudgetNotices:   true,
	})
	bt.nowFn = func() time.Time { return now }

	_, _, _ = bt.CheckAndBegin("tr_1", false)
	// At 50% (30m): no notice yet
	now = now.Add(30 * time.Minute)
	if tags, msg := bt.NextNotice("tr_1", false); len(tags) != 0 || msg != "" {
		t.Fatalf("expected no notice at 50%%, got %v %q", tags, msg)
	}

	// At 80% (48m): auxiliary request should NOT trigger notice
	now = now.Add(18 * time.Minute)
	if tags, _ := bt.NextNotice("tr_1", true); len(tags) != 0 {
		t.Fatalf("auxiliary request must not trigger budget notice, got %v", tags)
	}

	// Primary request at 80% triggers time_80 once
	tags, msg := bt.NextNotice("tr_1", false)
	if len(tags) != 1 || tags[0] != "time_80" || !strings.Contains(msg, "12m remaining") {
		t.Fatalf("expected time_80 notice, got tags=%v msg=%q", tags, msg)
	}
	// Second call at 82% does not re-fire time_80
	now = now.Add(1 * time.Minute)
	if tags2, _ := bt.NextNotice("tr_1", false); len(tags2) != 0 {
		t.Fatalf("expected time_80 to fire only once, got %v", tags2)
	}

	// Jump straight to 58m30s (1m30s left) -> fires time_95 and suppresses time_90
	now = now.Add(9*time.Minute + 30*time.Second)
	tags, msg = bt.NextNotice("tr_1", false)
	if len(tags) != 1 || tags[0] != "time_95" || !strings.Contains(msg, "nearly exhausted") {
		t.Fatalf("expected time_95 notice, got tags=%v msg=%q", tags, msg)
	}
	if tags2, _ := bt.NextNotice("tr_1", false); len(tags2) != 0 {
		t.Fatalf("expected no duplicate notice after time_95, got %v", tags2)
	}

	// Billable token usage at 91% triggers tokens_90 once
	bt.RecordUsage("tr_1", Usage{UncachedInput: 8500, CacheRead: 50000, Output: 600}, 0)
	tags, msg = bt.NextNotice("tr_1", false)
	if len(tags) != 1 || tags[0] != "tokens_90" || !strings.Contains(msg, "91%") {
		t.Fatalf("expected tokens_90 notice, got tags=%v msg=%q", tags, msg)
	}
	if tags2, _ := bt.NextNotice("tr_1", false); len(tags2) != 0 {
		t.Fatalf("expected tokens_90 to fire only once, got %v", tags2)
	}
}

func TestBudgetNoticesCustomPercentages(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	bt := NewBudgetTracker(BudgetConfig{
		WallTimeoutSec:   1000,
		BudgetNotices:    true,
		BudgetNoticePcts: []int{85, 50, 85, 0, 120}, // unsorted, duplicate, out-of-range
	})
	bt.nowFn = func() time.Time { return now }
	_, _, _ = bt.CheckAndBegin("tr_custom", false)

	now = now.Add(490 * time.Second)
	if tags, _ := bt.NextNotice("tr_custom", false); len(tags) != 0 {
		t.Fatalf("expected no notice at 49%%, got %v", tags)
	}
	now = now.Add(15 * time.Second) // 50.5%
	tags, msg := bt.NextNotice("tr_custom", false)
	if len(tags) != 1 || tags[0] != "time_50" || !strings.Contains(msg, "50%") {
		t.Fatalf("expected time_50 notice, got tags=%v msg=%q", tags, msg)
	}
	now = now.Add(350 * time.Second) // 85.5%
	tags, msg = bt.NextNotice("tr_custom", false)
	if len(tags) != 1 || tags[0] != "time_85" || !strings.Contains(msg, "85%") {
		t.Fatalf("expected time_85 notice, got tags=%v msg=%q", tags, msg)
	}
}

func TestBudgetNoticeInjectionPreservesPrefixAcrossProtocols(t *testing.T) {
	notice := "[Budget Notice] 55m/60m elapsed (~5m remaining)."

	// 1. Anthropic Messages with system + cached tool_result prefix
	anthRaw := map[string]any{
		"model":  "claude-sonnet-4",
		"system": []any{map[string]any{"type": "text", "text": "SYS_PREFIX", "cache_control": map[string]any{"type": "ephemeral"}}},
		"messages": []any{
			map[string]any{"role": "user", "content": "first turn"},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_1", "name": "bash"}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": "ok"}}},
		},
	}
	origSys, _ := json.Marshal(anthRaw["system"])
	origFirst, _ := json.Marshal(anthRaw["messages"].([]any)[0])
	origToolRes, _ := json.Marshal(anthRaw["messages"].([]any)[2].(map[string]any)["content"].([]any)[0])

	if !injectNoticeIntoRawMap(ProtocolAnthropicMessages, anthRaw, notice) {
		t.Fatalf("expected anthropic injection to succeed")
	}
	afterSys, _ := json.Marshal(anthRaw["system"])
	afterFirst, _ := json.Marshal(anthRaw["messages"].([]any)[0])
	afterBlocks := anthRaw["messages"].([]any)[2].(map[string]any)["content"].([]any)
	afterToolRes, _ := json.Marshal(afterBlocks[0])
	if string(origSys) != string(afterSys) || string(origFirst) != string(afterFirst) || string(origToolRes) != string(afterToolRes) {
		t.Fatalf("anthropic prefix was mutated!")
	}
	if len(afterBlocks) != 2 || afterBlocks[1].(map[string]any)["text"] != notice {
		t.Fatalf("expected trailing text block with notice, got %#v", afterBlocks)
	}

	// 2. OpenAI Responses with function_call_output at tail
	respRaw := map[string]any{
		"model":        "gpt-5",
		"instructions": "RESP_SYS_PREFIX",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "start"},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": "done"},
		},
	}
	origRespInstr := respRaw["instructions"].(string)
	origRespItem0, _ := json.Marshal(respRaw["input"].([]any)[0])
	origRespItem1, _ := json.Marshal(respRaw["input"].([]any)[1])

	if !injectNoticeIntoRawMap(ProtocolOpenAIResponses, respRaw, notice) {
		t.Fatalf("expected responses injection to succeed")
	}
	if respRaw["instructions"].(string) != origRespInstr {
		t.Fatalf("responses instructions mutated!")
	}
	inp := respRaw["input"].([]any)
	if len(inp) != 3 {
		t.Fatalf("expected 3 input items after appending trailing user notice, got %d", len(inp))
	}
	b0, _ := json.Marshal(inp[0])
	b1, _ := json.Marshal(inp[1])
	if string(b0) != string(origRespItem0) || string(b1) != string(origRespItem1) {
		t.Fatalf("responses prefix items mutated!")
	}
	tailContent := inp[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if tailContent["type"] != "input_text" || tailContent["text"] != notice {
		t.Fatalf("unexpected responses tail item: %#v", inp[2])
	}

	// 3. OpenAI Chat with tool message at tail
	chatRaw := map[string]any{
		"model": "deepseek-chat",
		"messages": []any{
			map[string]any{"role": "system", "content": "CHAT_SYS"},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "stdout"},
		},
	}
	if !injectNoticeIntoRawMap(ProtocolOpenAIChat, chatRaw, notice) {
		t.Fatalf("expected chat injection to succeed")
	}
	if chatRaw["messages"].([]any)[0].(map[string]any)["content"] != "CHAT_SYS" {
		t.Fatalf("chat system prompt mutated!")
	}
	if !strings.HasSuffix(chatRaw["messages"].([]any)[1].(map[string]any)["content"].(string), notice) {
		t.Fatalf("expected notice appended to chat tail message")
	}
}
