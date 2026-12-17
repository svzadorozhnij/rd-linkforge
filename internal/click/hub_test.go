package click

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestHubDeliversOnlyToTheOwner(t *testing.T) {
	h := NewHub()
	ann, stopAnn := h.Subscribe(t.Context(), "ann")
	defer stopAnn()
	bob, stopBob := h.Subscribe(t.Context(), "bob")
	defer stopBob()

	h.Publish(Click{Code: "a", OwnerID: "ann"})
	if got := <-ann; got.Code != "a" {
		t.Errorf("ann got %+v", got)
	}
	if len(bob) != 0 {
		t.Errorf("bob got a click on a link of ann: %+v", <-bob)
	}
}

func TestHubDropsForASlowSubscriber(t *testing.T) {
	h := NewHub()
	clicks, stop := h.Subscribe(t.Context(), "ann")
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range subscriberBuffer + 10 {
			h.Publish(Click{OwnerID: "ann"})
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked on a subscriber that does not read")
	}
	if len(clicks) != subscriberBuffer {
		t.Errorf("%d clicks buffered, want %d", len(clicks), subscriberBuffer)
	}
}

func TestHubSubscriptionEnds(t *testing.T) {
	h := NewHub()
	ctx, cancel := context.WithCancel(t.Context())
	byContext, stop := h.Subscribe(ctx, "ann")
	byCall, stopCall := h.Subscribe(t.Context(), "ann")

	cancel()
	stopCall()
	stopCall()
	for name, ch := range map[string]<-chan Click{"context": byContext, "call": byCall} {
		select {
		case _, ok := <-ch:
			if ok {
				t.Errorf("%s: got a click, want a closed channel", name)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the channel was not closed", name)
		}
	}
	stop()
	if len(h.subs) != 0 {
		t.Errorf("the hub still holds %d owners", len(h.subs))
	}
	h.Publish(Click{OwnerID: "ann"})
}

func TestHubConcurrentUse(t *testing.T) {
	h := NewHub()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 500 {
				h.Publish(Click{OwnerID: "ann"})
			}
		}()
		go func() {
			defer wg.Done()
			for range 100 {
				_, stop := h.Subscribe(t.Context(), "ann")
				stop()
			}
		}()
	}
	wg.Wait()
}

func TestCountersRestore(t *testing.T) {
	c := NewCounters()
	defer c.Close()
	hour := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	if err := c.Restore(t.Context(), []HourTotal{{"a", hour, 3}, {"a", hour.Add(time.Hour), 2}, {"b", hour, 1}, {"", hour, 9}}); err != nil {
		t.Fatal(err)
	}
	c.Add([]Click{{Code: "a", At: hour.Add(5 * time.Minute)}})

	w := Window{From: hour, To: hour.Add(24 * time.Hour)}
	series, err := c.Series(t.Context(), "a", w, GranularityHour)
	if err != nil || len(series) != 2 || series[0].Clicks != 4 || series[1].Clicks != 2 {
		t.Errorf("Series = %+v, %v; want 4 and 2: new clicks add to the restored ones", series, err)
	}
	top, err := c.Top(t.Context(), w, 10)
	if err != nil || len(top) != 2 || top[0] != (Total{"a", 6}) {
		t.Errorf("Top = %+v, %v", top, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Restore(ctx, nil); err == nil {
		t.Error("Restore ignored a cancelled context")
	}
}
