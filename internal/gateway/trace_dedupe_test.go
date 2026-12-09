package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readJSONLTraceRecords(t *testing.T, path string) []TraceRecord {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read trace file: %v", err)
	}
	var out []TraceRecord
	r := bufio.NewReader(bytes.NewReader(raw))
	for {
		line, err := r.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			var rec TraceRecord
			if uerr := json.Unmarshal(line, &rec); uerr != nil {
				t.Fatalf("unmarshal line: %v", uerr)
			}
			out = append(out, rec)
		}
		if err != nil {
			break
		}
	}
	return out
}

func makeSampleTools(count int, schemaPad int) []Tool {
	tools := make([]Tool, 0, count)
	pad := strings.Repeat("x", schemaPad)
	for i := range count {
		schema := fmt.Sprintf(`{"type":"object","properties":{"cmd":{"type":"string","description":"%s"}},"required":["cmd"]}`, pad)
		tools = append(tools, Tool{
			Type:        "function",
			Name:        fmt.Sprintf("tool_%02d", i),
			Description: fmt.Sprintf("Tool %d description", i),
			Schema:      json.RawMessage(schema),
		})
	}
	return tools
}

func canonicalJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal canonical: %v", err)
	}
	return string(b)
}

func TestTraceWriterDedupeLinearTurnsAndSizeSavings(t *testing.T) {
	tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
	tw := NewTraceWriter(tracePath, "")
	defer tw.Close()

	tools := makeSampleTools(12, 256)
	sysPrompt := "You are an autonomous software engineer. " + strings.Repeat("rule ", 400)

	var expectedFullRequests []map[string]any
	var rawO2Bytes int64
	var msgs []Message

	const totalTurns = 25
	for turn := 1; turn <= totalTurns; turn++ {
		if turn == 1 {
			msgs = append(msgs, Message{
				Role:  "user",
				Parts: []Part{{Kind: PartText, Text: "Solve the benchmark task."}},
			})
		} else {
			msgs = append(msgs,
				Message{
					Role: "assistant",
					Parts: []Part{{
						Kind: PartToolCall,
						ID:   fmt.Sprintf("call_%d", turn),
						Name: "tool_00",
						Args: json.RawMessage(fmt.Sprintf(`{"cmd":"step %d"}`, turn)),
					}},
				},
				Message{
					Role: "tool",
					Parts: []Part{{
						Kind:   PartToolResult,
						CallID: fmt.Sprintf("call_%d", turn),
						Name:   "tool_00",
						Text:   fmt.Sprintf("turn-%d-output: %s", turn, strings.Repeat("payload-", 300)),
					}},
				},
			)
		}

		reqIR := &Request{
			Model:    "test-model",
			System:   sysPrompt,
			Messages: append([]Message(nil), msgs...),
			Tools:    tools,
		}
		fullReq := buildFullRequestTrace(reqIR)
		expectedFullRequests = append(expectedFullRequests, fullReq)

		fullBytes, _ := json.Marshal(fullReq)
		rawO2Bytes += int64(len(fullBytes))

		if err := tw.Write(TraceRecord{
			TrialID: "tr_linear",
			Turn:    turn,
			Request: fullReq,
		}); err != nil {
			t.Fatalf("write turn %d: %v", turn, err)
		}
	}

	records := readJSONLTraceRecords(t, tracePath)
	if len(records) != totalTurns {
		t.Fatalf("expected %d records, got %d", totalTurns, len(records))
	}

	// Turn 1 must contain full system, tools, messages (no refs).
	if _, ok := records[0].Request["system"]; !ok {
		t.Fatalf("turn 1 missing full system")
	}
	if _, ok := records[0].Request["tools"]; !ok {
		t.Fatalf("turn 1 missing full tools")
	}
	if _, ok := records[0].Request["messages"]; !ok {
		t.Fatalf("turn 1 missing full messages")
	}

	// Turns 2..N must use system_ref_seq=1, tools_ref_seq=1, messages_prefix_ref + messages_delta(len=2).
	for i := 1; i < len(records); i++ {
		req := records[i].Request
		if _, hasFullSys := req["system"]; hasFullSys {
			t.Fatalf("turn %d unexpectedly wrote full system", i+1)
		}
		if seq, ok := asInt64(req["system_ref_seq"]); !ok || seq != 1 {
			t.Fatalf("turn %d expected system_ref_seq=1, got %v", i+1, req["system_ref_seq"])
		}
		if _, hasFullTools := req["tools"]; hasFullTools {
			t.Fatalf("turn %d unexpectedly wrote full tools", i+1)
		}
		if seq, ok := asInt64(req["tools_ref_seq"]); !ok || seq != 1 {
			t.Fatalf("turn %d expected tools_ref_seq=1, got %v", i+1, req["tools_ref_seq"])
		}
		if _, hasFullMsgs := req["messages"]; hasFullMsgs {
			t.Fatalf("turn %d unexpectedly wrote full messages", i+1)
		}
		refMap, ok := req["messages_prefix_ref"].(map[string]any)
		if !ok {
			t.Fatalf("turn %d missing messages_prefix_ref", i+1)
		}
		refSeq, _ := asInt64(refMap["seq"])
		refCount, _ := asInt64(refMap["count"])
		if refSeq != int64(i) || refCount != int64(2*i-1) {
			t.Fatalf("turn %d unexpected prefix ref: seq=%d count=%d", i+1, refSeq, refCount)
		}
		delta, ok := normalizeMessageSlice(req["messages_delta"])
		if !ok || len(delta) != 2 {
			t.Fatalf("turn %d expected messages_delta len=2, got %v", i+1, req["messages_delta"])
		}
	}

	// Verify 100% byte-for-byte reconstruction across all 25 turns.
	reconstructed, err := ReconstructTraceRequests(records)
	if err != nil {
		t.Fatalf("ReconstructTraceRequests: %v", err)
	}
	for i := range reconstructed {
		got := canonicalJSONString(t, reconstructed[i].Request)
		want := canonicalJSONString(t, expectedFullRequests[i])
		if got != want {
			t.Fatalf("turn %d reconstructed mismatch:\ngot:  %s\nwant: %s", i+1, got, want)
		}
	}

	// Verify substantial O(N) vs O(N^2) disk savings.
	info, err := os.Stat(tracePath)
	if err != nil {
		t.Fatalf("stat trace file: %v", err)
	}
	ratio := float64(rawO2Bytes) / float64(info.Size())
	if ratio < 5.0 {
		t.Fatalf("expected >=5x deduplication savings for 25 turns, got %.2fx (deduped=%d rawO2=%d)", ratio, info.Size(), rawO2Bytes)
	}
	t.Logf("25-turn dedupe size: %d bytes vs raw O(N^2) %d bytes (%.1fx smaller)", info.Size(), rawO2Bytes, ratio)
}

