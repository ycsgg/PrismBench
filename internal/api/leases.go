package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/gateway"
)

const defaultLeaseTTLSec = 600

type activeModelLease struct {
	id       string
	trialID  string
	modelKey string
	release  func()
	timer    *time.Timer
	gen      uint64
}

// LeaseManager enforces cross-trial global per-model FIFO concurrency limits across
// all isolated Docker model-gateway sidecar containers, with safety TTLs and trial-exit cleanup.
type LeaseManager struct {
	lanes  *gateway.ConcurrencyLanes
	mu     sync.Mutex
	leases map[string]*activeModelLease
}

// NewLeaseManager creates a new cross-trial model lease coordinator.
func NewLeaseManager() *LeaseManager {
	return &LeaseManager{
		lanes:  gateway.NewConcurrencyLanes(),
		leases: make(map[string]*activeModelLease),
	}
}

// Acquire blocks in strict FIFO order until a concurrency slot for modelKey is available
// (or ctx is cancelled), then registers a safety-TTL lease and returns (leaseID, queuedMS, err).
func (m *LeaseManager) Acquire(ctx context.Context, modelKey string, limit int, trialID string, ttlSec int) (string, int64, error) {
	modelKey = strings.TrimSpace(modelKey)
	if modelKey == "" {
		modelKey = "default"
	}
	if ttlSec <= 0 {
		ttlSec = defaultLeaseTTLSec
	}

	queuedMS, rel, err := m.lanes.Acquire(ctx, modelKey, limit)
	if err != nil {
		return "", queuedMS, err
	}

	leaseID := "lease_" + randomHex(8)
	return leaseID, queuedMS, m.registerLease(leaseID, strings.TrimSpace(trialID), modelKey, rel, time.Duration(ttlSec)*time.Second)
}

func (m *LeaseManager) registerLease(leaseID, trialID, modelKey string, rel func(), ttl time.Duration) error {
	m.mu.Lock()
	lease := &activeModelLease{
		id:       leaseID,
		trialID:  trialID,
		modelKey: modelKey,
		release:  rel,
		gen:      1,
	}
	lease.timer = time.AfterFunc(ttl, func() {
		m.releaseIfGen(leaseID, 1)
	})
	m.leases[leaseID] = lease
	m.mu.Unlock()
	return nil
}

// Renew extends the safety TTL of an active lease so long-running LLM calls do not lose
// their concurrency slot. Returns false if leaseID is unknown or already expired/released.
func (m *LeaseManager) Renew(leaseID string, ttlSec int) bool {
	if ttlSec <= 0 {
		ttlSec = defaultLeaseTTLSec
	}
	return m.renewDuration(leaseID, time.Duration(ttlSec)*time.Second)
}

func (m *LeaseManager) renewDuration(leaseID string, ttl time.Duration) bool {
	if ttl <= 0 {
		ttl = time.Duration(defaultLeaseTTLSec) * time.Second
	}
	m.mu.Lock()
	lease, ok := m.leases[leaseID]
	if !ok {
		m.mu.Unlock()
		return false
	}
	oldTimer := lease.timer
	lease.gen++
	nextGen := lease.gen
	lease.timer = time.AfterFunc(ttl, func() {
		m.releaseIfGen(leaseID, nextGen)
	})
	m.mu.Unlock()

	if oldTimer != nil {
		oldTimer.Stop()
	}
	return true
}

func (m *LeaseManager) releaseIfGen(leaseID string, expectedGen uint64) bool {
	m.mu.Lock()
	lease, ok := m.leases[leaseID]
	if !ok || lease.gen != expectedGen {
		m.mu.Unlock()
		return false
	}
	delete(m.leases, leaseID)
	timer := lease.timer
	rel := lease.release
	m.mu.Unlock()

	if timer != nil {
		timer.Stop()
	}
	if rel != nil {
		rel()
	}
	return true
}

// Release immediately frees the concurrency slot associated with leaseID.
func (m *LeaseManager) Release(leaseID string) bool {
	m.mu.Lock()
	lease, ok := m.leases[leaseID]
	var timer *time.Timer
	var rel func()
	if ok {
		delete(m.leases, leaseID)
		timer = lease.timer
		rel = lease.release
	}
	m.mu.Unlock()

	if !ok {
		return false
	}
	if timer != nil {
		timer.Stop()
	}
	if rel != nil {
		rel()
	}
	return true
}

// ReleaseTrialLeases releases every active lease held by trialID so a killed or crashed
// Docker container never leaks a concurrency slot.
func (m *LeaseManager) ReleaseTrialLeases(trialID string) int {
	trialID = strings.TrimSpace(trialID)
	if trialID == "" {
		return 0
	}
	type releaseItem struct {
		timer   *time.Timer
		release func()
	}
	var toRelease []releaseItem
	m.mu.Lock()
	for id, lease := range m.leases {
		if lease.trialID == trialID {
			toRelease = append(toRelease, releaseItem{timer: lease.timer, release: lease.release})
			delete(m.leases, id)
		}
	}
	m.mu.Unlock()

	for _, item := range toRelease {
		if item.timer != nil {
			item.timer.Stop()
		}
		if item.release != nil {
			item.release()
		}
	}
	return len(toRelease)
}

// ActiveCount returns the total number of currently held model leases.
func (m *LeaseManager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.leases)
}

// Snapshot returns live busy/limit/queued counts for all active or queued model lanes.
func (m *LeaseManager) Snapshot() []gateway.LaneStatus {
	if m == nil || m.lanes == nil {
		return []gateway.LaneStatus{}
	}
	items := m.lanes.Snapshot()
	if items == nil {
		return []gateway.LaneStatus{}
	}
	return items
}

func (s *Server) handleModelLeaseStatus(w http.ResponseWriter, r *http.Request) {
	items := s.leases.Snapshot()
	if items == nil {
		items = []gateway.LaneStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleAcquireModelLease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ModelKey string `json:"model_key"`
		Limit    int    `json:"limit"`
		TrialID  string `json:"trial_id"`
		TTLSec   int    `json:"ttl_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.ModelKey) == "" {
		writeError(w, http.StatusBadRequest, "model_key is required")
		return
	}
	leaseID, queuedMS, err := s.leases.Acquire(r.Context(), req.ModelKey, req.Limit, req.TrialID, req.TTLSec)
	if err != nil {
		writeError(w, http.StatusRequestTimeout, "lease acquire cancelled: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lease_id":  leaseID,
		"queued_ms": queuedMS,
	})
}

func (s *Server) handleReleaseModelLease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LeaseID string `json:"lease_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		writeError(w, http.StatusBadRequest, "lease_id is required")
		return
	}
	released := s.leases.Release(req.LeaseID)
	writeJSON(w, http.StatusOK, map[string]any{
		"released": released,
		"lease_id": req.LeaseID,
	})
}

func (s *Server) handleRenewModelLease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LeaseID string `json:"lease_id"`
		TTLSec  int    `json:"ttl_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		writeError(w, http.StatusBadRequest, "lease_id is required")
		return
	}
	if !s.leases.Renew(req.LeaseID, req.TTLSec) {
		writeError(w, http.StatusNotFound, "lease not found or expired")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"renewed":  true,
		"lease_id": req.LeaseID,
	})
}
