package gateway

import (
	"context"
	"sync"
)

// ConcurrencyLanes is a backward-compatible facade over ConcurrencySemaphore.
// External callers (internal/api/leases.go, CLI status views, tests) continue to
// work unchanged while sharing the single FIFO semaphore implementation.
type ConcurrencyLanes struct {
	once sync.Once
	sem  *ConcurrencySemaphore
}

// NewConcurrencyLanes constructs an empty FIFO concurrency lane coordinator.
func NewConcurrencyLanes() *ConcurrencyLanes {
	return &ConcurrencyLanes{
		sem: NewConcurrencySemaphore(),
	}
}

func (l *ConcurrencyLanes) semaphore() *ConcurrencySemaphore {
	if l.sem != nil {
		return l.sem
	}
	l.once.Do(func() {
		if l.sem == nil {
			l.sem = NewConcurrencySemaphore()
		}
	})
	return l.sem
}

// SetLimit dynamically updates the concurrency cap for key, waking any newly-unblocked FIFO waiters.
func (l *ConcurrencyLanes) SetLimit(key string, limit int) {
	l.semaphore().SetLimit(key, limit)
}

// Acquire reserves a concurrency slot for key under limit.
// Returns the milliseconds spent waiting in queue, an idempotent release callback, or ctx.Err().
func (l *ConcurrencyLanes) Acquire(ctx context.Context, key string, limit int) (queuedMS int64, release func(), err error) {
	return l.semaphore().acquireWithLimit(ctx, key, limit)
}

// InFlight returns the current number of active requests for key.
func (l *ConcurrencyLanes) InFlight(key string) int {
	return l.semaphore().InFlight(key)
}

// Queued returns the current number of waiting requests for key.
func (l *ConcurrencyLanes) Queued(key string) int {
	return l.semaphore().Queued(key)
}

// Snapshot returns live busy/limit/queued status for all active or queued lanes, sorted by model_key.
func (l *ConcurrencyLanes) Snapshot() []LaneStatus {
	return l.semaphore().Snapshot()
}
