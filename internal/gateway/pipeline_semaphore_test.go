package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

// TestConcurrencySemaphore_DynamicSetLimitScaleUpScaleDownAndCancel verifies:
// 1. SetLimit scale-up wakes FIFO waiters immediately WITHOUT a new Acquire or release.
// 2. SetLimit scale-down never disrupts in-flight holders and blocks new waiters until in-flight < limit.
// 3. Cancel-while-queued cleanly removes the waiter without breaking FIFO order or leaking slots.
// 4. SetLimit(0) (unlimited) immediately drains all remaining queued waiters.
func TestConcurrencySemaphore_DynamicSetLimitScaleUpScaleDownAndCancel(t *testing.T) {
	sem := NewConcurrencySemaphore()
	ctx := context.Background()

	// Unconfigured key is unlimited.
	q0, rel0, err := sem.Acquire(ctx, "unconfigured")
	if err != nil || q0 != 0 {
		t.Fatalf("unconfigured acquire: q=%d err=%v", q0, err)
	}
	rel0()

	// Configure limit=1 and acquire slot #1.
	sem.SetLimit("m1", 1)
	_, rel1, err := sem.Acquire(ctx, "m1")
	if err != nil {
		t.Fatalf("acquire #1: %v", err)
	}

	// Queue waiters #2, #3, #4 (cancellable), #5 in strict FIFO order.
	got2 := make(chan func(), 1)
	got3 := make(chan func(), 1)
	got4Err := make(chan error, 1)
	got5 := make(chan func(), 1)

	go func() {
		_, r, e := sem.Acquire(ctx, "m1")
		if e == nil {
			got2 <- r
		}
	}()
	waitUntil(t, time.Second, "waiter #2 queued", func() bool { return sem.Queued("m1") == 1 })

	go func() {
		_, r, e := sem.Acquire(ctx, "m1")
		if e == nil {
			got3 <- r
		}
	}()
	waitUntil(t, time.Second, "waiter #3 queued", func() bool { return sem.Queued("m1") == 2 })

	ctx4, cancel4 := context.WithCancel(ctx)
	go func() {
		_, _, e := sem.Acquire(ctx4, "m1")
		got4Err <- e
	}()
	waitUntil(t, time.Second, "waiter #4 queued", func() bool { return sem.Queued("m1") == 3 })

	go func() {
		_, r, e := sem.Acquire(ctx, "m1")
		if e == nil {
			got5 <- r
		}
	}()
	waitUntil(t, time.Second, "waiter #5 queued", func() bool { return sem.Queued("m1") == 4 })

	// Scale UP: SetLimit(3) MUST wake #2 and #3 immediately without any new Acquire!
	sem.SetLimit("m1", 3)

	var rel2, rel3 func()
	select {
	case rel2 = <-got2:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #2 did not wake immediately on SetLimit(3)")
	}
	select {
	case rel3 = <-got3:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #3 did not wake immediately on SetLimit(3)")
	}
	if sem.InFlight("m1") != 3 || sem.Queued("m1") != 2 {
		t.Fatalf("expected InFlight=3 Queued=2 after SetLimit(3), got InFlight=%d Queued=%d", sem.InFlight("m1"), sem.Queued("m1"))
	}

	// Cancel #4 while queued -> queue drops from 2 to 1; #5 remains queued.
	cancel4()
	select {
	case e := <-got4Err:
		if e == nil {
			t.Fatalf("expected ctx.Canceled for waiter #4")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #4 did not unblock on cancel")
	}
	waitUntil(t, time.Second, "queued drops to 1", func() bool { return sem.Queued("m1") == 1 })

	// Scale DOWN: SetLimit(1) while 3 are in-flight.
	sem.SetLimit("m1", 1)
	if sem.InFlight("m1") != 3 || sem.Queued("m1") != 1 {
		t.Fatalf("expected InFlight=3 Queued=1 immediately after SetLimit(1), got InFlight=%d Queued=%d", sem.InFlight("m1"), sem.Queued("m1"))
	}

	// Releasing #1 (3->2) and #2 (2->1) must NOT wake #5 because busy >= limit (1).
	rel1()
	rel2()
	time.Sleep(25 * time.Millisecond)
	select {
	case <-got5:
		t.Fatalf("waiter #5 woke prematurely while InFlight=1 >= Limit=1")
	default:
	}
	if sem.InFlight("m1") != 1 || sem.Queued("m1") != 1 {
		t.Fatalf("expected InFlight=1 Queued=1, got InFlight=%d Queued=%d", sem.InFlight("m1"), sem.Queued("m1"))
	}

	// Releasing #3 (1->0) wakes #5 (busy becomes 1).
	rel3()
	var rel5 func()
	select {
	case rel5 = <-got5:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #5 did not wake after in-flight dropped below scaled-down limit")
	}
	if sem.InFlight("m1") != 1 || sem.Queued("m1") != 0 {
		t.Fatalf("expected InFlight=1 Queued=0, got InFlight=%d Queued=%d", sem.InFlight("m1"), sem.Queued("m1"))
	}

	// Queue waiter #6 and #7 under limit=1, then lift limit to 0 (unlimited): both must wake immediately.
	got6 := make(chan func(), 1)
	got7 := make(chan func(), 1)
	go func() {
		_, r, e := sem.Acquire(ctx, "m1")
		if e == nil {
			got6 <- r
		}
	}()
	go func() {
		_, r, e := sem.Acquire(ctx, "m1")
		if e == nil {
			got7 <- r
		}
	}()
	waitUntil(t, time.Second, "waiters #6 and #7 queued", func() bool { return sem.Queued("m1") == 2 })

	sem.SetLimit("m1", 0)
	var rel6, rel7 func()
	select {
	case rel6 = <-got6:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #6 did not wake on SetLimit(0)")
	}
	select {
	case rel7 = <-got7:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter #7 did not wake on SetLimit(0)")
	}
	rel5()
	rel6()
	rel7()

	if sem.InFlight("m1") != 0 || sem.Queued("m1") != 0 || len(sem.Snapshot()) != 0 {
		t.Fatalf("expected clean zero state, got InFlight=%d Queued=%d Snap=%+v", sem.InFlight("m1"), sem.Queued("m1"), sem.Snapshot())
	}
}

func TestConcurrencySemaphore_RaceStressDynamicLimitsAndCancellations(t *testing.T) {
	sem := NewConcurrencySemaphore()
	sem.SetLimit("stress", 2)

	var wg sync.WaitGroup
	stopMutator := make(chan struct{})
	mutatorDone := make(chan struct{})
	go func() {
		defer close(mutatorDone)
		limits := []int{1, 4, 2, 0, 1, 3, 2}
		idx := 0
		for {
			select {
			case <-stopMutator:
				return
			default:
				sem.SetLimit("stress", limits[idx%len(limits)])
				idx++
				_ = sem.Snapshot()
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()

	var succeeded atomic.Int32
	var cancelled atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx := context.Background()
			var cancel context.CancelFunc
			if id%3 == 0 {
				ctx, cancel = context.WithTimeout(ctx, 5*time.Millisecond)
				defer cancel()
			}
			_, rel, err := sem.Acquire(ctx, "stress")
			if err != nil {
				cancelled.Add(1)
				return
			}
			succeeded.Add(1)
			time.Sleep(4 * time.Millisecond)
			rel()
		}(i)
	}

	wg.Wait()
	close(stopMutator)
	<-mutatorDone

	if succeeded.Load()+cancelled.Load() != 32 {
		t.Fatalf("expected 32 total outcomes, got succeeded=%d cancelled=%d", succeeded.Load(), cancelled.Load())
	}
	if sem.InFlight("stress") != 0 || sem.Queued("stress") != 0 {
		t.Fatalf("leaked semaphore state: InFlight=%d Queued=%d", sem.InFlight("stress"), sem.Queued("stress"))
	}
}

// TestMiddlewareOrder_BudgetPreCheck429BypassesQueueAndRecordsTrace verifies:
//   - Step 1 BudgetGuard.PreCheck rejects already-exhausted trials with HTTP 429 BEFORE
//     Step 2 ConcurrencySemaphore.Acquire (so doomed requests never block in a saturated FIFO lane).
//   - Upstream is NOT called.
//   - TraceRecorder still records the 429 with budget_tripped="max_turns" and queued_ms=0.
func TestMiddlewareOrder_BudgetPreCheck429BypassesQueueAndRecordsTrace(t *testing.T) {
	var upstreamCalls atomic.Int32
	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-precheck",
			"object":  "chat.completion",
			"model":   "m1",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "precheck_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_precheck",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol:       ProtocolOpenAIChat,
			BaseURL:        mockUp.URL,
			Model:          "m1",
			MaxConcurrency: 1,
		},
		Budget: BudgetConfig{
			MaxTurns: 1,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	body := `{"model":"m1","messages":[{"role":"user","content":"turn 1"}]}`

	// Turn 1 consumes the single allowed turn.
	r1 := postJSON(t, gwSrv.URL+"/v1/chat/completions", body, nil)
	_, _ = io.ReadAll(r1.Body)
	r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("turn 1 expected 200, got %d", r1.StatusCode)
	}

	// Saturate the single FIFO concurrency slot for "m1" so any queued request would hang.
	_, releaseSaturated, err := gw.Semaphore().Acquire(context.Background(), "m1")
	if err != nil {
		t.Fatalf("saturate semaphore: %v", err)
	}
	defer releaseSaturated()

	// Turn 2 must fail-fast via BudgetGuard.PreCheck WITHOUT queueing in the saturated lane!
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, gwSrv.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("turn 2 blocked or failed instead of fail-fast 429: %v", err)
	}
	b2, _ := io.ReadAll(r2.Body)
	r2.Body.Close()

	if r2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b2), "max_turns") {
		t.Fatalf("expected fail-fast 429 max_turns, got %d: %s", r2.StatusCode, string(b2))
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream call (zero for 429), got %d", upstreamCalls.Load())
	}
	if gw.Semaphore().Queued("m1") != 0 {
		t.Fatalf("expected 0 queued callers in saturated lane, got %d", gw.Semaphore().Queued("m1"))
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 2 {
		t.Fatalf("expected 2 trace records (turn 1 + PreCheck 429), got %d: %+v", len(recs), recs)
	}
	if recs[1].StatusCode != http.StatusTooManyRequests || recs[1].BudgetTripped != "max_turns" || recs[1].QueuedMs != 0 {
		t.Fatalf("unexpected PreCheck 429 trace record: %+v", recs[1])
	}
}

