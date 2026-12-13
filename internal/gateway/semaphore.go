package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// LaneStatus is a live snapshot of one model concurrency lane.
type LaneStatus struct {
	ModelKey string `json:"model_key"`
	Busy     int    `json:"busy"`
	Limit    int    `json:"limit"`
	Queued   int    `json:"queued"`
}

// Limiter reserves a per-key concurrency slot in strict FIFO order.
type Limiter interface {
	Acquire(ctx context.Context, key string, limit int, trialID string) (queuedMS int64, release func(), err error)
}

type semaphoreLane struct {
	limit int
	busy  int
	queue []chan struct{}
}

func (ln *semaphoreLane) drainLocked() {
	for len(ln.queue) > 0 && (ln.limit <= 0 || ln.busy < ln.limit) {
		head := ln.queue[0]
		ln.queue = ln.queue[1:]
		ln.busy++
		close(head)
	}
}

// ConcurrencySemaphore enforces per-key strict FIFO concurrency caps with dynamic
// limit reconfiguration. Waiting is NOT failing: requests beyond a lane's configured
// limit wait in strict arrival order until a slot opens (or ctx is cancelled).
// A limit <= 0 means unlimited (zero queueing).
type ConcurrencySemaphore struct {
	mu    sync.Mutex
	lanes map[string]*semaphoreLane
}

// NewConcurrencySemaphore constructs an empty per-key FIFO semaphore.
func NewConcurrencySemaphore() *ConcurrencySemaphore {
	return &ConcurrencySemaphore{
		lanes: make(map[string]*semaphoreLane),
	}
}

// SetLimit configures the concurrency cap for key. If the new limit increases capacity
// (or becomes <= 0 for unlimited), queued FIFO waiters are woken immediately without
// waiting for a new Acquire or release. Scaling down never interrupts in-flight holders;
// new arrivals simply queue until in-flight count drops below limit.
func (s *ConcurrencySemaphore) SetLimit(key string, limit int) {
	if limit < 0 {
		limit = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lanes == nil {
		s.lanes = make(map[string]*semaphoreLane)
	}
	ln := s.lanes[key]
	if ln == nil {
		if limit == 0 {
			return
		}
		s.lanes[key] = &semaphoreLane{limit: limit}
		return
	}
	ln.limit = limit
	ln.drainLocked()
	if ln.limit <= 0 && ln.busy <= 0 && len(ln.queue) == 0 {
		delete(s.lanes, key)
	}
}

// EnsureLimit sets the limit for key only if no limit is currently configured.
func (s *ConcurrencySemaphore) EnsureLimit(key string, limit int) {
	if limit <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lanes == nil {
		s.lanes = make(map[string]*semaphoreLane)
	}
	if _, exists := s.lanes[key]; !exists {
		s.lanes[key] = &semaphoreLane{limit: limit}
	}
}

// Acquire reserves a concurrency slot for key using its currently configured limit.
// Acquire never mutates the lane's limit. If no limit > 0 is configured for key,
// Acquire returns immediately with a no-op release function.
func (s *ConcurrencySemaphore) Acquire(ctx context.Context, key string) (queuedMS int64, release func(), err error) {
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}

	s.mu.Lock()
	ln := s.lanes[key]
	if ln == nil || ln.limit <= 0 {
		s.mu.Unlock()
		return 0, func() {}, nil
	}

	// Fast path: room available and nobody ahead in FIFO queue.
	if ln.busy < ln.limit && len(ln.queue) == 0 {
		ln.busy++
		s.mu.Unlock()
		return 0, s.releaser(key, ln), nil
	}

	// Slow path: enqueue behind existing waiters in strict FIFO order.
	ch := make(chan struct{})
	ln.queue = append(ln.queue, ch)
	s.mu.Unlock()

	return s.waitForSlot(ctx, key, ln, ch)
}

// acquireWithLimit atomically sets limit for key and acquires a slot.
// Used by the backward-compatible ConcurrencyLanes facade.
func (s *ConcurrencySemaphore) acquireWithLimit(ctx context.Context, key string, limit int) (queuedMS int64, release func(), err error) {
	if limit <= 0 {
		s.SetLimit(key, 0)
		return 0, func() {}, nil
	}
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}

	s.mu.Lock()
	if s.lanes == nil {
		s.lanes = make(map[string]*semaphoreLane)
	}
	ln := s.lanes[key]
	if ln == nil {
		ln = &semaphoreLane{limit: limit}
		s.lanes[key] = ln
	} else {
		ln.limit = limit
		ln.drainLocked()
	}

	if ln.busy < ln.limit && len(ln.queue) == 0 {
		ln.busy++
		s.mu.Unlock()
		return 0, s.releaser(key, ln), nil
	}

	ch := make(chan struct{})
	ln.queue = append(ln.queue, ch)
	s.mu.Unlock()

	return s.waitForSlot(ctx, key, ln, ch)
}

