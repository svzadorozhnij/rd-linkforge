package cache

import (
	"container/list"
	"errors"
	"sync"
	"time"
)

// ErrInvalidCapacity is returned when a cache capacity is not positive.
var ErrInvalidCapacity = errors.New("cache: capacity must be positive")

// LRU is a bounded, concurrency-safe cache that evicts the least recently used
// entry. Construct it with NewLRU. An LRU must not be copied after first use.
//
// With WithTTL, entries also expire. Expiry is lazy: an expired entry is removed
// only when Get finds it, so until then Len and Keys still count it and it still
// takes up capacity.
type LRU[K comparable, V any] struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration // Zero means that entries do not expire.
	now      func() time.Time
	items    map[K]*list.Element
	order    list.List // Front is the most recently used entry.
}

type entry[K comparable, V any] struct {
	key       K
	value     V
	expiresAt time.Time // Meaningful only when the cache has a TTL.
}

type options struct {
	ttl time.Duration
	now func() time.Time
}

// Option configures an LRU.
type Option func(*options)

// WithTTL makes every entry expire ttl after it was Put. Reading an entry does
// not extend its life. A ttl that is not positive is ignored: the entries do not
// expire.
func WithTTL(ttl time.Duration) Option {
	return func(o *options) {
		if ttl > 0 {
			o.ttl = ttl
		}
	}
}

// WithClock replaces the time source so that tests can control time. A nil clock
// is ignored.
func WithClock(now func() time.Time) Option {
	return func(o *options) {
		if now != nil {
			o.now = now
		}
	}
}

var _ Cache[string, int] = (*LRU[string, int])(nil)

// NewLRU returns ErrInvalidCapacity when capacity is zero or negative.
func NewLRU[K comparable, V any](capacity int, opts ...Option) (*LRU[K, V], error) {
	if capacity <= 0 {
		return nil, ErrInvalidCapacity
	}
	o := options{now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	return &LRU[K, V]{
		capacity: capacity,
		ttl:      o.ttl,
		now:      o.now,
		items:    make(map[K]*list.Element, capacity),
	}, nil
}

// Get returns the value for key and marks a hit as most recently used. An entry
// whose TTL is over is removed and reported as a miss.
func (c *LRU[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var zero V
	elem, ok := c.items[key]
	if !ok {
		return zero, false
	}
	e := elem.Value.(entry[K, V])
	if c.ttl > 0 && !c.now().Before(e.expiresAt) {
		c.remove(elem)
		return zero, false
	}
	c.order.MoveToFront(elem)
	return e.value, true
}

// Put inserts or replaces a value and marks it as most recently used. Its TTL
// starts now, also when the key was already cached.
func (c *LRU[K, V]) Put(key K, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e := entry[K, V]{key: key, value: value}
	if c.ttl > 0 {
		e.expiresAt = c.now().Add(c.ttl)
	}
	if elem, ok := c.items[key]; ok {
		elem.Value = e
		c.order.MoveToFront(elem)
		return
	}
	if len(c.items) == c.capacity {
		c.remove(c.order.Back())
	}
	c.items[key] = c.order.PushFront(e)
}

// Delete removes key if it exists.
func (c *LRU[K, V]) Delete(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.items[key]; ok {
		c.remove(elem)
	}
}

// remove drops an entry. The caller must hold c.mu.
func (c *LRU[K, V]) remove(elem *list.Element) {
	delete(c.items, elem.Value.(entry[K, V]).key)
	c.order.Remove(elem)
}

// Len returns the number of cached entries.
func (c *LRU[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// Keys returns the keys from the most recently used to the least recently used.
// It does not change the order. The returned slice is independent of the cache.
func (c *LRU[K, V]) Keys() []K {
	c.mu.Lock()
	defer c.mu.Unlock()

	keys := make([]K, 0, len(c.items))
	for elem := c.order.Front(); elem != nil; elem = elem.Next() {
		keys = append(keys, elem.Value.(entry[K, V]).key)
	}
	return keys
}
