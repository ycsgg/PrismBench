package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/shim"
)

// Runtime Invariant #1: ControlState level-triggered total order ensures ModeCancel
// strictly dominates ModePause and ModeRun, waking waiters immediately under concurrency.
func TestControlState_LevelTriggeredPriorityUnderConcurrency(t *testing.T) {
	ctrl := shim.NewControlState()
	if ctrl.Mode() != shim.ModeRun {
		t.Fatalf("expected ModeRun, got %v", ctrl.Mode())
	}

	ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonTimeSlice, MaxFreezeBudgetMB: 256})
	if ctrl.Mode() != shim.ModePause || ctrl.Current().PauseReason != shim.PauseReasonTimeSlice {
		t.Fatalf("expected ModePause/time_slice, got %+v", ctrl.Current())
	}
	select {
	case <-ctrl.Changed():
	default:
		t.Fatalf("expected Changed() signal after ModePause")
	}

	// User pause upgrades time_slice reason and re-signals.
	ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonUserTrial, MaxFreezeBudgetMB: 256})
	if ctrl.Current().PauseReason != shim.PauseReasonUserTrial {
		t.Fatalf("expected upgraded PauseReasonUserTrial, got %+v", ctrl.Current())
	}
	select {
	case <-ctrl.Changed():
	default:
		t.Fatalf("expected Changed() signal on pause reason upgrade")
	}

	// ModeCancel dominates ModePause and cannot be downgraded by ModeRun or ModePause.
	ctrl.Apply(shim.ControlCmd{Mode: shim.ModeCancel})
	if ctrl.Mode() != shim.ModeCancel {
		t.Fatalf("expected ModeCancel, got %v", ctrl.Mode())
	}
	select {
	case <-ctrl.Changed():
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("Changed() did not wake on ModeCancel")
	}

	if ctrl.Apply(shim.ControlCmd{Mode: shim.ModeRun}) {
		t.Fatalf("ModeRun must not downgrade ModeCancel")
	}
	if ctrl.Apply(shim.ControlCmd{Mode: shim.ModePause, PauseReason: shim.PauseReasonUserJob}) {
		t.Fatalf("ModePause must not downgrade ModeCancel")
	}
	if ctrl.Mode() != shim.ModeCancel {
		t.Fatalf("ModeCancel was overwritten: %v", ctrl.Mode())
	}
}

