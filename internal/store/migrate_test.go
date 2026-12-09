package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

// Failures that need no database.

func TestMigrateRejectsABadURL(t *testing.T) {
	t.Parallel()
	err := MigrateUp(t.Context(), "postgres://host:notaport/db")
	if err == nil || !strings.Contains(err.Error(), "parse database URL") {
		t.Fatalf("err = %v, want a parse error", err)
	}
}

func TestMigrateFailsWhenTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()
	// Port 1 on loopback refuses connections at once.
	err := MigrateUp(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=2")
	if err == nil || !strings.Contains(err.Error(), "connect to database") {
		t.Fatalf("err = %v, want a connect error", err)
	}
}

func TestMigrateFailsWhenItsContextIsDone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := MigrateDown(ctx, "postgres://u:p@127.0.0.1:1/db?sslmode=disable")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestMigrateFailsWithoutMigrations(t *testing.T) {
	t.Parallel()
	err := runMigrations(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable", fstest.MapFS{}, nil)
	if err == nil || !strings.Contains(err.Error(), "read migrations") {
		t.Fatalf("err = %v, want a read error", err)
	}
}

func TestEveryMigrationHasUpAndDown(t *testing.T) {
	t.Parallel()
	entries, err := migrations.ReadDir("migrations")
	if err != nil || len(entries) == 0 {
		t.Fatalf("read migrations: %d entries, %v", len(entries), err)
	}
	ups, downs := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".up.sql"):
			ups[strings.TrimSuffix(name, ".up.sql")] = true
		case strings.HasSuffix(name, ".down.sql"):
			downs[strings.TrimSuffix(name, ".down.sql")] = true
		default:
			t.Errorf("%s: not an .up.sql or .down.sql file", name)
		}
	}
	for v := range ups {
		if !downs[v] {
			t.Errorf("%s has no down migration", v)
		}
	}
	for v := range downs {
		if !ups[v] {
			t.Errorf("%s has no up migration", v)
		}
	}
}

func TestOpenPool(t *testing.T) {
	t.Parallel()
	if _, err := OpenPool(t.Context(), "postgres://host:notaport/db", 20); err == nil {
		t.Fatal("bad URL accepted")
	}
	pool, err := OpenPool(t.Context(), "postgres://u:p@127.0.0.1:1/db", 20)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if got := pool.Config().MaxConns; got != 20 {
		t.Fatalf("MaxConns = %d, want 20", got)
	}
}