func TestTraceWriterDedupeSubagentBranchingAndCompaction(t *testing.T) {
	tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
	tw := NewTraceWriter(tracePath, "")
	defer tw.Close()

	mainTools := makeSampleTools(4, 32)
	subTools := makeSampleTools(2, 32)

	mkMsg := func(role, text string) Message {
		return Message{Role: role, Parts: []Part{{Kind: PartText, Text: text}}}
	}

	turns := []*Request{
		// seq 1: Main turn 1
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "M0")}},
		// seq 2: Main turn 2 (extends seq 1)
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "M0"), mkMsg("assistant", "M1"), mkMsg("user", "M2")}},
		// seq 3: Subagent turn 1 (completely separate conversation branch)
		{System: "SUB_SYS", Tools: subTools, Messages: []Message{mkMsg("user", "S0")}},
		// seq 4: Subagent turn 2 (extends seq 3)
		{System: "SUB_SYS", Tools: subTools, Messages: []Message{mkMsg("user", "S0"), mkMsg("assistant", "S1"), mkMsg("user", "S2")}},
		// seq 5: Main turn 3 (resumes main branch -> must match seq 2 with count=3!)
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "M0"), mkMsg("assistant", "M1"), mkMsg("user", "M2"), mkMsg("assistant", "M3"), mkMsg("user", "M4")}},
		// seq 6: Partial Compaction on Main (keeps M0, replaces rest with summary -> count=1 from seq 5!)
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "M0"), mkMsg("user", "COMPACTED_SUMMARY_1")}},
		// seq 7: Main turn after partial compaction (must match seq 6 with count=2!)
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "M0"), mkMsg("user", "COMPACTED_SUMMARY_1"), mkMsg("assistant", "C1"), mkMsg("user", "C2")}},
		// seq 8: Full Compaction (0 shared prefix -> writes full messages)
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "BRAND_NEW_COMPACTED_ROOT")}},
		// seq 9: Exact retry of seq 8 (count=1, empty messages_delta=[])
		{System: "MAIN_SYS", Tools: mainTools, Messages: []Message{mkMsg("user", "BRAND_NEW_COMPACTED_ROOT")}},
		// seq 10: Subagent resumes (must still match seq 4 with count=3!)
		{System: "SUB_SYS", Tools: subTools, Messages: []Message{mkMsg("user", "S0"), mkMsg("assistant", "S1"), mkMsg("user", "S2"), mkMsg("assistant", "S3")}},
	}

	expected := make([]map[string]any, len(turns))
	for i, req := range turns {
		full := buildFullRequestTrace(req)
		expected[i] = full
		if err := tw.Write(TraceRecord{TrialID: "tr_complex", Turn: i + 1, Request: full}); err != nil {
			t.Fatalf("write seq %d: %v", i+1, err)
		}
	}

	records := readJSONLTraceRecords(t, tracePath)

	assertPrefixRef := func(seq int, wantRefSeq, wantCount int64, wantDeltaLen int) {
		t.Helper()
		rec := records[seq-1]
		ref, ok := rec.Request["messages_prefix_ref"].(map[string]any)
		if !ok {
			t.Fatalf("seq %d: expected messages_prefix_ref, got %+v", seq, rec.Request)
		}
		gotSeq, _ := asInt64(ref["seq"])
		gotCount, _ := asInt64(ref["count"])
		if gotSeq != wantRefSeq || gotCount != wantCount {
			t.Fatalf("seq %d: prefix_ref={seq:%d,count:%d}, want {seq:%d,count:%d}", seq, gotSeq, gotCount, wantRefSeq, wantCount)
		}
		delta, ok := normalizeMessageSlice(rec.Request["messages_delta"])
		if !ok || len(delta) != wantDeltaLen {
			t.Fatalf("seq %d: delta len=%d (ok=%v), want %d", seq, len(delta), ok, wantDeltaLen)
		}
	}

	assertPrefixRef(2, 1, 1, 2)
	assertPrefixRef(4, 3, 1, 2)
	assertPrefixRef(5, 2, 3, 2) // Main resumed cleanly after subagent!
	assertPrefixRef(6, 5, 1, 1) // Partial compaction matched M0!
	assertPrefixRef(7, 6, 2, 2) // Post-compaction continued from compacted branch!
	if _, ok := records[7].Request["messages"]; !ok {
		t.Fatalf("seq 8 (full compaction): expected full messages field")
	}
	assertPrefixRef(9, 8, 1, 0)  // Exact retry -> count=1, delta=[]
	assertPrefixRef(10, 4, 3, 1) // Subagent resumed cleanly after compaction!

	// Verify system & tools refs across subagent/main switches
	if s, _ := asInt64(records[9].Request["system_ref_seq"]); s != 3 {
		t.Fatalf("seq 10 expected system_ref_seq=3 (SUB_SYS), got %v", records[9].Request["system_ref_seq"])
	}
	if s, _ := asInt64(records[9].Request["tools_ref_seq"]); s != 3 {
		t.Fatalf("seq 10 expected tools_ref_seq=3 (subTools), got %v", records[9].Request["tools_ref_seq"])
	}

	// Verify 100% byte-for-byte identical reconstruction for all 10 turns!
	reconstructed, err := ReconstructTraceRequests(records)
	if err != nil {
		t.Fatalf("ReconstructTraceRequests: %v", err)
	}
	for i := range reconstructed {
		got := canonicalJSONString(t, reconstructed[i].Request)
		want := canonicalJSONString(t, expected[i])
		if got != want {
			t.Fatalf("seq %d reconstructed mismatch:\ngot:  %s\nwant: %s", i+1, got, want)
		}
	}
}

