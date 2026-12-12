package server

import (
	"context"
	"sync"
	"time"
)

// hub fans out "something changed" signals to SSE subscribers. Signals are coalesced: however
// many notifications arrive, subscribers are signalled at most once per interval, and a
// notification that arrives while a signal is being rate-limited is delivered when the interval
// ends (so the last change is never lost). Signals carry no data; subscribers re-fetch whatever
// they display.
type hub struct {
	interval time.Duration
	notify   chan struct{}

	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func newHub(interval time.Duration) *hub {
	return &hub{interval: interval, notify: make(chan struct{}, 1), subs: map[chan struct{}]struct{}{}}
}

// Notify records that state changed. It never blocks.
func (h *hub) Notify() {
	select {
	case h.notify <- struct{}{}:
	default: // a notification is already pending
	}
}

// Subscribe returns a channel that receives a value after changes, and a cancel func that must
// be called when the subscriber goes away.
func (h *hub) Subscribe() (<-chan struct{}, func()) {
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
func (h *hub) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.notify:
		}
		h.broadcast()
		// Notifications arriving during this pause collapse into the one pending in h.notify,
		// which the next iteration delivers.
		select {
		case <-ctx.Done():
			return
		case <-time.After(h.interval):
		}
	}
}

func (h *hub) broadcast() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default: // the subscriber hasn't consumed the previous signal; one is enough
		}
	}
}
