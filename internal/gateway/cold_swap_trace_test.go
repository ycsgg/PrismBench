package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTraceWriterCrossSliceSeqMonotonicAndLosslessReconstruct(t *testing.T) {
	traceFile := filepath.Join(t.TempDir(), "llm_trace.jsonl")

	// Slice 1 gateway process writes seq 1 & 2
	w1 := NewTraceWriter(traceFile, "")
	if err := w1.Write(TraceRecord{
		TrialID: "tr_swap",
		Turn:    1,
		Request: map[string]any{
			"system": "sys-prompt",
			"tools":  []any{map[string]any{"name": "bash"}},
			"messages": []any{
				map[string]any{"role": "user", "content": "step 1"},
			},
		},
	}); err != nil {
		t.Fatalf("w1 write 1: %v", err)
	}
	if err := w1.Write(TraceRecord{
		TrialID: "tr_swap",
		Turn:    2,
		Request: map[string]any{
			"system": "sys-prompt",
			"tools":  []any{map[string]any{"name": "bash"}},
			"messages": []any{
				map[string]any{"role": "user", "content": "step 1"},
				map[string]any{"role": "assistant", "content": "done 1"},
				map[string]any{"role": "user", "content": "step 2"},
			},
		},
	}); err != nil {
		t.Fatalf("w1 write 2: %v", err)
	}
	_ = w1.Close()

	// Slice 2 brand-new gateway process appends to the SAME llm_trace.jsonl -> must start at seq 3!
	w2 := NewTraceWriter(traceFile, "")
	if err := w2.Write(TraceRecord{
		TrialID: "tr_swap",
		Turn:    3,
		Request: map[string]any{
			"system": "sys-prompt",
			"tools":  []any{map[string]any{"name": "bash"}},
			"messages": []any{
				map[string]any{"role": "user", "content": "step 1"},
				map[string]any{"role": "assistant", "content": "done 1"},
				map[string]any{"role": "user", "content": "[System Note] resumed"},
			},
		},
	}); err != nil {
		t.Fatalf("w2 write 3: %v", err)
	}
	if err := w2.Write(TraceRecord{
		TrialID: "tr_swap",
		Turn:    4,
		Request: map[string]any{
			"system": "sys-prompt",
			"tools":  []any{map[string]any{"name": "bash"}},
			"messages": []any{
				map[string]any{"role": "user", "content": "step 1"},
				map[string]any{"role": "assistant", "content": "done 1"},
				map[string]any{"role": "user", "content": "[System Note] resumed"},
				map[string]any{"role": "assistant", "content": "done 2"},
			},
		},
	}); err != nil {
		t.Fatalf("w2 write 4: %v", err)
	}
	_ = w2.Close()

	raw, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	var records []TraceRecord
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var r TraceRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal line: %v", err)
		}
		records = append(records, r)
	}
	if len(records) != 4 {
		t.Fatalf("expected 4 trace records, got %d", len(records))
	}
	for i, r := range records {
		if int(r.Seq) != i+1 {
			t.Fatalf("record %d expected seq=%d, got %d", i, i+1, r.Seq)
		}
	}

	// Reconstruct full requests and verify zero collisions!
	reconstructed, err := ReconstructTraceRequests(records)
	if err != nil {
		t.Fatalf("ReconstructTraceRequests failed: %v", err)
	}
	msgs4 := reconstructed[3].Request["messages"].([]any)
	if len(msgs4) != 4 {
		t.Fatalf("expected 4 reconstructed messages on seq 4, got %d", len(msgs4))
	}
	if msgs4[2].(map[string]any)["content"] != "[System Note] resumed" {
		t.Fatalf("unexpected msg[2] on seq 4: %v", msgs4[2])
	}
}
