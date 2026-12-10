//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Run(m)) }

// migrated returns a pool on a fresh database brought up to the newest
// schema, and the database's URL.
func migrated(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	url := pgtest.NewDatabase(t)
	if err := MigrateUp(t.Context(), url); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, url
}

// queryStrings runs a query returning one text column and sorts the result.
func queryStrings(t *testing.T, pool *pgxpool.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	slices.Sort(out)
	return out
}

// userTables lists plain and partitioned tables, without partitions and
// without golang-migrate's own table.
func userTables(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	return queryStrings(t, pool, `SELECT c.relname::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND NOT c.relispartition AND c.relname <> 'schema_migrations'`)
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) error {
	t.Helper()
	_, err := pool.Exec(t.Context(), sql, args...)
	return err
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if err := exec(t, pool, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// sqlState returns the PostgreSQL error code of err, or "".
func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

const (
	uniqueViolation = "23505"
	checkViolation  = "23514"
	noPartition     = "23514" // "no partition of relation found for row" is a check violation
	fkViolation     = "23503"
)

var tables = []string{"alerts", "commands", "drones", "logs", "logs_staging", "rollup_dirty", "seed_info", "telemetry", "telemetry_1m", "telemetry_staging"}

// The "Done when" check: an empty database migrates up, then back down.
func TestMigrateUpAndDown(t *testing.T) {
	t.Parallel()
	pool, url := migrated(t)
	if got := userTables(t, pool); !slices.Equal(got, tables) {
		t.Fatalf("tables after up = %v, want %v", got, tables)
	}

	// Up again on an up-to-date database is a no-op.
	if err := MigrateUp(t.Context(), url); err != nil {
		t.Fatalf("second migrate up: %v", err)
	}

	// Partitions go with their parent on the way down.
	mustExec(t, pool, `CREATE TABLE telemetry_p PARTITION OF telemetry FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
	if err := MigrateDown(t.Context(), url); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND c.relname <> 'schema_migrations'`); n != 0 {
		t.Fatalf("%d tables left after down, want none", n)
	}

	// And up again from empty, so the down file leaves nothing in the way.
	if err := MigrateUp(t.Context(), url); err != nil {
		t.Fatalf("migrate up after down: %v", err)
	}
	if got := userTables(t, pool); !slices.Equal(got, tables) {
		t.Fatalf("tables after re-up = %v, want %v", got, tables)
	}
}

func TestSchemaPartitionsTelemetryAndLogsByTimestamp(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	got := queryStrings(t, pool, `SELECT c.relname || ' ' || pg_get_partkeydef(c.oid) FROM pg_partitioned_table p
		JOIN pg_class c ON c.oid = p.partrelid`)
	want := []string{`logs RANGE ("timestamp")`, `telemetry RANGE ("timestamp")`}
	if !slices.Equal(got, want) {
		t.Fatalf("partitioned tables = %v, want %v", got, want)
	}
}

func TestSchemaIndexes(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	defs := queryStrings(t, pool, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'public'`)
	// Each entry lists fragments that one index definition must all contain.
	for _, want := range [][]string{
		{"INDEX drones_location ", "USING gist (location)"},
		{"UNIQUE INDEX telemetry_pkey ", `(drone_id, boot_id, seq, "timestamp")`},
		{"INDEX telemetry_drone_time ", `(drone_id, "timestamp" DESC)`},
		{"UNIQUE INDEX logs_pkey ", `(drone_id, boot_id, seq, "timestamp")`},
		{"INDEX logs_drone_time ", `(drone_id, "timestamp" DESC)`},
		{"INDEX logs_warn_time ", `("timestamp" DESC) WHERE (level >= 2)`},
		// The whole definition: a WHERE would stop it serving INFO backfill.
		{"INDEX logs_time ", `USING btree ("timestamp" DESC)`},
		{"UNIQUE INDEX telemetry_1m_pkey ", "(drone_id, bucket)"},
		{"UNIQUE INDEX alerts_one_open ", "(drone_id, rule) WHERE (status = ANY", "ACTIVE", "ACKNOWLEDGED"},
		{"INDEX alerts_status_opened ", "(status, opened_at DESC)"},
		{"UNIQUE INDEX commands_idempotency ", "(drone_id, idempotency_key) WHERE (idempotency_key IS NOT NULL)"},
		{"INDEX commands_open ", "(drone_id, created_at) WHERE (status = ANY", "PENDING", "DELIVERED"},
		{"INDEX commands_expiry ", "(expires_at) WHERE (status = ANY", "PENDING", "DELIVERED"},
	} {
		if !slices.ContainsFunc(defs, func(def string) bool {
			for _, part := range want {
				if !strings.Contains(def, part) {
					return false
				}
			}
			return true
		}) {
			t.Errorf("no index with %q among:\n%s", want, strings.Join(defs, "\n"))
		}
	}
	if !slices.ContainsFunc(defs, func(def string) bool {
		return strings.HasSuffix(def, `logs_time ON ONLY public.logs USING btree ("timestamp" DESC)`)
	}) {
		t.Errorf("logs_time is not a plain index on timestamp among:\n%s", strings.Join(defs, "\n"))
	}
}

// The keys and checks hold against real rows: the rules the server's
// idempotency relies on (data layer design, "Write paths and idempotency").
func TestSchemaConstraints(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	const boot = "6f1c1f5e-0000-4000-8000-000000000001"
	ts := time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC)

	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location, location) VALUES
		('drn-0001', '1.0.0', point(4.89, 52.37), point(4.90, 52.38)),
		('drn-0002', '1.0.0', point(4.89, 52.37), point(13.40, 52.52))`)
	if got := count(t, pool, `SELECT count(*) FROM drones WHERE status = 'UNKNOWN'`); got != 2 {
		t.Errorf("new drones with status UNKNOWN = %d, want 2", got)
	}
	if err := exec(t, pool, `UPDATE drones SET status = 'FLYING'`); sqlState(err) != checkViolation {
		t.Errorf("unknown drone status: err = %v, want a check violation", err)
	}

	t.Run("area search uses point(lon, lat)", func(t *testing.T) {
		// Amsterdam's box holds drn-0001; drn-0002 is in Berlin.
		got := count(t, pool, `SELECT count(*) FROM drones WHERE location <@ box(point($1, $2), point($3, $4))`, 4.7, 52.2, 5.1, 52.5)
		if got != 1 {
			t.Errorf("drones in the box = %d, want 1", got)
		}
	})

	t.Run("telemetry and logs need a partition and reject repeats", func(t *testing.T) {
		insertFrame := `INSERT INTO telemetry (drone_id, boot_id, seq, timestamp, received_at) VALUES ('drn-0001', $1, 7, $2, now())
			ON CONFLICT DO NOTHING`
		insertLog := `INSERT INTO logs (drone_id, boot_id, seq, timestamp, received_at, source, level, message)
			VALUES ('drn-0001', $1, 7, $2, now(), 'kernel', 2, 'hot') ON CONFLICT DO NOTHING`
		if err := exec(t, pool, insertFrame, boot, ts); sqlState(err) != noPartition {
			t.Errorf("frame with no partition: err = %v, want a check violation", err)
		}
		mustExec(t, pool, `CREATE TABLE telemetry_h PARTITION OF telemetry FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
		mustExec(t, pool, `CREATE TABLE logs_h PARTITION OF logs FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
		for range 2 {
			mustExec(t, pool, insertFrame, boot, ts)
			mustExec(t, pool, insertLog, boot, ts)
		}
		if got := count(t, pool, `SELECT count(*) FROM telemetry`); got != 1 {
			t.Errorf("telemetry rows after a repeat = %d, want 1", got)
		}
		if got := count(t, pool, `SELECT count(*) FROM logs`); got != 1 {
			t.Errorf("log rows after a repeat = %d, want 1", got)
		}
		err := exec(t, pool, `INSERT INTO logs (drone_id, boot_id, seq, timestamp, received_at, source, level, message)
			VALUES ('drn-0001', $1, 8, $2, now(), 'cloud', 1, 'x')`, boot, ts)
		if sqlState(err) != checkViolation {
			t.Errorf("unknown log source: err = %v, want a check violation", err)
		}
	})

	t.Run("one open alert per drone and rule", func(t *testing.T) {
		insert := `INSERT INTO alerts (alert_id, drone_id, rule, severity, status, opened_at, first_value, last_value, peak_value, last_breach_at)
			VALUES (gen_random_uuid(), $1, 'motor_overheat', 'critical', $2, now(), 90, 90, 90, now())`
		mustExec(t, pool, insert, "drn-0001", "RESOLVED")
		mustExec(t, pool, insert, "drn-0001", "ACTIVE")
		if err := exec(t, pool, insert, "drn-0001", "ACKNOWLEDGED"); sqlState(err) != uniqueViolation {
			t.Errorf("second open alert: err = %v, want a unique violation", err)
		}
		mustExec(t, pool, insert, "drn-0002", "ACTIVE")
		if err := exec(t, pool, insert, "drn-9999", "ACTIVE"); sqlState(err) != fkViolation {
			t.Errorf("alert for an unknown drone: err = %v, want a foreign key violation", err)
		}
		if err := exec(t, pool, insert, "drn-0002", "OPEN"); sqlState(err) != checkViolation {
			t.Errorf("unknown alert status: err = %v, want a check violation", err)
		}
	})

	t.Run("one command per idempotency key", func(t *testing.T) {
		insert := `INSERT INTO commands (command_id, drone_id, type, status, idempotency_key, expires_at)
			VALUES (gen_random_uuid(), $1, 'RETURN_TO_BASE', $2, $3, now() + interval '30 seconds')`
		mustExec(t, pool, insert, "drn-0001", "PENDING", "k1")
		if err := exec(t, pool, insert, "drn-0001", "PENDING", "k1"); sqlState(err) != uniqueViolation {
			t.Errorf("repeated idempotency key: err = %v, want a unique violation", err)
		}
		mustExec(t, pool, insert, "drn-0002", "PENDING", "k1") // keys are per drone
		mustExec(t, pool, insert, "drn-0001", "PENDING", nil)  // no key, no limit
		mustExec(t, pool, insert, "drn-0001", "PENDING", nil)
		if err := exec(t, pool, insert, "drn-0001", "SENT", nil); sqlState(err) != checkViolation {
			t.Errorf("unknown command status: err = %v, want a check violation", err)
		}
		if got := count(t, pool, `SELECT count(*) FROM commands WHERE params = '{}'::jsonb`); got != 4 {
			t.Errorf("commands with default params = %d, want 4", got)
		}
	})
}

func migrationsFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, sql := range files {
		fsys["migrations/"+name] = &fstest.MapFile{Data: []byte(sql)}
	}
	return fsys
}

func TestMigrateReportsAFailedMigrationThenTheDirtySchema(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	bad := migrationsFS(map[string]string{"1_bad.up.sql": "CREATE TABLE x (", "1_bad.down.sql": ""})
	err := runMigrations(t.Context(), url, bad, (*migrate.Migrate).Up)
	if err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("err = %v, want the migration's syntax error", err)
	}
	// The failed migration stays marked dirty, and the next start says how to recover.
	err = runMigrations(t.Context(), url, bad, (*migrate.Migrate).Up)
	if _, ok := errors.AsType[migrate.ErrDirty](err); !ok || !strings.Contains(err.Error(), "migrate force") {
		t.Fatalf("second run: err = %v, want ErrDirty with a recovery hint", err)
	}
}

// openConn connects to url for the length of the test.
func openConn(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestMigrateStopsBetweenMigrationsWhenCanceled(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	slow := migrationsFS(map[string]string{
		"1_slow.up.sql": "SELECT pg_sleep(1); CREATE TABLE first (x int);", "1_slow.down.sql": "",
		"2_next.up.sql": "CREATE TABLE second (x int);", "2_next.down.sql": "",
	})
	conn := openConn(t, url)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- migrateSync(ctx, url, slow, (*migrate.Migrate).Up) }()
	// Cancel once the first migration is running, not after a guessed delay.
	testutil.Eventually(t, 10*time.Second, func() bool {
		var running bool
		err := conn.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND query LIKE 'SELECT pg_sleep(1)%')`).Scan(&running)
		return err == nil && running
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	// The running migration finished; the next one never started.
	var first, second bool
	if err := conn.QueryRow(t.Context(), `SELECT to_regclass('first') IS NOT NULL, to_regclass('second') IS NOT NULL`).Scan(&first, &second); err != nil {
		t.Fatal(err)
	}
	if !first || second {
		t.Fatalf("first created = %v, second created = %v; want true, false", first, second)
	}
}

// golang-migrate's lock waits ignore contexts; runMigrations still returns
// when its context ends.
func TestMigrateReturnsWhenCanceledWhileStuck(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	release := make(chan struct{})
	defer close(release)
	stuck := func(*migrate.Migrate) error { <-release; return nil }

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := runMigrations(ctx, url, migrations, stuck); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestMigrateFailsWhenTheDriverCannotStart(t *testing.T) {
	t.Parallel()
	// With no schema on the search path the driver cannot place its version table.
	url := pgtest.NewDatabase(t) + "&search_path=nowhere"
	if err := MigrateUp(t.Context(), url); err == nil || !strings.Contains(err.Error(), "open driver") {
		t.Fatalf("err = %v, want a driver error", err)
	}
}

// Migration 3 adds logs_time to a database that already holds logs: an
// install upgraded in place. Every partition, filled or empty, gets a valid
// copy of the index, and no row changes. Down takes the copies away again.
func TestLogsTimeIndexMigratesFilledPartitions(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	toVersion := func(v uint) {
		t.Helper()
		if err := runMigrations(t.Context(), url, migrations, func(m *migrate.Migrate) error { return m.Migrate(v) }); err != nil {
			t.Fatalf("migrate to %d: %v", v, err)
		}
	}
	toVersion(2)
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	// Three hourly partitions with lines, and an empty one ahead, as retention
	// and partition upkeep leave them.
	partitions := []string{"logs_p08", "logs_p09", "logs_p10", "logs_p11"}
	for i, name := range partitions {
		mustExec(t, pool, fmt.Sprintf(`CREATE TABLE %s PARTITION OF logs FOR VALUES FROM ('2026-12-09 %02d:00Z') TO ('2026-12-09 %02d:00Z')`, name, 8+i, 9+i))
	}
	mustExec(t, pool, `INSERT INTO logs (drone_id, boot_id, seq, timestamp, received_at, source, level, error_code, flow_id, message, location, firmware_ver)
		SELECT 'drn-' || lpad((n % 50)::text, 4, '0'), 'aaaaaaaa-0000-4000-8000-000000000001', n,
			'2026-12-09 08:00Z'::timestamptz + n * interval '1 s', '2026-12-09 12:00Z', (ARRAY['kernel', 'agent'])[1 + n % 2],
			(ARRAY[1, 2, 3, 4, 9])[1 + n % 5], n % 7, n, 'line ' || n, point(4.9, 52.4), '1.0'
		FROM generate_series(0, 3 * 3600 - 1) AS n`)
	const digest = `SELECT count(*)::text || ' ' || md5(string_agg(logs::text, '|' ORDER BY drone_id, boot_id, seq, timestamp)) FROM logs`
	before := queryStrings(t, pool, digest)

	toVersion(3)
	if got := queryStrings(t, pool, digest); !slices.Equal(got, before) {
		t.Fatalf("rows changed by the migration: %v, want %v", got, before)
	}
	// Each partition's copy of logs_time: attached to the parent index, valid
	// and ready.
	copies := queryStrings(t, pool, `SELECT t.relname || ' ' || pg_index.indisvalid || ' ' || pg_index.indisready
		FROM pg_inherits i
		JOIN pg_class parent ON parent.oid = i.inhparent AND parent.relname = 'logs_time'
		JOIN pg_index ON pg_index.indexrelid = i.inhrelid
		JOIN pg_class t ON t.oid = pg_index.indrelid`)
	want := []string{"logs_p08 true true", "logs_p09 true true", "logs_p10 true true", "logs_p11 true true"}
	if !slices.Equal(copies, want) {
		t.Fatalf("logs_time on partitions = %v, want %v", copies, want)
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_index WHERE indexrelid = 'logs_time'::regclass AND indisvalid`); n != 1 {
		t.Fatal("the parent logs_time index is not valid")
	}

	toVersion(2)
	if n := count(t, pool, `SELECT count(*) FROM pg_inherits i JOIN pg_class p ON p.oid = i.inhparent WHERE p.relname = 'logs_time'`); n != 0 {
		t.Fatalf("%d partition copies of logs_time left after down", n)
	}
	if got := queryStrings(t, pool, digest); !slices.Equal(got, before) {
		t.Fatalf("rows changed by down: %v, want %v", got, before)
	}
}
