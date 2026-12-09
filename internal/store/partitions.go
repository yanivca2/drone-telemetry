package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/clock"
)

// Retention says how long each partitioned table keeps rows and how far
// ahead partitions are made (data layer design, "Volume and retention").
type Retention struct {
	Telemetry time.Duration // TELEMETRY_RETENTION
	Logs      time.Duration // LOG_RETENTION
	// Ahead is how many hourly partitions past the current hour exist at all
	// times (PARTITIONS_AHEAD).
	Ahead int
}

// partitioned lists the hourly-partitioned tables with their retention.
func (r Retention) partitioned() []partitionedTable {
	return []partitionedTable{{"telemetry", r.Telemetry}, {"logs", r.Logs}}
}

type partitionedTable struct {
	name      string
	retention time.Duration
}

// window returns the timestamps a table keeps at now: from the start of its
// retention to the start of the Ahead-th hour after now's. Upkeep makes
// partitions an hour past that, so the window stays covered until the next
// pass even when the hour turns in between.
func (r Retention) window(retention time.Duration, now time.Time) (from, to time.Time) {
	return now.Add(-retention), now.UTC().Truncate(time.Hour).Add(time.Duration(r.Ahead) * time.Hour)
}

// partitionLayout names a table's partition after the UTC hour it starts:
// telemetry_p2026120910 holds 10:00 to 11:00 on 2026-12-09.
const partitionLayout = "2006010215"

func partitionName(table string, hour time.Time) string {
	return table + "_p" + hour.UTC().Format(partitionLayout)
}

// partitionHour parses a name made by partitionName; ok is false for any
// other table, which upkeep then leaves alone.
func partitionHour(table, name string) (time.Time, bool) {
	suffix, found := strings.CutPrefix(name, table+"_p")
	if !found {
		return time.Time{}, false
	}
	hour, err := time.Parse(partitionLayout, suffix)
	return hour, err == nil
}

// Coverage records, per table, the hours its partitions are known to cover:
// the keeper sets it after each pass that made them, and the writer drops
// any row it would not hold. A row without a partition fails the whole COPY
// it is in, so the writer must never send one, whatever the clock says; there
// is no DEFAULT partition to catch it. Safe for concurrent use.
type Coverage struct {
	mu    sync.RWMutex
	spans map[string][2]time.Time
}

// NewCoverage returns a Coverage that covers nothing yet.
func NewCoverage() *Coverage { return &Coverage{spans: map[string][2]time.Time{}} }

func (c *Coverage) set(table string, from, to time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spans[table] = [2]time.Time{from, to}
}

// CoversAll reports whether every partitioned table has a partition for a
// row at ts.
func (c *Coverage) CoversAll(ts time.Time) bool {
	return c.Covers("telemetry", ts) && c.Covers("logs", ts)
}

// Covers reports whether table has a partition for a row at ts.
func (c *Coverage) Covers(table string, ts time.Time) bool {
	c.mu.RLock()
	span, ok := c.spans[table]
	c.mu.RUnlock()
	return ok && !ts.Before(span[0]) && ts.Before(span[1])
}

// PartitionKeeper makes and drops the hourly partitions: Upkeep does one
// pass, Run one every Interval.
type PartitionKeeper struct {
	Pool      *pgxpool.Pool
	Retention Retention
	// Interval is the time between passes (PARTITION_UPKEEP_INTERVAL). It
	// must be under an hour: the writer's window counts on the partitions of
	// a pass made within the last hour.
	Interval time.Duration
	// LockTimeout bounds each pass's wait for a table lock
	// (PARTITION_LOCK_TIMEOUT). Making or dropping a partition locks its
	// parent table exclusively, and while that request waits, say behind a
	// long query, every insert into the table waits behind it; giving up
	// leaves the work to the next pass, covered by the hours made ahead.
	LockTimeout time.Duration
	Clock       clock.Clock
	Logger      *slog.Logger
	// Coverage, if set, learns what each pass made.
	Coverage *Coverage
}

// Upkeep makes sure each partitioned table has an hourly partition for
// every hour from the start of its retention window to Ahead hours after
// now's, and drops the partitions whose whole hour is older than retention.
// Dropping a partition is instant, unlike deleting its rows.
func (k *PartitionKeeper) Upkeep(ctx context.Context, now time.Time) error {
	var errs []error
	for _, t := range k.Retention.partitioned() {
		if err := k.upkeepTable(ctx, t, now); err != nil {
			errs = append(errs, fmt.Errorf("store: partitions of %s: %w", t.name, err))
		}
	}
	return errors.Join(errs...)
}

func (k *PartitionKeeper) upkeepTable(ctx context.Context, t partitionedTable, now time.Time) error {
	// Query errors surface from CollectRows.
	rows, _ := k.Pool.Query(ctx, `SELECT c.relname::text FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = $1::regclass`, t.name)
	existing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}

	// Creating partitions comes first and on its own, so a partition that
	// cannot be dropped never keeps the next hours from being made; if the
	// creates fail, nothing is dropped.
	from, to := k.Retention.window(t.retention, now)
	var creates, drops []string
	for hour := from.UTC().Truncate(time.Hour); !hour.After(to); hour = hour.Add(time.Hour) {
		creates = append(creates, fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')",
			pgx.Identifier{partitionName(t.name, hour)}.Sanitize(), pgx.Identifier{t.name}.Sanitize(),
			hour.Format(time.RFC3339), hour.Add(time.Hour).Format(time.RFC3339)))
	}
	for _, name := range existing {
		if hour, ok := partitionHour(t.name, name); ok && !hour.Add(time.Hour).After(from) {
			drops = append(drops, "DROP TABLE IF EXISTS "+pgx.Identifier{name}.Sanitize())
		}
	}
	if err := k.script(ctx, creates); err != nil {
		// Drop nothing either, so Coverage, still the last good pass's, never
		// claims an hour that is gone.
		return err
	}
	if k.Coverage != nil {
		// Every hour of the window now has its partition; older ones that
		// are still there are about to go, and are outside the window anyway.
		k.Coverage.set(t.name, from.UTC().Truncate(time.Hour), to.UTC().Truncate(time.Hour).Add(time.Hour))
	}
	return k.script(ctx, drops)
}

// script runs statements in one round trip and, as a simple query, in one
// implicit transaction, under the keeper's lock timeout.
func (k *PartitionKeeper) script(ctx context.Context, statements []string) error {
	if len(statements) == 0 {
		return nil
	}
	sql := fmt.Sprintf("SET LOCAL lock_timeout = %d;\n%s;", k.LockTimeout.Milliseconds(), strings.Join(statements, ";\n"))
	_, err := k.Pool.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol)
	return err
}

// Run keeps partitions until ctx ends. The server runs one pass itself
// before it serves, so Run waits an Interval before its first.
func (k *PartitionKeeper) Run(ctx context.Context) {
	ticker := k.Clock.NewTicker(k.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
		}
		now := k.Clock.Now()
		if err := k.Upkeep(ctx, now); err != nil && ctx.Err() == nil {
			// The partitions made ahead cover the hours until the next pass.
			k.Logger.Error("store: partition upkeep failed; retrying at the next pass", "err", err)
			continue
		}
		k.Logger.Debug("store: partitions kept", "at", now)
	}
}
