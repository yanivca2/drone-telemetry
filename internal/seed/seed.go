// Package seed loads the demo data (data layer design, "Seed data") on the
// server's first start: when the drones table is empty, it writes the set
// that package gen builds, in one transaction using COPY.
package seed

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/seed/gen"
	"drone-telemetry/internal/store"
)

// Config says what to load.
type Config struct {
	Gen gen.Config
	// Coverage holds the partitions made: raw rows no partition covers (a
	// retention shorter than the seed's last minutes) are left out.
	Coverage *store.Coverage
	Logger   *slog.Logger
}

// Load writes the seed once: when the drones table is empty, in one
// transaction, so a server that stops midway leaves nothing behind and seeds
// again on its next start. It reports whether it wrote anything.
func Load(ctx context.Context, pool *pgxpool.Pool, cfg Config) (bool, error) {
	start := time.Now()
	var set *gen.Set
	// A seeded database, every start but the first, needs no lock.
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if seeded, err := hasDrones(ctx, tx); err != nil || seeded {
			return err
		}
		// A second server starting at the same moment waits here, then
		// finds the drones.
		if _, err := tx.Exec(ctx, `LOCK TABLE drones IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		if seeded, err := hasDrones(ctx, tx); err != nil || seeded {
			return err
		}
		var err error
		if set, err = gen.Generate(cfg.Gen); err != nil {
			return err
		}
		if err = write(ctx, tx, set, cfg.Coverage); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO seed_info (epoch, warning_at) VALUES ($1, $2)`, set.Epoch, set.WarningAt)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("seed: %w", err)
	}
	if set == nil {
		cfg.Logger.Info("seed skipped: the database already holds drones")
		return false, nil
	}
	n := [...]int{len(set.Drones), len(set.Rollups), len(set.Telemetry), len(set.Logs), len(set.Alerts), len(set.Commands)}
	// The set is garbage now; give its memory back rather than keep it for
	// the server's life.
	set = nil
	debug.FreeOSMemory()
	cfg.Logger.Info("seed loaded", "drones", n[0], "rollups", n[1], "telemetry", n[2],
		"logs", n[3], "alerts", n[4], "commands", n[5], "took", time.Since(start).Round(time.Millisecond))
	return true, nil
}

