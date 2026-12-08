// Package pgtest runs integration tests against a real PostgreSQL 16 in Docker
// (Testcontainers). Each test package gets one container; each test gets its
// own empty database in it, so tests stay isolated and can run in parallel.
//
// Test files using it start with //go:build integration, so that `make test`
// runs them and `make test-unit` skips them. Wire it up in TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(pgtest.Run(m)) }
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Image matches the postgres service in deploy/docker-compose.yml.
const Image = "postgres:16"

const startTimeout = 2 * time.Minute

// adminURL points at the container's maintenance database; set by Run.
var adminURL *url.URL

// Run starts the package's PostgreSQL container, runs the tests and removes
// the container. It returns the exit code for os.Exit.
func Run(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	container, err := postgres.Run(ctx, Image,
		postgres.WithDatabase("postgres"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		postgres.BasicWaitStrategies(),
		// Room for many parallel tests, each with its own pool.
		testcontainers.WithCmdArgs("-c", "max_connections=500"),
	)
	cancel()
	// Run can return a started container together with an error (for example
	// a wait timeout), so remove it before looking at the error.
	defer func() {
		if termErr := testcontainers.TerminateContainer(container); termErr != nil {
			fmt.Fprintf(os.Stderr, "pgtest: remove container: %v\n", termErr)
		}
	}()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: start PostgreSQL (is Docker running?): %v\n", err)
		return 1
	}

	dsn, err := container.ConnectionString(context.Background(), "sslmode=disable")
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: connection string: %v\n", err)
		return 1
	}
	if adminURL, err = url.Parse(dsn); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: parse connection string: %v\n", err)
		return 1
	}
	return m.Run()
}

// NewDatabase creates an empty database for this test, dropped when the test
// ends, and returns its connection string.
func NewDatabase(t testing.TB) string {
	t.Helper()
	if adminURL == nil {
		t.Fatal("pgtest: no container; call pgtest.Run from TestMain")
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "test_" + hex.EncodeToString(suffix)

	ctx := t.Context()
	admin, err := pgx.Connect(ctx, adminURL.String())
	if err != nil {
		t.Fatalf("pgtest: connect: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, adminURL.String())
		if err != nil {
			t.Errorf("pgtest: connect to drop database: %v", err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("pgtest: drop database: %v", err)
		}
	})

	u := *adminURL
	u.Path = "/" + name
	return u.String()
}

// poolMaxConns caps each test's pool, so parallel tests stay well inside the
// container's max_connections.
const poolMaxConns = 4

// NewPool returns a connection pool (at most 4 connections) to a fresh
// database for this test; the pool is closed and the database dropped when
// the test ends.
func NewPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(NewDatabase(t))
	if err != nil {
		t.Fatalf("pgtest: parse connection string: %v", err)
	}
	cfg.MaxConns = poolMaxConns
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pgtest: open pool: %v", err)
	}
	t.Cleanup(pool.Close) // runs before the database is dropped
	return pool
}

// HostPort returns the container's host and port, for tools that need them.
func HostPort() (string, string, error) {
	if adminURL == nil {
		return "", "", fmt.Errorf("pgtest: no container; call pgtest.Run from TestMain")
	}
	return net.SplitHostPort(adminURL.Host)
}
