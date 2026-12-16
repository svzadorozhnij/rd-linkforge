// Package postgres stores links and users in PostgreSQL.
package postgres

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

// Migrate creates the tables and the indexes that are missing. It can run again.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, schema, pgx.QueryExecModeSimpleProtocol)

	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}
