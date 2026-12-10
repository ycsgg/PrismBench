package api

import (
	"encoding/json"
	"sync"
	"time"
)

// SSEEvent is an event pushed to connected SSE clients on /api/v1/jobs/:id/events.
type SSEEvent struct {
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
	ch := make(chan SSEEvent, 128)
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
func (b *EventBus) Publish(jobID, eventType string, data any) {
	if b == nil {
		return
	}
	ev := SSEEvent{
		Type:      eventType,
		JobID:     jobID,
		Timestamp: time.Now().UTC(),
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
