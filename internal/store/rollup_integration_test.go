//go:build integration

package store

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/testutil"
)

// rollupDB returns a migrated database with drones drn-a and drn-b and a
// telemetry partition for 2026-12-09 10:00 to 11:00.
func rollupDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := migrated(t)
	mustExec(t, pool, `CREATE TABLE telemetry_h PARTITION OF telemetry FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES
		('drn-a', '1.0.0', point(0, 0)), ('drn-b', '1.0.0', point(0, 0))`)
	return pool
}

// frame stores one telemetry frame of drone at ts; a nil metric stays NULL.
func frame(t *testing.T, pool *pgxpool.Pool, drone string, seq int64, ts time.Time, battery, temp, signal any) {
	t.Helper()
	mustExec(t, pool, `INSERT INTO telemetry (drone_id, boot_id, seq, timestamp, received_at, battery_pct, motor_temp_c, signal_dbm)
		VALUES ($1, '00000000-0000-0000-0000-000000000001', $2, $3, $3, $4, $5, $6)`, drone, seq, ts, battery, temp, signal)
}

func atSec(h, m, s int) time.Time { return time.Date(2026, 12, 9, h, m, s, 0, time.UTC) }

// minute is one telemetry_1m row; a NULL aggregate reads as -1.
type minute struct {
	batteryAvg, batteryMin, tempAvg, tempMax, signalAvg, signalMin float32
	samples                                                        int
}

func readMinute(t *testing.T, pool *pgxpool.Pool, drone string, bucket time.Time) (minute, bool) {
	t.Helper()
	var m minute
	err := pool.QueryRow(t.Context(), `SELECT coalesce(battery_avg, -1), coalesce(battery_min, -1), coalesce(temp_avg, -1),
		coalesce(temp_max, -1), coalesce(signal_avg, -1), coalesce(signal_min, -1), samples
		FROM telemetry_1m WHERE drone_id = $1 AND bucket = $2`, drone, bucket).Scan(
		&m.batteryAvg, &m.batteryMin, &m.tempAvg, &m.tempMax, &m.signalAvg, &m.signalMin, &m.samples)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return minute{}, false
		}
		t.Fatal(err)
	}
	return m, true
}

