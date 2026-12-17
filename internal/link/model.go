// Package link holds the domain model and the contracts its consumers require.
// It may not import a transport or a storage package.
package link

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/base62"
)

var (
	ErrEmptyTarget       = errors.New("link: empty target")
	ErrUnsupportedScheme = errors.New("link: unsupported scheme")
	ErrInvalidTarget     = errors.New("link: target is not a valid URL with a host")
	ErrInternalTarget    = errors.New("link: target is an internal address")
	ErrNotFound          = errors.New("link: not found")
	ErrAliasTaken        = errors.New("link: alias already taken")
	ErrInvalidAlias      = errors.New("link: invalid alias")
	ErrReservedAlias     = errors.New("link: reserved alias")
	ErrForbidden         = errors.New("link: forbidden")
	ErrExpired           = errors.New("link: expired")
	ErrInvalidExpiry     = errors.New("link: invalid expiry")
	ErrEmptyOwner        = errors.New("link: owner is required")
	ErrInvalidCursor     = errors.New("link: invalid cursor")
)

const (
	DefaultPageLimit = 20
	MaxPageLimit     = 100
)

// Link is a shortened URL. A zero ExpiresAt means it never expires.
type Link struct {
	ID        uint64
	Code      string
	Target    string
	OwnerID   string
	CreatedAt time.Time
	ExpiresAt time.Time
}

func New(id uint64, target string) (Link, error) {
	if len(target) == 0 {
		return Link{}, ErrEmptyTarget
	}

	allowsPrefixes := []string{"http://", "https://"}

	hasError := true

	for i := range allowsPrefixes {
		if strings.HasPrefix(target, allowsPrefixes[i]) {
			hasError = false
		}
	}
	if hasError {
		return Link{}, ErrUnsupportedScheme
	}
	// The parse error quotes the target, which may hold credentials, so it is dropped.
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" {
		return Link{}, ErrInvalidTarget
	}
	if isInternalHost(u.Hostname()) {
		return Link{}, ErrInternalTarget
	}
	result := Link{ID: id,
		Code:      base62.EncodeWidth(id, 6),
		Target:    target,
		CreatedAt: time.Now().UTC(),
	}

	return result, nil
}

// ShortenRequest carries everything needed to create a link. An empty Alias
// asks for a generated code.
type ShortenRequest struct {
	Target    string
	Alias     string
	OwnerID   string
	ExpiresAt time.Time
}

// Page describes one slice of a cursor-paginated listing.
type Page struct {
	Cursor string
	Limit  int
}

func (p Page) Normalize() Page {
	if p.Limit <= 0 {
		p.Limit = DefaultPageLimit
	} else if p.Limit > MaxPageLimit {
		p.Limit = MaxPageLimit
	}
	return p
}

func (p Page) AfterID() (uint64, error) {
	if p.Cursor == "" {
		return 0, nil
	}
	v, err := base62.Decode(p.Cursor)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalidCursor, err)
	}
	return v, nil
}

type AliasError struct {
	Alias string
	Err   error
}

func (e *AliasError) Error() string {
	return fmt.Sprintf("alias %q: %v", e.Alias, e.Err)
}
func (e *AliasError) Unwrap() error {
	return e.Err
}
