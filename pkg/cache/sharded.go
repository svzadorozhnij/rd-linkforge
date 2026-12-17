package cache

import "hash/maphash"

// maxShards is a power of two well above the number of cores that usually compete for
// one lock.
const maxShards = 16

// Sharded is a bounded cache made of several LRUs, each with a lock of its own. Even Get
// of an LRU writes, because it reorders the entries, so one LRU makes all readers wait
// for each other; here only those of the same shard do.
//
// The price is that the eviction order is kept per shard: a full shard evicts its own
// least recently used entry, which need not be the oldest one of the whole cache.
//
// It is safe for concurrent use. Construct it with NewSharded.
type Sharded[K comparable, V any] struct {
	seed   maphash.Seed
	shards []*LRU[K, V]
}

var _ Cache[string, int] = (*Sharded[string, int])(nil)

// NewSharded returns a cache that holds at most capacity entries in all its shards
// together. The options apply to every shard. It returns ErrInvalidCapacity when capacity
// is zero or negative.
func NewSharded[K comparable, V any](capacity int, opts ...Option) (*Sharded[K, V], error) {
	if capacity <= 0 {
		return nil, ErrInvalidCapacity
	}
	n := min(maxShards, capacity) // every shard needs room for an entry
	c := &Sharded[K, V]{seed: maphash.MakeSeed(), shards: make([]*LRU[K, V], n)}
	for i := range c.shards {
		size := capacity / n
		if i < capacity%n {
			size++
		}
		shard, err := NewLRU[K, V](size, opts...)
		if err != nil {
			return nil, err
		}
		c.shards[i] = shard
	}
	return c, nil
}

func (c *Sharded[K, V]) shard(key K) *LRU[K, V] {
	return c.shards[maphash.Comparable(c.seed, key)%uint64(len(c.shards))]
}

// Get returns the value for key and marks a hit as most recently used in its shard.
func (c *Sharded[K, V]) Get(key K) (V, bool) { return c.shard(key).Get(key) }

// Put inserts or replaces a value.
func (c *Sharded[K, V]) Put(key K, value V) { c.shard(key).Put(key, value) }

// Delete removes key if it exists.
func (c *Sharded[K, V]) Delete(key K) { c.shard(key).Delete(key) }

// Len returns the number of cached entries. While others write, it is approximate.
func (c *Sharded[K, V]) Len() int {
	var n int
	for _, shard := range c.shards {
		n += shard.Len()
	}
	return n
}
