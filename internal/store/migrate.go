// Package store is the server's only door to PostgreSQL: schema migrations,
// repositories and the batched writer (data layer design).
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// The migrations are plain SQL files, numbered, each with an up and a down
// file; they are built into the binary, so the server needs no files at run time.
//
//go:embed migrations/*.sql
var migrations embed.FS

// MigrateUp brings the database to the newest schema. Running it on an
// up-to-date database changes nothing. Servers migrating at the same time
// take turns on a PostgreSQL advisory lock; golang-migrate gives up waiting
// for it after 15 s. MigrateUp returns as soon as ctx ends, even while it
// waits for that lock, and a migration already running finishes on its own.
func MigrateUp(ctx context.Context, databaseURL string) error {
	return runMigrations(ctx, databaseURL, migrations, (*migrate.Migrate).Up)
}

// MigrateDown undoes every migration, leaving an empty schema. It is for
// tests and development, never called by the server.
func MigrateDown(ctx context.Context, databaseURL string) error {
	return runMigrations(ctx, databaseURL, migrations, (*migrate.Migrate).Down)
}

// runMigrations runs migrateSync in the background and returns when it
// finishes or ctx ends. golang-migrate's lock waits ignore contexts, so this
// is the only way to keep a stuck wait from outliving the caller's deadline.
func runMigrations(ctx context.Context, databaseURL string, fsys fs.FS, step func(*migrate.Migrate) error) error {
	done := make(chan error, 1)
	go func() { done <- migrateSync(ctx, databaseURL, fsys, step) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("migrate: %w", ctx.Err())
	}
}

// migrateSync runs step with the migrations in fsys's "migrations" directory.
// When ctx ends it stops between migrations, never inside one.
func migrateSync(ctx context.Context, databaseURL string, fsys fs.FS, step func(*migrate.Migrate) error) error {
	connCfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("migrate: parse database URL: %w", err)
	}
	src, err := iofs.New(fsys, "migrations")
	if err != nil {
		return fmt.Errorf("migrate: read migrations: %w", err)
	}
	db := stdlib.OpenDB(*connCfg)
	// Connect here, with ctx, so an unreachable database fails as the caller
	// asks; the driver below would ping without a deadline.
	if err = db.PingContext(ctx); err != nil {
		_ = db.Close()
		_ = src.Close()
		return fmt.Errorf("migrate: connect to database: %w", err)
	}
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{})
	if err != nil {
		_ = db.Close()
		_ = src.Close()
		return fmt.Errorf("migrate: open driver: %w", err)
	}
	m, _ := migrate.NewWithInstance("iofs", src, "pgx5", driver) // never fails
	defer m.Close()                                              // closes src, driver and db

	stop := context.AfterFunc(ctx, func() { m.GracefulStop <- true })
	defer stop()

	err = step(m)
	if dirty, ok := errors.AsType[migrate.ErrDirty](err); ok {
		// golang-migrate marks a migration dirty before running it and clean
		// after; a failed or killed one stays dirty and blocks every start.
		return fmt.Errorf("migrate: schema version %d was left half-applied by a failed or interrupted migration; "+
			"repair the database and record the version really applied with `migrate force <version>`, "+
			"or start from an empty database (make reset): %w", dirty.Version, err)
	}
	if err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}
