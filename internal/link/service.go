package link

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/base62"
)

// maxShortenAttempts bounds how many codes Shorten tries before it gives up on a taken one.
const maxShortenAttempts = 3

// CodeGenerator hands out random short codes. A generator is safe for concurrent use.
type CodeGenerator interface {
	Next() (string, error)
}

// Metrics is told whether a lookup was answered by the cache. It must be safe for
// concurrent use.
type Metrics interface {
	ObserveCacheLookup(hit bool)
}

// Service is the link use-case layer: it shortens, resolves and deletes links.
//
// Resolve, List and Delete may be called from many goroutines at once when the
// store and the cache allow it. So may Shorten when a CodeGenerator is set,
// because then the in-memory counter is not used; without one, Shorten is not
// safe for concurrent use.
type Service struct {
	store   Store
	cache   Cache
	metrics Metrics // nil records nothing
	codes   CodeGenerator
	nextID  uint64
	now     func() time.Time
}

var _ Shortener = (*Service)(nil)

func (s *Service) Shorten(ctx context.Context, req ShortenRequest) (Link, error) {
	if err := ctx.Err(); err != nil {
		return Link{}, err
	}
	if req.OwnerID == "" {
		return Link{}, ErrEmptyOwner
	}
	id := s.nextID
	if s.codes != nil {
		// With a generator the store assigns the ID, and the counter stays untouched.
		id = 0
	}
	link, err := New(id, req.Target)
	if err != nil {
		return Link{}, err
	}
	now := s.now()
	if !req.ExpiresAt.IsZero() && !req.ExpiresAt.After(now) {
		return Link{}, ErrInvalidExpiry
	}
	if req.Alias != "" {
		if err := validateAlias(req.Alias); err != nil {
			return Link{}, &AliasError{Alias: req.Alias, Err: err}
		}
	}

	link.OwnerID = req.OwnerID
	link.ExpiresAt = req.ExpiresAt
	link.CreatedAt = now.UTC()
	if s.codes != nil {
		return s.shortenGenerated(ctx, link, req.Alias)
	}
	for range maxShortenAttempts {
		link.ID = s.nextID
		link.Code = req.Alias
		if link.Code == "" {
			link.Code = base62.EncodeWidth(link.ID, 6)
		}
		created, err := s.store.Create(ctx, link)
		if err == nil {
			s.nextID++
			return created, nil
		}
		if !errors.Is(err, ErrAliasTaken) {
			return Link{}, fmt.Errorf("create link: %w", err)
		}
		if req.Alias != "" {
			return Link{}, &AliasError{Alias: req.Alias, Err: err}
		}
		s.nextID++
	}
	return Link{}, &AliasError{Alias: link.Code, Err: ErrAliasTaken}
}

// shortenGenerated creates link with ID 0 so the store assigns it. A caller's alias is
// used as is; otherwise codes come from the generator, and a taken one is retried.
func (s *Service) shortenGenerated(ctx context.Context, link Link, alias string) (Link, error) {
	if alias != "" {
		link.Code = alias
		created, err := s.store.Create(ctx, link)
		if errors.Is(err, ErrAliasTaken) {
			return Link{}, &AliasError{Alias: alias, Err: err}
		}
		if err != nil {
			return Link{}, fmt.Errorf("create link: %w", err)
		}
		return created, nil
	}

	var err error
	for range maxShortenAttempts {
		if link.Code, err = s.codes.Next(); err != nil {
			return Link{}, fmt.Errorf("generate code: %w", err)
		}
		var created Link
		created, err = s.store.Create(ctx, link)
		if err == nil {
			return created, nil
		}
		if !errors.Is(err, ErrAliasTaken) {
			return Link{}, fmt.Errorf("create link: %w", err)
		}
	}
	return Link{}, fmt.Errorf("no free code after %d attempts: %w", maxShortenAttempts, err)
}

func (s *Service) Resolve(ctx context.Context, code string) (Link, error) {
	if err := ctx.Err(); err != nil {
		return Link{}, err
	}
	var l Link
	var hit bool
	if s.cache != nil {
		l, hit = s.cache.Get(code)
		if s.metrics != nil {
			s.metrics.ObserveCacheLookup(hit)
		}
	}
	if !hit {
		var err error
		l, err = s.store.ByCode(ctx, code)
		if err != nil {
			return Link{}, fmt.Errorf("resolve link %q: %w", code, err)
		}
		if s.cache != nil {
			s.cache.Put(code, l)
		}
	}
	if !l.ExpiresAt.IsZero() && !s.now().Before(l.ExpiresAt) {
		return Link{}, ErrExpired
	}
	return l, nil
}

func (s *Service) List(ctx context.Context, ownerID string, page Page) ([]Link, error) {
	if err := ctx.Err(); err != nil {
		return []Link{}, err
	}
	if ownerID == "" {
		return nil, ErrEmptyOwner
	}
	return s.store.ListByOwner(ctx, ownerID, page.Normalize())
}

func (s *Service) Delete(ctx context.Context, ownerID, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ownerID == "" {
		return ErrEmptyOwner
	}
	l, err := s.store.ByCode(ctx, code)
	if err != nil {
		return fmt.Errorf("find link to delete %q: %w", code, err)
	}
	if l.OwnerID != ownerID {
		return ErrForbidden
	}
	if err := s.store.Delete(ctx, l.ID); err != nil {
		return fmt.Errorf("delete link %q: %w", code, err)
	}
	if s.cache != nil {
		s.cache.Delete(code)
	}
	return nil
}

type Option func(*Service)

// WithClock replaces the time source, so that tests can control time.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.now = now
	}
}

// WithMetrics sets where the cache lookups of Resolve are recorded.
func WithMetrics(m Metrics) Option {
	return func(s *Service) {
		s.metrics = m
	}
}

// WithFirstID sets the ID handed out first. Values below 1 are ignored.
func WithFirstID(id uint64) Option {
	return func(s *Service) {
		if id >= 1 {
			s.nextID = id
		}
	}
}

// WithCodeGenerator makes Shorten take generated codes from g, and leave the ID to the
// store: a link is created with ID 0 and the store returns it with the ID it assigned.
func WithCodeGenerator(g CodeGenerator) Option {
	return func(s *Service) {
		s.codes = g
	}
}

func NewService(store Store, opts ...Option) *Service {
	s := &Service{store: store, nextID: 1, now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func validateAlias(alias string) error {
	switch strings.ToLower(alias) {
	case "api", "ws", "healthz", "readyz", "metrics", "admin":
		return ErrReservedAlias
	}
	if len(alias) < 3 || len(alias) > 32 {
		return ErrInvalidAlias
	}
	for _, c := range alias {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		return ErrInvalidAlias
	}
	return nil
}