// TestMiddlewareOrder_BeginTurnRecheckCatchesExhaustionAfterQueue verifies that when a
// queued request passes PreCheck before an in-flight request completes, the in-flight request
// settles RecordUsageNative BEFORE releasing the semaphore, so the woken request's
// BudgetGuard.BeginTurn rejects it with 429 without calling upstream.
func TestMiddlewareOrder_BeginTurnRecheckCatchesExhaustionAfterQueue(t *testing.T) {
	inUpstream := make(chan struct{})
	releaseUpstream := make(chan struct{})
	var upstreamCalls atomic.Int32

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamCalls.Add(1)
		if n == 1 {
			close(inUpstream)
			<-releaseUpstream
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-big",
			"object":  "chat.completion",
			"model":   "m1",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "big"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 50, "total_tokens": 150},
		})
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "beginturn_recheck.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_recheck",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol:       ProtocolOpenAIChat,
			BaseURL:        mockUp.URL,
			Model:          "m1",
			MaxConcurrency: 1,
		},
		Budget: BudgetConfig{
			MaxTokens: 100,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	body := `{"model":"m1","messages":[{"role":"user","content":"go"}]}`

	var wg sync.WaitGroup
	var status1, status2 int

	// Request 1 enters upstream and blocks (0 tokens used so far).
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := postJSON(t, gwSrv.URL+"/v1/chat/completions", body, nil)
		_, _ = io.ReadAll(r.Body)
		r.Body.Close()
		status1 = r.StatusCode
	}()
	<-inUpstream

	// Request 2 passes PreCheck (0 < 100 tokens) and queues in FIFO lane.
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := postJSON(t, gwSrv.URL+"/v1/chat/completions", body, nil)
		_, _ = io.ReadAll(r.Body)
		r.Body.Close()
		status2 = r.StatusCode
	}()
	waitUntil(t, time.Second, "req 2 queued behind req 1", func() bool { return gw.Semaphore().Queued("m1") == 1 })

	// Release Request 1 (records 150 tokens >= MaxTokens 100 before releasing semaphore).
	close(releaseUpstream)
	wg.Wait()

	if status1 != http.StatusOK {
		t.Fatalf("req 1 expected 200, got %d", status1)
	}
	if status2 != http.StatusTooManyRequests {
		t.Fatalf("req 2 expected 429 from BeginTurn atomic re-check, got %d", status2)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream call, got %d", upstreamCalls.Load())
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 2 {
		t.Fatalf("expected 2 trace records, got %d", len(recs))
	}
	if recs[1].StatusCode != http.StatusTooManyRequests || recs[1].BudgetTripped != "max_tokens" || recs[1].QueuedMs <= 0 {
		t.Fatalf("expected queued BeginTurn 429 trace record, got %+v", recs[1])
	}
}

