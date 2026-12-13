package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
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

const (
	defaultCoordinatorLeaseTTL = 600 * time.Second
	defaultAcquireRetryWindow  = 20 * time.Second
	defaultAcquireBaseBackoff  = 200 * time.Millisecond
	defaultAcquireMaxBackoff   = 3 * time.Second
	defaultReleaseMaxRetries   = 3
	defaultReleaseBaseBackoff  = 200 * time.Millisecond
	defaultReleaseBudget       = 6 * time.Second
	defaultReleaseReqTimeout   = 2 * time.Second
)

// coordinatorLimiter implements Limiter using the remote coordinator lease endpoint
// when configured, falling back gracefully to a local ConcurrencySemaphore.
type coordinatorLimiter struct {
	coordURL string
	client   *http.Client
	local    *ConcurrencySemaphore
	mu       sync.Mutex
	seeded   map[string]bool

	leaseTTL           time.Duration
	acquireRetryWindow time.Duration
	acquireBaseBackoff time.Duration
	acquireMaxBackoff  time.Duration
	releaseMaxRetries  int
	releaseBaseBackoff time.Duration
	releaseBudget      time.Duration
	releaseReqTimeout  time.Duration
}

func newCoordinatorLimiter(coordURL string, client *http.Client, local *ConcurrencySemaphore) *coordinatorLimiter {
	return &coordinatorLimiter{
		coordURL:           strings.TrimRight(strings.TrimSpace(coordURL), "/"),
		client:             client,
		local:              local,
		seeded:             make(map[string]bool),
		leaseTTL:           defaultCoordinatorLeaseTTL,
		acquireRetryWindow: defaultAcquireRetryWindow,
		acquireBaseBackoff: defaultAcquireBaseBackoff,
		acquireMaxBackoff:  defaultAcquireMaxBackoff,
		releaseMaxRetries:  defaultReleaseMaxRetries,
		releaseBaseBackoff: defaultReleaseBaseBackoff,
		releaseBudget:      defaultReleaseBudget,
		releaseReqTimeout:  defaultReleaseReqTimeout,
	}
}

func isRetryableCoordinatorStatus(code int) bool {
	return code >= 500 || code == http.StatusRequestTimeout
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
	leaseTTL := c.leaseTTL
	if leaseTTL <= 0 {
		leaseTTL = defaultCoordinatorLeaseTTL
	}
	ttlSec := int(math.Ceil(leaseTTL.Seconds()))
	if ttlSec <= 0 {
		ttlSec = 1
	}
	retryWindow := c.acquireRetryWindow
	if retryWindow <= 0 {
		retryWindow = defaultAcquireRetryWindow
	}
	baseBackoff := c.acquireBaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultAcquireBaseBackoff
	}
	maxBackoff := c.acquireMaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultAcquireMaxBackoff
	}

	body, _ := json.Marshal(map[string]any{
		"model_key": modelKey,
		"limit":     limit,
		"trial_id":  trialID,
		"ttl_sec":   ttlSec,
	})

	deadline := time.Now().Add(retryWindow)
	var out struct {
		LeaseID  string `json:"lease_id"`
		QueuedMS int64  `json:"queued_ms"`
	}
	var lastErr error

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.coordURL+"/api/v1/runtime/model-leases/acquire", bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.client.Do(req)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				decErr := json.NewDecoder(resp.Body).Decode(&out)
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				if decErr != nil || out.LeaseID == "" {
					return 0, nil, fmt.Errorf("invalid coordinator lease response")
				}
				break
			}
			statusCode := resp.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("coordinator lease acquire HTTP %d", statusCode)
			if !isRetryableCoordinatorStatus(statusCode) {
				return 0, nil, lastErr
			}
		} else {
			lastErr = err
		}

		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return 0, nil, lastErr
		}

		shift := min(attempt, 6)
		backoff := baseBackoff << shift
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
		delay := jitterDuration(backoff, 0.25)
		if delay > remaining {
			delay = remaining
		}
		if !sleepWithContext(ctx, delay) {
			return 0, nil, ctx.Err()
		}
	}

	// Start periodic lease renewal heartbeat every TTL/3 so long-reasoning LLM calls
	// (>600s) never lose their global concurrency slot.
	renewInterval := leaseTTL / 3
	if renewInterval < 10*time.Millisecond {
		renewInterval = 10 * time.Millisecond
	}
	heartbeatCtx, stopHeartbeat := context.WithCancel(context.Background())
	heartbeatDone := make(chan struct{})
	go func(leaseID string) {
		defer close(heartbeatDone)
		ticker := time.NewTicker(renewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				if !c.renewCoordinatorLease(heartbeatCtx, leaseID, ttlSec, renewInterval) {
					return
				}
			}
		}
	}(out.LeaseID)

	var once sync.Once
	release := func() {
		once.Do(func() {
			stopHeartbeat()
			<-heartbeatDone
			c.releaseCoordinatorLease(out.LeaseID)
		})
	}
	return out.QueuedMS, release, nil
}

