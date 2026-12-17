package click

import (
	"context"
	"sync"
)

// subscriberBuffer is how many clicks a subscriber may lag behind before it loses some.
const subscriberBuffer = 64

// Hub hands every click to the subscribers that own the link. It keeps nothing: a click
// without a subscriber is gone. It is safe for concurrent use.
type Hub struct {
	mu sync.RWMutex // write-locked to add, remove and close channels, so Publish never sends on a closed one
	// subs holds the channels by owner.
	subs map[string]map[chan Click]struct{}
}

var _ Publisher = (*Hub)(nil)

// NewHub returns a Hub without subscribers.
func NewHub() *Hub {
	return &Hub{subs: make(map[string]map[chan Click]struct{})}
}

// Publish never blocks: a subscriber whose buffer is full does not get the click.
func (h *Hub) Publish(c Click) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[c.OwnerID] {
		select {
		case ch <- c:
		default:
		}
	}
}

// Subscribe returns the clicks on the links of ownerID from now on. The channel closes
// when ctx ends or the returned function is called; it may be called more than once.
func (h *Hub) Subscribe(ctx context.Context, ownerID string) (<-chan Click, func()) {
	ch := make(chan Click, subscriberBuffer)
	h.mu.Lock()
	if h.subs[ownerID] == nil {
		h.subs[ownerID] = make(map[chan Click]struct{})
	}
	h.subs[ownerID][ch] = struct{}{}
	h.mu.Unlock()

	remove := sync.OnceFunc(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs[ownerID], ch)
		if len(h.subs[ownerID]) == 0 {
			delete(h.subs, ownerID)
		}
		close(ch)
	})
	stop := context.AfterFunc(ctx, remove)
	return ch, func() {
		stop()
		remove()
	}
}
