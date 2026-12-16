package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/link"
)

func TestTextThatPostgresCannotHoldIsNotFound(t *testing.T) {
	pool := testPool(t)

	for _, text := range []string{"\x00", "a\xff"} {
		if _, err := NewLinkStore(pool).ByCode(context.Background(), text); !errors.Is(err, link.ErrNotFound) {
			t.Errorf("ByCode(%q) err = %v, want link.ErrNotFound", text, err)
		}
		if _, err := NewUserStore(pool).ByEmail(context.Background(), text); !errors.Is(err, auth.ErrUserNotFound) {
			t.Errorf("ByEmail(%q) err = %v, want auth.ErrUserNotFound", text, err)
		}
	}
}
