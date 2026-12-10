package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStreamingLongActiveExceedsIdleAndHeaderTimeout(t *testing.T) {
	t.Parallel()

	t.Run("responses_passthrough_slow_active_stream_succeeds", func(t *testing.T) {
		t.Parallel()
		mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			f, _ := w.(http.Flusher)

			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_slow1\",\"model\":\"gpt-5-codex\"}}\n\n")
			f.Flush()

			// Emit 6 reasoning/text chunks spaced 250ms apart (~1.5s total),
			// exceeding both TimeoutSec=1 and StreamIdleTimeoutSec=1.
			for i := 0; i < 6; i++ {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(250 * time.Millisecond):
				}
				fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"chunk-%d \"}\n\n", i)
				f.Flush()
			}
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_slow1\",\"model\":\"gpt-5-codex\",\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":60}}}\n\n")
			f.Flush()
		}))
		defer mockUp.Close()

		tracePath := filepath.Join(t.TempDir(), "slow_pass.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_slow_pass",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol:             ProtocolOpenAIResponses,
				BaseURL:              mockUp.URL,
				TimeoutSec:           1,
				StreamIdleTimeoutSec: 1,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		start := time.Now()
		resp := postJSON(t, gwSrv.URL+"/v1/responses", `{"model":"gpt-5-codex","stream":true,"input":"think long"}`, nil)
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		evs := collectSSEEvents(t, resp.Body)
		elapsed := time.Since(start)
		if elapsed < 1200*time.Millisecond {
			t.Fatalf("expected slow stream to run >1.2s, finished in %v", elapsed)
		}

		sawCompleted := false
		sawFailed := false
		deltaCount := 0
		for _, ev := range evs {
			switch ev.Event {
			case "response.output_text.delta":
				deltaCount++
			case "response.completed":
				sawCompleted = true
			case "response.failed":
				sawFailed = true
			}
		}
		if deltaCount != 6 || !sawCompleted || sawFailed {
			t.Fatalf("expected 6 deltas + response.completed without failure, got deltas=%d completed=%v failed=%v", deltaCount, sawCompleted, sawFailed)
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 1 || recs[0].Error != "" || recs[0].StopReason != "stop" {
			t.Fatalf("expected clean trace record, got %+v", recs)
		}
	})

	t.Run("responses_translated_slow_active_stream_succeeds", func(t *testing.T) {
		t.Parallel()
		mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			f, _ := w.(http.Flusher)

			for i := 0; i < 6; i++ {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(250 * time.Millisecond):
				}
				fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-slow\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"step-%d \"},\"finish_reason\":null}]}\n\n", i)
				f.Flush()
			}
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-slow\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":25}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			f.Flush()
		}))
		defer mockUp.Close()

		tracePath := filepath.Join(t.TempDir(), "slow_xlate.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_slow_xlate",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol:             ProtocolOpenAIChat,
				BaseURL:              mockUp.URL,
				TimeoutSec:           1,
				StreamIdleTimeoutSec: 1,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		resp := postJSON(t, gwSrv.URL+"/v1/responses", `{"model":"gpt-5","stream":true,"input":"think long"}`, nil)
		defer resp.Body.Close()

		evs := collectSSEEvents(t, resp.Body)
		sawCompleted := false
		sawFailed := false
		for _, ev := range evs {
			if ev.Event == "response.completed" {
				sawCompleted = true
			}
			if ev.Event == "response.failed" {
				sawFailed = true
			}
		}
		if !sawCompleted || sawFailed {
			t.Fatalf("expected clean response.completed without failure, got completed=%v failed=%v", sawCompleted, sawFailed)
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 1 || recs[0].Error != "" || recs[0].StopReason != "stop" {
			t.Fatalf("expected clean trace record, got %+v", recs)
		}
	})
}

