package gateway

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	upstreamMaxRetries    = 6
	upstreamBaseBackoff   = 250 * time.Millisecond
	upstreamMaxBackoff    = 60 * time.Second
	upstreamRetryBodyPeek = 4096
)

var retryInHintRe = regexp.MustCompile(`(?i)try again in\s+([0-9]+(?:\.[0-9]+)?)\s*(ms|s|m)\b`)

func isRetryableUpstreamStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		520, // Cloudflare unknown error
		522, // Cloudflare connection timed out
		524, // Cloudflare timeout occurred
		529: // Anthropic overloaded_error
		return true
	default:
		return false
	}
}

func parseUpstreamRetryDelay(resp *http.Response, bodySnippet []byte, attempt int) time.Duration {
	// 1. Honor standard Retry-After header when present.
	if resp != nil {
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, err := strconv.ParseFloat(ra, 64); err == nil && secs > 0 {
				return clampRetryDelay(time.Duration(secs * float64(time.Second)))
			}
			if t, err := http.ParseTime(ra); err == nil {
				if d := time.Until(t); d > 0 {
					return clampRetryDelay(d)
				}
			}
		}
	}
	// 2. Honor provider hints like "Please try again in 95ms" / "try again in 1.5s".
	if len(bodySnippet) > 0 {
		if m := retryInHintRe.FindSubmatch(bodySnippet); len(m) == 3 {
			if val, err := strconv.ParseFloat(string(m[1]), 64); err == nil && val > 0 {
				var d time.Duration
				switch strings.ToLower(string(m[2])) {
				case "ms":
					d = time.Duration(val * float64(time.Millisecond))
				case "m":
					d = time.Duration(val * float64(time.Minute))
				default:
					d = time.Duration(val * float64(time.Second))
				}
				// Add small safety cushion so we don't collide at the exact bucket boundary.
				return clampRetryDelay(d + 150*time.Millisecond)
			}
		}
	}
	// 3. Exponential backoff with ±25% random jitter: ~250ms, 500ms, 1s, 2s, 4s, 8s.
	return jitteredExponentialBackoff(attempt)
}

func jitteredExponentialBackoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 10 {
		attempt = 10
	}
	d := upstreamBaseBackoff << attempt
	return clampRetryDelay(jitterDuration(d, 0.25))
}

// jitterDuration applies uniform random jitter of ±fraction (e.g. 0.25 for ±25%) to d.
func jitterDuration(d time.Duration, fraction float64) time.Duration {
	if d <= 0 || fraction <= 0 {
		return d
	}
	scale := 1.0 + (rand.Float64()*2.0-1.0)*fraction
	return time.Duration(float64(d) * scale)
}

func clampRetryDelay(d time.Duration) time.Duration {
	if d < 100*time.Millisecond {
		return 100 * time.Millisecond
	}
	if d > upstreamMaxBackoff {
		return upstreamMaxBackoff
	}
	return d
}

// doUpstreamWithRetry executes an upstream LLM POST request and transparently retries transient
// 429 / 500 / 502 / 503 / 504 / 520 / 522 / 524 / 529 responses before any response bytes are committed to the client.
func (s *Server) doUpstreamWithRetry(
	ctx context.Context,
	httpClient *http.Client,
	upURL string,
	outboundBody []byte,
	stream bool,
	clientHeaders http.Header,
	upstream UpstreamConfig,
	driver EgressDriver,
	passThrough bool,
) (*http.Response, error) {
	maxRetries := upstreamMaxRetries
	if s.upstreamMaxRetriesOverride >= 0 {
		maxRetries = s.upstreamMaxRetriesOverride
	}

	var lastResp *http.Response
	var lastErr error

	for attempt := 0; attempt <= maxRetries; attempt++ {
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, upURL, bytes.NewReader(outboundBody))
		if err != nil {
			return nil, err
		}
		upReq.Header.Set("Content-Type", "application/json")
		if stream {
			upReq.Header.Set("Accept", "text/event-stream")
		}
		driver.ApplyAuthHeaders(upReq, clientHeaders, upstream, passThrough)

		resp, err := httpClient.Do(upReq)
		if err != nil {
			lastErr = err
			if attempt >= maxRetries || ctx.Err() != nil {
				return nil, err
			}
			delay := jitteredExponentialBackoff(attempt)
			if s.retrySleepFn != nil {
				if !s.retrySleepFn(ctx, delay) {
					return nil, ctx.Err()
				}
			} else if !sleepWithContext(ctx, delay) {
				return nil, ctx.Err()
			}
			continue
		}

		if !isRetryableUpstreamStatus(resp.StatusCode) || attempt >= maxRetries {
			return resp, nil
		}

		// Peek error body for "try again in ..." hint, drain, and close before retrying.
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, upstreamRetryBodyPeek))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		lastResp = resp

		delay := parseUpstreamRetryDelay(resp, snippet, attempt)
		if s.retrySleepFn != nil {
			if !s.retrySleepFn(ctx, delay) {
				return nil, ctx.Err()
			}
		} else if !sleepWithContext(ctx, delay) {
			return nil, ctx.Err()
		}
	}

	return lastResp, lastErr
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