func TestTraceWriterDedupeIsolatedPerTrial(t *testing.T) {
	traceDir := t.TempDir()
	tw := NewTraceWriter("", traceDir)
	defer tw.Close()

	req := &Request{
		System:   "SHARED_SYSTEM",
		Tools:    makeSampleTools(2, 16),
		Messages: []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "Hello"}}}},
	}
	for _, tid := range []string{"trial_A", "trial_B"} {
		if err := tw.Write(TraceRecord{TrialID: tid, Turn: 1, Request: buildFullRequestTrace(req)}); err != nil {
			t.Fatalf("write %s: %v", tid, err)
		}
	}

	// Both trials must independently store full system/tools/messages on their seq 1!
	for _, tid := range []string{"trial_A", "trial_B"} {
		recs := readJSONLTraceRecords(t, filepath.Join(traceDir, tid, "llm_trace.jsonl"))
		if len(recs) != 1 {
			t.Fatalf("%s: expected 1 record, got %d", tid, len(recs))
		}
		if _, ok := recs[0].Request["system"]; !ok {
			t.Fatalf("%s seq 1 must carry full system (no cross-trial leak)", tid)
		}
		if _, ok := recs[0].Request["tools"]; !ok {
			t.Fatalf("%s seq 1 must carry full tools (no cross-trial leak)", tid)
		}
		if _, ok := recs[0].Request["messages"]; !ok {
			t.Fatalf("%s seq 1 must carry full messages (no cross-trial leak)", tid)
		}
	}
}
