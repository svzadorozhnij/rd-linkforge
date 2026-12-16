package postgres

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/base62"
	"github.com/skskuzan/rd-linkforge/internal/link"
)

func newLink(code, owner string) link.Link {
	return link.Link{
		ID:        999, // the store must ignore it
		Code:      code,
		Target:    "https://example.com/" + code,
		OwnerID:   owner,
		CreatedAt: time.Date(2030, 1, 2, 3, 4, 5, 123456000, time.UTC),
	}
}

func mustCreate(t *testing.T, s *LinkStore, l link.Link) link.Link {
	t.Helper()

	got, err := s.Create(context.Background(), l)
	if err != nil {
		t.Fatalf("Create(%q): %v", l.Code, err)
	}

	return got
}

func TestLinkStoreCreateAssignsIDs(t *testing.T) {
	s := NewLinkStore(testPool(t))

	for want := uint64(1); want <= 3; want++ {
		got := mustCreate(t, s, newLink(fmt.Sprint("c", want), "u1"))
		if got.ID != want {
			t.Errorf("ID = %d, want %d: the database assigns it and the caller's ID is ignored", got.ID, want)
		}
	}
}

func TestLinkStoreRoundTrip(t *testing.T) {
	s := NewLinkStore(testPool(t))
	ctx := context.Background()

	withExpiry := newLink("exp", "u1")
	withExpiry.ExpiresAt = time.Date(2031, 5, 6, 7, 8, 9, 0, time.UTC)
	created := mustCreate(t, s, withExpiry)
	mustCreate(t, s, newLink("never", "u1"))

	got, err := s.ByCode(ctx, "exp")
	if err != nil {
		t.Fatalf("ByCode: %v", err)
	}
	if got.ID != created.ID || got.Code != "exp" || got.Target != "https://example.com/exp" || got.OwnerID != "u1" {
		t.Errorf("ByCode = %+v", got)
	}
	if !got.ExpiresAt.Equal(withExpiry.ExpiresAt) || !got.CreatedAt.Equal(withExpiry.CreatedAt) {
		t.Errorf("times = %v, %v; want %v, %v", got.ExpiresAt, got.CreatedAt, withExpiry.ExpiresAt, withExpiry.CreatedAt)
	}

	never, err := s.ByCode(ctx, "never")
	if err != nil || !never.ExpiresAt.IsZero() {
		t.Errorf("a link without expiry came back as %v, %v; want the zero time", never.ExpiresAt, err)
	}
}

func TestLinkStoreByCodeReturnsExpiredLinks(t *testing.T) {
	s := NewLinkStore(testPool(t))
	old := newLink("old", "u1")
	old.ExpiresAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	mustCreate(t, s, old)

	if _, err := s.ByCode(context.Background(), "old"); err != nil {
		t.Errorf("ByCode of an expired link = %v: the Service decides about expiry, the store returns it", err)
	}
}

func TestLinkStoreByCodeNotFound(t *testing.T) {
	s := NewLinkStore(testPool(t))

	if _, err := s.ByCode(context.Background(), "nope"); !errors.Is(err, link.ErrNotFound) {
		t.Errorf("err = %v, want link.ErrNotFound", err)
	}
}

func TestLinkStoreDuplicateCode(t *testing.T) {
	s := NewLinkStore(testPool(t))
	mustCreate(t, s, newLink("same", "u1"))

	_, err := s.Create(context.Background(), newLink("same", "u2"))
	if !errors.Is(err, link.ErrAliasTaken) {
		t.Fatalf("err = %v, want link.ErrAliasTaken", err)
	}

	got, err := s.ListByOwner(context.Background(), "u2", link.Page{})
	if err != nil || len(got) != 0 {
		t.Errorf("the rejected link was stored: %v, %v", got, err)
	}
}

