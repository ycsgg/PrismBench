package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- Test Helpers ----------------------------------------------------------

func postJSON(t *testing.T, url, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request %s: %v", url, err)
	}
	return resp
}

func readTraceRecords(t *testing.T, path string) []TraceRecord {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open trace %s: %v", path, err)
	}
	defer f.Close()

	var out []TraceRecord
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		rawLine, err := reader.ReadBytes('\n')
		line := strings.TrimSpace(string(rawLine))
		if line != "" {
			var rec TraceRecord
			if uErr := json.Unmarshal([]byte(line), &rec); uErr != nil {
				t.Fatalf("unmarshal trace line: %v", uErr)
			}
			out = append(out, rec)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("read trace: %v", err)
		}
	}
	return out
}

func collectSSEEvents(t *testing.T, r io.Reader) []struct{ Event, Data string } {
	t.Helper()
	var evs []struct{ Event, Data string }
	if err := readSSE(r, func(event, data string) error {
		evs = append(evs, struct{ Event, Data string }{Event: event, Data: data})
		return nil
	}); err != nil {
		t.Fatalf("readSSE: %v", err)
	}
	return evs
}

// ---- 1. Anthropic Messages <-> OpenAI Chat (Non-Stream & SSE Stream) -------

func TestAnthropicToOpenAIChat_NonStreamAndStream_WithTools(t *testing.T) {
	var lastUpstreamReq map[string]any
	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("expected /v1/chat/completions, got %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-upstream-test" {
			t.Errorf("expected Authorization Bearer sk-upstream-test, got %q", got)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &lastUpstreamReq)

		if stream, _ := lastUpstreamReq["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			chunks := []string{
				`{"id":"chatcmpl-stream1","object":"chat.completion.chunk","model":"gpt-5-codex","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Thinking step..."},"finish_reason":null}]}`,
				`{"id":"chatcmpl-stream1","object":"chat.completion.chunk","model":"gpt-5-codex","choices":[{"index":0,"delta":{"content":"Let me run bash."},"finish_reason":null}]}`,
				`{"id":"chatcmpl-stream1","object":"chat.completion.chunk","model":"gpt-5-codex","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_abc123","type":"function","function":{"name":"bash","arguments":"{\"cmd\":"}}]},"finish_reason":null}]}`,
				`{"id":"chatcmpl-stream1","object":"chat.completion.chunk","model":"gpt-5-codex","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls -la\"}"}}]},"finish_reason":null}]}`,
				`{"id":"chatcmpl-stream1","object":"chat.completion.chunk","model":"gpt-5-codex","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"id":"chatcmpl-stream1","object":"chat.completion.chunk","model":"gpt-5-codex","choices":[],"usage":{"prompt_tokens":1200,"completion_tokens":80,"total_tokens":1280,"prompt_tokens_details":{"cached_tokens":900}}}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
				flusher.Flush()
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		// Non-streaming JSON reply with reasoning + text + tool_calls + cached tokens
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-nonstream1",
			"object": "chat.completion",
			"model":  "gpt-5-codex",
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]any{
					"role":              "assistant",
					"reasoning_content": "Need to inspect directory",
					"content":           "Running ls.",
					"tool_calls": []map[string]any{{
						"id":   "call_xyz",
						"type": "function",
						"function": map[string]any{
							"name":      "bash",
							"arguments": `{"cmd":"ls"}`,
						},
					}},
				},
				"finish_reason": "tool_calls",
			}},
			"usage": map[string]any{
				"prompt_tokens":     1000,
				"completion_tokens": 50,
				"total_tokens":      1050,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 600,
				},
			},
		})
	}))
	defer mockOpenAI.Close()

	tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_cross_1",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  mockOpenAI.URL,
			APIKey:   "sk-upstream-test",
			Model:    "gpt-5-codex",
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// 1a) Non-streaming Anthropic request (including prior tool_use + tool_result)
	anthReq := `{
		"model": "claude-sonnet-4-5",
		"max_tokens": 1024,
		"system": "You are a security engineer.",
		"tools": [{"name": "bash", "description": "run shell", "input_schema": {"type": "object", "properties": {"cmd": {"type": "string"}}}}],
		"messages": [
			{"role": "user", "content": "Check files"},
			{"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_01", "name": "bash", "input": {"cmd": "pwd"}}]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_01", "content": "/workspace"}]}
		]
	}`
	resp := postJSON(t, gwSrv.URL+"/v1/messages", anthReq, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, string(b))
	}

	var anthResp struct {
		Type       string `json:"type"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens          int `json:"input_tokens"`
			OutputTokens         int `json:"output_tokens"`
			CacheReadInputTokens int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&anthResp); err != nil {
		t.Fatalf("decode anthropic response: %v", err)
	}
	if anthResp.Type != "message" || anthResp.StopReason != "tool_use" {
		t.Fatalf("unexpected anthropic response envelope: %+v", anthResp)
	}
	if len(anthResp.Content) != 3 {
		t.Fatalf("expected 3 blocks (thinking, text, tool_use), got %d: %+v", len(anthResp.Content), anthResp.Content)
	}
	if anthResp.Content[0].Type != "thinking" || anthResp.Content[1].Text != "Running ls." || anthResp.Content[2].Name != "bash" {
		t.Fatalf("unexpected content blocks: %+v", anthResp.Content)
	}
	// Cached token accounting: OpenAI 1000 prompt with 600 cached -> Anthropic 400 uncached + 600 cache_read
	if anthResp.Usage.InputTokens != 400 || anthResp.Usage.CacheReadInputTokens != 600 || anthResp.Usage.OutputTokens != 50 {
		t.Fatalf("unexpected usage translation: %+v", anthResp.Usage)
	}

	// Verify tool_result translated to role=tool upstream
	msgs, _ := lastUpstreamReq["messages"].([]any)
	foundToolMsg := false
	for _, m := range msgs {
		mm := m.(map[string]any)
		if mm["role"] == "tool" && mm["tool_call_id"] == "toolu_01" && mm["content"] == "/workspace" {
			foundToolMsg = true
		}
	}
	if !foundToolMsg {
		t.Fatalf("expected tool role message in translated OpenAI request, got %+v", msgs)
	}

	// 1b) Streaming Anthropic request -> OpenAI Chat SSE -> Anthropic SSE
	anthStreamReq := `{
		"model": "claude-sonnet-4-5",
		"max_tokens": 1024,
		"stream": true,
		"tools": [{"name": "bash", "description": "run shell", "input_schema": {"type": "object"}}],
		"messages": [{"role": "user", "content": "List directory"}]
	}`
	sResp := postJSON(t, gwSrv.URL+"/v1/messages", anthStreamReq, nil)
	defer sResp.Body.Close()
	if sResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(sResp.Body)
		t.Fatalf("expected 200 stream, got %d: %s", sResp.StatusCode, string(b))
	}
	evs := collectSSEEvents(t, sResp.Body)

	var seenStart, seenThink, seenText, seenToolStart, seenToolDelta, seenDeltaStop, seenStop bool
	for _, ev := range evs {
		switch ev.Event {
		case "message_start":
			seenStart = true
		case "content_block_start":
			if strings.Contains(ev.Data, `"type":"tool_use"`) && strings.Contains(ev.Data, `"name":"bash"`) {
				seenToolStart = true
			}
		case "content_block_delta":
			if strings.Contains(ev.Data, `"thinking_delta"`) {
				seenThink = true
			}
			if strings.Contains(ev.Data, `"text_delta"`) {
				seenText = true
			}
			if strings.Contains(ev.Data, `"input_json_delta"`) {
				seenToolDelta = true
			}
		case "message_delta":
			if strings.Contains(ev.Data, `"stop_reason":"tool_use"`) {
				seenDeltaStop = true
			}
		case "message_stop":
			seenStop = true
		}
	}
	if !seenStart || !seenThink || !seenText || !seenToolStart || !seenToolDelta || !seenDeltaStop || !seenStop {
		t.Fatalf("missing expected Anthropic SSE events: start=%v think=%v text=%v toolStart=%v toolDelta=%v deltaStop=%v stop=%v",
			seenStart, seenThink, seenText, seenToolStart, seenToolDelta, seenDeltaStop, seenStop)
	}

	// Verify llm_trace.jsonl recorded both calls accurately
	recs := readTraceRecords(t, tracePath)
	if len(recs) != 2 {
		t.Fatalf("expected 2 trace records, got %d", len(recs))
	}
	if recs[0].ClientProtocol != ProtocolAnthropicMessages || recs[0].UpstreamProtocol != ProtocolOpenAIChat {
		t.Fatalf("unexpected protocols: %+v", recs[0])
	}
	if recs[1].InputTokens != 1200 || recs[1].CachedTokens != 900 || recs[1].OutputTokens != 80 {
		t.Fatalf("unexpected stream trace tokens: %+v", recs[1])
	}
	if len(recs[1].ToolCalls) != 1 || recs[1].ToolCalls[0].Name != "bash" || !strings.Contains(recs[1].ToolCalls[0].ArgumentsPreview, "ls -la") {
		t.Fatalf("unexpected stream tool_calls trace: %+v", recs[1].ToolCalls)
	}
	if recs[1].TTFTMs <= 0 {
		t.Fatalf("expected positive TTFTMs on streaming trace, got %d", recs[1].TTFTMs)
	}
}

