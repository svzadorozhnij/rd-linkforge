package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skskuzan/rd-linkforge/internal/link"
)

// uniqueViolation is the SQLSTATE PostgreSQL reports when a unique index rejects a row.
const uniqueViolation = "23505"

// untranslatableText is the SQLSTATE for text that PostgreSQL cannot hold: a zero byte or
// broken UTF-8.
const untranslatableText = "22021"

// linkCodeConstraint is the name PostgreSQL gives the UNIQUE constraint on links.code.
const linkCodeConstraint = "links_code_key"

// LinkStore keeps links in PostgreSQL. It is safe for concurrent use, because the pool is.
type LinkStore struct {
	pool *pgxpool.Pool
}

var _ link.Store = (*LinkStore)(nil)

// NewLinkStore returns a LinkStore that runs its queries on pool.
func NewLinkStore(pool *pgxpool.Pool) *LinkStore {
	return &LinkStore{pool: pool}
}

// Create inserts l and returns it with the ID the database assigned; l.ID is ignored.
func (s *LinkStore) Create(ctx context.Context, l link.Link) (link.Link, error) {
	createdAt := l.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	createdAt = createdAt.UTC()

	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO links (code, target_url, owner_id, expires_at, created_at)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id`,
		l.Code, l.Target, l.OwnerID, nullTime(l.ExpiresAt), createdAt,
	).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == linkCodeConstraint {
			return link.Link{}, fmt.Errorf("create link %q: %w", l.Code, link.ErrAliasTaken)
		}
		return link.Link{}, fmt.Errorf("create link %q: %w", l.Code, err)
	}

	l.ID = uint64(id)
	l.CreatedAt = createdAt
	if !l.ExpiresAt.IsZero() {
		l.ExpiresAt = l.ExpiresAt.UTC()
	}
	return l, nil
}

// ByCode returns the link with code, expired or not: expiry is the Service's decision.
func (s *LinkStore) ByCode(ctx context.Context, code string) (link.Link, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT id, code, target_url, owner_id, expires_at, created_at
		 FROM links
		 WHERE code = $1`,
		code,
	)
	l, err := scanLink(row)
	if noSuchRow(err) {
		return link.Link{}, fmt.Errorf("find link %q: %w", code, link.ErrNotFound)
	}
	if err != nil {
		return link.Link{}, fmt.Errorf("find link %q: %w", code, err)
	}
	return l, nil
}

// noSuchRow reports that a lookup by text found nothing. A value that PostgreSQL cannot hold
// counts as well: no row can have it, so it is a miss and not a failure of the database.
func noSuchRow(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, pgx.ErrNoRows) || errors.As(err, &pgErr) && pgErr.Code == untranslatableText
}

// ListByOwner returns the owner's links with an ID above the page cursor, in ID order.
func (s *LinkStore) ListByOwner(ctx context.Context, ownerID string, page link.Page) ([]link.Link, error) {
	page = page.Normalize()
	afterID, err := page.AfterID()
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx,
		`SELECT id, code, target_url, owner_id, expires_at, created_at
		 FROM links
		 WHERE owner_id = $1 AND id > $2
		 ORDER BY id
		 LIMIT $3`,
		ownerID, int64(afterID), page.Limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list links of %q: %w", ownerID, err)
	}

	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (link.Link, error) {
		return scanLink(row)
	})
	if err != nil {
		return nil, fmt.Errorf("list links of %q: %w", ownerID, err)
	}
	return links, nil
}

// Delete removes the link with id. An unknown id gives link.ErrNotFound.
func (s *LinkStore) Delete(ctx context.Context, id uint64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM links WHERE id = $1`, int64(id))
	if err != nil {
		return fmt.Errorf("delete link %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete link %d: %w", id, link.ErrNotFound)
	}
	return nil
}

func scanLink(row pgx.Row) (link.Link, error) {
	var (
		l         link.Link
		id        int64
		expiresAt *time.Time
	)
	if err := row.Scan(&id, &l.Code, &l.Target, &l.OwnerID, &expiresAt, &l.CreatedAt); err != nil {
		return link.Link{}, err
	}
	l.ID = uint64(id)
	l.CreatedAt = l.CreatedAt.UTC()
	if expiresAt != nil {
		l.ExpiresAt = expiresAt.UTC()
	}
	return l, nil
}

// nullTime maps the zero time, which means "never" in the domain, to SQL NULL.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}