// TestMiddlewareOrder_CancelledWhileQueuedBurnsZeroTurnsAndZeroTrace verifies that
// a request cancelled while waiting in ConcurrencySemaphore.Acquire neither increments
// MaxTurns nor writes a trace record.
func TestMiddlewareOrder_CancelledWhileQueuedBurnsZeroTurnsAndZeroTrace(t *testing.T) {
	inUpstream := make(chan struct{})
	releaseUpstream := make(chan struct{})
	var upstreamCalls atomic.Int32

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamCalls.Add(1)
		if n == 1 {
			close(inUpstream)
			<-releaseUpstream
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      fmt.Sprintf("chatcmpl-%d", n),
			"object":  "chat.completion",
			"model":   "m1",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "cancel_queued.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_cancel_q",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol:       ProtocolOpenAIChat,
			BaseURL:        mockUp.URL,
			Model:          "m1",
			MaxConcurrency: 1,
		},
		Budget: BudgetConfig{
			MaxTurns: 2,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	body := `{"model":"m1","messages":[{"role":"user","content":"hi"}]}`

	// Request 1 occupies the single slot in upstream (turn 1).
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := postJSON(t, gwSrv.URL+"/v1/chat/completions", body, nil)
		_, _ = io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Errorf("req 1 expected 200, got %d", r.StatusCode)
		}
	}()
	<-inUpstream

	// Request 2 queues behind Request 1 and cancels while queued.
	ctx2, cancel2 := context.WithCancel(context.Background())
	req2Done := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx2, http.MethodPost, gwSrv.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		req2Done <- err
	}()
	waitUntil(t, time.Second, "req 2 queued", func() bool { return gw.Semaphore().Queued("m1") == 1 })

	cancel2()
	if err := <-req2Done; err == nil {
		t.Fatalf("expected error on cancelled queued request")
	}
	waitUntil(t, time.Second, "req 2 left queue", func() bool { return gw.Semaphore().Queued("m1") == 0 })

	// Finish Request 1.
	close(releaseUpstream)
	wg.Wait()

	snap := gw.Budget().Snapshots()["tr_cancel_q"]
	if snap.Turns != 1 {
		t.Fatalf("cancelled-while-queued request burned a turn! expected Turns=1, got %d", snap.Turns)
	}

	// Request 3 must succeed as Turn 2 (confirming Request 2 burned 0 turns).
	r3 := postJSON(t, gwSrv.URL+"/v1/chat/completions", body, nil)
	_, _ = io.ReadAll(r3.Body)
	r3.Body.Close()
	if r3.StatusCode != http.StatusOK {
		t.Fatalf("req 3 expected 200 (turn 2 of 2), got %d", r3.StatusCode)
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 2 {
		t.Fatalf("expected exactly 2 trace records (0 for cancelled-while-queued), got %d: %+v", len(recs), recs)
	}
	if recs[0].Turn != 1 || recs[1].Turn != 2 {
		t.Fatalf("expected turns [1, 2], got [%d, %d]", recs[0].Turn, recs[1].Turn)
	}
}