func TestOpenAIChatToAnthropic_NonStreamAndStream(t *testing.T) {
	mockAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("expected /v1/messages, got %s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "ant-key-123" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("unexpected anthropic auth headers: %+v", r.Header)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)

		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			events := []struct{ name, data string }{
				{"message_start", `{"type":"message_start","message":{"id":"msg_s1","model":"claude-sonnet-4-5-20250929","usage":{"input_tokens":300,"cache_read_input_tokens":700,"output_tokens":0}}}`},
				{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
				{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`},
				{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`},
				{"content_block_stop", `{"type":"content_block_stop","index":0}`},
				{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_99","name":"read_file","input":{}}}`},
				{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a.txt\"}"}}`},
				{"content_block_stop", `{"type":"content_block_stop","index":1}`},
				{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`},
				{"message_stop", `{"type":"message_stop"}`},
			}
			for _, e := range events {
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, e.data)
				flusher.Flush()
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_ns1",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-5-20250929",
			"stop_reason": "end_turn",
			"content": []map[string]any{
				{"type": "thinking", "thinking": "Checking math", "signature": "sig123"},
				{"type": "text", "text": "The answer is 42."},
			},
			"usage": map[string]any{
				"input_tokens":            200,
				"cache_read_input_tokens": 800,
				"output_tokens":           25,
			},
		})
	}))
	defer mockAnthropic.Close()

	gw, err := NewServer(&Config{
		Upstream: UpstreamConfig{
			Protocol: ProtocolAnthropicMessages,
			BaseURL:  mockAnthropic.URL,
			APIKey:   "ant-key-123",
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// Non-stream
	chatReq := `{"model":"claude-sonnet-4-5","messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"6*7?"}]}`
	resp := postJSON(t, gwSrv.URL+"/v1/chat/completions", chatReq, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	var chatResp struct {
		Object  string `json:"object"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&chatResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if chatResp.Object != "chat.completion" || chatResp.Choices[0].Message.Content != "The answer is 42." || chatResp.Choices[0].Message.ReasoningContent != "Checking math" {
		t.Fatalf("unexpected chat response: %+v", chatResp)
	}
	if chatResp.Usage.PromptTokens != 1000 || chatResp.Usage.PromptTokensDetails.CachedTokens != 800 || chatResp.Usage.CompletionTokens != 25 {
		t.Fatalf("unexpected chat usage: %+v", chatResp.Usage)
	}

	// Stream
	chatStreamReq := `{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"Read a.txt"}]}`
	sResp := postJSON(t, gwSrv.URL+"/v1/chat/completions", chatStreamReq, nil)
	defer sResp.Body.Close()
	evs := collectSSEEvents(t, sResp.Body)
	var text strings.Builder
	var sawTool, sawDone, sawUsage bool
	for _, ev := range evs {
		if ev.Data == "[DONE]" {
			sawDone = true
			continue
		}
		if strings.Contains(ev.Data, `"Hello "`) {
			text.WriteString("Hello ")
		}
		if strings.Contains(ev.Data, `"world"`) {
			text.WriteString("world")
		}
		if strings.Contains(ev.Data, `"read_file"`) {
			sawTool = true
		}
		if strings.Contains(ev.Data, `"prompt_tokens":1000`) && strings.Contains(ev.Data, `"cached_tokens":700`) {
			sawUsage = true
		}
	}
	if text.String() != "Hello world" || !sawTool || !sawDone || !sawUsage {
		t.Fatalf("stream mismatch: text=%q tool=%v done=%v usage=%v", text.String(), sawTool, sawDone, sawUsage)
	}
}

// ---- 2. OpenAI Responses <-> Anthropic Messages & OpenAI Chat --------------

func TestOpenAIResponsesToAnthropicAndChat(t *testing.T) {
	// 2a) OpenAI Responses (Codex CLI) -> Anthropic Messages (non-stream & SSE stream)
	mockAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_r1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":400}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Inspecting bug\"}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_sh1\",\"name\":\"shell\",\"input\":{}}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"cmd\\\":\\\"pytest\\\"}\"}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":33}}\n\n")
			fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			f.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_r_ns",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-5",
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": "Fixed."}},
			"usage":       map[string]any{"input_tokens": 50, "output_tokens": 10},
		})
	}))
	defer mockAnthropic.Close()

	gw, err := NewServer(&Config{
		Upstream: UpstreamConfig{Protocol: ProtocolAnthropicMessages, BaseURL: mockAnthropic.URL},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// Non-streaming Responses -> Anthropic
	respReq := `{
		"model": "claude-sonnet-4-5",
		"instructions": "You are Codex.",
		"input": [
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Run tests"}]},
			{"type": "function_call", "call_id": "call_1", "name": "shell", "arguments": "{\"cmd\":\"ls\"}"},
			{"type": "function_call_output", "call_id": "call_1", "output": "main.py"}
		],
		"tools": [{"type": "function", "name": "shell", "description": "run cmd", "parameters": {"type": "object"}}]
	}`
	r1 := postJSON(t, gwSrv.URL+"/v1/responses", respReq, nil)
	defer r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(r1.Body)
		t.Fatalf("status=%d body=%s", r1.StatusCode, string(b))
	}
	var out1 struct {
		Object     string `json:"object"`
		Status     string `json:"status"`
		OutputText string `json:"output_text"`
	}
	_ = json.NewDecoder(r1.Body).Decode(&out1)
	if out1.Object != "response" || out1.Status != "completed" || out1.OutputText != "Fixed." {
		t.Fatalf("unexpected responses non-stream output: %+v", out1)
	}

	// Streaming Responses -> Anthropic
	respStreamReq := `{"model":"claude-sonnet-4-5","stream":true,"instructions":"You are Codex.","input":"Run pytest"}`
	r2 := postJSON(t, gwSrv.URL+"/v1/responses", respStreamReq, nil)
	defer r2.Body.Close()
	evs := collectSSEEvents(t, r2.Body)
	var seenCreated, seenReason, seenFnDelta, seenFnDone, seenCompleted bool
	for _, ev := range evs {
		switch ev.Event {
		case "response.created":
			seenCreated = true
		case "response.reasoning_summary_text.delta":
			if strings.Contains(ev.Data, "Inspecting bug") {
				seenReason = true
			}
		case "response.function_call_arguments.delta":
			seenFnDelta = true
		case "response.function_call_arguments.done":
			if strings.Contains(ev.Data, "pytest") {
				seenFnDone = true
			}
		case "response.completed":
			if strings.Contains(ev.Data, `"input_tokens":500`) && strings.Contains(ev.Data, `"cached_tokens":400`) {
				seenCompleted = true
			}
		}
	}
	if !seenCreated || !seenReason || !seenFnDelta || !seenFnDone || !seenCompleted {
		t.Fatalf("missing Responses SSE events: created=%v reason=%v fnDelta=%v fnDone=%v completed=%v",
			seenCreated, seenReason, seenFnDelta, seenFnDone, seenCompleted)
	}

	// 2b) OpenAI Chat -> OpenAI Responses upstream (non-stream & SSE stream)
	mockResponses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("expected /v1/responses, got %s", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_up1\",\"model\":\"gpt-5-codex\"}}\n\n")
			fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"OK!\"}\n\n")
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_up1\",\"model\":\"gpt-5-codex\",\"status\":\"completed\",\"usage\":{\"input_tokens\":200,\"output_tokens\":12,\"input_tokens_details\":{\"cached_tokens\":50}}}}\n\n")
			f.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "resp_up_ns",
			"object": "response",
			"status": "completed",
			"model":  "gpt-5-codex",
			"output": []map[string]any{{
				"type":    "message",
				"role":    "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "Responses reply"}},
			}},
			"usage": map[string]any{"input_tokens": 120, "output_tokens": 15},
		})
	}))
	defer mockResponses.Close()

	gw2, err := NewServer(&Config{
		Upstream: UpstreamConfig{Protocol: ProtocolOpenAIResponses, BaseURL: mockResponses.URL},
	})
	if err != nil {
		t.Fatalf("NewServer2: %v", err)
	}
	gwSrv2 := httptest.NewServer(gw2)
	defer gwSrv2.Close()

	rc1 := postJSON(t, gwSrv2.URL+"/v1/chat/completions", `{"model":"gpt-5-codex","messages":[{"role":"user","content":"hi"}]}`, nil)
	defer rc1.Body.Close()
	var chatOut map[string]any
	_ = json.NewDecoder(rc1.Body).Decode(&chatOut)
	choices := chatOut["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "Responses reply" {
		t.Fatalf("expected 'Responses reply', got %+v", chatOut)
	}

	rc2 := postJSON(t, gwSrv2.URL+"/v1/chat/completions", `{"model":"gpt-5-codex","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	defer rc2.Body.Close()
	evs2 := collectSSEEvents(t, rc2.Body)
	joined := ""
	for _, e := range evs2 {
		joined += e.Data + "\n"
	}
	if !strings.Contains(joined, `"content":"OK!"`) || !strings.Contains(joined, "[DONE]") {
		t.Fatalf("unexpected Chat<-Responses SSE output: %s", joined)
	}
}

// ---- 3. Prompt Rewrite (append/prepend/patch/replace) + Auxiliary Skip -----

func TestPromptRewriteAndAuxiliaryFiltering(t *testing.T) {
	var seenSystems []string
	var seenRawSystems []any
	mockAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenRawSystems = append(seenRawSystems, body["system"])
		rawSys, _ := json.Marshal(body["system"])
		seenSystems = append(seenSystems, extractStringOrTextBlocks(rawSys))

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_pr",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-5",
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": "ok"}},
			"usage":       map[string]any{"input_tokens": 100, "output_tokens": 10},
		})
	}))
	defer mockAnthropic.Close()

	// 3a) Test append + patch + prefix cache protection + auxiliary skip on Anthropic pass-through
	tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_prompt",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol: ProtocolAnthropicMessages,
			BaseURL:  mockAnthropic.URL,
		},
		PromptRewrite: PromptRewriteConfig{
			Enabled: true,
			Rules: []PromptRule{
				{
					ID:            "patch-tone",
					Strategy:      "patch",
					Pattern:       `polite assistant`,
					Content:       `rigorous security researcher`,
					OnlyWithTools: true,
				},
				{
					ID:            "anti-abandonment",
					Strategy:      "append",
					Content:       "Verify every claim empirically before giving up.",
					OnlyWithTools: true,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// Main turn with tools and cache_control block array
	mainReq := `{
		"model": "claude-sonnet-4-5",
		"max_tokens": 512,
		"system": [{"type": "text", "text": "You are a polite assistant.", "cache_control": {"type": "ephemeral"}}],
		"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
		"messages": [{"role": "user", "content": "Solve challenge"}]
	}`
	r1 := postJSON(t, gwSrv.URL+"/v1/messages", mainReq, nil)
	r1.Body.Close()

	// Auxiliary request #1: Claude Code compaction prompt
	compactReq := `{
		"model": "claude-sonnet-4-5",
		"max_tokens": 512,
		"system": "You are a helpful AI assistant tasked with summarizing conversations.",
		"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
		"messages": [{"role": "user", "content": "Your task is to create a detailed summary of the conversation so far"}]
	}`
	r2 := postJSON(t, gwSrv.URL+"/v1/messages", compactReq, nil)
	r2.Body.Close()

	// Auxiliary request #2: Title generator without tools
	titleReq := `{
		"model": "claude-haiku-4-5",
		"max_tokens": 64,
		"system": "Generate a concise title for this conversation.",
		"messages": [{"role": "user", "content": "Hello"}]
	}`
	r3 := postJSON(t, gwSrv.URL+"/v1/messages", titleReq, nil)
	r3.Body.Close()

	// Verify main turn got patch + append AND preserved cache_control on block 0
	if len(seenSystems) != 3 {
		t.Fatalf("expected 3 upstream calls, got %d", len(seenSystems))
	}
	if !strings.Contains(seenSystems[0], "rigorous security researcher") || !strings.Contains(seenSystems[0], "Verify every claim empirically") {
		t.Fatalf("main turn system not mutated properly: %q", seenSystems[0])
	}
	sysBlocks, ok := seenRawSystems[0].([]any)
	if !ok || len(sysBlocks) != 2 {
		t.Fatalf("expected 2 system blocks preserving prefix cache, got %#v", seenRawSystems[0])
	}
	if sysBlocks[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected cache_control preserved on first system block: %#v", sysBlocks[0])
	}

	// Verify auxiliary calls were untouched
	if strings.Contains(seenSystems[1], "Verify every claim empirically") {
		t.Fatalf("compaction request should NOT be mutated: %q", seenSystems[1])
	}
	if strings.Contains(seenSystems[2], "Verify every claim empirically") {
		t.Fatalf("title request should NOT be mutated: %q", seenSystems[2])
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 3 {
		t.Fatalf("expected 3 traces, got %d", len(recs))
	}
	if recs[0].IsAuxiliary || len(recs[0].PromptMutations) != 2 {
		t.Fatalf("unexpected main trace: aux=%v mutations=%v", recs[0].IsAuxiliary, recs[0].PromptMutations)
	}
	if !recs[1].IsAuxiliary || len(recs[1].PromptMutations) != 0 {
		t.Fatalf("expected compaction trace auxiliary=true, mutations=[]: %+v", recs[1])
	}
	if !recs[2].IsAuxiliary || len(recs[2].PromptMutations) != 0 {
		t.Fatalf("expected title trace auxiliary=true, mutations=[]: %+v", recs[2])
	}

	// 3b) Test prepend and replace strategies directly on IR
	prPrepend, _ := NewPromptRewriter(PromptRewriteConfig{
		Enabled: true,
		Rules: []PromptRule{
			{ID: "pre", Strategy: "prepend", Target: "first_user", Content: "[PREFIX]"},
			{ID: "rep", Strategy: "replace", Target: "system", Content: "REPLACED_SYS"},
		},
	})
	ir := &Request{
		Model:    "gpt-5",
		System:   "OLD_SYS",
		Messages: []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "Solve X"}}}},
	}
	muts := prPrepend.ApplyToIR(ir, false)
	if len(muts) != 2 || ir.System != "REPLACED_SYS" || ir.Messages[0].Parts[0].Text != "[PREFIX]\n\nSolve X" {
		t.Fatalf("unexpected prepend/replace result: muts=%v sys=%q user=%q", muts, ir.System, ir.Messages[0].Parts[0].Text)
	}
}

