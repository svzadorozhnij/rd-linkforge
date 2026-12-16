package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skskuzan/rd-linkforge/internal/auth"
)

// UserStore keeps accounts in PostgreSQL. It is safe for concurrent use, because the pool is.
// It does not validate values: that belongs to the auth service.
type UserStore struct {
	pool *pgxpool.Pool
}

var _ auth.UserStore = (*UserStore)(nil)

// NewUserStore returns a UserStore that runs its queries on pool.
func NewUserStore(pool *pgxpool.Pool) *UserStore {
	return &UserStore{pool: pool}
}

// Create inserts u and returns it with the ID and creation time the database assigned.
// An email already taken, in any letter case, gives auth.ErrEmailTaken.
func (s *UserStore) Create(ctx context.Context, u auth.User) (auth.User, error) {
	err := s.pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash)
		 VALUES ($1, $2)
		 RETURNING id::text, created_at`,
		u.Email, u.PasswordHash,
	).Scan(&u.ID, &u.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return auth.User{}, fmt.Errorf("create user: %w", auth.ErrEmailTaken)
		}
		return auth.User{}, fmt.Errorf("create user: %w", err)
	}

	u.CreatedAt = u.CreatedAt.UTC()
	return u, nil
}

// ByEmail returns the user whose email matches, ignoring letter case.
func (s *UserStore) ByEmail(ctx context.Context, email string) (auth.User, error) {
	var u auth.User
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, email, password_hash, created_at
		 FROM users
		 WHERE lower(email) = lower($1)`,
		email,
	).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.User{}, fmt.Errorf("find user: %w", auth.ErrUserNotFound)
	}
	if err != nil {
		return auth.User{}, fmt.Errorf("find user: %w", err)
	}

	u.CreatedAt = u.CreatedAt.UTC()
	return u, nil
}