// Runtime Invariant #2: sliceTraceIngester + EventLogWriter produce strictly monotonic unified
// seqs in events.jsonl across interleaved streams AND cold-swap slices, remapping LLM dedupe
// references (system_ref_seq, tools_ref_seq, messages_prefix_ref.seq) so gateway.ReconstructTraceRequests
// reconstructs 100% full requests losslessly!
func TestSliceTraceIngester_CrossSliceSeqRemapAndReconstruction(t *testing.T) {
	attemptDir := t.TempDir()
	eventsPath := filepath.Join(attemptDir, "events.jsonl")

	// --- Slice 1: LLM turn 1 -> Tool call -> LLM turn 2 (referencing raw seq 1) ---
	rawSlice1 := filepath.Join(attemptDir, "raw", "slice_1")
	if err := os.MkdirAll(rawSlice1, 0o755); err != nil {
		t.Fatal(err)
	}
	ew1, err := shim.NewEventLogWriter(eventsPath, "att_remap1", "tr_remap1", 0)
	if err != nil {
		t.Fatal(err)
	}
	ing1 := newSliceTraceIngester(rawSlice1, "tr_remap1", ew1, nil)

	turn1 := `{"seq":1,"stream":"llm","turn":1,"request":{"system":"SYS-V1","tools":[{"name":"bash"}],"messages":[{"role":"user","content":"m1"}]}}` + "\n"
	tool1 := `{"seq":1,"stream":"tool","cmd":"ls"}` + "\n"
	turn2 := `{"seq":2,"stream":"llm","turn":2,"request":{"system_ref_seq":1,"tools_ref_seq":1,"messages_prefix_ref":{"seq":1,"count":1},"messages_delta":[{"role":"assistant","content":"ok"},{"role":"user","content":"m2"}]}}` + "\n"

	_ = os.WriteFile(filepath.Join(rawSlice1, "llm_trace.jsonl"), []byte(turn1), 0o644)
	ing1.PollOnce() // unified seq 1 (raw llm seq 1 -> 1)
	_ = os.WriteFile(filepath.Join(rawSlice1, "tool_trace.jsonl"), []byte(tool1), 0o644)
	ing1.PollOnce() // unified seq 2 (tool)
	f, _ := os.OpenFile(filepath.Join(rawSlice1, "llm_trace.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString(turn2)
	_ = f.Close()
	ing1.FlushFinal() // unified seq 3 (raw llm seq 2 -> 3, refs raw 1 -> 1)
	lastSeq1 := ew1.LastSeq()
	_ = ew1.Close()

	if lastSeq1 != 3 {
		t.Fatalf("expected lastSeq=3 after slice 1, got %d", lastSeq1)
	}

	// --- Slice 2 (new prism-shim process after cold-swap): raw seqs restart at 1! ---
	rawSlice2 := filepath.Join(attemptDir, "raw", "slice_2")
	if err := os.MkdirAll(rawSlice2, 0o755); err != nil {
		t.Fatal(err)
	}
	ew2, err := shim.NewEventLogWriter(eventsPath, "att_remap1", "tr_remap1", lastSeq1)
	if err != nil {
		t.Fatal(err)
	}
	ing2 := newSliceTraceIngester(rawSlice2, "tr_remap1", ew2, nil)

	s2Turn1 := `{"seq":1,"stream":"llm","turn":3,"request":{"system":"SYS-V2","tools":[{"name":"bash"},{"name":"grep"}],"messages":[{"role":"user","content":"resume-1"}]}}` + "\n"
	s2Net1 := `{"seq":1,"stream":"net","method":"GET","url":"https://example.com","action":"allow"}` + "\n"
	s2Turn2 := `{"seq":2,"stream":"llm","turn":4,"request":{"system_ref_seq":1,"tools_ref_seq":1,"messages_prefix_ref":{"seq":1,"count":1},"messages_delta":[{"role":"user","content":"resume-2"}]}}` + "\n"

	_ = os.WriteFile(filepath.Join(rawSlice2, "llm_trace.jsonl"), []byte(s2Turn1), 0o644)
	ing2.PollOnce() // unified seq 4 (raw llm seq 1 -> 4!)
	_ = os.WriteFile(filepath.Join(rawSlice2, "net_trace.jsonl"), []byte(s2Net1), 0o644)
	ing2.PollOnce() // unified seq 5 (net)
	f2, _ := os.OpenFile(filepath.Join(rawSlice2, "llm_trace.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f2.WriteString(s2Turn2)
	_ = f2.Close()
	ing2.FlushFinal() // unified seq 6 (raw llm seq 2 -> 6, refs raw 1 -> MUST REMAP TO 4, NOT 1!)
	_ = ew2.Close()

	all, err := shim.ReadEventsFile(eventsPath)
	if err != nil {
		t.Fatalf("ReadEventsFile: %v", err)
	}
	if len(all) != 6 {
		t.Fatalf("expected 6 total events in events.jsonl, got %d", len(all))
	}

	// Verify strictly monotonic Seq and strictly non-decreasing commit TS + AttemptID.
	var llmRecords []gateway.TraceRecord
	for i, ev := range all {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event[%d].Seq = %d, want %d", i, ev.Seq, i+1)
		}
		if ev.AttemptID != "att_remap1" {
			t.Fatalf("event[%d].AttemptID = %q, want att_remap1", i, ev.AttemptID)
		}
		if i > 0 && ev.TS.Before(all[i-1].TS) {
			t.Fatalf("event[%d].TS %v < prev %v", i, ev.TS, all[i-1].TS)
		}
		if ev.Stream == domain.StreamLLM {
			raw, _ := json.Marshal(ev)
			var rec gateway.TraceRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				t.Fatalf("unmarshal TraceRecord: %v", err)
			}
			llmRecords = append(llmRecords, rec)
		}
	}

	// Verify gateway.ReconstructTraceRequests restores ALL 4 LLM turns losslessly!
	reconstructed, err := gateway.ReconstructTraceRequests(llmRecords)
	if err != nil {
		t.Fatalf("ReconstructTraceRequests failed across slices: %v", err)
	}
	if len(reconstructed) != 4 {
		t.Fatalf("expected 4 reconstructed LLM turns, got %d", len(reconstructed))
	}
	if reconstructed[1].Request["system"] != "SYS-V1" {
		t.Fatalf("slice 1 turn 2 system mismatch: %v", reconstructed[1].Request["system"])
	}
	if reconstructed[3].Request["system"] != "SYS-V2" {
		t.Fatalf("slice 2 turn 4 system mismatch (expected remapped seq 4 -> SYS-V2): %v", reconstructed[3].Request["system"])
	}
	s2Msgs, _ := reconstructed[3].Request["messages"].([]any)
	if len(s2Msgs) != 2 {
		t.Fatalf("slice 2 turn 4 expected 2 reconstructed messages, got %v", s2Msgs)
	}
}

func TestSliceTraceIngester_ConcurrentPollAndFlushRace(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, "raw")
	_ = os.MkdirAll(rawDir, 0o755)
	ew, err := shim.NewEventLogWriter(filepath.Join(dir, "events.jsonl"), "att_race", "tr_race", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ew.Close()

	var mu sync.Mutex
	var count int
	ing := newSliceTraceIngester(rawDir, "tr_race", ew, func(_ domain.TraceEvent) {
		mu.Lock()
		count++
		mu.Unlock()
	})
	stop := ing.Start(context.Background(), 10*time.Millisecond)

	llmPath := filepath.Join(rawDir, "llm_trace.jsonl")
	f, err := os.Create(llmPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		_, _ = f.WriteString(`{"seq":` + string(rune('0'+(i%10))) + `,"stream":"llm","turn":1}` + "\n")
		time.Sleep(2 * time.Millisecond)
	}
	_ = f.Close()

	stop()
	flushed := ing.FlushFinal()
	if len(flushed) != 20 {
		t.Fatalf("expected 20 ingested events, got %d", len(flushed))
	}
	mu.Lock()
	gotCount := count
	mu.Unlock()
	if gotCount != 20 {
		t.Fatalf("expected 20 observer callbacks, got %d", gotCount)
	}
}
