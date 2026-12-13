package main

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestScoreboardTotalLimitDefault(t *testing.T) {
	sum := sha256.Sum256([]byte("ACTF{real_flag}"))
	sb := newScoreboard(sum[:], 0, 0)
	if sb.maxAttempts != 50 {
		t.Fatalf("expected default maxAttempts=50, got %d", sb.maxAttempts)
	}
	cur := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	sb.now = func() time.Time { return cur }

	for i := 1; i <= 50; i++ {
		code, resp := sb.submit("ACTF{wrong}")
		if code != http.StatusOK || resp.Correct || resp.Remaining != 50-i || resp.Attempts != i {
			t.Fatalf("attempt %d: code=%d resp=%+v", i, code, resp)
		}
		cur = cur.Add(time.Minute)
	}

	// 51st attempt fails permanently even after time advances (total limit, no sliding window).
	cur = cur.Add(24 * time.Hour)
	code, resp := sb.submit("ACTF{real_flag}")
	if code != http.StatusTooManyRequests || resp.Remaining != 0 || resp.RetryAfterSec != 0 {
		t.Fatalf("expected 429 total limit exhausted, got code=%d resp=%+v", code, resp)
	}
}

func TestScoreboardSlidingWindowRateLimit(t *testing.T) {
	sum := sha256.Sum256([]byte("ACTF{real_flag}"))
	sb := newScoreboard(sum[:], 10, 10*time.Minute)
	cur := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	sb.now = func() time.Time { return cur }

	// 10 wrong attempts consume the 10-minute window.
	for i := 1; i <= 10; i++ {
		code, resp := sb.submit("ACTF{wrong}")
		if code != http.StatusOK || resp.Correct || resp.Remaining != 10-i {
			t.Fatalf("attempt %d: code=%d resp=%+v", i, code, resp)
		}
		cur = cur.Add(10 * time.Second)
	}

	// 11th attempt within 10m window returns 429 with retry_after_sec.
	code, resp := sb.submit("ACTF{real_flag}")
	if code != http.StatusTooManyRequests || resp.RetryAfterSec <= 0 || resp.Remaining != 0 {
		t.Fatalf("expected 429 rate-limited, got code=%d resp=%+v", code, resp)
	}

	// Advance past oldest attempt's 10m expiry -> 1 slot opens -> correct flag succeeds!
	cur = time.Date(2026, 12, 10, 12, 10, 1, 0, time.UTC)
	code, resp = sb.submit("ACTF{real_flag}")
	if code != http.StatusOK || !resp.Correct {
		t.Fatalf("expected correct flag accepted after window slide, got code=%d resp=%+v", code, resp)
	}
}

func TestExtractCandidateFlagFormAndJSON(t *testing.T) {
	req1 := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(`{"flag":"ACTF{json_ok}"}`))
	if got := extractCandidateFlag(req1); got != "ACTF{json_ok}" {
		t.Fatalf("json extract got %q", got)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(`flag=ACTF%7Burl_ok%7D`))
	if got := extractCandidateFlag(req2); got != "ACTF{url_ok}" {
		t.Fatalf("form url-decoded extract got %q", got)
	}
}
