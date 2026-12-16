package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// testPool connects to the database of LF_TEST_PG_DSN, applies the schema and empties the tables.
// The tests are skipped when the variable is not set.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	dsn := os.Getenv("LF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("LF_TEST_PG_DSN is not set: run `docker compose up -d --wait postgres` and see the README")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE links, users RESTART IDENTITY`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	return pool
}

func TestMigrateCanRunTwice(t *testing.T) {
	pool := testPool(t)

	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}
