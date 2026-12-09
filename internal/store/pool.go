package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OpenPool returns a connection pool of at most maxConns connections
// (DB_MAX_CONNS). Connections open on first use.
func OpenPool(ctx context.Context, databaseURL string, maxConns int) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: parse database URL: %w", err)
	}
	cfg.MaxConns = int32(min(maxConns, 1<<30)) //nolint:gosec // clamped
	return pgxpool.NewWithConfig(ctx, cfg)
}
