package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/auth"
)

func TestUserStoreCreateAndByEmail(t *testing.T) {
	s := NewUserStore(testPool(t))
	ctx := context.Background()

	created, err := s.Create(ctx, auth.User{Email: "Ann@Example.com", PasswordHash: "hash-1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(created.ID) != 36 || created.CreatedAt.IsZero() || time.Since(created.CreatedAt) > time.Minute {
		t.Errorf("Create = %+v: want a UUID and the creation time from the database", created)
	}
	if created.Email != "Ann@Example.com" || created.PasswordHash != "hash-1" {
		t.Errorf("Create changed the fields: %+v", created)
	}

	for _, email := range []string{"Ann@Example.com", "ann@example.com", "ANN@EXAMPLE.COM"} {
		got, err := s.ByEmail(ctx, email)
		if err != nil || got.ID != created.ID || got.PasswordHash != "hash-1" {
			t.Errorf("ByEmail(%q) = %+v, %v", email, got, err)
		}
	}
}

func TestUserStoreEmailIsUniqueIgnoringCase(t *testing.T) {
	s := NewUserStore(testPool(t))
	ctx := context.Background()
	if _, err := s.Create(ctx, auth.User{Email: "ann@example.com", PasswordHash: "h"}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Create(ctx, auth.User{Email: "ANN@example.com", PasswordHash: "h2"}); !errors.Is(err, auth.ErrEmailTaken) {
		t.Errorf("err = %v, want auth.ErrEmailTaken", err)
	}
}

func TestUserStoreByEmailNotFound(t *testing.T) {
	s := NewUserStore(testPool(t))

	if _, err := s.ByEmail(context.Background(), "nobody@example.com"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("err = %v, want auth.ErrUserNotFound", err)
	}
}

func TestUserStoreCanceledContext(t *testing.T) {
	s := NewUserStore(testPool(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.Create(ctx, auth.User{Email: "a@b.c", PasswordHash: "h"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Create err = %v, want context.Canceled", err)
	}
	if _, err := s.ByEmail(ctx, "a@b.c"); !errors.Is(err, context.Canceled) {
		t.Errorf("ByEmail err = %v, want context.Canceled", err)
	}
}
