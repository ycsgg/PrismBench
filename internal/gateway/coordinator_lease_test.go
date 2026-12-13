package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoordinatorLimiter_AcquireRetriesOn5xx408AndRespectsContext(t *testing.T) {
	var acquireAttempts atomic.Int32
	var releaseAttempts atomic.Int32

	coordSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/runtime/model-leases/acquire":
			n := acquireAttempts.Add(1)
			switch n {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case 2:
				w.WriteHeader(http.StatusRequestTimeout)
				return
			case 3:
				w.WriteHeader(http.StatusBadGateway)
				return
			default:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"lease_id":  "lease_retry_ok",
					"queued_ms": 12,
				})
			}
		case "/api/v1/runtime/model-leases/release":
			releaseAttempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"released": true})
		case "/api/v1/runtime/model-leases/renew":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"renewed": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer coordSrv.Close()

	local := NewConcurrencySemaphore()
	lim := newCoordinatorLimiter(coordSrv.URL, coordSrv.Client(), local)
	lim.acquireRetryWindow = 2 * time.Second
	lim.acquireBaseBackoff = 15 * time.Millisecond
	lim.acquireMaxBackoff = 50 * time.Millisecond

	queuedMS, rel, err := lim.Acquire(context.Background(), "m-retry", 2, "tr_1")
	if err != nil {
		t.Fatalf("Acquire failed despite transient coordinator errors: %v", err)
	}
	if queuedMS != 12 {
		t.Fatalf("expected coordinator queued_ms=12 (proving no premature local fallback), got %d", queuedMS)
	}
	if acquireAttempts.Load() != 4 {
		t.Fatalf("expected 4 acquire attempts, got %d", acquireAttempts.Load())
	}
	if local.InFlight("m-retry") != 0 {
		t.Fatalf("expected 0 local semaphore holds when coordinator succeeded")
	}
	rel()
	if releaseAttempts.Load() != 1 {
		t.Fatalf("expected 1 release attempt, got %d", releaseAttempts.Load())
	}

	// Verify ctx cancellation aborts acquire backoff immediately.
	always503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer always503.Close()

	lim2 := newCoordinatorLimiter(always503.URL, always503.Client(), NewConcurrencySemaphore())
	lim2.acquireRetryWindow = 10 * time.Second
	lim2.acquireBaseBackoff = 200 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err = lim2.Acquire(ctx, "m-cancel", 1, "tr_2")
	if err == nil {
		t.Fatalf("expected context error on cancelled acquire")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("cancelled acquire did not abort promptly: took %v", time.Since(start))
	}
}

func TestCoordinatorLimiter_ReleaseRetriesTransientFailures(t *testing.T) {
	var releaseAttempts atomic.Int32
	coordSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/runtime/model-leases/acquire":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"lease_id": "lease_rel_retry", "queued_ms": 0})
		case "/api/v1/runtime/model-leases/release":
			n := releaseAttempts.Add(1)
			if n <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"released": true})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer coordSrv.Close()

	lim := newCoordinatorLimiter(coordSrv.URL, coordSrv.Client(), NewConcurrencySemaphore())
	lim.releaseBaseBackoff = 15 * time.Millisecond
	lim.releaseBudget = 2 * time.Second

	_, rel, err := lim.Acquire(context.Background(), "m-rel", 1, "tr_rel")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	rel()
	if got := releaseAttempts.Load(); got != 3 {
		t.Fatalf("expected 3 release attempts (2 transient 503s + 1 success), got %d", got)
	}
}

func TestCoordinatorLimiter_PeriodicRenewalHeartbeatAndStopOnRelease(t *testing.T) {
	var mu sync.Mutex
	var renewedIDs []string
	var renewedTTLs []int
	var releaseCount atomic.Int32

	coordSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/runtime/model-leases/acquire":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"lease_id": "lease_hb_1", "queued_ms": 0})
		case "/api/v1/runtime/model-leases/renew":
			var req struct {
				LeaseID string `json:"lease_id"`
				TTLSec  int    `json:"ttl_sec"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			renewedIDs = append(renewedIDs, req.LeaseID)
			renewedTTLs = append(renewedTTLs, req.TTLSec)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"renewed": true, "lease_id": req.LeaseID})
		case "/api/v1/runtime/model-leases/release":
			releaseCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"released": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer coordSrv.Close()

	lim := newCoordinatorLimiter(coordSrv.URL, coordSrv.Client(), NewConcurrencySemaphore())
	lim.leaseTTL = 150 * time.Millisecond // renew interval = 50ms

	_, rel, err := lim.Acquire(context.Background(), "m-hb", 1, "tr_hb")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	waitUntil(t, 2*time.Second, "at least 2 lease renewal heartbeats", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(renewedIDs) >= 2
	})

	rel()

	mu.Lock()
	countAfterRelease := len(renewedIDs)
	idsCopy := append([]string(nil), renewedIDs...)
	ttlsCopy := append([]int(nil), renewedTTLs...)
	mu.Unlock()

	// Ensure heartbeat goroutine is completely stopped after release().
	time.Sleep(130 * time.Millisecond)

	mu.Lock()
	countLater := len(renewedIDs)
	mu.Unlock()

	if countLater != countAfterRelease {
		t.Fatalf("heartbeat continued renewing after release(): before=%d after=%d", countAfterRelease, countLater)
	}
	for i, id := range idsCopy {
		if id != "lease_hb_1" || ttlsCopy[i] <= 0 {
			t.Fatalf("unexpected renewal payload #%d: id=%q ttl=%d", i, id, ttlsCopy[i])
		}
	}
	if releaseCount.Load() != 1 {
		t.Fatalf("expected 1 release call, got %d", releaseCount.Load())
	}
}
