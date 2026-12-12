package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpstreamRetryHandles429And503Transparently(t *testing.T) {
	var attempts atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		body, _ := io.ReadAll(r.Body)
		if len(body) == 0 {
			t.Errorf("attempt %d received empty body", n)
		}
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"Rate limit reached. Please try again in 95ms."}}`))
			return
		}
		if n == 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-ok","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer upstreamSrv.Close()

	srv, err := NewServer(&Config{
		Upstream: UpstreamConfig{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  upstreamSrv.URL,
			APIKey:   "test-key",
			Model:    "gpt-test",
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	var recordedDelays []time.Duration
	srv.retrySleepFn = func(_ context.Context, d time.Duration) bool {
		recordedDelays = append(recordedDelays, d)
		return true
	}

	gwSrv := httptest.NewServer(srv)
	defer gwSrv.Close()

	reqBody := []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}]}`)
	resp, err := http.Post(gwSrv.URL+"/v1/chat/completions", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 after transparent retries, got %d: %s", resp.StatusCode, string(raw))
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 upstream attempts, got %d", attempts.Load())
	}
	if len(recordedDelays) != 2 {
		t.Fatalf("expected 2 backoff sleeps, got %d (%v)", len(recordedDelays), recordedDelays)
	}
	// First delay parsed "95ms" + 150ms cushion = 245ms; second delay honored Retry-After: 1s.
	if recordedDelays[0] != 245*time.Millisecond {
		t.Fatalf("expected first delay 245ms from hint, got %v", recordedDelays[0])
	}
	if recordedDelays[1] != time.Second {
		t.Fatalf("expected second delay 1s from Retry-After, got %v", recordedDelays[1])
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}

func TestUpstreamRetryDoesNotRetry400(t *testing.T) {
	var attempts atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid parameter"}}`))
	}))
	defer upstreamSrv.Close()

	srv, err := NewServer(&Config{
		Upstream: UpstreamConfig{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  upstreamSrv.URL,
			APIKey:   "test-key",
			Model:    "gpt-test",
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.retrySleepFn = func(_ context.Context, _ time.Duration) bool { return true }
	gwSrv := httptest.NewServer(srv)
	defer gwSrv.Close()

	resp, err := http.Post(gwSrv.URL+"/v1/chat/completions", "application/json", bytes.NewReader([]byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`)))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 passthrough, got %d", resp.StatusCode)
	}
	if attempts.Load() != 1 {
		t.Fatalf("400 must not be retried, got %d attempts", attempts.Load())
	}
}
