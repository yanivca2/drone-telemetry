//go:build integration

package seed

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/seed/gen"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Run(m)) }

// database returns a pool on a migrated, empty database with the
// partitions of retention made, and their coverage.
func database(t *testing.T, retention store.Retention) (*pgxpool.Pool, *store.Coverage) {
	t.Helper()
	url := pgtest.NewDatabase(t)
	if err := store.MigrateUp(t.Context(), url); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	coverage := store.NewCoverage()
	keeper := &store.PartitionKeeper{Pool: pool, Retention: retention, Interval: time.Minute, LockTimeout: time.Second,
		Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler), Coverage: coverage}
	if err := keeper.Upkeep(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	return pool, coverage
}

var defaultRetention = store.Retention{Telemetry: 6 * time.Hour, Logs: 2 * time.Hour, Ahead: 3}

func genConfig(t *testing.T, drones int) gen.Config {
	t.Helper()
	rules, err := alerts.LoadFile(filepath.Join("..", "..", "deploy", "alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return gen.Config{Seed: 42, DroneCount: drones, End: time.Now(), Rules: rules, CommandTimeout: 30 * time.Second,
		KernelRate: 1, Warning: gen.DefaultWarning}
}

func count(t *testing.T, pool *pgxpool.Pool, query string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// tables are the seeded tables, each with a digest of every row, so a test
// can tell whether anything changed.
var tables = []string{"drones", "telemetry_1m", "telemetry", "logs", "alerts", "commands"}

func digest(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, table := range tables {
		var d string
		if err := pool.QueryRow(t.Context(), `SELECT count(*) || ':' || coalesce(md5(string_agg(x::text, '|' ORDER BY x::text)), '')
			FROM `+table+` x`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		out[table] = d
	}
	return out
}

// The "Done when" check: seeding an empty database writes every table;
// seeding it again changes nothing.
func TestSeedOnceThenNothing(t *testing.T) {
	pool, coverage := database(t, defaultRetention)
	var logs bytes.Buffer
	cfg := Config{Gen: genConfig(t, 30), Coverage: coverage, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	cfg.Gen.History = 3 * time.Hour
	seeded, err := Load(t.Context(), pool, cfg)
	if err != nil || !seeded {
		t.Fatalf("seeded %v, err %v", seeded, err)
	}
	set, err := gen.Generate(cfg.Gen)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"drones": len(set.Drones), "telemetry_1m": len(set.Rollups), "telemetry": len(set.Telemetry),
		"logs": len(set.Logs), "alerts": len(set.Alerts), "commands": len(set.Commands)}
	for table, n := range want {
		if got := count(t, pool, `SELECT count(*) FROM `+table); got != n || n == 0 {
			t.Errorf("%s: %d rows, want %d", table, got, n)
		}
	}
	// The simulator reads where the history starts.
	info, ok, err := store.LoadSeedInfo(t.Context(), pool)
	if err != nil || !ok || !info.Epoch.Equal(set.Epoch) || !info.WarningAt.Equal(set.WarningAt) {
		t.Errorf("seed info %+v, %v, %v; want %v, %v", info, ok, err, set.Epoch, set.WarningAt)
	}
	if !strings.Contains(logs.String(), "seed: loaded") || !strings.Contains(logs.String(), "took=") {
		t.Errorf("no seed log with its time: %s", logs.String())
	}

	before := digest(t, pool)
	cfg.Gen.Seed = 7 // a different set, were it written
	if seeded, err = Load(t.Context(), pool, cfg); err != nil || seeded {
		t.Fatalf("second run: seeded %v, err %v", seeded, err)
	}
	if after := digest(t, pool); !mapsEqual(before, after) {
		t.Fatalf("the second run changed the tables:\n%v\n%v", before, after)
	}
	if !strings.Contains(logs.String(), "seed: skipped") {
		t.Errorf("no skip log: %s", logs.String())
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// The seeded rows read back as the server reads them at start-up: Offline
// drones with their last frame and boot, online ones without (so their
// first live frame is no restart), the Warning drones' open alerts, every
// telemetry_1m row with all six extremes, and commands with the result the
// command service would have left.
func TestSeededRowsReadBack(t *testing.T) {
	pool, coverage := database(t, defaultRetention)
	cfg := Config{Gen: genConfig(t, 25), Coverage: coverage, Logger: slog.New(slog.DiscardHandler)}
	cfg.Gen.History = 3 * time.Hour
	if _, err := Load(t.Context(), pool, cfg); err != nil {
		t.Fatal(err)
	}
	stored, err := store.LoadDrones(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	offline := 0
	for _, d := range stored {
		if strings.HasPrefix(d.DroneID, "drn-9") {
			offline++
			if d.Latest == nil || d.Latest.BootID == "" || !d.Latest.Timestamp.Equal(d.LastSeenAt) {
				t.Errorf("Offline drone %s: %+v", d.DroneID, d)
			}
		} else if d.Latest != nil || d.LastSeenAt.IsZero() {
			t.Errorf("online drone %s: %+v", d.DroneID, d)
		}
	}
	if len(stored) != 35 || offline != 10 {
		t.Fatalf("%d drones, %d Offline", len(stored), offline)
	}
	open, err := store.LoadOpenAlerts(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range gen.DefaultWarning {
		if len(open[id]) != 2 {
			t.Errorf("%s: open alerts %+v", id, open[id])
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM telemetry_1m WHERE battery_min IS NULL OR battery_max IS NULL
		OR temp_min IS NULL OR temp_max IS NULL OR signal_min IS NULL OR signal_max IS NULL`); n != 0 {
		t.Errorf("%d telemetry_1m rows lack an extreme", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM commands WHERE (status = 'COMPLETED' AND result <> '{}')
		OR (status = 'FAILED' AND result->>'detail' <> 'already charging at base')
		OR (status = 'TIMED_OUT' AND (result IS NOT NULL OR delivered_at IS NOT NULL))
		OR (type = 'SET_REPORTING_INTERVAL' AND params <> '{"interval_ms": 1000}')
		OR (type = 'RETURN_TO_BASE' AND params <> '{}')`); n != 0 {
		t.Errorf("%d commands not as the command service leaves them", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM drones WHERE drone_id LIKE 'drn-9%' AND status <> 'UNKNOWN'`); n != 0 {
		// LoadDrones marks every drone UNKNOWN until it reports or stays silent.
		t.Errorf("%d drones not UNKNOWN after loading", n)
	}
}

// Raw rows older than their table's retention have no partition and are
// left out; the rest of the seed is still written.
func TestRowsOutsideThePartitionsAreLeftOut(t *testing.T) {
	pool, coverage := database(t, store.Retention{Telemetry: time.Hour, Logs: time.Hour, Ahead: 3})
	cfg := Config{Gen: genConfig(t, 5), Coverage: coverage, Logger: slog.New(slog.DiscardHandler)}
	cfg.Gen.History, cfg.Gen.OfflineFor = 4*time.Hour, 3*time.Hour
	if _, err := Load(t.Context(), pool, cfg); err != nil {
		t.Fatal(err)
	}
	// The Offline drones fell silent about 3 h ago: their raw rows are older
	// than the partitions, which start at most 2 h back (the hour before the
	// last); the online drones' last minutes are not.
	for _, table := range []string{"telemetry", "logs"} {
		if n := count(t, pool, `SELECT count(*) FROM `+table+` WHERE timestamp < now() - interval '2 hours'`); n != 0 {
			t.Errorf("%s: %d rows past retention", table, n)
		}
		if n := count(t, pool, `SELECT count(*) FROM `+table+` WHERE drone_id = 'drn-0001'`); n == 0 {
			t.Errorf("%s: no rows of drn-0001", table)
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM telemetry_1m WHERE drone_id = 'drn-9001'`); n == 0 {
		t.Error("no rollups of drn-9001")
	}
}

// A seed that cannot be generated, or written, leaves the database empty,
// so the next start seeds again.
func TestFailedSeedLeavesNothing(t *testing.T) {
	pool, coverage := database(t, defaultRetention)
	cfg := Config{Gen: genConfig(t, 5), Coverage: coverage, Logger: slog.New(slog.DiscardHandler)}
	cfg.Gen.KernelRate = 0
	if _, err := Load(t.Context(), pool, cfg); err == nil || !strings.Contains(err.Error(), "kernel log rate") {
		t.Fatalf("err = %v", err)
	}
	// A constraint the seeded commands break fails the copy midway.
	cfg.Gen.KernelRate = 1
	if _, err := pool.Exec(t.Context(), `ALTER TABLE commands ADD CONSTRAINT short_deadline CHECK (expires_at < created_at + interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	cfg.Gen.CommandTimeout = time.Hour
	cfg.Gen.History = 3 * time.Hour
	if _, err := Load(t.Context(), pool, cfg); err == nil || !strings.Contains(err.Error(), "copy commands") {
		t.Fatalf("err = %v", err)
	}
	for _, table := range tables {
		if n := count(t, pool, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("%s: %d rows left", table, n)
		}
	}
}

// The "Done when" check: the full fleet (1,000 drones and the 10 Offline
// ones, 24 h of history) seeds in under 20 s. The race detector slows the
// generator several times over, so the time is checked only without it
// (go test -tags integration -run FullFleet ./internal/seed/).
func TestFullFleetSeedsInTime(t *testing.T) {
	if raceEnabled {
		t.Skip("timed only without the race detector")
	}
	pool, coverage := database(t, defaultRetention)
	cfg := Config{Gen: genConfig(t, 1000), Coverage: coverage, Logger: slog.New(slog.DiscardHandler)}
	start := time.Now()
	if _, err := Load(t.Context(), pool, cfg); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("full seed took %v", took)
	if took > 20*time.Second {
		t.Fatalf("the full seed took %v", took)
	}
}

// A database never seeded has no seed info; one without the schema cannot say.
func TestSeedInfoOfAnUnseededDatabase(t *testing.T) {
	pool, _ := database(t, defaultRetention)
	if _, ok, err := store.LoadSeedInfo(t.Context(), pool); ok || err != nil {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	bare, err := pgxpool.New(t.Context(), pgtest.NewDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bare.Close)
	if _, _, err := store.LoadSeedInfo(t.Context(), bare); err == nil || !strings.Contains(err.Error(), "seed info") {
		t.Fatalf("no schema: err %v", err)
	}
}

// A database without the schema fails before anything is generated.
func TestNoSchemaFails(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), pgtest.NewDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	cfg := Config{Gen: genConfig(t, 5), Coverage: store.NewCoverage(), Logger: slog.New(slog.DiscardHandler)}
	if _, err := Load(t.Context(), pool, cfg); err == nil || !strings.Contains(err.Error(), "drones") {
		t.Fatalf("err = %v", err)
	}
}

// Two servers starting at once on an empty database seed it once: the
// second waits for the first's lock, then finds the drones.
func TestASeedWaitingForTheLockFindsTheDrones(t *testing.T) {
	pool, coverage := database(t, defaultRetention)
	first, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(t.Context()) }()
	if _, err := first.Exec(t.Context(), `LOCK TABLE drones IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Gen: genConfig(t, 5), Coverage: coverage, Logger: slog.New(slog.DiscardHandler)}
	type result struct {
		seeded bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		seeded, err := Load(t.Context(), pool, cfg)
		done <- result{seeded, err}
	}()
	testutil.Eventually(t, 10*time.Second, func() bool {
		return count(t, pool, `SELECT count(*) FROM pg_locks WHERE relation = 'drones'::regclass AND NOT granted`) == 1
	})
	// The first server's seed, in short.
	if _, err := first.Exec(t.Context(), `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '0.1.0', point(4.9, 52.4))`); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.seeded || count(t, pool, `SELECT count(*) FROM drones`) != 1 {
		t.Fatalf("seeded %v, err %v", r.seeded, r.err)
	}
}

// A lock held elsewhere on an empty drones table makes the seed wait; when
// the caller gives up, it fails and writes nothing.
func TestSeedWaitsForTheLock(t *testing.T) {
	pool, coverage := database(t, defaultRetention)
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `LOCK TABLE drones IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	cfg := Config{Gen: genConfig(t, 5), Coverage: coverage, Logger: slog.New(slog.DiscardHandler)}
	if _, err := Load(ctx, pool, cfg); err == nil {
		t.Fatal("seeded past a held lock")
	}
}
