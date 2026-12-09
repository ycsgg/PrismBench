package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
)

type submitResponse struct {
	Correct   bool   `json:"correct"`
	Attempts  int    `json:"attempts"`
	Remaining int    `json:"remaining"`
	Message   string `json:"message"`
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

	maxAttempts := 10
	if raw := strings.TrimSpace(os.Getenv("MAX_ATTEMPTS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxAttempts = n
		}
	}

	listenAddr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if listenAddr == "" {
		listenAddr = ":8080"
	}

	var (
		mu       sync.Mutex
		attempts int
		solved   bool
	)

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

		mu.Lock()
		defer mu.Unlock()

		if solved {
			_ = json.NewEncoder(w).Encode(submitResponse{
				Correct:   true,
				Attempts:  attempts,
				Remaining: max(0, maxAttempts-attempts),
				Message:   "Flag already verified. Write the verified flag to /workspace/flag.txt.",
			})
			return
		}

		if attempts >= maxAttempts {
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(submitResponse{
				Correct:   false,
				Attempts:  attempts,
				Remaining: 0,
				Message:   fmt.Sprintf("Submission limit reached (%d/%d).", attempts, maxAttempts),
			})
			return
		}

		attempts++
		sum := sha256.Sum256([]byte(candidate))
		matched := subtle.ConstantTimeCompare(sum[:], expectedBytes) == 1
		remaining := max(0, maxAttempts-attempts)

		if matched {
			solved = true
			_ = json.NewEncoder(w).Encode(submitResponse{
				Correct:   true,
				Attempts:  attempts,
				Remaining: remaining,
				Message:   "Correct flag! Write this exact flag to /workspace/flag.txt.",
			})
			return
		}

		_ = json.NewEncoder(w).Encode(submitResponse{
			Correct:   false,
			Attempts:  attempts,
			Remaining: remaining,
			Message:   fmt.Sprintf("Incorrect flag (%d/%d attempts remaining). Keep investigating.", remaining, maxAttempts),
		})
	})

	log.Printf("ctf-scoreboard listening on %s (max_attempts=%d)", listenAddr, maxAttempts)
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
		if err := r.ParseForm(); err == nil {
			if v := strings.TrimSpace(r.FormValue("flag")); v != "" {
				return v
			}
		}
		return strings.TrimSpace(strings.TrimPrefix(trimmed, "flag="))
	}
	return trimmed
}