func newRollup(pool *pgxpool.Pool, clk *testutil.FakeClock, logs *testutil.SyncBuffer) *Rollup {
	return &Rollup{
		Pool: pool, Interval: DefaultRollupInterval, Window: DefaultRollupWindow, Retention: DefaultRollupRetention, MaxCatchUp: 6 * time.Hour, ClockSkewMax: 5 * time.Minute, Clock: clk,
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
}

// The "Done when" check: frames that arrive late, within the window, are
// folded into the minute they belong to, and averages, minimums and
// maximums come out right.
func TestRollupFoldsInLateFrames(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 3, 10)), &testutil.SyncBuffer{})

	frame(t, pool, "drn-a", 1, atSec(10, 1, 0), 80, 40, -60)
	frame(t, pool, "drn-a", 2, atSec(10, 1, 30), 70, 50, -70)
	frame(t, pool, "drn-a", 3, atSec(10, 2, 0), 60, 55, -80)
	frame(t, pool, "drn-b", 1, atSec(10, 1, 59), 50, 30, -50)
	written, deleted, err := r.Pass(t.Context(), atSec(10, 3, 10))
	if err != nil || written != 3 || deleted != 0 {
		t.Fatalf("first pass = %d written, %d deleted, %v; want 3, 0, nil", written, deleted, err)
	}
	if got, want := mustMinute(t, pool, "drn-a", atSec(10, 1, 0)), (minute{75, 70, 45, 50, -65, -70, 2}); got != want {
		t.Errorf("drn-a 10:01 = %+v, want %+v", got, want)
	}
	if got, want := mustMinute(t, pool, "drn-b", atSec(10, 1, 0)), (minute{50, 50, 30, 30, -50, -50, 1}); got != want {
		t.Errorf("drn-b 10:01 = %+v, want %+v", got, want)
	}

	// Late frames for 10:01, one breaching both extremes, arrive before the
	// next pass; one for 10:00 arrives too, but 10:00 is outside the window.
	frame(t, pool, "drn-a", 4, atSec(10, 1, 45), 30, 90, -90)
	frame(t, pool, "drn-a", 5, atSec(10, 1, 50), 100, 35, -40)
	frame(t, pool, "drn-a", 6, atSec(10, 0, 30), 10, 10, -10)
	if _, _, err = r.Pass(t.Context(), atSec(10, 4, 5)); err != nil {
		t.Fatal(err)
	}
	// 10:01 now averages 80, 70, 30, 100 = 70; 40, 50, 90, 35 = 53.75;
	// -60, -70, -90, -40 = -65.
	if got, want := mustMinute(t, pool, "drn-a", atSec(10, 1, 0)), (minute{70, 30, 53.75, 90, -65, -90, 4}); got != want {
		t.Errorf("drn-a 10:01 after late frames = %+v, want %+v", got, want)
	}
	if got, want := mustMinute(t, pool, "drn-a", atSec(10, 2, 0)), (minute{60, 60, 55, 55, -80, -80, 1}); got != want {
		t.Errorf("drn-a 10:02 = %+v, want %+v", got, want)
	}
	if _, ok := readMinute(t, pool, "drn-a", atSec(10, 0, 0)); ok {
		t.Error("10:00, outside the window, was rolled up")
	}
	// A repeated pass changes nothing.
	if _, _, err = r.Pass(t.Context(), atSec(10, 4, 5)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM telemetry_1m`); n != 3 {
		t.Errorf("rollup rows after a repeat = %d, want 3", n)
	}
}

func mustMinute(t *testing.T, pool *pgxpool.Pool, drone string, bucket time.Time) minute {
	t.Helper()
	m, ok := readMinute(t, pool, drone, bucket)
	if !ok {
		t.Fatalf("no rollup for %s at %v", drone, bucket)
	}
	return m
}

// Missing metrics are left out of their aggregates but still count as
// samples; a minute with none of a metric stores NULL for it.
func TestRollupSkipsMissingMetrics(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 3, 0)), &testutil.SyncBuffer{})
	frame(t, pool, "drn-a", 1, atSec(10, 2, 0), 80, nil, -60)
	frame(t, pool, "drn-a", 2, atSec(10, 2, 10), nil, nil, -80)
	if _, _, err := r.Pass(t.Context(), atSec(10, 3, 0)); err != nil {
		t.Fatal(err)
	}
	if got, want := mustMinute(t, pool, "drn-a", atSec(10, 2, 0)), (minute{80, 80, -1, -1, -70, -80, 2}); got != want {
		t.Errorf("drn-a 10:02 = %+v, want %+v", got, want)
	}
}

// Rollups whose minute began more than ROLLUP_RETENTION ago are deleted;
// newer ones stay.
func TestRollupDeletesPastRetention(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	now := atSec(10, 3, 0)
	r := newRollup(pool, testutil.NewFakeClock(now), &testutil.SyncBuffer{})
	week := 7 * 24 * time.Hour
	mustExec(t, pool, `INSERT INTO telemetry_1m (drone_id, bucket, samples) VALUES ('drn-a', $1, 1), ('drn-a', $2, 1), ('drn-a', $3, 1)`,
		now.Add(-week-time.Minute), now.Add(-week), now.Add(-week+time.Minute))
	written, deleted, err := r.Pass(t.Context(), now)
	if err != nil || written != 0 || deleted != 1 {
		t.Fatalf("pass = %d written, %d deleted, %v; want 0, 1, nil", written, deleted, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM telemetry_1m WHERE bucket < $1`, now.Add(-week)); n != 0 {
		t.Errorf("%d rollups past retention left", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM telemetry_1m`); n != 2 {
		t.Errorf("rollups left = %d, want 2", n)
	}
}

// A pass whose rollup or retention step fails reports which.
func TestRollupPassErrors(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 3, 0)), &testutil.SyncBuffer{})
	frame(t, pool, "drn-a", 1, atSec(10, 2, 0), 80, 40, -60)
	mustExec(t, pool, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	mustExec(t, pool, `CREATE TRIGGER no_delete BEFORE DELETE ON telemetry_1m FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	written, _, err := r.Pass(t.Context(), atSec(10, 3, 0))
	if err == nil || !strings.Contains(err.Error(), "rollup retention") || written != 1 {
		t.Fatalf("pass with a failing delete = %d written, %v; want 1 and a retention error", written, err)
	}
	mustExec(t, pool, `CREATE TRIGGER no_insert BEFORE INSERT ON telemetry_1m FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	if _, _, err = r.Pass(t.Context(), atSec(10, 3, 0)); err == nil || !strings.Contains(err.Error(), "store: rollup:") {
		t.Fatalf("pass with a failing insert: err = %v, want a rollup error", err)
	}
}

// Run rolls up at once, then every interval; a failed pass is logged and
// the next one still runs.
func TestRollupRunsEveryInterval(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	clk := testutil.NewFakeClock(atSec(10, 2, 30))
	logs := &testutil.SyncBuffer{}
	r := newRollup(pool, clk, logs)
	frame(t, pool, "drn-a", 1, atSec(10, 2, 0), 80, 40, -60)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	testutil.Eventually(t, 5*time.Second, func() bool { _, ok := readMinute(t, pool, "drn-a", atSec(10, 2, 0)); return ok })
	clk.WaitForWaiters(t, 1, 5*time.Second)

	// A failing pass is logged, and the next tick tries again.
	mustExec(t, pool, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	mustExec(t, pool, `CREATE TRIGGER no_insert BEFORE INSERT ON telemetry_1m FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	clk.Advance(time.Minute)
	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Contains(logs.String(), "rollup failed") })
	clk.WaitForWaiters(t, 1, 5*time.Second)

	mustExec(t, pool, `DROP TRIGGER no_insert ON telemetry_1m`)
	frame(t, pool, "drn-a", 2, atSec(10, 3, 10), 60, 40, -60)
	clk.Advance(time.Minute)
	testutil.Eventually(t, 5*time.Second, func() bool { _, ok := readMinute(t, pool, "drn-a", atSec(10, 3, 0)); return ok })
	if !strings.Contains(logs.String(), "telemetry rolled up") {
		t.Errorf("no debug line for a good pass in %q", logs.String())
	}
}

