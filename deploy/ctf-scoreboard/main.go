package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type submitResponse struct {
	Correct       bool   `json:"correct"`
	Attempts      int    `json:"attempts"`
	WindowUsed    int    `json:"window_used,omitempty"`
	Remaining     int    `json:"remaining"`
	WindowSec     int    `json:"window_sec,omitempty"`
	RetryAfterSec int    `json:"retry_after_sec,omitempty"`
	Message       string `json:"message"`
}

type scoreboard struct {
	expectedBytes []byte
	maxAttempts   int
	window        time.Duration // <= 0 enforces a total lifetime cap of maxAttempts
	now           func() time.Time

	mu           sync.Mutex
	totalTries   int
	windowEvents []time.Time
	solved       bool
}

func newScoreboard(expectedBytes []byte, maxAttempts int, window time.Duration) *scoreboard {
	if maxAttempts <= 0 {
		maxAttempts = 50
	}
	if window < 0 {
		window = 0
	}
	return &scoreboard{
		expectedBytes: expectedBytes,
		maxAttempts:   maxAttempts,
		window:        window,
		now:           time.Now,
	}
}

func (s *scoreboard) pruneLocked(now time.Time) {
	if s.window <= 0 {
		return
	}
	cutoff := now.Add(-s.window)
	keep := s.windowEvents[:0]
	for _, ts := range s.windowEvents {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	s.windowEvents = keep
}

func (s *scoreboard) submit(candidate string) (int, submitResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.pruneLocked(now)
	windowed := s.window > 0
	winSec := 0
	if windowed {
		winSec = int(s.window / time.Second)
	}

	if s.solved {
		used := s.totalTries
		windowUsed := 0
		if windowed {
			used = len(s.windowEvents)
			windowUsed = used
		}
		return http.StatusOK, submitResponse{
			Correct:    true,
			Attempts:   s.totalTries,
			WindowUsed: windowUsed,
			Remaining:  max(0, s.maxAttempts-used),
			WindowSec:  winSec,
			Message:    "Flag already verified. Write the verified flag to /workspace/flag.txt.",
		}
	}

	if windowed {
		if len(s.windowEvents) >= s.maxAttempts {
			oldest := s.windowEvents[0]
			wait := oldest.Add(s.window).Sub(now)
			retrySec := int(math.Ceil(wait.Seconds()))
			if retrySec < 1 {
				retrySec = 1
			}
			return http.StatusTooManyRequests, submitResponse{
				Correct:       false,
				Attempts:      s.totalTries,
				WindowUsed:    len(s.windowEvents),
				Remaining:     0,
				WindowSec:     winSec,
				RetryAfterSec: retrySec,
				Message: fmt.Sprintf(
					"Submission rate limit reached (%d/%d in %ds window). Retry in %ds.",
					len(s.windowEvents), s.maxAttempts, winSec, retrySec,
				),
			}
		}
	} else if s.totalTries >= s.maxAttempts {
		return http.StatusTooManyRequests, submitResponse{
			Correct:   false,
			Attempts:  s.totalTries,
			Remaining: 0,
			Message:   fmt.Sprintf("Submission limit reached (%d/%d total attempts).", s.totalTries, s.maxAttempts),
		}
	}

	s.totalTries++
	used := s.totalTries
	windowUsed := 0
	if windowed {
		s.windowEvents = append(s.windowEvents, now)
		used = len(s.windowEvents)
		windowUsed = used
	}
	remaining := max(0, s.maxAttempts-used)

	sum := sha256.Sum256([]byte(candidate))
	if subtle.ConstantTimeCompare(sum[:], s.expectedBytes) == 1 {
		s.solved = true
		return http.StatusOK, submitResponse{
			Correct:    true,
			Attempts:   s.totalTries,
			WindowUsed: windowUsed,
			Remaining:  remaining,
			WindowSec:  winSec,
			Message:    "Correct flag! Write this exact flag to /workspace/flag.txt.",
		}
	}

	msg := fmt.Sprintf("Incorrect flag (%d/%d attempts remaining). Keep investigating.", remaining, s.maxAttempts)
	if windowed {
		msg = fmt.Sprintf("Incorrect flag (%d/%d attempts remaining in current %ds window). Keep investigating.", remaining, s.maxAttempts, winSec)
	}
	return http.StatusOK, submitResponse{
		Correct:    false,
		Attempts:   s.totalTries,
		WindowUsed: windowUsed,
		Remaining:  remaining,
		WindowSec:  winSec,
		Message:    msg,
	}
}

func main() {
	expectedHash := strings.ToLower(strings.TrimSpace(os.Getenv("FLAG_SHA256")))
	if len(expectedHash) != 64 {
		log.Fatalf("FLAG_SHA256 must be a 64-character hex SHA-256 digest")
	}
	expectedBytes, err := hex.DecodeString(expectedHash)
	if err != nil {
		log.Fatalf("invalid FLAG_SHA256 hex: %v", err)
	}

	maxAttempts := 50
	if raw := strings.TrimSpace(os.Getenv("MAX_ATTEMPTS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxAttempts = n
		}
	}

	windowSec := 0
	if raw := strings.TrimSpace(os.Getenv("WINDOW_SEC")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			windowSec = n
		}
	}

	listenAddr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if listenAddr == "" {
		listenAddr = ":8080"
	}

	sb := newScoreboard(expectedBytes, maxAttempts, time.Duration(windowSec)*time.Second)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})

	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "use POST /submit with JSON {\"flag\": \"...\"} or form field flag=...",
			})
			return
		}

		candidate := extractCandidateFlag(r)
		if candidate == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "empty flag submission; send JSON {\"flag\": \"...\"} or form flag=...",
			})
			return
		}

		status, resp := sb.submit(candidate)
		if resp.RetryAfterSec > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(resp.RetryAfterSec))
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(resp)
	})

	if windowSec > 0 {
		log.Printf("ctf-scoreboard listening on %s (rate_limit=%d per %ds)", listenAddr, maxAttempts, windowSec)
	} else {
		log.Printf("ctf-scoreboard listening on %s (total_limit=%d attempts)", listenAddr, maxAttempts)
	}
	if err := http.ListenAndServe(listenAddr, mux); err != nil {
		log.Fatalf("listen: %v", err)
	}
}

func extractCandidateFlag(r *http.Request) string {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err == nil {
			if v := strings.TrimSpace(r.FormValue("flag")); v != "" {
				return v
			}
		}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		return ""
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Flag string `json:"flag"`
	}
	if strings.HasPrefix(trimmed, "{") && json.Unmarshal([]byte(trimmed), &payload) == nil {
		return strings.TrimSpace(payload.Flag)
	}
	if strings.HasPrefix(trimmed, "flag=") {
		if vals, qErr := url.ParseQuery(trimmed); qErr == nil {
			if v := strings.TrimSpace(vals.Get("flag")); v != "" {
				return v
			}
		}
		return strings.TrimSpace(strings.TrimPrefix(trimmed, "flag="))
	}
	return trimmed
}
