package gateway

import (
	"context"
	"sort"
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

type concurrencyLane struct {
	limit int
	busy  int
	queue []chan struct{}
}

// ConcurrencyLanes enforces per-model FIFO concurrency caps without failing excess requests.
// Waiting is NOT failing: requests beyond `limit` wait in strict arrival order until an
// in-flight request completes (or the waiting caller's context is cancelled).
// A limit <= 0 means unlimited (zero queueing).
type ConcurrencyLanes struct {
	mu sync.Mutex
	m  map[string]*concurrencyLane
}

// NewConcurrencyLanes constructs an empty FIFO concurrency lane coordinator.
func NewConcurrencyLanes() *ConcurrencyLanes {
	return &ConcurrencyLanes{
		m: make(map[string]*concurrencyLane),
	}
}

// Acquire reserves a concurrency slot for `key` under `limit`.
// Returns the milliseconds spent waiting in queue, an idempotent release callback, or ctx.Err().
func (l *ConcurrencyLanes) Acquire(ctx context.Context, key string, limit int) (queuedMS int64, release func(), err error) {
	if limit <= 0 {
		return 0, func() {}, nil
	}
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}

	l.mu.Lock()
	if l.m == nil {
		l.m = make(map[string]*concurrencyLane)
	}
	ln := l.m[key]
	if ln == nil {
		ln = &concurrencyLane{limit: limit}
		l.m[key] = ln
	} else {
		ln.limit = limit
	}

	// Fast path: room available and nobody ahead in FIFO queue.
	if ln.busy < limit && len(ln.queue) == 0 {
		ln.busy++
		l.mu.Unlock()
		return 0, l.releaser(key, ln), nil
	}

	// Slow path: enqueue behind existing waiters in strict FIFO order.
	ch := make(chan struct{})
	ln.queue = append(ln.queue, ch)
	l.mu.Unlock()

	waitStart := time.Now()
	select {
	case <-ch:
		return max(time.Since(waitStart).Milliseconds(), 1), l.releaser(key, ln), nil
	case <-ctx.Done():
		waited := time.Since(waitStart).Milliseconds()
		l.mu.Lock()
		removed := false
		for i, q := range ln.queue {
			if q == ch {
				ln.queue = append(ln.queue[:i], ln.queue[i+1:]...)
				removed = true
				break
			}
		}
		if removed {
			if ln.busy <= 0 && len(ln.queue) == 0 {
				delete(l.m, key)
			}
			l.mu.Unlock()
			return waited, nil, ctx.Err()
		}
		// A releaser popped and handed us the slot just as ctx cancelled: hand it back immediately.
		l.releaseLocked(key, ln)
		l.mu.Unlock()
		return waited, nil, ctx.Err()
	}
}

func (l *ConcurrencyLanes) releaser(key string, ln *concurrencyLane) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			l.releaseLocked(key, ln)
			l.mu.Unlock()
		})
	}
}

func (l *ConcurrencyLanes) releaseLocked(key string, ln *concurrencyLane) {
	if len(ln.queue) > 0 && (ln.limit <= 0 || ln.busy-1 < ln.limit) {
		head := ln.queue[0]
		ln.queue = ln.queue[1:]
		close(head)
		return
	}
	ln.busy--
	if ln.busy <= 0 && len(ln.queue) == 0 {
		delete(l.m, key)
	}
}

// InFlight returns the current number of active requests for key.
func (l *ConcurrencyLanes) InFlight(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ln := l.m[key]; ln != nil {
		return ln.busy
	}
	return 0
}

// Queued returns the current number of waiting requests for key.
func (l *ConcurrencyLanes) Queued(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ln := l.m[key]; ln != nil {
		return len(ln.queue)
	}
	return 0
}

// Snapshot returns live busy/limit/queued status for all active or queued lanes, sorted by model_key.
func (l *ConcurrencyLanes) Snapshot() []LaneStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LaneStatus, 0, len(l.m))
	for k, ln := range l.m {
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