func TestStreamingStalledAbortsWithoutFakeCompletion(t *testing.T) {
	t.Parallel()

	t.Run("responses_translated_stalled_emits_response_failed_not_completed", func(t *testing.T) {
		t.Parallel()
		mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			f, _ := w.(http.Flusher)

			// Emit one chunk, then stall longer than StreamIdleTimeoutSec=1.
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-stall\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"thinking...\"},\"finish_reason\":null}]}\n\n")
			f.Flush()

			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		}))
		defer mockUp.Close()

		tracePath := filepath.Join(t.TempDir(), "stall_resp_xlate.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_stall_resp_xlate",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol:             ProtocolOpenAIChat,
				BaseURL:              mockUp.URL,
				TimeoutSec:           5,
				StreamIdleTimeoutSec: 1,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		start := time.Now()
		resp := postJSON(t, gwSrv.URL+"/v1/responses", `{"model":"gpt-5","stream":true,"input":"stall"}`, nil)
		defer resp.Body.Close()

		evs := collectSSEEvents(t, resp.Body)
		elapsed := time.Since(start)
		if elapsed > 3*time.Second {
			t.Fatalf("expected stalled stream to abort around 1s, took %v", elapsed)
		}

		sawFailed := false
		sawCompleted := false
		for _, ev := range evs {
			switch ev.Event {
			case "response.failed":
				if strings.Contains(ev.Data, "idle timeout") {
					sawFailed = true
				}
			case "response.completed":
				sawCompleted = true
			}
		}
		if sawCompleted {
			t.Fatalf("stalled stream MUST NOT emit response.completed; events=%+v", evs)
		}
		if !sawFailed {
			t.Fatalf("expected response.failed with idle timeout message; events=%+v", evs)
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 1 || !strings.Contains(recs[0].Error, "idle timeout") || recs[0].StopReason != "error" {
			t.Fatalf("expected trace error with idle timeout and stop_reason=error, got %+v", recs)
		}
	})

	t.Run("responses_passthrough_stalled_emits_response_failed_not_completed", func(t *testing.T) {
		t.Parallel()
		mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			f, _ := w.(http.Flusher)

			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_stall_pt\",\"model\":\"gpt-5-codex\"}}\n\n")
			fmt.Fprint(w, "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"working...\"}\n\n")
			f.Flush()

			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		}))
		defer mockUp.Close()

		tracePath := filepath.Join(t.TempDir(), "stall_resp_pt.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_stall_resp_pt",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol:             ProtocolOpenAIResponses,
				BaseURL:              mockUp.URL,
				TimeoutSec:           5,
				StreamIdleTimeoutSec: 1,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		resp := postJSON(t, gwSrv.URL+"/v1/responses", `{"model":"gpt-5-codex","stream":true,"input":"stall"}`, nil)
		defer resp.Body.Close()

		evs := collectSSEEvents(t, resp.Body)
		sawFailed := false
		sawCompleted := false
		for _, ev := range evs {
			if ev.Event == "response.failed" && strings.Contains(ev.Data, "idle timeout") {
				sawFailed = true
			}
			if ev.Event == "response.completed" {
				sawCompleted = true
			}
		}
		if sawCompleted {
			t.Fatalf("stalled pass-through stream MUST NOT emit response.completed; events=%+v", evs)
		}
		if !sawFailed {
			t.Fatalf("expected response.failed on stalled pass-through stream; events=%+v", evs)
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 1 || !strings.Contains(recs[0].Error, "idle timeout") || recs[0].StopReason != "error" {
			t.Fatalf("expected trace error with idle timeout, got %+v", recs)
		}
	})

	t.Run("anthropic_stalled_emits_error_not_message_stop", func(t *testing.T) {
		t.Parallel()
		mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			f, _ := w.(http.Flusher)

			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-anth-stall\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n")
			f.Flush()

			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		}))
		defer mockUp.Close()

		tracePath := filepath.Join(t.TempDir(), "stall_anth.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_stall_anth",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol:             ProtocolOpenAIChat,
				BaseURL:              mockUp.URL,
				TimeoutSec:           5,
				StreamIdleTimeoutSec: 1,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		resp := postJSON(t, gwSrv.URL+"/v1/messages", `{"model":"gpt-5","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"stall"}]}`, nil)
		defer resp.Body.Close()

		evs := collectSSEEvents(t, resp.Body)
		sawErr := false
		sawStop := false
		for _, ev := range evs {
			if ev.Event == "error" && strings.Contains(ev.Data, "idle timeout") {
				sawErr = true
			}
			if ev.Event == "message_stop" {
				sawStop = true
			}
		}
		if sawStop {
			t.Fatalf("stalled Anthropic stream MUST NOT emit message_stop; events=%+v", evs)
		}
		if !sawErr {
			t.Fatalf("expected error SSE event for stalled Anthropic stream; events=%+v", evs)
		}
	})

	t.Run("chat_passthrough_stalled_emits_error_not_done", func(t *testing.T) {
		t.Parallel()
		mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			f, _ := w.(http.Flusher)

			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-pt-stall\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half\"},\"finish_reason\":null}]}\n\n")
			f.Flush()

			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		}))
		defer mockUp.Close()

		tracePath := filepath.Join(t.TempDir(), "stall_chat.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_stall_chat",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol:             ProtocolOpenAIChat,
				BaseURL:              mockUp.URL,
				TimeoutSec:           5,
				StreamIdleTimeoutSec: 1,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		resp := postJSON(t, gwSrv.URL+"/v1/chat/completions", `{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"stall"}]}`, nil)
		defer resp.Body.Close()

		evs := collectSSEEvents(t, resp.Body)
		sawErr := false
		sawDone := false
		for _, ev := range evs {
			if strings.Contains(ev.Data, `"error"`) && strings.Contains(ev.Data, "idle timeout") {
				sawErr = true
			}
			if strings.TrimSpace(ev.Data) == "[DONE]" {
				sawDone = true
			}
		}
		if sawDone {
			t.Fatalf("stalled Chat stream MUST NOT emit [DONE]; events=%+v", evs)
		}
		if !sawErr {
			t.Fatalf("expected error SSE chunk for stalled Chat stream; events=%+v", evs)
		}
	})
}

func TestStreamingUnexpectedEOFBeforeDoneDoesNotFakeCompletion(t *testing.T) {
	t.Parallel()

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, _ := w.(http.Flusher)
		// Send one delta and close cleanly WITHOUT finish_reason or [DONE].
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-eof\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut off\"},\"finish_reason\":null}]}\n\n")
		f.Flush()
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "eof_resp.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_eof",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol:             ProtocolOpenAIChat,
			BaseURL:              mockUp.URL,
			TimeoutSec:           5,
			StreamIdleTimeoutSec: 5,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	resp := postJSON(t, gwSrv.URL+"/v1/responses", `{"model":"gpt-5","stream":true,"input":"cut off"}`, nil)
	defer resp.Body.Close()

	evs := collectSSEEvents(t, resp.Body)
	sawCompleted := false
	sawFailed := false
	for _, ev := range evs {
		if ev.Event == "response.completed" {
			sawCompleted = true
		}
		if ev.Event == "response.failed" {
			sawFailed = true
		}
	}
	if sawCompleted {
		t.Fatalf("unexpected EOF stream MUST NOT emit response.completed; events=%+v", evs)
	}
	if !sawFailed {
		t.Fatalf("expected response.failed on unexpected EOF; events=%+v", evs)
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 1 || !strings.Contains(recs[0].Error, "ended unexpectedly") || recs[0].StopReason != "error" {
		t.Fatalf("expected trace record with unexpected EOF error, got %+v", recs)
	}
}
