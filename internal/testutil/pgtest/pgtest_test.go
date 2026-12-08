//go:build integration

package pgtest

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(Run(m)) }

func TestEachTestGetsItsOwnDatabase(t *testing.T) {
	a, b := NewPool(t), NewPool(t)
	ctx := t.Context()

	if _, err := a.Exec(ctx, "CREATE TABLE probe (x int); INSERT INTO probe VALUES (42)"); err != nil {
		t.Fatalf("write to first database: %v", err)
	}
	var x int
	if err := a.QueryRow(ctx, "SELECT x FROM probe").Scan(&x); err != nil || x != 42 {
		t.Fatalf("read back = %d, %v; want 42", x, err)
	}

	var tables int
	if err := b.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE tablename = 'probe'").Scan(&tables); err != nil {
		t.Fatalf("query second database: %v", err)
	}
	if tables != 0 {
		t.Fatal("second database sees the first database's table")
	}

	var version string
	if err := a.QueryRow(ctx, "SHOW server_version").Scan(&version); err != nil || version[:3] != "16." {
		t.Fatalf("server_version = %q, %v; want 16.x", version, err)
	}
	if got := a.Config().MaxConns; got != poolMaxConns {
		t.Fatalf("pool MaxConns = %d, want %d", got, poolMaxConns)
	}
	var maxConns string
	if err := a.QueryRow(ctx, "SHOW max_connections").Scan(&maxConns); err != nil || maxConns != "500" {
		t.Fatalf("max_connections = %q, %v; want 500", maxConns, err)
	}
	if host, port, err := HostPort(); err != nil || host == "" || port == "" {
		t.Fatalf("HostPort = %q, %q, %v", host, port, err)
	}
}
