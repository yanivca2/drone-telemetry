package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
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

// Pinger checks the database over a connection of its own, outside the
// pool, so a pool whose connections are all busy (long area searches, say)
// is never taken for a database that does not answer. The connection opens
// on the first ping and again after a failed one. Pings from one goroutine
// at a time.
type Pinger struct {
	databaseURL string
	conn        *pgx.Conn
}

// NewPinger returns a Pinger for the database at databaseURL.
func NewPinger(databaseURL string) *Pinger { return &Pinger{databaseURL: databaseURL} }

// Ping checks that the database answers by ctx's deadline.
func (p *Pinger) Ping(ctx context.Context) error {
	if p.conn == nil {
		conn, err := pgx.Connect(ctx, p.databaseURL)
		if err != nil {
			return err
		}
		p.conn = conn
	}
	if err := p.conn.Ping(ctx); err != nil {
		p.Close(ctx)
		return err
	}
	return nil
}

// Close closes the Pinger's connection, if open; once ctx ends it drops the
// connection without saying goodbye to the server.
func (p *Pinger) Close(ctx context.Context) {
	if p.conn != nil {
		_ = p.conn.Close(ctx)
		p.conn = nil
	}
}
