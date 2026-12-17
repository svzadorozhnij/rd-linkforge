package cache

import (
	"errors"
	"testing"
	"time"
)

func TestShardedStoresAndDeletes(t *testing.T) {
	c, err := NewSharded[string, int](100)
	if err != nil {
		t.Fatal(err)
	}
	c.Put("a", 1)
	c.Put("b", 2)
	c.Put("a", 3)
	if v, ok := c.Get("a"); !ok || v != 3 {
		t.Errorf("Get(a) = %d, %t; want the replaced value 3", v, ok)
	}
	c.Delete("a")
	if _, ok := c.Get("a"); ok || c.Len() != 1 {
		t.Errorf("after Delete: found %t, Len %d; want only b", ok, c.Len())
	}
}

func TestShardedNeverExceedsItsCapacity(t *testing.T) {
	for _, capacity := range []int{1, 5, 16, 50} {
		c, err := NewSharded[int, int](capacity)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 5000 {
			c.Put(i, i)
		}
		// With so many keys every shard is full, so the parts add up to the whole.
		if c.Len() != capacity {
			t.Errorf("Len = %d, want %d", c.Len(), capacity)
		}
	}
}

func TestShardedRejectsInvalidCapacity(t *testing.T) {
	for _, capacity := range []int{0, -1} {
		if _, err := NewSharded[int, int](capacity); !errors.Is(err, ErrInvalidCapacity) {
			t.Errorf("NewSharded(%d) = %v, want ErrInvalidCapacity", capacity, err)
		}
	}
}

func TestShardedPassesTheOptionsOn(t *testing.T) {
	now := time.Unix(0, 0)
	c, err := NewSharded[string, int](10, WithTTL(time.Minute), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	c.Put("a", 1)
	now = now.Add(time.Minute)
	if _, ok := c.Get("a"); ok {
		t.Error("an entry outlived its TTL")
	}
}

func TestShardedIsSafeForConcurrentUse(t *testing.T) {
	c, err := NewSharded[int, int](50)
	if err != nil {
		t.Fatal(err)
	}
	hw5Hammer(t, c, 8, 2000)
}

// The two parallel benchmarks show what the shards are for.
func BenchmarkParallelGet(b *testing.B) {
	const keys = 1024
	lru, _ := NewLRU[int, int](keys * 4)
	sharded, _ := NewSharded[int, int](keys * 4)
	for name, c := range map[string]Cache[int, int]{"LRU": lru, "Sharded": sharded} {
		for i := range keys {
			c.Put(i, i)
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for i := 0; pb.Next(); i++ {
					c.Get(i % keys)
				}
			})
		})
	}
}