// TestPassThroughLosslessMutationAndRawSSEForwarding verifies that when clientProto == upstreamProto:
// - RequestMutator mutates RawMap directly (ToolStrip + PromptRewrite + NoticeInjector + Driver.PreparePassThrough)
// - Vendor fields (encrypted_content, namespace tools, prompt_cache_key, custom metadata) are preserved losslessly
// - Raw SSE frames (including vendor-only custom events/fields) are forwarded untouched.
func TestPassThroughLosslessMutationAndRawSSEForwarding(t *testing.T) {
	var capturedBody map[string]any
	mockResponses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_pt_1\",\"model\":\"gpt-5-codex\",\"vendor_ext\":\"kept\"}}\n\n")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\",\"opaque_token\":42}\n\n")
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_pt_1\",\"model\":\"gpt-5-codex\",\"status\":\"completed\",\"usage\":{\"input_tokens\":50,\"output_tokens\":10}}}\n\n")
		flusher.Flush()
	}))
	defer mockResponses.Close()

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	tracePath := filepath.Join(t.TempDir(), "passthrough_lossless.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_pt_lossless",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol:        ProtocolOpenAIResponses,
			BaseURL:         mockResponses.URL,
			Model:           "gpt-5-codex",
			MaxOutputTokens: 4096,
		},
		ToolStrip: ToolStripConfig{
			Enabled:         true,
			DefaultBuiltins: true,
		},
		PromptRewrite: PromptRewriteConfig{
			Enabled: true,
			Rules: []PromptRule{{
				ID:       "rule_append",
				Strategy: "append",
				Target:   "system",
				Content:  "REWRITTEN_SUFFIX",
			}},
		},
		Budget: BudgetConfig{
			WallTimeoutSec: 100,
			BudgetNotices:  true,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()

	// Seed trial start time so 85% elapsed triggers time_80 budget notice on this turn.
	gw.Budget().nowFn = func() time.Time { return now }
	_, _, _ = gw.Budget().CheckAndBegin("tr_pt_lossless", false)
	gw.Budget().nowFn = func() time.Time { return now.Add(85 * time.Second) }

	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	inReq := `{
		"model": "gpt-5-codex",
		"stream": true,
		"instructions": "BASE_SYS",
		"prompt_cache_key": "vendor-cache-key-99",
		"max_output_tokens": 99999,
		"metadata": {"vendor_flag": true},
		"input": [
			{"type": "reasoning", "encrypted_content": "enc_blob_xyz", "summary": [{"type": "summary_text", "text": "thought"}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "solve it"}]}
		],
		"tools": [
			{"type": "web_search_preview"},
			{"type": "namespace", "name": "mcp_fs", "tools": [{"type": "function", "name": "read_file", "parameters": {"type": "object"}}]}
		]
	}`

	resp := postJSON(t, gwSrv.URL+"/v1/responses", inReq, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, string(b))
	}
	rawSSE, _ := io.ReadAll(resp.Body)

	// Verify raw SSE vendor fields forwarded untouched.
	if !bytes.Contains(rawSSE, []byte(`"vendor_ext":"kept"`)) || !bytes.Contains(rawSSE, []byte(`"opaque_token":42`)) {
		t.Fatalf("expected lossless raw SSE pass-through, got:\n%s", string(rawSSE))
	}

	// Verify outbound RawMap preserved vendor fields while applying ToolStrip, PromptRewrite, BudgetNotice, and MaxOutputTokens clamp.
	rawCap, _ := json.Marshal(capturedBody)
	if !strings.Contains(string(rawCap), `"encrypted_content":"enc_blob_xyz"`) {
		t.Fatalf("encrypted_content lost in pass-through: %s", string(rawCap))
	}
	if !strings.Contains(string(rawCap), `"type":"namespace"`) {
		t.Fatalf("namespace tool lost in pass-through: %s", string(rawCap))
	}
	if strings.Contains(string(rawCap), `"web_search_preview"`) {
		t.Fatalf("web_search_preview was not stripped: %s", string(rawCap))
	}
	if capturedBody["prompt_cache_key"] != "vendor-cache-key-99" {
		t.Fatalf("prompt_cache_key mutated: %v", capturedBody["prompt_cache_key"])
	}
	if int(capturedBody["max_output_tokens"].(float64)) != 4096 {
		t.Fatalf("max_output_tokens not clamped to 4096: %v", capturedBody["max_output_tokens"])
	}
	if !strings.Contains(capturedBody["instructions"].(string), "REWRITTEN_SUFFIX") {
		t.Fatalf("PromptRewrite did not mutate instructions: %v", capturedBody["instructions"])
	}
	if !strings.Contains(string(rawCap), "[Budget Notice]") {
		t.Fatalf("BudgetNotice not injected into RawMap: %s", string(rawCap))
	}
}
