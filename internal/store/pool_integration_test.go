//go:build integration

package store

import (
	"context"
	"testing"
	"time"

	"drone-telemetry/internal/testutil/pgtest"
)

// The Pinger keeps one connection of its own: it opens on the first ping,
// is reused, and opens again after a ping fails on it.
func TestPingerUsesAConnectionOfItsOwn(t *testing.T) {
	url := pgtest.NewDatabase(t)
	p := NewPinger(url)
	defer p.Close(context.Background())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := p.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	first := p.conn
	if err := p.Ping(ctx); err != nil || p.conn != first {
		t.Fatalf("second ping: %v, same connection %v", err, p.conn == first)
	}
	// The connection breaks (the database restarted, say): the ping fails,
	// and the next opens a new one.
	_ = first.Close(ctx)
	if err := p.Ping(ctx); err == nil || p.conn != nil {
		t.Fatalf("ping on a closed connection: %v", err)
	}
	if err := p.Ping(ctx); err != nil || p.conn == nil || p.conn == first {
		t.Fatalf("ping after reconnecting: %v", err)
	}
	p.Close(ctx)
	p.Close(ctx) // twice is fine
}
