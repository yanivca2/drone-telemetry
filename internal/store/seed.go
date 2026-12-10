package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SeedInfo is where the demo seed's history starts (model time 0 of every
// drone) and when its Warning drones' warning episode began.
type SeedInfo struct {
	Epoch     time.Time
	WarningAt time.Time
}

// RowQuerier runs a query for one row: a pool, a connection or a
// transaction.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LoadSeedInfo returns the seed's info, and false if the database was never
// seeded.
func LoadSeedInfo(ctx context.Context, db RowQuerier) (SeedInfo, bool, error) {
	var s SeedInfo
	err := db.QueryRow(ctx, `SELECT epoch, warning_at FROM seed_info`).Scan(&s.Epoch, &s.WarningAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return SeedInfo{}, false, nil
	case err != nil:
		return SeedInfo{}, false, fmt.Errorf("store: load seed info: %w", err)
	}
	s.Epoch, s.WarningAt = s.Epoch.UTC(), s.WarningAt.UTC()
	return s, true, nil
}