// hasDrones reports whether the drones table holds a row.
func hasDrones(ctx context.Context, tx pgx.Tx) (bool, error) {
	var seeded bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM drones)`).Scan(&seeded)
	return seeded, err
}

// table is one table's rows to copy, made one at a time as COPY reads
// them, so the seed never holds a second copy of the set.
type table struct {
	name    string
	columns []string
	rows    pgx.CopyFromSource
}

// write copies the set into its tables.
func write(ctx context.Context, tx pgx.Tx, set *gen.Set, coverage *store.Coverage) error {
	for _, t := range []table{
		{"drones", droneColumns, rowsOf(set.Drones, droneRow)},
		{"telemetry_1m", rollupColumns, rowsOf(set.Rollups, rollupRow)},
		{"telemetry", store.TelemetryColumns, rowsOf(set.Telemetry, func(f gen.Frame) ([]any, error) {
			if !coverage.Covers("telemetry", f.Timestamp.Time) {
				return nil, nil
			}
			r := store.TelemetryRow{DroneID: f.DroneID, BootID: f.BootID, ReceivedAt: f.Timestamp.Time, TelemetryFrame: f.TelemetryFrame}
			return r.Values()
		})},
		{"logs", store.LogColumns, rowsOf(set.Logs, func(l gen.Log) ([]any, error) {
			if !coverage.Covers("logs", l.Timestamp.Time) {
				return nil, nil
			}
			r := store.LogRow{DroneID: l.DroneID, BootID: l.BootID, ReceivedAt: l.Timestamp.Time, LogEntry: l.LogEntry}
			return r.Values()
		})},
		{"alerts", alertColumns, rowsOf(set.Alerts, alertRow)},
		{"commands", commandColumns, rowsOf(set.Commands, commandRow)},
	} {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{t.name}, t.columns, t.rows); err != nil {
			return fmt.Errorf("copy %s: %w", t.name, err)
		}
	}
	return nil
}

// rowsOf feeds COPY the rows of items, made by row; a nil row is left out
// (raw rows no partition covers). An error ends the copy.
func rowsOf[T any](items []T, row func(T) ([]any, error)) pgx.CopyFromSource {
	i := 0
	return pgx.CopyFromFunc(func() ([]any, error) {
		for i < len(items) {
			it := items[i]
			i++
			if v, err := row(it); err != nil || v != nil {
				return v, err
			}
		}
		return nil, nil
	})
}

var droneColumns = []string{"drone_id", "firmware_ver", "home_location", "location", "location_at", "status",
	"last_seen_at", "boot_id", "last_seq", "latest"}

// droneRow writes a drone's home, last position and last-seen time. Only
// an Offline drone keeps its last frame and boot: an online drone's first
// live frame comes from a new boot, and against a stored boot the server
// would mark a restart for every drone at start-up.
func droneRow(d gen.Drone) ([]any, error) {
	status, boot, seq, latest := "UNKNOWN", any(nil), any(nil), any(nil)
	if d.Offline {
		status, boot, seq = "OFFLINE", d.BootID, d.Latest.Seq
		latest = store.LatestState{BootID: d.BootID, TelemetryFrame: d.Latest}
	}
	return []any{d.ID, d.FirmwareVer, point(d.Home), point(d.Latest.Location), d.LastSeenAt, status,
		d.LastSeenAt, boot, seq, latest}, nil
}

func point(l contract.Location) pgtype.Point {
	return pgtype.Point{P: pgtype.Vec2{X: l.Lon, Y: l.Lat}, Valid: true}
}

var rollupColumns = []string{"drone_id", "bucket", "battery_avg", "battery_min", "battery_max",
	"temp_avg", "temp_min", "temp_max", "signal_avg", "signal_min", "signal_max", "samples"}

func rollupRow(r gen.Rollup) ([]any, error) {
	return []any{r.DroneID, r.Bucket, float32(r.BatteryAvg), float32(r.BatteryMin), float32(r.BatteryMax),
		float32(r.TempAvg), float32(r.TempMin), float32(r.TempMax),
		float32(r.SignalAvg), float32(r.SignalMin), float32(r.SignalMax), r.Samples}, nil
}

var alertColumns = []string{"alert_id", "drone_id", "rule", "severity", "status", "opened_at", "acknowledged_at",
	"resolved_at", "first_value", "last_value", "peak_value", "breach_count", "last_breach_at"}

func alertRow(a alerts.Alert) ([]any, error) {
	return []any{a.ID, a.DroneID, a.Rule, a.Severity, string(a.Status), a.OpenedAt, orNull(a.AcknowledgedAt),
		orNull(a.ResolvedAt), float32(a.FirstValue), float32(a.LastValue), float32(a.PeakValue), a.BreachCount, a.LastBreachAt}, nil
}

var commandColumns = []string{"command_id", "drone_id", "type", "params", "status", "created_at", "expires_at",
	"delivered_at", "finished_at", "result"}

// commandRow writes a command as the command service leaves it: a result,
// with the agent's detail if any, once the agent reported one; none for a
// command that timed out.
func commandRow(c commands.Command) ([]any, error) {
	var result any
	switch c.Status {
	case commands.StatusCompleted:
		result = map[string]string{}
	case commands.StatusFailed:
		result = map[string]string{"detail": c.Detail}
	}
	return []any{c.ID, c.DroneID, string(c.Type), c.Params, string(c.Status), c.CreatedAt, c.ExpiresAt,
		orNull(c.DeliveredAt), c.FinishedAt, result}, nil
}

// orNull is t, or NULL for the zero time.
func orNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