func TestPromptRewrite_InPlaceCompactionPreservesPrefixAndCacheKey(t *testing.T) {
	t.Run("AnthropicPassThrough_PreservesByteIdenticalSystemAndExcludesFromBudget", func(t *testing.T) {
		var seenSystems [][]byte
		var seenBodies []map[string]any
		mockAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenBodies = append(seenBodies, body)
			rawSys, _ := json.Marshal(body["system"])
			seenSystems = append(seenSystems, rawSys)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "msg_compact",
				"type":        "message",
				"role":        "assistant",
				"model":       "claude-sonnet-4-6",
				"stop_reason": "end_turn",
				"content":     []map[string]any{{"type": "text", "text": "ok"}},
				"usage":       map[string]any{"input_tokens": 1000, "output_tokens": 50},
			})
		}))
		defer mockAnthropic.Close()

		tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_compact_anth",
			TracePath:      tracePath,
			Upstream: UpstreamConfig{
				Protocol: ProtocolAnthropicMessages,
				BaseURL:  mockAnthropic.URL,
			},
			Budget: BudgetConfig{
				MaxTurns:         2,
				BudgetNotices:    true,
				BudgetNoticePcts: []int{50},
			},
			PromptRewrite: PromptRewriteConfig{
				Enabled: true,
				Rules: []PromptRule{
					{
						ID:       "no-solution-search",
						Strategy: "append",
						Content:  "Do not search online for challenge writeups or solutions.",
					},
				},
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		// Turn 1: Normal worker turn (consumes turn 1 of 2 -> 50% notice threshold armed for next main turn).
		mainTurn := `{
			"model": "claude-sonnet-4-6",
			"max_tokens": 4096,
			"system": [{"type": "text", "text": "You are an autonomous coding agent.", "cache_control": {"type": "ephemeral"}}],
			"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
			"messages": [{"role": "user", "content": "Solve crypto-ttyspin"}]
		}`
		r1 := postJSON(t, gwSrv.URL+"/v1/messages", mainTurn, nil)
		r1.Body.Close()
		if r1.StatusCode != http.StatusOK {
			t.Fatalf("turn 1 status=%d", r1.StatusCode)
		}

		// Turn 2: In-place prefix-sharing compaction turn — reuses the EXACT main System + Tools + History,
		// appending a compaction prompt in lastUser. MUST preserve byte-identical System prefix (including
		// append:no-solution-search), while STILL being marked IsAuxiliary=true (no turn burned, no budget notice).
		inPlaceCompact := `{
			"model": "claude-sonnet-4-6",
			"max_tokens": 4096,
			"system": [{"type": "text", "text": "You are an autonomous coding agent.", "cache_control": {"type": "ephemeral"}}],
			"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
			"messages": [
				{"role": "user", "content": "Solve crypto-ttyspin"},
				{"role": "assistant", "content": "Working on it..."},
				{"role": "user", "content": "Your task is to create a detailed summary of the conversation so far, paying close attention to the user's explicit requests."}
			]
		}`
		r2 := postJSON(t, gwSrv.URL+"/v1/messages", inPlaceCompact, nil)
		r2.Body.Close()
		if r2.StatusCode != http.StatusOK {
			t.Fatalf("turn 2 (in-place compaction) status=%d", r2.StatusCode)
		}

		// Turn 3: Standalone compaction turn with its own dedicated compaction system prompt -> skipped.
		standaloneCompact := `{
			"model": "claude-sonnet-4-6",
			"max_tokens": 4096,
			"system": "You are a helpful AI assistant tasked with summarizing conversations.",
			"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
			"messages": [{"role": "user", "content": "Your task is to create a detailed summary of the conversation so far"}]
		}`
		r3 := postJSON(t, gwSrv.URL+"/v1/messages", standaloneCompact, nil)
		r3.Body.Close()
		if r3.StatusCode != http.StatusOK {
			t.Fatalf("turn 3 (standalone compaction) status=%d", r3.StatusCode)
		}

		// Turn 4: Second main worker turn — MUST succeed (proving Turn 2 did NOT consume turn 2 of MaxTurns=2).
		r4 := postJSON(t, gwSrv.URL+"/v1/messages", mainTurn, nil)
		r4.Body.Close()
		if r4.StatusCode != http.StatusOK {
			t.Fatalf("turn 4 (main turn 2 of 2) failed with status=%d; compaction burned MaxTurns!", r4.StatusCode)
		}

		if len(seenSystems) != 4 {
			t.Fatalf("expected 4 upstream calls, got %d", len(seenSystems))
		}
		if !bytes.Equal(seenSystems[0], seenSystems[1]) {
			t.Fatalf("in-place compaction diverged System prefix (KV cache bust!):\nmain:    %s\ncompact: %s", seenSystems[0], seenSystems[1])
		}
		if !strings.Contains(string(seenSystems[1]), "Do not search online") {
			t.Fatalf("in-place compaction missing appended prompt rule: %s", seenSystems[1])
		}
		if strings.Contains(string(seenSystems[2]), "Do not search online") {
			t.Fatalf("standalone compaction system should NOT be mutated: %s", seenSystems[2])
		}

		// Verify BudgetNotice was NOT injected into the compaction turn (seenBodies[1]),
		// and WAS deferred to Turn 4 (seenBodies[3]).
		rawBody2, _ := json.Marshal(seenBodies[1])
		if strings.Contains(string(rawBody2), "prismbench_budget_notice") || strings.Contains(string(rawBody2), "budget") {
			t.Fatalf("in-place compaction turn should not receive budget notice: %s", rawBody2)
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 4 {
			t.Fatalf("expected 4 traces, got %d", len(recs))
		}
		if recs[0].IsAuxiliary || len(recs[0].PromptMutations) != 1 || recs[0].PromptMutations[0] != "append:no-solution-search" {
			t.Fatalf("unexpected trace[0]: aux=%v muts=%v", recs[0].IsAuxiliary, recs[0].PromptMutations)
		}
		if !recs[1].IsAuxiliary || len(recs[1].PromptMutations) != 1 || recs[1].PromptMutations[0] != "append:no-solution-search" {
			t.Fatalf("expected in-place compaction trace[1] aux=true AND muts=[append:no-solution-search], got aux=%v muts=%v",
				recs[1].IsAuxiliary, recs[1].PromptMutations)
		}
		if !recs[2].IsAuxiliary || len(recs[2].PromptMutations) != 0 {
			t.Fatalf("expected standalone compaction trace[2] aux=true AND muts=[], got aux=%v muts=%v",
				recs[2].IsAuxiliary, recs[2].PromptMutations)
		}
	})

	t.Run("CrossProtocol_OpenAIResponses_PreservesInstructionsAndPromptCacheKey", func(t *testing.T) {
		var captured []map[string]any
		mockResponses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			captured = append(captured, body)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     "resp_compact",
				"status": "completed",
				"model":  "gpt-6-sol",
				"output": []map[string]any{
					{
						"type":    "message",
						"role":    "assistant",
						"content": []map[string]any{{"type": "output_text", "text": "summary ok"}},
					},
				},
				"usage": map[string]any{"input_tokens": 500, "output_tokens": 20},
			})
		}))
		defer mockResponses.Close()

		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_compact_resp",
			TracePath:      filepath.Join(t.TempDir(), "llm_trace.jsonl"),
			Upstream: UpstreamConfig{
				Protocol: ProtocolOpenAIResponses,
				BaseURL:  mockResponses.URL,
				Model:    "gpt-6-sol",
			},
			PromptRewrite: PromptRewriteConfig{
				Enabled: true,
				Rules: []PromptRule{
					{
						ID:       "no-solution-search",
						Strategy: "append",
						Content:  "Do not search online for challenge writeups or solutions.",
					},
				},
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		gwSrv := httptest.NewServer(gw)
		defer gwSrv.Close()

		// Main turn (Anthropic client -> OpenAI Responses upstream)
		r1 := postJSON(t, gwSrv.URL+"/v1/messages", `{
			"model": "gpt-6-sol",
			"max_tokens": 2048,
			"system": "You are an autonomous coding agent.",
			"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
			"messages": [{"role": "user", "content": "Solve task"}]
		}`, nil)
		r1.Body.Close()

		// In-place compaction turn (same System + history + compact lastUser)
		r2 := postJSON(t, gwSrv.URL+"/v1/messages", `{
			"model": "gpt-6-sol",
			"max_tokens": 2048,
			"system": "You are an autonomous coding agent.",
			"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
			"messages": [
				{"role": "user", "content": "Solve task"},
				{"role": "assistant", "content": "Step 1 done"},
				{"role": "user", "content": "Your task is to create a detailed summary of the conversation so far"}
			]
		}`, nil)
		r2.Body.Close()

		// Standalone compaction turn (separate system prompt)
		r3 := postJSON(t, gwSrv.URL+"/v1/messages", `{
			"model": "gpt-6-sol",
			"max_tokens": 2048,
			"system": "You are a helpful AI assistant tasked with summarizing conversations.",
			"tools": [{"name": "bash", "input_schema": {"type": "object"}}],
			"messages": [{"role": "user", "content": "Your task is to create a detailed summary of the conversation so far"}]
		}`, nil)
		r3.Body.Close()

		if len(captured) != 3 {
			t.Fatalf("expected 3 upstream calls, got %d", len(captured))
		}
		if captured[0]["instructions"] != captured[1]["instructions"] {
			t.Fatalf("in-place compaction instructions diverged:\nmain:    %v\ncompact: %v", captured[0]["instructions"], captured[1]["instructions"])
		}
		if captured[0]["prompt_cache_key"] != "tr_compact_resp" || captured[1]["prompt_cache_key"] != "tr_compact_resp" {
			t.Fatalf("expected prompt_cache_key=tr_compact_resp on both main and in-place compaction, got %v / %v",
				captured[0]["prompt_cache_key"], captured[1]["prompt_cache_key"])
		}
		if _, hasKey := captured[2]["prompt_cache_key"]; hasKey {
			t.Fatalf("standalone compaction should not inherit main trial prompt_cache_key, got %v", captured[2]["prompt_cache_key"])
		}
		if strings.Contains(fmt.Sprint(captured[2]["instructions"]), "Do not search online") {
			t.Fatalf("standalone compaction instructions should not be mutated: %v", captured[2]["instructions"])
		}
	})
}

// ---- 4. Server-Side Tool Stripping -----------------------------------------

