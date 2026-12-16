package cache

import (
	"testing"
	"time"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func newTTLCache(t *testing.T, capacity int, opts ...Option) (*LRU[string, int], *fakeClock) {
	t.Helper()

	clock := &fakeClock{now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	c, err := NewLRU[string, int](capacity, append([]Option{WithClock(clock.Now)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return c, clock
}

func TestEntryExpiresAfterTTL(t *testing.T) {
	c, clock := newTTLCache(t, 2, WithTTL(time.Minute))
	c.Put("a", 1)

	clock.now = clock.now.Add(time.Minute - time.Nanosecond)
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Errorf("just before the TTL: Get = %d, %t, want a hit", v, ok)
	}
	clock.now = clock.now.Add(time.Nanosecond)
	if v, ok := c.Get("a"); ok || v != 0 || c.Len() != 0 {
		t.Errorf("when the TTL is over: Get = %d, %t, Len = %d; want a miss and the entry removed", v, ok, c.Len())
	}
}

func TestReadingDoesNotExtendButPutRestartsTheTTL(t *testing.T) {
	c, clock := newTTLCache(t, 2, WithTTL(time.Minute))
	c.Put("read", 1)
	c.Put("rewritten", 1)

	clock.now = clock.now.Add(50 * time.Second)
	if _, ok := c.Get("read"); !ok {
		t.Fatal("a miss before the TTL")
	}
	c.Put("rewritten", 2)

	clock.now = clock.now.Add(20 * time.Second)
	if _, ok := c.Get("read"); ok {
		t.Error("a hit 70 seconds after Put: Get must not extend the TTL")
	}
	if v, ok := c.Get("rewritten"); !ok || v != 2 {
		t.Errorf("Get = %d, %t: Put of an existing key starts its TTL again", v, ok)
	}
}

func TestTTLWorksTogetherWithEvictionAndDefaults(t *testing.T) {
	c, clock := newTTLCache(t, 2, WithTTL(time.Minute))
	c.Put("a", 1)
	c.Put("b", 2)
	c.Get("a")
	c.Put("c", 3) // evicts b, the least recently used
	if _, ok := c.Get("b"); ok {
		t.Error("b must have been evicted")
	}

	plain, plainClock := newTTLCache(t, 2, WithTTL(0), WithTTL(-time.Second), WithClock(nil))
	plain.Put("a", 1)
	plainClock.now = plainClock.now.Add(1000 * time.Hour)
	if _, ok := plain.Get("a"); !ok {
		t.Error("without a positive TTL an entry lives until it is evicted")
	}

	clock.now = clock.now.Add(2 * time.Minute)
	for _, key := range []string{"a", "c"} {
		if _, ok := c.Get(key); ok {
			t.Errorf("%s must have expired", key)
		}
	}

	real, err := NewLRU[string, int](1, WithClock(nil))
	if err != nil {
		t.Fatal(err)
	}
	real.Put("x", 1)
	if _, ok := real.Get("x"); !ok {
		t.Error("a nil clock must leave the real one")
	}
}