func (s *ConcurrencySemaphore) waitForSlot(ctx context.Context, key string, ln *semaphoreLane, ch chan struct{}) (int64, func(), error) {
	waitStart := time.Now()
	select {
	case <-ch:
		return max(time.Since(waitStart).Milliseconds(), 1), s.releaser(key, ln), nil
	case <-ctx.Done():
		waited := time.Since(waitStart).Milliseconds()
		s.mu.Lock()
		removed := false
		for i, q := range ln.queue {
			if q == ch {
				ln.queue = append(ln.queue[:i], ln.queue[i+1:]...)
				removed = true
				break
			}
		}
		if removed {
			if ln.limit <= 0 && ln.busy <= 0 && len(ln.queue) == 0 {
				delete(s.lanes, key)
			}
			s.mu.Unlock()
			return waited, nil, ctx.Err()
		}
		// A releaser or SetLimit popped and handed us the slot just as ctx cancelled: hand it back immediately.
		s.releaseLocked(key, ln)
		s.mu.Unlock()
		return waited, nil, ctx.Err()
	}
}

func (s *ConcurrencySemaphore) releaser(key string, ln *semaphoreLane) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.releaseLocked(key, ln)
			s.mu.Unlock()
		})
	}
}

func (s *ConcurrencySemaphore) releaseLocked(key string, ln *semaphoreLane) {
	ln.busy--
	ln.drainLocked()
	if ln.limit <= 0 && ln.busy <= 0 && len(ln.queue) == 0 {
		delete(s.lanes, key)
	}
}

// InFlight returns the current number of active holders for key.
func (s *ConcurrencySemaphore) InFlight(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ln := s.lanes[key]; ln != nil {
		return ln.busy
	}
	return 0
}

// Queued returns the current number of waiting callers for key.
func (s *ConcurrencySemaphore) Queued(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ln := s.lanes[key]; ln != nil {
		return len(ln.queue)
	}
	return 0
}

// Snapshot returns live busy/limit/queued status for all active or queued lanes, sorted by model_key.
func (s *ConcurrencySemaphore) Snapshot() []LaneStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LaneStatus, 0, len(s.lanes))
	for k, ln := range s.lanes {
		if ln == nil || (ln.busy <= 0 && len(ln.queue) == 0) {
			continue
		}
		out = append(out, LaneStatus{
			ModelKey: k,
			Busy:     ln.busy,
			Limit:    ln.limit,
			Queued:   len(ln.queue),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ModelKey < out[j].ModelKey
	})
	return out
}

// coordinatorLimiter implements Limiter using the remote coordinator lease endpoint
// when configured, falling back gracefully to a local ConcurrencySemaphore.
type coordinatorLimiter struct {
	coordURL string
	client   *http.Client
	local    *ConcurrencySemaphore
	mu       sync.Mutex
	seeded   map[string]bool
}

func newCoordinatorLimiter(coordURL string, client *http.Client, local *ConcurrencySemaphore) *coordinatorLimiter {
	return &coordinatorLimiter{
		coordURL: strings.TrimRight(strings.TrimSpace(coordURL), "/"),
		client:   client,
		local:    local,
		seeded:   make(map[string]bool),
	}
}

func (c *coordinatorLimiter) Acquire(ctx context.Context, key string, limit int, trialID string) (int64, func(), error) {
	if limit <= 0 {
		return 0, func() {}, nil
	}
	if c.coordURL != "" {
		queuedMS, rel, err := c.acquireCoordinatorLease(ctx, key, limit, trialID)
		if err == nil {
			return queuedMS, rel, nil
		}
		if ctx.Err() != nil {
			return queuedMS, nil, ctx.Err()
		}
		// Graceful fallback to local FIFO semaphore if coordinator is unreachable.
	}
	c.mu.Lock()
	if !c.seeded[key] {
		c.seeded[key] = true
		c.local.EnsureLimit(key, limit)
	}
	c.mu.Unlock()
	return c.local.Acquire(ctx, key)
}

func (c *coordinatorLimiter) acquireCoordinatorLease(ctx context.Context, modelKey string, limit int, trialID string) (int64, func(), error) {
	body, _ := json.Marshal(map[string]any{
		"model_key": modelKey,
		"limit":     limit,
		"trial_id":  trialID,
		"ttl_sec":   600,
	})
	var resp *http.Response
	var lastErr error
	backoffs := []time.Duration{200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1200 * time.Millisecond}
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.coordURL+"/api/v1/runtime/model-leases/acquire", bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, lastErr = c.client.Do(req)
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil || attempt == len(backoffs) {
			return 0, nil, lastErr
		}
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(backoffs[attempt]):
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, nil, fmt.Errorf("coordinator lease acquire HTTP %d", resp.StatusCode)
	}
	var out struct {
		LeaseID  string `json:"lease_id"`
		QueuedMS int64  `json:"queued_ms"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.LeaseID == "" {
		return 0, nil, fmt.Errorf("invalid coordinator lease response")
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			relBody, _ := json.Marshal(map[string]any{"lease_id": out.LeaseID})
			relReq, err := http.NewRequestWithContext(relCtx, http.MethodPost, c.coordURL+"/api/v1/runtime/model-leases/release", bytes.NewReader(relBody))
			if err != nil {
				return
			}
			relReq.Header.Set("Content-Type", "application/json")
			if rResp, err := c.client.Do(relReq); err == nil {
				_, _ = io.Copy(io.Discard, rResp.Body)
				_ = rResp.Body.Close()
			}
		})
	}
	return out.QueuedMS, release, nil
}