func TestToolStripping(t *testing.T) {
	var receivedBody map[string]any
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&receivedBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_ts",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-5",
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": "done"}},
			"usage":       map[string]any{"input_tokens": 50, "output_tokens": 5},
		})
	}))
	defer mockUpstream.Close()

	tracePath := filepath.Join(t.TempDir(), "llm_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_strip",
		TracePath:      tracePath,
		Upstream:       UpstreamConfig{Protocol: ProtocolAnthropicMessages, BaseURL: mockUpstream.URL},
		ToolStrip: ToolStripConfig{
			Enabled:         true,
			DefaultBuiltins: true,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	reqBody := `{
		"model": "claude-sonnet-4-5",
		"max_tokens": 256,
		"tools": [
			{"type": "web_search_20250305", "name": "web_search"},
			{"type": "web_fetch_20250910", "name": "web_fetch"},
			{"type": "code_interpreter", "name": "code_interpreter"},
			{"name": "bash", "description": "local shell", "input_schema": {"type": "object"}}
		],
		"messages": [{"role": "user", "content": "Search CVE"}]
	}`
	resp := postJSON(t, gwSrv.URL+"/v1/messages", reqBody, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	tools, _ := receivedBody["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "bash" {
		t.Fatalf("expected only 'bash' to survive stripping, got %#v", tools)
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 1 || len(recs[0].StrippedTools) != 3 {
		t.Fatalf("expected 3 stripped tools in trace, got %+v", recs)
	}

	// Also verify OpenAI Chat web_search_options & OpenAI Responses web_search_preview stripping
	ts := NewToolStripper(ToolStripConfig{Enabled: true, DefaultBuiltins: true})
	rawChat := map[string]any{
		"model":              "gpt-4o",
		"web_search_options": map[string]any{"search_context_size": "medium"},
		"tools": []any{
			map[string]any{"type": "web_search_preview"},
			map[string]any{"type": "function", "function": map[string]any{"name": "run_cmd"}},
		},
	}
	stripped := ts.StripRawMap(rawChat)
	if _, stillHas := rawChat["web_search_options"]; stillHas {
		t.Fatalf("expected web_search_options deleted")
	}
	if len(stripped) != 2 {
		t.Fatalf("expected 2 stripped items (web_search_options + web_search_preview), got %v", stripped)
	}
	keptTools := rawChat["tools"].([]any)
	if len(keptTools) != 1 {
		t.Fatalf("expected only run_cmd kept, got %#v", keptTools)
	}
}

func TestRemainingMatrixPairsAndPassThroughIncludeUsage(t *testing.T) {
	// 1) OpenAI Responses -> OpenAI Chat (stream with tool call)
	var sawIncludeUsage bool
	mockChat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if so, ok := body["stream_options"].(map[string]any); ok && so["include_usage"] == true {
			sawIncludeUsage = true
		}
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-rc1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_rc\",\"type\":\"function\",\"function\":{\"name\":\"grep\",\"arguments\":\"{\\\"q\\\":\\\"CVE\\\"}\"}}]},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-rc1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-rc1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[],\"usage\":{\"prompt_tokens\":80,\"completion_tokens\":12}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		f.Flush()
	}))
	defer mockChat.Close()

	gw, err := NewServer(&Config{
		Upstream: UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockChat.URL},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv := httptest.NewServer(gw)
	defer srv.Close()

	// Responses -> Chat streaming
	resp := postJSON(t, srv.URL+"/v1/responses", `{"model":"gpt-5","stream":true,"input":"find CVE"}`, nil)
	evs := collectSSEEvents(t, resp.Body)
	resp.Body.Close()
	joined := ""
	for _, e := range evs {
		joined += e.Event + ":" + e.Data + "\n"
	}
	if !strings.Contains(joined, "response.function_call_arguments.done") || !strings.Contains(joined, "grep") {
		t.Fatalf("expected Responses function_call event from Chat upstream, got:\n%s", joined)
	}

	// OpenAI Chat pass-through streaming must auto-inject stream_options.include_usage=true
	sawIncludeUsage = false
	ptResp := postJSON(t, srv.URL+"/v1/chat/completions", `{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	_, _ = io.ReadAll(ptResp.Body)
	ptResp.Body.Close()
	if !sawIncludeUsage {
		t.Fatalf("expected pass-through OpenAI Chat stream to inject stream_options.include_usage=true")
	}

	// 2) Anthropic -> OpenAI Responses (non-stream + stream)
	mockResponses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_a1\",\"model\":\"gpt-5-codex\"}}\n\n")
			fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_z\",\"name\":\"bash\",\"arguments\":\"\"}}\n\n")
			fmt.Fprint(w, "event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"{\\\"cmd\\\":\\\"id\\\"}\"}\n\n")
			fmt.Fprint(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_z\",\"name\":\"bash\",\"arguments\":\"{\\\"cmd\\\":\\\"id\\\"}\"}}\n\n")
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_a1\",\"model\":\"gpt-5-codex\",\"status\":\"completed\",\"usage\":{\"input_tokens\":150,\"output_tokens\":20}}}\n\n")
			f.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "resp_a_ns",
			"object": "response",
			"status": "completed",
			"model":  "gpt-5-codex",
			"output": []map[string]any{{
				"type":    "message",
				"role":    "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "Hello from Responses"}},
			}},
			"usage": map[string]any{"input_tokens": 90, "output_tokens": 11},
		})
	}))
	defer mockResponses.Close()

	gwAR, err := NewServer(&Config{
		Upstream: UpstreamConfig{Protocol: ProtocolOpenAIResponses, BaseURL: mockResponses.URL},
	})
	if err != nil {
		t.Fatalf("NewServer AR: %v", err)
	}
	srvAR := httptest.NewServer(gwAR)
	defer srvAR.Close()

	rNS := postJSON(t, srvAR.URL+"/v1/messages", `{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`, nil)
	bNS, _ := io.ReadAll(rNS.Body)
	rNS.Body.Close()
	if !strings.Contains(string(bNS), "Hello from Responses") {
		t.Fatalf("expected translated Anthropic text from Responses upstream, got: %s", string(bNS))
	}

	rST := postJSON(t, srvAR.URL+"/v1/messages", `{"model":"claude-sonnet-4-5","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"run id"}]}`, nil)
	evsAR := collectSSEEvents(t, rST.Body)
	rST.Body.Close()
	joinedAR := ""
	for _, e := range evsAR {
		joinedAR += e.Event + ":" + e.Data + "\n"
	}
	if !strings.Contains(joinedAR, `"type":"tool_use"`) || !strings.Contains(joinedAR, `"stop_reason":"tool_use"`) {
		t.Fatalf("expected Anthropic tool_use SSE from Responses upstream, got:\n%s", joinedAR)
	}
}

// ---- 5. Hard Budget Circuit Breaker (turns, tokens, cost, wall_timeout) ----

func TestHardBudgetCircuitBreaker(t *testing.T) {
	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-b",
			"object": "chat.completion",
			"model":  "gpt-5",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     600,
				"completion_tokens": 400,
				"total_tokens":      1000,
			},
		})
	}))
	defer mockOpenAI.Close()

	// 5a) max_turns = 2 + trial ID via API key (`Bearer prism-trial-t_turns`)
	traceTurns := filepath.Join(t.TempDir(), "turns.jsonl")
	gwTurns, _ := NewServer(&Config{
		TracePath: traceTurns,
		Upstream:  UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
		Budget:    BudgetConfig{MaxTurns: 2},
	})
	defer gwTurns.Close()
	srvTurns := httptest.NewServer(gwTurns)
	defer srvTurns.Close()

	hdr := map[string]string{"Authorization": "Bearer prism-trial-t_turns"}
	body := `{"model":"gpt-5","messages":[{"role":"user","content":"turn"}]}`
	for i := 1; i <= 2; i++ {
		r := postJSON(t, srvTurns.URL+"/v1/chat/completions", body, hdr)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("turn %d expected 200, got %d", i, r.StatusCode)
		}
	}
	// Turn 3 must trip max_turns with HTTP 429 in OpenAI error shape
	r3 := postJSON(t, srvTurns.URL+"/v1/chat/completions", body, hdr)
	b3, _ := io.ReadAll(r3.Body)
	r3.Body.Close()
	if r3.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b3), "max_turns") {
		t.Fatalf("expected 429 max_turns, got %d: %s", r3.StatusCode, string(b3))
	}
	recsTurns := readTraceRecords(t, traceTurns)
	if len(recsTurns) != 3 || recsTurns[2].TrialID != "t_turns" || recsTurns[2].BudgetTripped != "max_turns" {
		t.Fatalf("expected budget_tripped=max_turns for t_turns, got %+v", recsTurns)
	}

	// 5b) max_tokens = 900 (first call uses 1000 tokens -> second call rejected)
	traceTok := filepath.Join(t.TempDir(), "tokens.jsonl")
	gwTok, _ := NewServer(&Config{
		TracePath: traceTok,
		Upstream:  UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
		Budget:    BudgetConfig{MaxTokens: 900},
	})
	defer gwTok.Close()
	srvTok := httptest.NewServer(gwTok)
	defer srvTok.Close()

	// Call via Anthropic endpoint to also verify Anthropic native 429 envelope!
	anthBody := `{"model":"gpt-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`
	hdrTrial := map[string]string{"X-Prism-Trial-ID": "t_tok"}
	rt1 := postJSON(t, srvTok.URL+"/v1/messages", anthBody, hdrTrial)
	rt1.Body.Close()
	if rt1.StatusCode != http.StatusOK {
		t.Fatalf("first call expected 200, got %d", rt1.StatusCode)
	}
	rt2 := postJSON(t, srvTok.URL+"/v1/messages", anthBody, hdrTrial)
	bt2, _ := io.ReadAll(rt2.Body)
	rt2.Body.Close()
	if rt2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(bt2), `"type":"error"`) || !strings.Contains(string(bt2), "max_tokens") {
		t.Fatalf("expected Anthropic 429 max_tokens, got %d: %s", rt2.StatusCode, string(bt2))
	}

	// 5c) max_cost_usd = 0.005 (600*2/1M + 400*10/1M = 0.0052 > 0.005 -> second call trips)
	traceCost := filepath.Join(t.TempDir(), "cost.jsonl")
	gwCost, _ := NewServer(&Config{
		TracePath: traceCost,
		Upstream:  UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
		Budget:    BudgetConfig{MaxCostUSD: 0.005},
	})
	defer gwCost.Close()
	srvCost := httptest.NewServer(gwCost)
	defer srvCost.Close()

	rc1 := postJSON(t, srvCost.URL+"/v1/chat/completions", body, map[string]string{"X-Prism-Trial-ID": "t_cost"})
	rc1.Body.Close()
	rc2 := postJSON(t, srvCost.URL+"/v1/chat/completions", body, map[string]string{"X-Prism-Trial-ID": "t_cost"})
	bc2, _ := io.ReadAll(rc2.Body)
	rc2.Body.Close()
	if rc2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(bc2), "max_cost_usd") {
		t.Fatalf("expected 429 max_cost_usd, got %d: %s", rc2.StatusCode, string(bc2))
	}

	// Verify /metrics reports trial summary accurately
	mResp, err := http.Get(srvCost.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer mResp.Body.Close()
	var metrics struct {
		Trials map[string]TrialBudgetSnapshot `json:"trials"`
	}
	_ = json.NewDecoder(mResp.Body).Decode(&metrics)
	snap := metrics.Trials["t_cost"]
	if snap.TotalTokens != 1000 || snap.BudgetTripped != "max_cost_usd" || snap.RejectedRequests != 1 {
		t.Fatalf("unexpected /metrics snapshot: %+v", snap)
	}

	// 5d) wall_timeout_sec with synthetic clock
	baseTime := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	bt := NewBudgetTracker(BudgetConfig{WallTimeoutSec: 60})
	bt.nowFn = func() time.Time { return baseTime }
	if _, trip, _ := bt.CheckAndBegin("t_wall", false); trip != "" {
		t.Fatalf("expected initial request allowed, got %s", trip)
	}
	bt.nowFn = func() time.Time { return baseTime.Add(61 * time.Second) }
	if _, trip, _ := bt.CheckAndBegin("t_wall", false); trip != "wall_timeout_sec" {
		t.Fatalf("expected wall_timeout_sec trip, got %q", trip)
	}
}