func TestLinkStoreListByOwnerPages(t *testing.T) {
	s := NewLinkStore(testPool(t))
	for i := 1; i <= 7; i++ {
		owner := "a"
		if i%3 == 0 {
			owner = "b"
		}
		mustCreate(t, s, newLink(fmt.Sprint("c", i), owner))
	}
	ctx := context.Background()

	var codes []string
	page := link.Page{Limit: 2}
	for rounds := 0; rounds < 10; rounds++ {
		got, err := s.ListByOwner(ctx, "a", page)
		if err != nil {
			t.Fatalf("ListByOwner: %v", err)
		}
		if len(got) == 0 {
			break
		}
		for _, l := range got {
			if l.OwnerID != "a" {
				t.Errorf("link of %q in the list of a", l.OwnerID)
			}
			codes = append(codes, l.Code)
		}
		page.Cursor = base62.Encode(got[len(got)-1].ID)
	}
	if fmt.Sprint(codes) != "[c1 c2 c4 c5 c7]" {
		t.Errorf("walking the pages gave %v, want [c1 c2 c4 c5 c7] in ID order", codes)
	}

	if _, err := s.ListByOwner(ctx, "a", link.Page{Cursor: "!!"}); !errors.Is(err, link.ErrInvalidCursor) {
		t.Errorf("bad cursor err = %v, want link.ErrInvalidCursor", err)
	}
	if got, err := s.ListByOwner(ctx, "nobody", link.Page{}); err != nil || len(got) != 0 {
		t.Errorf("unknown owner = %v, %v", got, err)
	}
}

func TestLinkStoreListUsesTheDefaultLimit(t *testing.T) {
	const defaultLimit = 20 // the default page limit of homework 2

	s := NewLinkStore(testPool(t))
	for i := 0; i < defaultLimit+5; i++ {
		mustCreate(t, s, newLink(fmt.Sprint("c", i), "u1"))
	}

	got, err := s.ListByOwner(context.Background(), "u1", link.Page{})
	if err != nil || len(got) != defaultLimit {
		t.Errorf("len = %d, %v; want the default limit %d", len(got), err, defaultLimit)
	}
}

func TestLinkStoreDelete(t *testing.T) {
	s := NewLinkStore(testPool(t))
	ctx := context.Background()
	first := mustCreate(t, s, newLink("gone", "u1"))

	if err := s.Delete(ctx, first.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.ByCode(ctx, "gone"); !errors.Is(err, link.ErrNotFound) {
		t.Errorf("ByCode after Delete = %v, want link.ErrNotFound", err)
	}
	if err := s.Delete(ctx, first.ID); !errors.Is(err, link.ErrNotFound) {
		t.Errorf("second Delete = %v, want link.ErrNotFound", err)
	}
	if _, err := s.Create(ctx, newLink("gone", "u2")); err != nil {
		t.Errorf("the code of a deleted link must be free again: %v", err)
	}
}

func TestLinkStoreCanceledContext(t *testing.T) {
	s := NewLinkStore(testPool(t))
	created := mustCreate(t, s, newLink("c1", "u1"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.Create(ctx, newLink("c2", "u1")); !errors.Is(err, context.Canceled) {
		t.Errorf("Create err = %v, want context.Canceled", err)
	}
	if _, err := s.ByCode(ctx, "c1"); !errors.Is(err, context.Canceled) {
		t.Errorf("ByCode err = %v, want context.Canceled", err)
	}
	if _, err := s.ListByOwner(ctx, "u1", link.Page{}); !errors.Is(err, context.Canceled) {
		t.Errorf("ListByOwner err = %v, want context.Canceled", err)
	}
	if err := s.Delete(ctx, created.ID); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete err = %v, want context.Canceled", err)
	}
	if _, err := s.ByCode(context.Background(), "c2"); !errors.Is(err, link.ErrNotFound) {
		t.Errorf("a cancelled Create stored the link: %v", err)
	}
}

func TestLinkStoreConcurrentCreate(t *testing.T) {
	s := NewLinkStore(testPool(t))
	ctx := context.Background()

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids []int
	)
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := s.Create(ctx, newLink(fmt.Sprint("c", i), "u1"))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids = append(ids, int(l.ID))
			mu.Unlock()
		}()
	}
	wg.Wait()

	sort.Ints(ids)
	for i, id := range ids {
		if id != i+1 {
			t.Fatalf("IDs = %v, want 1..30 without gaps or repeats", ids)
		}
	}

	var taken, created int
	var mu2 sync.Mutex
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Create(ctx, newLink("race", "u1"))
			mu2.Lock()
			defer mu2.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, link.ErrAliasTaken):
				taken++
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if created != 1 || taken != 9 {
		t.Errorf("same code from 10 goroutines: created %d, taken %d; want 1 and 9", created, taken)
	}
}