// renewCoordinatorLease sends a single lease renewal heartbeat. It returns false only when
// the heartbeat context is cancelled or the coordinator reports the lease is gone (4xx).
func (c *coordinatorLimiter) renewCoordinatorLease(ctx context.Context, leaseID string, ttlSec int, renewInterval time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	reqTimeout := 5 * time.Second
	if renewInterval > 0 && renewInterval < reqTimeout {
		reqTimeout = max(renewInterval, 250*time.Millisecond)
	}
	reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()

	body, _ := json.Marshal(map[string]any{
		"lease_id": leaseID,
		"ttl_sec":  ttlSec,
	})
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.coordURL+"/api/v1/runtime/model-leases/renew", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return ctx.Err() == nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true
	}
	// Retry on transient 5xx/408 next tick; stop on 404/400/405 (lease expired or route absent).
	return isRetryableCoordinatorStatus(resp.StatusCode)
}

// releaseCoordinatorLease releases leaseID with up to releaseMaxRetries short jittered retries
// bounded by releaseBudget (~6s) so a transient timeout never leaks a model slot for 600s.
func (c *coordinatorLimiter) releaseCoordinatorLease(leaseID string) {
	maxRetries := c.releaseMaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	baseBackoff := c.releaseBaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultReleaseBaseBackoff
	}
	budget := c.releaseBudget
	if budget <= 0 {
		budget = defaultReleaseBudget
	}
	reqTimeout := c.releaseReqTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultReleaseReqTimeout
	}

	relBody, _ := json.Marshal(map[string]any{"lease_id": leaseID})
	deadline := time.Now().Add(budget)

	for attempt := 0; attempt <= maxRetries; attempt++ {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return
		}
		perAttempt := reqTimeout
		if remaining < perAttempt {
			perAttempt = remaining
		}
		relCtx, cancel := context.WithTimeout(context.Background(), perAttempt)
		relReq, err := http.NewRequestWithContext(relCtx, http.MethodPost, c.coordURL+"/api/v1/runtime/model-leases/release", bytes.NewReader(relBody))
		if err != nil {
			cancel()
			return
		}
		relReq.Header.Set("Content-Type", "application/json")
		rResp, err := c.client.Do(relReq)
		cancel()
		if err == nil {
			statusCode := rResp.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(rResp.Body, 4096))
			_ = rResp.Body.Close()
			if statusCode == http.StatusOK || !isRetryableCoordinatorStatus(statusCode) {
				return
			}
		}

		if attempt == maxRetries {
			return
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			return
		}
		delay := jitterDuration(baseBackoff<<min(attempt, 4), 0.25)
		if delay > remaining {
			delay = remaining
		}
		t := time.NewTimer(delay)
		<-t.C
	}
}
