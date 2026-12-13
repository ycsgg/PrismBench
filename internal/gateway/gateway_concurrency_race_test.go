package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Runtime Invariant #4: TraceWriter.Write assigns completion-time TS atomically under mutex,
// so concurrent overlapping slow + fast requests always produce monotonically non-decreasing
// TS matching seq order.
func TestTraceWriter_MonotonicCompletionTimestampUnderConcurrency(t *testing.T) {
	slowRelease := make(chan struct{})
	fastDone := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs, _ := req["messages"].([]any)
		isSlow := false
		if len(msgs) > 0 {
			if m, ok := msgs[0].(map[string]any); ok {
				if c, _ := m["content"].(string); strings.Contains(c, "SLOW") {
					isSlow = true
				}
			}
		}
		if isSlow {
			<-slowRelease
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
		if !isSlow {
			select {
			case <-fastDone:
			default:
				close(fastDone)
			}
		}
	}))
	defer upstream.Close()

	tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
	srv, err := NewServer(&Config{
		DefaultTrialID: "tr_ts_mono",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  upstream.URL,
			APIKey:   "sk-test",
			Model:    "test-model",
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	gw := httptest.NewServer(srv)
	defer gw.Close()

	postReq := func(tag string) {
		body := []byte(`{"model":"test-model","messages":[{"role":"user","content":"` + tag + `"}]}`)
		resp, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Errorf("post %s: %v", tag, err)
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("post %s status=%d", tag, resp.StatusCode)
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		postReq("SLOW")
	}()
	// Ensure SLOW starts strictly earlier than FAST.
	time.Sleep(40 * time.Millisecond)

	wg.Add(1)
	go func() {
		defer wg.Done()
		postReq("FAST")
	}()
	<-fastDone
	time.Sleep(30 * time.Millisecond)
	close(slowRelease)
	wg.Wait()

	raw, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	var records []TraceRecord
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var rec TraceRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("unmarshal trace record: %v", err)
		}
		records = append(records, rec)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 trace records, got %d", len(records))
	}
	if records[0].Seq != 1 || records[1].Seq != 2 {
		t.Fatalf("unexpected seqs: %d, %d", records[0].Seq, records[1].Seq)
	}
	ts0, err := time.Parse(time.RFC3339Nano, records[0].TS)
	if err != nil {
		t.Fatalf("parse records[0].TS %q: %v", records[0].TS, err)
	}
	ts1, err := time.Parse(time.RFC3339Nano, records[1].TS)
	if err != nil {
		t.Fatalf("parse records[1].TS %q: %v", records[1].TS, err)
	}
	if ts1.Before(ts0) {
		t.Fatalf("non-monotonic TraceRecord.TS: seq1=%v > seq2=%v", ts0, ts1)
	}
}

// Runtime Invariant #6: ConcurrencyLanes.drainLocked wakes queued FIFO waiters immediately
// when limit increases dynamically (both on new Acquire and on release).
func TestConcurrencyLanes_DynamicLimitIncreaseWakesWaiters(t *testing.T) {
	lanes := NewConcurrencyLanes()
	ctx := context.Background()

	// Occupy single slot at limit=1.
	_, rel1, err := lanes.Acquire(ctx, "m1", 1)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	defer rel1()

	// Queue waiter #2 and waiter #3 under limit=1.
	got2 := make(chan func(), 1)
	got3 := make(chan func(), 1)
	go func() {
		_, r, e := lanes.Acquire(ctx, "m1", 1)
		if e == nil {
			got2 <- r
		}
	}()
	// Wait until #2 is queued so FIFO order is deterministic.
	for lanes.Queued("m1") < 1 {
		time.Sleep(2 * time.Millisecond)
	}
	go func() {
		_, r, e := lanes.Acquire(ctx, "m1", 1)
		if e == nil {
			got3 <- r
		}
	}()
	for lanes.Queued("m1") < 2 {
		time.Sleep(2 * time.Millisecond)
	}

	// Caller #4 arrives with dynamically raised limit=4: drainLocked MUST wake #2 and #3 AND admit #4 immediately!
	_, rel4, err := lanes.Acquire(ctx, "m1", 4)
	if err != nil {
		t.Fatalf("acquire 4 with raised limit: %v", err)
	}
	defer rel4()

	var rel2, rel3 func()
	select {
	case rel2 = <-got2:
		defer rel2()
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #2 stayed stranded after limit increased 1 -> 4")
	}
	select {
	case rel3 = <-got3:
		defer rel3()
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #3 stayed stranded after limit increased 1 -> 4")
	}

	if lanes.InFlight("m1") != 4 || lanes.Queued("m1") != 0 {
		t.Fatalf("expected inFlight=4 queued=0, got inFlight=%d queued=%d", lanes.InFlight("m1"), lanes.Queued("m1"))
	}
}
