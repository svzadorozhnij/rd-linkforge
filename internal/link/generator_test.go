package link

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// idStore assigns IDs the way a database does and rejects a code it already holds.
type idStore struct {
	NoopStore

	mu      sync.Mutex
	lastID  uint64
	byCode  map[string]Link
	gotIDs  []uint64
	creates int
}

func newIDStore(taken ...string) *idStore {
	s := &idStore{byCode: map[string]Link{}}
	for _, code := range taken {
		s.lastID++
		s.byCode[code] = Link{ID: s.lastID, Code: code}
	}
	return s
}

func (s *idStore) Create(_ context.Context, l Link) (Link, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.creates++
	s.gotIDs = append(s.gotIDs, l.ID)
	if _, ok := s.byCode[l.Code]; ok {
		return Link{}, fmt.Errorf("insert %q: %w", l.Code, ErrAliasTaken)
	}
	s.lastID++
	l.ID = s.lastID
	s.byCode[l.Code] = l
	return l, nil
}

// scriptedCodes returns its codes in order, then fails.
type scriptedCodes struct {
	mu    sync.Mutex
	codes []string
	calls int
	err   error
}

func (g *scriptedCodes) Next() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.calls++
	if g.err != nil {
		return "", g.err
	}
	if len(g.codes) == 0 {
		return "", errors.New("scriptedCodes: out of codes")
	}
	code := g.codes[0]
	g.codes = g.codes[1:]
	return code, nil
}

// counterCodes hands out distinct codes forever.
type counterCodes struct {
	mu sync.Mutex
	n  int
}

func (g *counterCodes) Next() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.n++
	return fmt.Sprintf("g%05d", g.n), nil
}

func shortenReq() ShortenRequest {
	return ShortenRequest{Target: "https://example.com", OwnerID: "u1"}
}

func TestShortenWithGeneratorLeavesTheIDToTheStore(t *testing.T) {
	st := newIDStore("taken1", "taken2")
	gen := &scriptedCodes{codes: []string{"fresh1"}}
	svc := NewService(st, WithCodeGenerator(gen), WithFirstID(500))

	got, err := svc.Shorten(context.Background(), shortenReq())
	if err != nil {
		t.Fatalf("Shorten: %v", err)
	}
	if got.Code != "fresh1" {
		t.Errorf("Code = %q, want the generated fresh1", got.Code)
	}
	if got.ID != 3 {
		t.Errorf("ID = %d, want 3 from the store", got.ID)
	}
	if len(st.gotIDs) != 1 || st.gotIDs[0] != 0 {
		t.Errorf("IDs passed to the store = %v, want [0]", st.gotIDs)
	}
}

func TestShortenWithGeneratorRetriesATakenCode(t *testing.T) {
	st := newIDStore("taken1", "taken2")
	gen := &scriptedCodes{codes: []string{"taken1", "taken2", "fresh1"}}
	svc := NewService(st, WithCodeGenerator(gen))

	got, err := svc.Shorten(context.Background(), shortenReq())
	if err != nil {
		t.Fatalf("Shorten: %v", err)
	}
	if got.Code != "fresh1" || gen.calls != 3 {
		t.Errorf("Code = %q after %d generator calls, want fresh1 after 3", got.Code, gen.calls)
	}
}

func TestShortenWithGeneratorGivesUpAfterThreeTakenCodes(t *testing.T) {
	st := newIDStore("taken1", "taken2", "taken3")
	gen := &scriptedCodes{codes: []string{"taken1", "taken2", "taken3", "fresh1"}}
	svc := NewService(st, WithCodeGenerator(gen))

	_, err := svc.Shorten(context.Background(), shortenReq())
	if !errors.Is(err, ErrAliasTaken) {
		t.Fatalf("err = %v, want ErrAliasTaken", err)
	}
	if gen.calls != 3 || st.creates != 3 {
		t.Errorf("generator calls = %d, creates = %d; want 3 and 3", gen.calls, st.creates)
	}
}

func TestShortenWithGeneratorUsesTheCallersAlias(t *testing.T) {
	st := newIDStore()
	gen := &scriptedCodes{codes: []string{"fresh1"}}
	svc := NewService(st, WithCodeGenerator(gen))

	req := shortenReq()
	req.Alias = "my-alias"
	got, err := svc.Shorten(context.Background(), req)
	if err != nil {
		t.Fatalf("Shorten: %v", err)
	}
	if got.Code != "my-alias" || gen.calls != 0 {
		t.Errorf("Code = %q, generator calls = %d; want my-alias and 0", got.Code, gen.calls)
	}
}

func TestShortenWithGeneratorDoesNotRetryATakenAlias(t *testing.T) {
	st := newIDStore("my-alias")
	gen := &scriptedCodes{codes: []string{"fresh1"}}
	svc := NewService(st, WithCodeGenerator(gen))

	req := shortenReq()
	req.Alias = "my-alias"
	_, err := svc.Shorten(context.Background(), req)

	var aliasErr *AliasError
	if !errors.As(err, &aliasErr) || aliasErr.Alias != "my-alias" || !errors.Is(err, ErrAliasTaken) {
		t.Fatalf("err = %v, want *AliasError for my-alias wrapping ErrAliasTaken", err)
	}
	if st.creates != 1 || gen.calls != 0 {
		t.Errorf("creates = %d, generator calls = %d; want 1 and 0", st.creates, gen.calls)
	}
}

func TestShortenWithGeneratorWrapsTheGeneratorError(t *testing.T) {
	boom := errors.New("entropy ran out")
	st := newIDStore()
	svc := NewService(st, WithCodeGenerator(&scriptedCodes{err: boom}))

	_, err := svc.Shorten(context.Background(), shortenReq())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the generator error", err)
	}
	if st.creates != 0 {
		t.Errorf("creates = %d, want 0", st.creates)
	}
}

func TestShortenWithGeneratorStillValidates(t *testing.T) {
	gen := &scriptedCodes{codes: []string{"fresh1"}}
	svc := NewService(newIDStore(), WithCodeGenerator(gen))

	req := shortenReq()
	req.Target = "ftp://example.com"
	if _, err := svc.Shorten(context.Background(), req); !errors.Is(err, ErrUnsupportedScheme) {
		t.Errorf("err = %v, want ErrUnsupportedScheme", err)
	}
	if gen.calls != 0 {
		t.Errorf("generator calls = %d, want 0 for an invalid request", gen.calls)
	}
}

func TestShortenWithGeneratorIsSafeForConcurrentUse(t *testing.T) {
	const goroutines = 50

	st := newIDStore()
	svc := NewService(st, WithCodeGenerator(&counterCodes{}))

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		codes = map[string]bool{}
		ids   = map[uint64]bool{}
	)
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := svc.Shorten(context.Background(), shortenReq())
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			codes[l.Code] = true
			ids[l.ID] = true
		}()
	}
	wg.Wait()

	if len(codes) != goroutines || len(ids) != goroutines {
		t.Errorf("distinct codes = %d, distinct IDs = %d; want %d each", len(codes), len(ids), goroutines)
	}
}