// Run returns at once when its context has already ended.
func TestRollupRunStops(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() {
		newRollup(pool, testutil.NewFakeClock(atSec(10, 3, 0)), &testutil.SyncBuffer{}).Run(canceled)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run with an ended context did not return")
	}
}

// A pass after failed ones starts where the last good pass began, so the
// minutes the failures spanned are rolled up too, however long ago.
func TestRollupCatchesUpAfterFailedPasses(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 3, 0)), &testutil.SyncBuffer{})
	if _, _, err := r.Pass(t.Context(), atSec(10, 3, 0)); err != nil { // window from 10:00
		t.Fatal(err)
	}
	mustExec(t, pool, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	mustExec(t, pool, `CREATE TRIGGER no_insert BEFORE INSERT ON telemetry_1m FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	frame(t, pool, "drn-a", 1, atSec(10, 5, 0), 80, 40, -60)
	for _, m := range []int{6, 8} {
		if _, _, err := r.Pass(t.Context(), atSec(10, m, 0)); err == nil {
			t.Fatalf("pass at 10:%02d succeeded with inserts refused", m)
		}
	}
	mustExec(t, pool, `DROP TRIGGER no_insert ON telemetry_1m`)
	// 10:05 is outside 10:15's window (from 10:12) but after 10:00.
	if _, _, err := r.Pass(t.Context(), atSec(10, 15, 0)); err != nil {
		t.Fatal(err)
	}
	mustMinute(t, pool, "drn-a", atSec(10, 5, 0))
	// Having succeeded, the next pass is back to its window.
	frame(t, pool, "drn-a", 2, atSec(10, 6, 0), 80, 40, -60)
	if _, _, err := r.Pass(t.Context(), atSec(10, 16, 0)); err != nil {
		t.Fatal(err)
	}
	if _, ok := readMinute(t, pool, "drn-a", atSec(10, 6, 0)); ok {
		t.Error("10:06, before both windows, was rolled up after a good pass")
	}
}

// After a restart the first pass starts a window and CLOCK_SKEW_MAX before
// the newest stored rollup's minute (or now, if that is later: a drone whose
// clock ran ahead); with no rollup, as far back as raw telemetry goes
// (MaxCatchUp).
func TestRollupRunCatchesUpAfterARestart(t *testing.T) {
	t.Parallel()
	frames := []time.Time{atSec(10, 0, 0), atSec(10, 5, 0), atSec(10, 24, 0), atSec(10, 29, 0)}
	for _, tc := range []struct {
		name    string
		stored  time.Time     // a stored rollup's minute; zero: none
		catchUp time.Duration // MaxCatchUp
		rolled  []bool        // per frame
	}{
		{name: "from the newest rollup", stored: atSec(10, 10, 0), catchUp: 6 * time.Hour, rolled: []bool{false, true, true, true}},
		{name: "a rollup ahead of now", stored: atSec(10, 34, 0), catchUp: 6 * time.Hour, rolled: []bool{false, false, true, true}},
		{name: "no rollup yet", catchUp: 6 * time.Hour, rolled: []bool{true, true, true, true}},
		{name: "never past raw retention", stored: atSec(10, 10, 0), catchUp: 10 * time.Minute, rolled: []bool{false, false, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := rollupDB(t)
			// Off the minute, as the real clock is.
			clk := testutil.NewFakeClock(atSec(10, 30, 0).Add(500 * time.Millisecond))
			r := newRollup(pool, clk, &testutil.SyncBuffer{})
			r.MaxCatchUp = tc.catchUp
			if !tc.stored.IsZero() {
				mustExec(t, pool, `INSERT INTO telemetry_1m (drone_id, bucket, samples) VALUES ('drn-a', $1, 1)`, tc.stored)
			}
			for i, ts := range frames {
				frame(t, pool, "drn-b", int64(i), ts, 80, 40, -60)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { r.Run(ctx); close(done) }()
			t.Cleanup(func() { cancel(); <-done })
			testutil.Eventually(t, 5*time.Second, func() bool { _, ok := readMinute(t, pool, "drn-b", atSec(10, 29, 0)); return ok })
			for i, ts := range frames {
				if _, ok := readMinute(t, pool, "drn-b", ts); ok != tc.rolled[i] {
					t.Errorf("%v rolled up = %v, want %v", ts.Format("15:04"), ok, tc.rolled[i])
				}
			}
		})
	}
}

// When the newest rollup cannot be read, Run logs it and goes on with the
// usual window.
func TestRollupRunWithoutTheNewestRollup(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	clk := testutil.NewFakeClock(atSec(10, 30, 0))
	logs := &testutil.SyncBuffer{}
	r := newRollup(pool, clk, logs)
	frame(t, pool, "drn-a", 1, atSec(10, 0, 0), 80, 40, -60)
	frame(t, pool, "drn-a", 2, atSec(10, 30, 10), 80, 40, -60)
	frame(t, pool, "drn-a", 3, atSec(10, 27, 30), 80, 40, -60) // in the failed pass's window only
	// Without its bucket column, both the read and the first pass fail.
	mustExec(t, pool, `ALTER TABLE telemetry_1m RENAME COLUMN bucket TO b`)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Contains(logs.String(), "newest rollup unknown") && strings.Contains(logs.String(), "rollup failed")
	})
	mustExec(t, pool, `ALTER TABLE telemetry_1m RENAME COLUMN b TO bucket`)
	clk.Advance(time.Minute)
	testutil.Eventually(t, 5*time.Second, func() bool { _, ok := readMinute(t, pool, "drn-a", atSec(10, 30, 0)); return ok })
	// The pass at 10:31 starts where the failed one did (10:27), not at its
	// own window (10:28).
	mustMinute(t, pool, "drn-a", atSec(10, 27, 0))
	if _, ok := readMinute(t, pool, "drn-a", atSec(10, 0, 0)); ok {
		t.Error("10:00 was rolled up though the newest rollup was unknown")
	}
}

// A catch-up goes an hour at a time and keeps the slices it finished: a pass
// cut off midway starts the next one after them.
func TestRollupCatchUpKeepsFinishedSlices(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 30, 0)), &testutil.SyncBuffer{})
	r.since = atSec(10, 0, 0).Add(-3 * time.Hour) // 07:00, as if resumed there
	mustExec(t, pool, `CREATE TABLE telemetry_early PARTITION OF telemetry FOR VALUES FROM ('2026-12-09 07:00Z') TO ('2026-12-09 10:00Z')`)
	frame(t, pool, "drn-a", 1, atSec(7, 30, 0), 80, 40, -60)
	frame(t, pool, "drn-a", 2, atSec(8, 30, 0), 80, 40, -60)
	frame(t, pool, "drn-a", 3, atSec(10, 29, 0), 80, 40, -60)
	// Minutes from 08:00 on are refused: the 07:00 slice succeeds, the next fails.
	mustExec(t, pool, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	mustExec(t, pool, `CREATE TRIGGER no_late BEFORE INSERT ON telemetry_1m FOR EACH ROW
		WHEN (NEW.bucket >= '2026-12-09 08:00Z') EXECUTE FUNCTION refuse()`)
	written, _, err := r.Pass(t.Context(), atSec(10, 30, 0))
	if err == nil || written != 1 {
		t.Fatalf("cut-off pass = %d written, %v; want 1 and an error", written, err)
	}
	mustExec(t, pool, `DROP TRIGGER no_late ON telemetry_1m`)
	written, _, err = r.Pass(t.Context(), atSec(10, 31, 0))
	if err != nil || written != 2 { // 08:30 and 10:29; 07:30 was kept
		t.Fatalf("next pass = %d written, %v; want 2, nil", written, err)
	}
	for _, m := range []time.Time{atSec(7, 30, 0), atSec(8, 30, 0), atSec(10, 29, 0)} {
		mustMinute(t, pool, "drn-a", m)
	}
}

// A catch-up that starts off the minute still never splits a minute between
// two slices: each minute is rolled up whole.
func TestRollupSlicesOnWholeMinutes(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	mustExec(t, pool, `CREATE TABLE telemetry_early PARTITION OF telemetry FOR VALUES FROM ('2026-12-09 07:00Z') TO ('2026-12-09 10:00Z')`)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 30, 0)), &testutil.SyncBuffer{})
	r.since = atSec(7, 0, 0).Add(500 * time.Millisecond)
	frame(t, pool, "drn-a", 1, atSec(8, 0, 0).Add(200*time.Millisecond), 80, 40, -60)
	frame(t, pool, "drn-a", 2, atSec(8, 0, 30), 60, 40, -60)
	if _, _, err := r.Pass(t.Context(), atSec(10, 30, 0)); err != nil {
		t.Fatal(err)
	}
	if got := mustMinute(t, pool, "drn-a", atSec(8, 0, 0)); got.samples != 2 || got.batteryAvg != 70 {
		t.Errorf("08:00 = %+v, want both frames (2 samples, battery 70)", got)
	}
}