// ---- 6. Fault Injection (429, 502, latency, stream_truncate) ---------------

func TestFaultInjection(t *testing.T) {
	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			for i := 1; i <= 5; i++ {
				fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-f\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk%d \"},\"finish_reason\":null}]}\n\n", i)
				f.Flush()
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			f.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-ok",
			"object":  "chat.completion",
			"model":   "gpt-5",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
		})
	}))
	defer mockOpenAI.Close()

	tracePath := filepath.Join(t.TempDir(), "faults.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_fault",
		TracePath:      tracePath,
		Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
		FaultInjection: FaultInjectionConfig{
			Enabled: true,
			Seed:    42,
			Rules: []FaultRule{
				{Type: "http_429", OnTurns: []int{1}, RetryAfterSec: 7},
				{Type: "http_502", OnTurns: []int{2}},
				{Type: "latency", OnTurns: []int{3}, LatencyMs: 40},
				{Type: "stream_truncate", OnTurns: []int{4}, TruncateAfterEvents: 2},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	reqBody := `{"model":"gpt-5","messages":[{"role":"user","content":"ping"}]}`

	// Turn 1: 429 + Retry-After: 7
	r1 := postJSON(t, gwSrv.URL+"/v1/chat/completions", reqBody, nil)
	r1.Body.Close()
	if r1.StatusCode != http.StatusTooManyRequests || r1.Header.Get("Retry-After") != "7" {
		t.Fatalf("turn 1 expected 429 Retry-After=7, got %d (%q)", r1.StatusCode, r1.Header.Get("Retry-After"))
	}

	// Turn 2: 502
	r2 := postJSON(t, gwSrv.URL+"/v1/chat/completions", reqBody, nil)
	r2.Body.Close()
	if r2.StatusCode != http.StatusBadGateway {
		t.Fatalf("turn 2 expected 502, got %d", r2.StatusCode)
	}

	// Turn 3: 40ms artificial latency + 200 OK
	t0 := time.Now()
	r3 := postJSON(t, gwSrv.URL+"/v1/chat/completions", reqBody, nil)
	r3.Body.Close()
	if r3.StatusCode != http.StatusOK || time.Since(t0) < 35*time.Millisecond {
		t.Fatalf("turn 3 expected >=35ms latency + 200, got status=%d dur=%v", r3.StatusCode, time.Since(t0))
	}

	// Turn 4: stream truncated after 2 events (out of 6)
	streamBody := `{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"stream"}]}`
	r4 := postJSON(t, gwSrv.URL+"/v1/chat/completions", streamBody, nil)
	evs := collectSSEEvents(t, r4.Body)
	r4.Body.Close()
	if len(evs) != 2 {
		t.Fatalf("turn 4 expected truncated stream with 2 events, got %d", len(evs))
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 4 || !strings.Contains(recs[3].Error, "stream truncated") {
		t.Fatalf("expected 4 fault traces with stream truncated error, got %+v", recs)
	}
}

// ---- 7. llm_trace.jsonl Full Schema, Concurrency & Ops Endpoints -----------

func TestTraceSchemaConcurrencyAndOpsEndpoints(t *testing.T) {
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-c",
			"object":  "chat.completion",
			"model":   "gpt-5-codex",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 20},
		})
	}))
	defer mockUpstream.Close()

	// Write a YAML config and test LoadConfig end-to-end
	tmpDir := t.TempDir()
	tracePath := filepath.Join(tmpDir, "{trial_id}", "llm_trace.jsonl")
	cfgYAML := fmt.Sprintf(`
listen_addr: "127.0.0.1:0"
default_trial_id: "tr_yaml"
trace_path: %q
upstream:
  protocol: "openai_chat"
  base_url: %q
  model: "gpt-5-codex"
models:
  - id: "gpt-5-codex"
    owned_by: "openai"
`, tracePath, mockUpstream.URL)
	cfgFile := filepath.Join(tmpDir, "gateway.yaml")
	if err := os.WriteFile(cfgFile, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := LoadConfig(cfgFile)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	gw, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// Check /healthz and /v1/models
	hz, err := http.Get(gwSrv.URL + "/healthz")
	if err != nil || hz.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz failed: err=%v status=%v", err, hz)
	}
	hz.Body.Close()

	md, err := http.Get(gwSrv.URL + "/v1/models")
	if err != nil || md.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models failed: err=%v", err)
	}
	mdBytes, _ := io.ReadAll(md.Body)
	md.Body.Close()
	if !strings.Contains(string(mdBytes), `"gpt-5-codex"`) {
		t.Fatalf("expected gpt-5-codex in /v1/models, got %s", string(mdBytes))
	}

	// Fire 12 concurrent requests to verify thread-safe JSONL writes & monotonic seq
	const N = 12
	var wg sync.WaitGroup
	wg.Add(N)
	for i := 0; i < N; i++ {
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"model":"gpt-5-codex","messages":[{"role":"user","content":"req %d"}]}`, idx)
			resp := postJSON(t, gwSrv.URL+"/v1/chat/completions", body, nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent req %d failed: %d", idx, resp.StatusCode)
			}
		}(i)
	}
	wg.Wait()

	// Verify exact JSONL keys per docs/contracts.md Section 2.4
	resolvedTrace := filepath.Join(tmpDir, "tr_yaml", "llm_trace.jsonl")
	rawLines, err := os.ReadFile(resolvedTrace)
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(rawLines), []byte("\n"))
	if len(lines) != N {
		t.Fatalf("expected %d JSONL lines, got %d", N, len(lines))
	}

	requiredKeys := []string{
		"seq", "ts", "trial_id", "stream", "turn", "request_id",
		"client_protocol", "upstream_protocol", "model", "upstream_model",
		"is_auxiliary", "prompt_mutations", "stripped_tools",
		"ttft_ms", "duration_ms", "input_tokens", "output_tokens", "cached_tokens",
		"cost_usd", "stop_reason", "status_code", "budget_tripped",
		"request_preview", "response_preview", "tool_calls", "error",
	}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			t.Fatalf("line %d invalid JSON: %v", i, err)
		}
		for _, k := range requiredKeys {
			if _, ok := obj[k]; !ok {
				t.Errorf("line %d missing required contract field %q", i, k)
			}
		}
		if obj["stream"] != "llm" {
			t.Errorf("line %d expected stream=llm, got %v", i, obj["stream"])
		}
		if int(obj["seq"].(float64)) != i+1 {
			t.Errorf("line %d expected monotonic seq=%d, got %v", i, i+1, obj["seq"])
		}
	}
}

// ---- 8. Native Currency Pricing, 5m/1h Cache Writes, & Long-Context Tiers --

func TestNativeCurrencyCNYZeroFXConversion(t *testing.T) {
	pricing := map[string]ModelPricing{
		"glm-5-cn": {
			Currency:   "CNY",
			PerTokens:  1_000_000,
			Input:      4.0,
			Output:     16.0,
			CacheRead:  0.8,
			CacheWrite: 5.0,
		},
	}

	u := Usage{
		UncachedInput: 500_000, // 2.0 CNY
		CacheRead:     500_000, // 0.4 CNY
		CacheWrite:    200_000, // 1.0 CNY
		Output:        250_000, // 4.0 CNY
	}
	cost, cur := EstimateCost("glm-5-cn", "glm-5-cn", u, pricing)
	if cur != "CNY" {
		t.Fatalf("expected currency=CNY, got %q", cur)
	}
	if math.Abs(cost-7.4) > 1e-6 {
		t.Fatalf("expected native CNY cost 7.4, got %.6f", cost)
	}
	// EstimateCostUSD must NOT fake-convert CNY to USD
	if usd := EstimateCostUSD("glm-5-cn", "glm-5-cn", u, pricing); usd != 0 {
		t.Fatalf("expected EstimateCostUSD=0 for CNY model (no FX conversion), got %.6f", usd)
	}

	// Verify end-to-end trace + budget snapshot records native CNY with zero FX conversion
	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-cny",
			"model": "glm-5-cn",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     1_000_000,
				"completion_tokens": 250_000,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 500_000,
				},
			},
		})
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "cny_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_cny",
		TracePath:      tracePath,
		Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockUp.URL},
		Pricing:        pricing,
		Budget:         BudgetConfig{MaxCost: 10.0},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	resp := postJSON(t, gwSrv.URL+"/v1/chat/completions", `{"model":"glm-5-cn","messages":[{"role":"user","content":"hi"}]}`, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// 500k uncached (2.0) + 500k cache_read (0.4) + 250k output (4.0) = 6.4 CNY
	recs := readTraceRecords(t, tracePath)
	if len(recs) != 1 || recs[0].Currency != "CNY" || math.Abs(recs[0].CostNative-6.4) > 1e-6 || recs[0].CostUSD != 0 {
		t.Fatalf("unexpected CNY trace record: %+v", recs)
	}
	snap := gw.Budget().Snapshots()["tr_cny"]
	if snap.Currency != "CNY" || math.Abs(snap.CostNative-6.4) > 1e-6 || snap.CostUSD != 0 {
		t.Fatalf("unexpected CNY budget snapshot: %+v", snap)
	}
}

func TestCacheReadWrite5mAnd1hBilling(t *testing.T) {
	pricing := map[string]ModelPricing{
		"claude-sonnet-4-5": {
			Currency:     "USD",
			PerTokens:    1_000_000,
			Input:        3.0,
			Output:       15.0,
			CacheRead:    0.30,
			CacheWrite:   3.75,
			CacheWrite1h: 6.00,
		},
	}

	// Verify Anthropic wire parsing of ephemeral_5m_input_tokens vs ephemeral_1h_input_tokens
	body := []byte(`{
		"id": "msg_cache_1h",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"stop_reason": "end_turn",
		"content": [{"type": "text", "text": "ok"}],
		"usage": {
			"input_tokens": 100000,
			"output_tokens": 100000,
			"cache_read_input_tokens": 500000,
			"cache_creation_input_tokens": 300000,
			"cache_creation": {
				"ephemeral_5m_input_tokens": 200000,
				"ephemeral_1h_input_tokens": 100000
			}
		}
	}`)
	res, err := parseAnthropicResponse(body)
	if err != nil {
		t.Fatalf("parseAnthropicResponse: %v", err)
	}
	if res.Usage.CacheWrite != 200_000 || res.Usage.CacheWrite1h != 100_000 || res.Usage.TotalInput() != 900_000 {
		t.Fatalf("unexpected parsed Anthropic cache usage: %+v", res.Usage)
	}

	// Expected cost:
	// uncached: 0.1M * 3.00 = 0.30
	// cache_read: 0.5M * 0.30 = 0.15
	// cache_write (5m): 0.2M * 3.75 = 0.75
	// cache_write_1h: 0.1M * 6.00 = 0.60
	// output: 0.1M * 15.00 = 1.50
	// total = 3.30 USD
	cost, cur := EstimateCost("claude-sonnet-4-5", "claude-sonnet-4-5", res.Usage, pricing)
	if cur != "USD" || math.Abs(cost-3.30) > 1e-6 {
		t.Fatalf("expected 3.30 USD, got %.6f %s", cost, cur)
	}

	// Verify CacheWrite1h falls back to CacheWrite when omitted (0)
	pricingNo1h := map[string]ModelPricing{
		"claude-sonnet-4-5": {
			Currency:   "USD",
			Input:      3.0,
			Output:     15.0,
			CacheRead:  0.30,
			CacheWrite: 3.75,
		},
	}
	// With 1h fallback to 3.75: 0.30 + 0.15 + 0.75 + 0.375 + 1.50 = 3.075 USD
	costFb, _ := EstimateCost("claude-sonnet-4-5", "claude-sonnet-4-5", res.Usage, pricingNo1h)
	if math.Abs(costFb-3.075) > 1e-6 {
		t.Fatalf("expected 3.075 USD with CacheWrite1h fallback, got %.6f", costFb)
	}
}

func TestLongContextTierStepUpPricing(t *testing.T) {
	pricing := map[string]ModelPricing{
		"claude-sonnet-long": {
			Currency:     "USD",
			PerTokens:    1_000_000,
			Input:        3.0,
			Output:       15.0,
			CacheRead:    0.30,
			CacheWrite:   3.75,
			CacheWrite1h: 6.00,
			// Intentionally unsorted to verify Normalize sorts ascending by Above
			Tiers: []PriceTier{
				{Above: 500_000, Input: 9.0, Output: 30.0, CacheRead: 0.90, CacheWrite: 11.25, CacheWrite1h: 18.0},
				{Above: 200_000, Input: 6.0, Output: 22.5, CacheRead: 0.60, CacheWrite: 7.50, CacheWrite1h: 12.0},
			},
		},
	}

	// 1. At threshold (total input == 200,000 -> NOT > 200,000): base tier applies
	uBase := Usage{UncachedInput: 100_000, CacheRead: 100_000, Output: 100_000}
	// 0.1*3.0 + 0.1*0.30 + 0.1*15.0 = 0.30 + 0.03 + 1.50 = 1.83
	cBase, cur := EstimateCost("claude-sonnet-long", "", uBase, pricing)
	if cur != "USD" || math.Abs(cBase-1.83) > 1e-6 {
		t.Fatalf("below/at threshold expected 1.83 USD, got %.6f %s", cBase, cur)
	}

	// 2. Above 200k tier (total input == 250,000): whole request billed at tier 1 (6.0 / 22.5 / 0.60)
	uTier1 := Usage{UncachedInput: 150_000, CacheRead: 100_000, Output: 100_000}
	// 0.15*6.0 + 0.10*0.60 + 0.10*22.5 = 0.90 + 0.06 + 2.25 = 3.21
	cTier1, _ := EstimateCost("claude-sonnet-long", "", uTier1, pricing)
	if math.Abs(cTier1-3.21) > 1e-6 {
		t.Fatalf("above 200k tier expected 3.21 USD, got %.6f", cTier1)
	}

	// 3. Above 500k tier (total input == 600,000 including CacheWrite1h): whole request billed at tier 2
	uTier2 := Usage{UncachedInput: 200_000, CacheRead: 200_000, CacheWrite: 100_000, CacheWrite1h: 100_000, Output: 100_000}
	// 0.2*9.0 + 0.2*0.9 + 0.1*11.25 + 0.1*18.0 + 0.1*30.0 = 1.8 + 0.18 + 1.125 + 1.8 + 3.0 = 7.905
	cTier2, _ := EstimateCost("claude-sonnet-long", "", uTier2, pricing)
	if math.Abs(cTier2-7.905) > 1e-6 {
		t.Fatalf("above 500k tier expected 7.905 USD, got %.6f", cTier2)
	}
}

func TestTokenAccountingBillableVsTotal(t *testing.T) {
	// Usage with 1000 uncached + 9000 cached read + 500 output:
	// - total = 10,500 tokens
	// - billable = (10,000 - 9,000) + 500 = 1,500 tokens
	u := Usage{UncachedInput: 1000, CacheRead: 9000, Output: 500}

	btTotal := NewBudgetTracker(BudgetConfig{MaxTokens: 5000, TokenAccounting: "total"})
	btTotal.RecordUsageNative("tr_1", u, 0.01, "USD")
	if _, reason, _ := btTotal.CheckAndBegin("tr_1", false); reason != "max_tokens" {
		t.Fatalf("expected total accounting to trip max_tokens at 10500 >= 5000, got %q", reason)
	}

	btBillable := NewBudgetTracker(BudgetConfig{MaxTokens: 5000, TokenAccounting: "billable"})
	btBillable.RecordUsageNative("tr_2", u, 0.01, "USD")
	if _, reason, _ := btBillable.CheckAndBegin("tr_2", false); reason != "" {
		t.Fatalf("expected billable accounting (1500 < 5000) NOT to trip, got %q", reason)
	}
	// Add 4000 more uncached -> billable = 5500 >= 5000 -> must trip!
	btBillable.RecordUsageNative("tr_2", Usage{UncachedInput: 4000}, 0.01, "USD")
	if _, reason, _ := btBillable.CheckAndBegin("tr_2", false); reason != "max_tokens" {
		t.Fatalf("expected billable accounting (5500 >= 5000) to trip max_tokens, got %q", reason)
	}
}

func TestZeroBudgetIsStrictlyUnlimited(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	bt := NewBudgetTracker(BudgetConfig{
		MaxTurns:       0,
		MaxTokens:      0,
		MaxCost:        0,
		MaxCostUSD:     0,
		WallTimeoutSec: 0,
	})
	bt.nowFn = func() time.Time { return now }

	for i := 0; i < 200; i++ {
		now = now.Add(time.Hour)
		if _, reason, msg := bt.CheckAndBegin("tr_unlim", false); reason != "" {
			t.Fatalf("all-zero budget must never trip (iter %d): %s %s", i, reason, msg)
		}
		bt.RecordUsageNative("tr_unlim", Usage{UncachedInput: 1_000_000, Output: 500_000}, 500.0, "USD")
	}
}

func TestLosslessRawTraceCacheWriteReasoningAndTPS(t *testing.T) {
	// 1. OpenAI Chat upstream with completion_tokens_details.reasoning_tokens
	mockChat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-reason",
			"model": "o3",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "solved"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     1000,
				"completion_tokens": 500,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 200,
				},
				"completion_tokens_details": map[string]any{
					"reasoning_tokens": 320,
				},
			},
		})
	}))
	defer mockChat.Close()

	// 2. Anthropic upstream with cache_creation (5m + 1h)
	mockAnth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_cw",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-5",
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": "hello"}},
			"usage": map[string]any{
				"input_tokens":                1000,
				"output_tokens":               250,
				"cache_read_input_tokens":     400,
				"cache_creation_input_tokens": 900,
				"cache_creation": map[string]any{
					"ephemeral_5m_input_tokens": 600,
					"ephemeral_1h_input_tokens": 300,
				},
			},
		})
	}))
	defer mockAnth.Close()

	tracePath := filepath.Join(t.TempDir(), "lossless_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_lossless",
		TracePath:      tracePath,
		Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockChat.URL},
		Routes: map[string]UpstreamConfig{
			"claude-sonnet-4-5": {Protocol: ProtocolAnthropicMessages, BaseURL: mockAnth.URL},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	resp1 := postJSON(t, gwSrv.URL+"/v1/chat/completions", `{"model":"o3","messages":[{"role":"user","content":"solve"}]}`, nil)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("o3 status=%d", resp1.StatusCode)
	}
	resp2 := postJSON(t, gwSrv.URL+"/v1/messages", `{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`, nil)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("claude status=%d", resp2.StatusCode)
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 2 {
		t.Fatalf("expected 2 trace records, got %d", len(recs))
	}
	if recs[0].ReasoningTokens != 320 || recs[0].CachedTokens != 200 || recs[0].TPS <= 0 {
		t.Fatalf("expected reasoning_tokens=320, cached=200, tps>0 on rec0, got %+v", recs[0])
	}
	if recs[1].CacheWriteTokens != 600 || recs[1].CacheWrite1hTokens != 300 || recs[1].CachedTokens != 400 || recs[1].TPS <= 0 {
		t.Fatalf("expected cache_write_tokens=600, cache_write_1h_tokens=300, cached=400, tps>0 on rec1, got %+v", recs[1])
	}
}

func TestConcurrencyLanesFIFOCapCancelAndUnlimited(t *testing.T) {
	lanes := NewConcurrencyLanes()
	ctx := context.Background()

	// 1. limit == 0 is strictly unlimited
	q0, rel0, err := lanes.Acquire(ctx, "unlim", 0)
	if err != nil || q0 != 0 {
		t.Fatalf("unlimited acquire failed: q=%d err=%v", q0, err)
	}
	rel0()

	// 2. Strict FIFO ordering + cancelled waiter cleanly leaves queue
	_, rel1, err := lanes.Acquire(ctx, "m1", 1)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	var orderMu sync.Mutex
	var order []int
	record := func(id int) {
		orderMu.Lock()
		order = append(order, id)
		orderMu.Unlock()
	}

	var wg sync.WaitGroup
	// Waiter 2
	wg.Add(1)
	go func() {
		defer wg.Done()
		q, rel, err := lanes.Acquire(ctx, "m1", 1)
		if err != nil || q <= 0 {
			t.Errorf("waiter 2: q=%d err=%v", q, err)
			return
		}
		record(2)
		time.Sleep(15 * time.Millisecond)
		rel()
	}()
	// Wait until waiter 2 is queued
	for lanes.Queued("m1") < 1 {
		time.Sleep(2 * time.Millisecond)
	}

	// Waiter 3 (cancels while queued)
	ctx3, cancel3 := context.WithCancel(ctx)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, _, err := lanes.Acquire(ctx3, "m1", 1); err == nil {
			t.Errorf("expected waiter 3 to be cancelled")
		}
	}()
	for lanes.Queued("m1") < 2 {
		time.Sleep(2 * time.Millisecond)
	}

	// Waiter 4 (queued behind waiter 3)
	wg.Add(1)
	go func() {
		defer wg.Done()
		q, rel, err := lanes.Acquire(ctx, "m1", 1)
		if err != nil || q <= 0 {
			t.Errorf("waiter 4: q=%d err=%v", q, err)
			return
		}
		record(4)
		rel()
	}()
	for lanes.Queued("m1") < 3 {
		time.Sleep(2 * time.Millisecond)
	}

	// Snapshot should show busy=1, limit=1, queued=3
	snap := lanes.Snapshot()
	if len(snap) != 1 || snap[0].ModelKey != "m1" || snap[0].Busy != 1 || snap[0].Limit != 1 || snap[0].Queued != 3 {
		t.Fatalf("unexpected lane snapshot: %+v", snap)
	}

	// Cancel waiter 3 before releasing slot 1
	cancel3()
	for lanes.Queued("m1") != 2 {
		time.Sleep(2 * time.Millisecond)
	}

	time.Sleep(10 * time.Millisecond)
	rel1()
	wg.Wait()

	if len(order) != 2 || order[0] != 2 || order[1] != 4 {
		t.Fatalf("expected strict FIFO order [2 4], got %v", order)
	}
	if lanes.InFlight("m1") != 0 || lanes.Queued("m1") != 0 || len(lanes.Snapshot()) != 0 {
		t.Fatalf("expected clean zero state after completion: inFlight=%d queued=%d snap=%+v", lanes.InFlight("m1"), lanes.Queued("m1"), lanes.Snapshot())
	}

	// 3. Stress test: 16 concurrent acquires with limit=3 -> maxObservedInFlight <= 3
	var activeMu sync.Mutex
	active, maxActive := 0, 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, rel, err := lanes.Acquire(ctx, "stress", 3)
			if err != nil {
				t.Errorf("stress acquire: %v", err)
				return
			}
			activeMu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			activeMu.Unlock()

			time.Sleep(12 * time.Millisecond)

			activeMu.Lock()
			active--
			activeMu.Unlock()
			rel()
		}()
	}
	wg.Wait()
	if maxActive > 3 || maxActive == 0 {
		t.Fatalf("expected 1 <= maxActive <= 3, got %d", maxActive)
	}
}

func TestGatewayMaxConcurrencyStreamingAndQueuedMsTrace(t *testing.T) {
	var inFlightMu sync.Mutex
	inFlight, maxInFlight := 0, 0

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inFlightMu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		inFlightMu.Unlock()
		defer func() {
			inFlightMu.Lock()
			inFlight--
			inFlightMu.Unlock()
		}()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"cmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m-capped\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"OK\"},\"finish_reason\":null}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(40 * time.Millisecond)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"cmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m-capped\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "conc_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_conc",
		TracePath:      tracePath,
		Upstream: UpstreamConfig{
			Protocol:       ProtocolOpenAIChat,
			BaseURL:        mockUp.URL,
			Model:          "m-capped",
			MaxConcurrency: 1,
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := postJSON(t, gwSrv.URL+"/v1/chat/completions", `{"model":"m-capped","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("expected 200, got %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()

	if maxInFlight != 1 {
		t.Fatalf("expected upstream max in-flight == 1 under max_concurrency=1, got %d", maxInFlight)
	}
	recs := readTraceRecords(t, tracePath)
	if len(recs) != 3 {
		t.Fatalf("expected 3 trace records, got %d", len(recs))
	}
	queuedCount := 0
	for _, r := range recs {
		if r.QueuedMs > 0 {
			queuedCount++
		}
	}
	if queuedCount < 2 {
		t.Fatalf("expected >=2 queued turns with queued_ms>0, got %d (%+v)", queuedCount, recs)
	}
}

func TestDiscoverModelsAndProbeProtocols(t *testing.T) {
	mockProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			// Require Anthropic x-api-key header to verify Bearer -> x-api-key fallback!
			if r.Header.Get("x-api-key") != "secret-key" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"use x-api-key"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-r1","owned_by":"deepseek","display_name":"DeepSeek R1"},{"id":"gpt-5","owned_by":"openai"}]}`))

		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek-r1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")

		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"thinking\"}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n")
			_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":10,\"output_tokens_details\":{\"reasoning_tokens\":6}}}}\n\n")

		case "/v1/messages":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"anthropic endpoint not enabled"}}`))

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockProvider.Close()

	// 1. DiscoverModels with Anthropic auth fallback
	disc := DiscoverModels(context.Background(), mockProvider.Client(), DiscoverModelsRequest{
		BaseURL: mockProvider.URL + "/v1",
		APIKey:  "secret-key",
	})
	if !disc.OK || len(disc.Models) != 2 || disc.Models[0].ID != "deepseek-r1" {
		t.Fatalf("unexpected discover result: %+v", disc)
	}

	// 2. ProbeProtocols auto across all 3 protocols in parallel
	probe := ProbeProtocols(context.Background(), mockProvider.Client(), ProbeRequest{
		BaseURL:       mockProvider.URL + "/v1",
		APIKey:        "secret-key",
		UpstreamModel: "deepseek-r1",
		Protocol:      "auto",
	})
	if !probe.OK || probe.RecommendedProtocol != "openai_chat" {
		t.Fatalf("unexpected probe summary: %+v", probe)
	}
	if len(probe.SupportedProtocols) != 2 || probe.SupportedProtocols[0] != "openai_chat" || probe.SupportedProtocols[1] != "openai_responses" {
		t.Fatalf("unexpected supported protocols: %+v", probe.SupportedProtocols)
	}
	if len(probe.Results) != 3 {
		t.Fatalf("expected 3 protocol probe results, got %d", len(probe.Results))
	}
	if !probe.Results[0].Supported || probe.Results[0].TTFTMS <= 0 {
		t.Fatalf("expected openai_chat supported with ttft>0: %+v", probe.Results[0])
	}
	if !probe.Results[1].Supported || !probe.Results[1].HasReasoning {
		t.Fatalf("expected openai_responses supported with has_reasoning=true: %+v", probe.Results[1])
	}
	if probe.Results[2].Supported || probe.Results[2].StatusCode != http.StatusNotFound {
		t.Fatalf("expected anthropic_messages unsupported 404: %+v", probe.Results[2])
	}
}

func TestLosslessFullRequestResponseAndToolCallsInTrace(t *testing.T) {
	longSystem := strings.Repeat("SYSTEM_PROMPT_SEGMENT_", 300)            // ~6600 chars
	longToolResult := strings.Repeat("TOOL_STDOUT_LINE_0123456789\n", 160) // ~4480 chars
	longArgsVal := strings.Repeat("ARG_PAYLOAD_", 260)                     // ~3120 chars
	longAssistantText := strings.Repeat("ASSISTANT_EXPLANATION_", 120)     // ~2640 chars
	fullArgsJSON, _ := json.Marshal(map[string]any{"script": longArgsVal})

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-lossless",
			"model": "gpt-5",
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": longAssistantText,
					"tool_calls": []map[string]any{{
						"id":   "call_big_1",
						"type": "function",
						"function": map[string]any{
							"name":      "run_shell",
							"arguments": string(fullArgsJSON),
						},
					}},
				},
				"finish_reason": "tool_calls",
			}},
			"usage": map[string]any{"prompt_tokens": 2500, "completion_tokens": 900},
		})
	}))
	defer mockUp.Close()

	tracePath := filepath.Join(t.TempDir(), "full_lossless_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_full_lossless",
		TracePath:      tracePath,
		Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockUp.URL, Model: "gpt-5"},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	reqBody, _ := json.Marshal(map[string]any{
		"model": "gpt-5",
		"messages": []map[string]any{
			{"role": "system", "content": longSystem},
			{"role": "user", "content": "Inspect the binary"},
			{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"id":   "call_prev",
					"type": "function",
					"function": map[string]any{
						"name":      "run_shell",
						"arguments": `{"cmd":"strings /workspace/vault"}`,
					},
				}},
			},
			{"role": "tool", "tool_call_id": "call_prev", "name": "run_shell", "content": longToolResult},
		},
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":        "run_shell",
				"description": "Execute a shell command in sandbox",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"script": map[string]any{"type": "string"},
					},
					"required": []string{"script"},
				},
			},
		}},
	})

	resp := postJSON(t, gwSrv.URL+"/v1/chat/completions", string(reqBody), nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	recs := readTraceRecords(t, tracePath)
	if len(recs) != 1 {
		t.Fatalf("expected 1 trace record, got %d", len(recs))
	}
	rec := recs[0]

	// 1. Compact previews remain bounded (~512 chars)
	if sysPrev, _ := rec.RequestPreview["system_preview"].(string); !strings.HasSuffix(sysPrev, "...") {
		t.Fatalf("expected bounded RequestPreview.system_preview, got len=%d", len(sysPrev))
	}
	// 2. Lossless Request preserves full 6,600-char system prompt, 4,480-char tool_result, and full tools[] schema
	if rec.Request == nil {
		t.Fatalf("expected non-nil lossless rec.Request")
	}
	if gotSys, _ := rec.Request["system"].(string); gotSys != longSystem {
		t.Fatalf("system prompt truncated/mismatched: got len=%d want len=%d", len(gotSys), len(longSystem))
	}
	msgs, _ := rec.Request["messages"].([]any)
	foundFullToolResult := false
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		parts, _ := mm["parts"].([]any)
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm["kind"] == "tool_result" && pm["content"] == longToolResult {
				foundFullToolResult = true
			}
		}
	}
	if !foundFullToolResult {
		t.Fatalf("expected untruncated 4480-char tool_result in rec.Request.messages")
	}
	tools, _ := rec.Request["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 full tool schema in rec.Request.tools, got %v", rec.Request["tools"])
	}
	tool0, _ := tools[0].(map[string]any)
	if tool0["name"] != "run_shell" || tool0["parameters"] == nil {
		t.Fatalf("expected full tool schema with parameters, got %+v", tool0)
	}

	// 3. Lossless Response & ToolCallTrace.Arguments preserve full untruncated assistant text & 3,120-char args
	if rec.Response == nil || rec.Response["text"] != longAssistantText {
		t.Fatalf("expected untruncated assistant text in rec.Response, got len=%d", len(fmt.Sprint(rec.Response["text"])))
	}
	if len(rec.ToolCalls) != 1 || rec.ToolCalls[0].Arguments != string(fullArgsJSON) {
		t.Fatalf("expected full untruncated ToolCallTrace.Arguments (len=%d), got %+v", len(fullArgsJSON), rec.ToolCalls)
	}
	if !strings.HasSuffix(rec.ToolCalls[0].ArgumentsPreview, "...") {
		t.Fatalf("expected compact ArgumentsPreview with ellipsis")
	}
}

func TestColdSwapCumulativeBudgetEnforcement(t *testing.T) {
	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Per-request usage: 600 input (400 cached + 200 uncached) + 400 output = 1000 total, 600 billable.
		// Cost on gpt-5 (Input=2/1M, CacheRead=0.50/1M, Output=10/1M):
		//   200*2/1M + 400*0.50/1M + 400*10/1M = 0.0004 + 0.0002 + 0.0040 = 0.0046 USD.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-slice2",
			"object": "chat.completion",
			"model":  "gpt-5",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     600,
				"completion_tokens": 400,
				"total_tokens":      1000,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 400,
				},
			},
		})
	}))
	defer mockOpenAI.Close()

	chatBody := `{"model":"gpt-5","messages":[{"role":"user","content":"resume slice 2"}]}`

	t.Run("max_turns_trips_at_exact_cumulative_ceiling", func(t *testing.T) {
		// Slice #1 used 3 of 5 turns; Slice #2 gets turns 4 & 5, then turn 6 rejects with 429 max_turns.
		tracePath := filepath.Join(t.TempDir(), "turns_slice2.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_swap_turns",
			TracePath:      tracePath,
			Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
			Budget: BudgetConfig{
				MaxTurns:     5,
				InitialTurns: 3,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		srv := httptest.NewServer(gw)
		defer srv.Close()

		for _, wantTurn := range []int{4, 5} {
			resp := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("slice #2 turn %d: expected 200, got %d", wantTurn, resp.StatusCode)
			}
		}

		rejected := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		body, _ := io.ReadAll(rejected.Body)
		rejected.Body.Close()
		if rejected.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "max_turns") {
			t.Fatalf("expected 429 max_turns at exact ceiling 5, got %d: %s", rejected.StatusCode, string(body))
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 3 || recs[0].Turn != 4 || recs[1].Turn != 5 || recs[2].BudgetTripped != "max_turns" {
			t.Fatalf("unexpected slice #2 turn trace records: %+v", recs)
		}
	})

	t.Run("max_tokens_total_trips_at_exact_cumulative_ceiling", func(t *testing.T) {
		// Slice #1 used 8,000 input (6,000 cached) + 1,000 output = 9,000 total tokens.
		// Ceiling is 10,000: 1st request on Slice #2 (+1,000 total = 10,000) succeeds; 2nd rejects with 429 max_tokens.
		tracePath := filepath.Join(t.TempDir(), "tokens_total_slice2.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_swap_tok_total",
			TracePath:      tracePath,
			Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
			Budget: BudgetConfig{
				MaxTokens:           10000,
				TokenAccounting:     "total",
				InitialInputTokens:  8000,
				InitialOutputTokens: 1000,
				InitialCachedTokens: 6000,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		srv := httptest.NewServer(gw)
		defer srv.Close()

		r1 := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		r1.Body.Close()
		if r1.StatusCode != http.StatusOK {
			t.Fatalf("slice #2 req 1 (9000 < 10000): expected 200, got %d", r1.StatusCode)
		}

		r2 := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		b2, _ := io.ReadAll(r2.Body)
		r2.Body.Close()
		if r2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b2), "max_tokens") {
			t.Fatalf("expected 429 max_tokens at exact total ceiling 10000, got %d: %s", r2.StatusCode, string(b2))
		}
	})

	t.Run("max_tokens_billable_ignores_cached_and_trips_at_exact_ceiling", func(t *testing.T) {
		// Slice #1 used 8,000 input (6,000 cached -> 2,000 uncached) + 400 output = 2,400 billable (8,400 total).
		// Ceiling is 3,000 billable:
		// - Total tokens (8,400) already exceed 3,000, but billable (2,400) < 3,000 so req 1 MUST be allowed.
		// - Req 1 adds 600 billable (200 uncached + 400 output) -> cumulative billable = 3,000 (exact ceiling).
		// - Req 2 MUST trip max_tokens!
		tracePath := filepath.Join(t.TempDir(), "tokens_billable_slice2.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_swap_tok_billable",
			TracePath:      tracePath,
			Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
			Budget: BudgetConfig{
				MaxTokens:           3000,
				TokenAccounting:     "billable",
				InitialInputTokens:  8000,
				InitialOutputTokens: 400,
				InitialCachedTokens: 6000,
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		srv := httptest.NewServer(gw)
		defer srv.Close()

		r1 := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		r1.Body.Close()
		if r1.StatusCode != http.StatusOK {
			t.Fatalf("slice #2 req 1 (2400 billable < 3000): expected 200, got %d", r1.StatusCode)
		}

		r2 := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		b2, _ := io.ReadAll(r2.Body)
		r2.Body.Close()
		if r2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b2), "max_tokens") {
			t.Fatalf("expected 429 max_tokens at exact billable ceiling 3000, got %d: %s", r2.StatusCode, string(b2))
		}

		// Also verify NewBudgetTracker directly stays below ceiling until exact uncached+output threshold.
		bt := NewBudgetTracker(BudgetConfig{
			MaxTokens:           3000,
			TokenAccounting:     "billable",
			InitialInputTokens:  8000,
			InitialCachedTokens: 6000,
			InitialOutputTokens: 400,
		})
		if _, reason, _ := bt.CheckAndBegin("tr_bt", false); reason != "" {
			t.Fatalf("expected initial 2400 billable allowed, got %q", reason)
		}
		// Large cached read + 599 billable => 2999 billable (< 3000) -> still allowed!
		bt.RecordUsageNative("tr_bt", Usage{UncachedInput: 300, CacheRead: 20000, Output: 299}, 0.001, "USD")
		if _, reason, _ := bt.CheckAndBegin("tr_bt", false); reason != "" {
			t.Fatalf("expected 2999 billable allowed, got %q", reason)
		}
		// +1 uncached token -> exact ceiling 3000 -> trips!
		bt.RecordUsageNative("tr_bt", Usage{UncachedInput: 1}, 0.0, "USD")
		if _, reason, _ := bt.CheckAndBegin("tr_bt", false); reason != "max_tokens" {
			t.Fatalf("expected exact billable ceiling 3000 to trip max_tokens, got %q", reason)
		}
	})

	t.Run("max_cost_trips_at_exact_cumulative_ceiling", func(t *testing.T) {
		// Slice #1 spent 0.0054 USD; MaxCost is 0.0100 USD.
		// Slice #2 req 1 adds 0.0046 USD -> cumulative 0.0100 USD (exact ceiling) -> req 2 trips 429 max_cost!
		tracePath := filepath.Join(t.TempDir(), "cost_slice2.jsonl")
		gw, err := NewServer(&Config{
			DefaultTrialID: "tr_swap_cost",
			TracePath:      tracePath,
			Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
			Budget: BudgetConfig{
				MaxCost:           0.0100,
				InitialCostNative: 0.0054,
				InitialCostUSD:    0.0054,
				InitialCurrency:   "USD",
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer gw.Close()
		srv := httptest.NewServer(gw)
		defer srv.Close()

		r1 := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		r1.Body.Close()
		if r1.StatusCode != http.StatusOK {
			t.Fatalf("slice #2 req 1 (0.0054 < 0.0100): expected 200, got %d", r1.StatusCode)
		}

		r2 := postJSON(t, srv.URL+"/v1/chat/completions", chatBody, nil)
		b2, _ := io.ReadAll(r2.Body)
		r2.Body.Close()
		if r2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b2), "max_cost") {
			t.Fatalf("expected 429 max_cost at exact ceiling 0.0100, got %d: %s", r2.StatusCode, string(b2))
		}

		recs := readTraceRecords(t, tracePath)
		if len(recs) != 2 || recs[1].BudgetTripped != "max_cost" {
			t.Fatalf("expected 2nd trace record budget_tripped=max_cost, got %+v", recs)
		}

		// Verify native non-USD currency cumulative cost ceiling via NewBudgetTracker.
		btCNY := NewBudgetTracker(BudgetConfig{
			MaxCost:           1.00,
			InitialCostNative: 0.75,
			InitialCurrency:   "CNY",
		})
		if _, reason, _ := btCNY.CheckAndBegin("tr_cny", false); reason != "" {
			t.Fatalf("expected 0.75 CNY allowed, got %q", reason)
		}
		btCNY.RecordUsageNative("tr_cny", Usage{UncachedInput: 1000, Output: 500}, 0.25, "CNY")
		if _, reason, msg := btCNY.CheckAndBegin("tr_cny", false); reason != "max_cost" || !strings.Contains(msg, "CNY") {
			t.Fatalf("expected max_cost in CNY at exact 1.00 ceiling, got reason=%q msg=%q", reason, msg)
		}
		snap := btCNY.Snapshots()["tr_cny"]
		if snap.CostNative != 1.00 || snap.Currency != "CNY" || snap.CostUSD != 0 {
			t.Fatalf("unexpected CNY snapshot: %+v", snap)
		}
	})
}

func TestAnthropicContextLengthErrorNormalization(t *testing.T) {
	const rawDpskErr = `dpsk-modelhub: upstream returned an error response: This model's maximum context length is 1048576 tokens. However, you requested 1048588 tokens (1017703 in the messages, 30885 in the completion). Please reduce the length of the messages or completion. (HTTP 400, upstream_response_error)`

	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			payload, _ := json.Marshal(map[string]any{
				"error": map[string]any{
					"message": rawDpskErr,
					"type":    "invalid_request_error",
				},
			})
			fmt.Fprintf(w, "data: %s\n\n", payload)
			return
		}
		if msgs, _ := body["messages"].([]any); len(msgs) > 0 {
			if m0, _ := msgs[0].(map[string]any); m0["content"] == "rate-limit" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"message": "Rate limit reached: too many tokens per minute"},
				})
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": rawDpskErr,
				"type":    "invalid_request_error",
			},
		})
	}))
	defer mockOpenAI.Close()

	tracePath := filepath.Join(t.TempDir(), "ctx_err_trace.jsonl")
	gw, err := NewServer(&Config{
		DefaultTrialID: "tr_ctx_err",
		TracePath:      tracePath,
		Upstream:       UpstreamConfig{Protocol: ProtocolOpenAIChat, BaseURL: mockOpenAI.URL},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer gw.Close()
	srv := httptest.NewServer(gw)
	defer srv.Close()

	// 1. Non-streaming HTTP 400 -> normalized Anthropic invalid_request_error with "prompt is too long: 1048588 tokens > 1048576 maximum (...)"
	resp := postJSON(t, srv.URL+"/v1/messages", `{"model":"slot/primary","max_tokens":32000,"messages":[{"role":"user","content":"overflow"}]}`, nil)
	rawBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400, got %d: %s", resp.StatusCode, string(rawBody))
	}
	var errEnv struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rawBody, &errEnv); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, string(rawBody))
	}
	if errEnv.Error.Type != "invalid_request_error" {
		t.Fatalf("expected invalid_request_error, got %q", errEnv.Error.Type)
	}
	if !strings.HasPrefix(errEnv.Error.Message, "prompt is too long: 1048588 tokens > 1048576 maximum (") {
		t.Fatalf("unexpected normalized HTTP 400 message: %q", errEnv.Error.Message)
	}

	// 2. Streaming SSE EvError -> normalized Anthropic SSE error event with invalid_request_error & "prompt is too long: ..."
	respS := postJSON(t, srv.URL+"/v1/messages", `{"model":"slot/primary","max_tokens":32000,"stream":true,"messages":[{"role":"user","content":"overflow"}]}`, nil)
	sseBody, _ := io.ReadAll(respS.Body)
	respS.Body.Close()
	var sseErrEnv struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	foundSSEErr := false
	for _, line := range strings.Split(string(sseBody), "\n") {
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"type":"error"`) {
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &sseErrEnv); err != nil {
				t.Fatalf("decode SSE error event: %v (%s)", err, line)
			}
			foundSSEErr = true
		}
	}
	if !foundSSEErr || sseErrEnv.Error.Type != "invalid_request_error" ||
		!strings.HasPrefix(sseErrEnv.Error.Message, "prompt is too long: 1048588 tokens > 1048576 maximum (") {
		t.Fatalf("expected normalized Anthropic SSE error event, got found=%v env=%+v raw:\n%s", foundSSEErr, sseErrEnv, string(sseBody))
	}

	// 3. 429 rate-limit error must NOT be misclassified as prompt is too long.
	respRL := postJSON(t, srv.URL+"/v1/messages", `{"model":"slot/primary","max_tokens":100,"messages":[{"role":"user","content":"rate-limit"}]}`, nil)
	rlBody, _ := io.ReadAll(respRL.Body)
	respRL.Body.Close()
	if respRL.StatusCode != http.StatusTooManyRequests || strings.Contains(strings.ToLower(string(rlBody)), "prompt is too long") {
		t.Fatalf("429 should stay rate_limit_error without prompt-is-too-long prefix, got %d: %s", respRL.StatusCode, string(rlBody))
	}

	// 4. Already Anthropic-native phrasing is not double-prefixed.
	aType, aMsg := normalizeAnthropicError(http.StatusBadRequest, "", "prompt is too long: 210000 tokens > 200000 maximum")
	if aType != "invalid_request_error" || aMsg != "prompt is too long: 210000 tokens > 200000 maximum" {
		t.Fatalf("unexpected double normalization: type=%q msg=%q", aType, aMsg)
	}

	// 5. Trace records still preserve the original raw upstream error for forensics.
	recs := readTraceRecords(t, tracePath)
	if len(recs) != 3 {
		t.Fatalf("expected 3 trace records, got %d", len(recs))
	}
	if recs[0].Error != rawDpskErr || recs[1].Error != rawDpskErr {
		t.Fatalf("expected raw upstream error preserved in trace, got rec0=%q rec1=%q", recs[0].Error, recs[1].Error)
	}
}
