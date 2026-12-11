package server

import (
	"context"
	"sync"
	"time"
)

// Hub fans out "something changed" signals to SSE subscribers. Signals are coalesced: no
// matter how many informer events arrive, subscribers are notified at most once per interval.
// Subscribers then re-fetch the view they're displaying, which keeps the hub filter-agnostic.
type Hub struct {
	interval time.Duration
	notify   chan struct{}

	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

// NewHub returns a hub that notifies subscribers at most once per interval.
func NewHub(interval time.Duration) *Hub {
	return &Hub{interval: interval, notify: make(chan struct{}, 1), subs: map[chan struct{}]struct{}{}}
}

// Notify records that state changed. It never blocks.
func (h *Hub) Notify() {
	select {
	case h.notify <- struct{}{}:
	default: // a notification is already pending
	}
}

// Subscribe returns a channel that receives a value after changes, and a cancel func.
func (h *Hub) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// Run delivers coalesced notifications until ctx is done.
func (h *Hub) Run(ctx context.Context) {
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.notify:
		}
		h.broadcast()
		// Rate limit: events arriving during this window collapse into one pending notify.
		t.Reset(h.interval)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (h *Hub) broadcast() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default: // subscriber hasn't consumed the previous signal; one is enough
		}
	}
}
