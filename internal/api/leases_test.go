package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLeaseManager_RenewExtendsTTLAndPreventsStaleTimerRace(t *testing.T) {
	lm := NewLeaseManager()

	// Acquire a slot with a short duration using internal registerLease path via Acquire + immediate renewDuration.
	leaseID, _, err := lm.Acquire(context.Background(), "m-renew", 1, "tr_1", 1)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if lm.ActiveCount() != 1 {
		t.Fatalf("expected ActiveCount=1, got %d", lm.ActiveCount())
	}

	// Shorten TTL to 80ms, then renew every 40ms across 200ms (> 80ms initial TTL) to verify lease stays alive.
	if !lm.renewDuration(leaseID, 80*time.Millisecond) {
		t.Fatalf("expected initial renewDuration to succeed")
	}
	for i := 0; i < 4; i++ {
		time.Sleep(40 * time.Millisecond)
		if !lm.renewDuration(leaseID, 120*time.Millisecond) {
			t.Fatalf("iteration %d: lease expired prematurely despite periodic renewal", i)
		}
	}
	if lm.ActiveCount() != 1 {
		t.Fatalf("expected lease still active after renewals, ActiveCount=%d", lm.ActiveCount())
	}

	// Concurrent Renew + Release race stress.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				lm.Renew(leaseID, 60)
			}
		}()
	}
	time.Sleep(5 * time.Millisecond)
	released := lm.Release(leaseID)
	wg.Wait()

	if !released {
		t.Fatalf("expected Release to succeed")
	}
	if lm.ActiveCount() != 0 {
		t.Fatalf("expected ActiveCount=0 after Release, got %d", lm.ActiveCount())
	}
	if lm.Renew(leaseID, 60) {
		t.Fatalf("expected Renew on released lease to return false")
	}
	if lm.Renew("lease_nonexistent", 60) {
		t.Fatalf("expected Renew on unknown lease to return false")
	}
}

func TestHandleRenewModelLease(t *testing.T) {
	srv, _ := newTestUploadServer(t)

	leaseID, _, err := srv.leases.Acquire(context.Background(), "m-http", 1, "tr_http", 60)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer srv.leases.Release(leaseID)

	// 1. Valid renewal returns 200 {renewed: true}.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runtime/model-leases/renew", strings.NewReader(`{"lease_id":"`+leaseID+`","ttl_sec":120}`))
	srv.handleRenewModelLease(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out["renewed"] != true || out["lease_id"] != leaseID {
		t.Fatalf("unexpected response: %+v", out)
	}

	// 2. Missing lease_id returns 400.
	rec400 := httptest.NewRecorder()
	srv.handleRenewModelLease(rec400, httptest.NewRequest(http.MethodPost, "/api/v1/runtime/model-leases/renew", strings.NewReader(`{}`)))
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on missing lease_id, got %d", rec400.Code)
	}

	// 3. Unknown/expired lease returns 404.
	rec404 := httptest.NewRecorder()
	srv.handleRenewModelLease(rec404, httptest.NewRequest(http.MethodPost, "/api/v1/runtime/model-leases/renew", strings.NewReader(`{"lease_id":"lease_missing","ttl_sec":60}`)))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown lease, got %d", rec404.Code)
	}
}
