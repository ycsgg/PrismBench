package api

import (
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

// SSEEvent is an event pushed to connected SSE clients on /api/v1/jobs/:id/events.
type SSEEvent struct {
	ID        string    `json:"id,omitempty"`
	Type      string    `json:"type"`
	JobID     string    `json:"job_id"`
	Timestamp time.Time `json:"ts"`
	Data      any       `json:"data"`
}

// EventBus fans out job lifecycle and telemetry events to SSE subscribers.
type EventBus struct {
	mu          sync.RWMutex
	subscribers map[string]map[chan SSEEvent]struct{}
	listeners   []func(SSEEvent)
}

// NewEventBus creates an initialized EventBus.
func NewEventBus() *EventBus {
	return &EventBus{
		subscribers: make(map[string]map[chan SSEEvent]struct{}),
	}
}

// Subscribe registers a buffered channel for events matching jobID.
// The returned unsubscribe function must be called when the client disconnects.
func (b *EventBus) Subscribe(jobID string) (<-chan SSEEvent, func()) {
	ch := make(chan SSEEvent, 256)
	b.mu.Lock()
	if b.subscribers[jobID] == nil {
		b.subscribers[jobID] = make(map[chan SSEEvent]struct{})
	}
	b.subscribers[jobID][ch] = struct{}{}
	b.mu.Unlock()

	unsubscribe := func() {
		b.mu.Lock()
		if subs, ok := b.subscribers[jobID]; ok {
			delete(subs, ch)
			if len(subs) == 0 {
				delete(b.subscribers, jobID)
			}
		}
		b.mu.Unlock()
	}
	return ch, unsubscribe
}

// AddListener registers a lightweight in-process observer invoked whenever Publish broadcasts an event.
// Callbacks must be non-blocking.
func (b *EventBus) AddListener(fn func(SSEEvent)) {
	if b == nil || fn == nil {
		return
	}
	b.mu.Lock()
	b.listeners = append(b.listeners, fn)
	b.mu.Unlock()
}

// Publish broadcasts an event to all active subscribers of jobID without blocking.
// Trace events carry an SSE id equal to the TraceEvent commit timestamp (UnixNano)
// for lossless Last-Event-ID replay; snapshot events (job.updated/trial.updated) omit id
// so they never advance the browser's Last-Event-ID past uncommitted events.jsonl entries.
func (b *EventBus) Publish(jobID, eventType string, data any) {
	if b == nil {
		return
	}
	now := time.Now().UTC()
	var evID string
	switch v := data.(type) {
	case domain.TraceEvent:
		if !v.TS.IsZero() {
			evID = strconv.FormatInt(v.TS.UnixNano(), 10)
		}
	case *domain.TraceEvent:
		if v != nil && !v.TS.IsZero() {
			evID = strconv.FormatInt(v.TS.UnixNano(), 10)
		}
	}
	ev := SSEEvent{
		ID:        evID,
		Type:      eventType,
		JobID:     jobID,
		Timestamp: now,
		Data:      data,
	}
	b.mu.RLock()
	subs := b.subscribers[jobID]
	for ch := range subs {
		select {
		case ch <- ev:
		default:
			// Drop for slow consumers so runners never stall.
		}
	}
	listeners := make([]func(SSEEvent), len(b.listeners))
	copy(listeners, b.listeners)
	b.mu.RUnlock()

	for _, fn := range listeners {
		fn(ev)
	}
}

// MarshalData serializes the event payload as compact JSON.
func (e SSEEvent) MarshalData() []byte {
	b, err := json.Marshal(e.Data)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}
