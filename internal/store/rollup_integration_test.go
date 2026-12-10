//go:build integration

package store

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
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
	if got := otherExtremes(t, pool, "drn-a", atSec(10, 1, 0)); got != [3]float32{100, 35, -40} {
		t.Errorf("drn-a 10:01 battery max, temperature min, signal max = %v, want [100 35 -40]", got)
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

// otherExtremes reads a minute's battery maximum, temperature minimum and
// signal maximum.
func otherExtremes(t *testing.T, pool *pgxpool.Pool, drone string, bucket time.Time) [3]float32 {
	t.Helper()
	var e [3]float32
	if err := pool.QueryRow(t.Context(), `SELECT battery_max, temp_min, signal_max FROM telemetry_1m WHERE drone_id = $1 AND bucket = $2`,
		drone, bucket).Scan(&e[0], &e[1], &e[2]); err != nil {
		t.Fatal(err)
	}
	return e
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

// lateFrame is a frame for the batch writer: drn-a's seq at ts.
func lateFrame(seq int64, ts time.Time, temp float64) TelemetryRow {
	f := testFrame(seq)
	f.DroneID = "drn-a"
	f.Timestamp = contract.NewTimestamp(ts)
	f.MotorTempC = temp
	return f
}

// waitForStats waits until the writer has counted its telemetry flushes:
// written rows and duplicates.
func waitForStats(t *testing.T, w *Writer, written, duplicates int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for st := w.Stats().Telemetry; st.Written != written || st.Duplicates != duplicates; st = w.Stats().Telemetry {
		if time.Now().After(deadline) {
			t.Fatalf("writer stats = %+v, want %d written and %d duplicates", st, written, duplicates)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The "Done when" check of the late-frame marks: a backlog arriving 10
// minutes late, past every pass's window, is in telemetry_1m after the
// next pass. Frames written on time mark nothing; a late repeat marks its
// minute again, harmlessly.
func TestRollupFoldsInABacklogTenMinutesLate(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	clk := testutil.NewFakeClock(atSec(10, 10, 0))
	r := newRollup(pool, clk, &testutil.SyncBuffer{})
	w := startWriter(t, pool, WriterConfig{Clock: clk, LateAfter: r.LateAfter()})

	// On time: 10:09:59 is written at 10:10.
	w.AddTelemetry(lateFrame(1, atSec(10, 9, 59), 40))
	waitForStats(t, w, 1, 0)
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 0 {
		t.Fatalf("marks after an on-time frame = %d, want 0", n)
	}
	for m := 10; m <= 20; m++ {
		if _, _, err := r.Pass(t.Context(), atSec(10, m, 5)); err != nil {
			t.Fatal(err)
		}
	}
	if got := mustMinute(t, pool, "drn-a", atSec(10, 9, 0)); got.samples != 1 || got.tempMax != 40 {
		t.Fatalf("10:09 before the backlog = %+v", got)
	}

	// At 10:20 a backlog for 10:09 and 10:10 arrives, along with a repeat
	// of the frame already stored.
	clk.Advance(10*time.Minute + 10*time.Second)
	w.AddTelemetry(lateFrame(1, atSec(10, 9, 59), 40))
	w.AddTelemetry(lateFrame(2, atSec(10, 9, 10), 95))
	w.AddTelemetry(lateFrame(3, atSec(10, 9, 20), 60))
	w.AddTelemetry(lateFrame(4, atSec(10, 10, 30), 50))
	waitForStats(t, w, 4, 1)
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 2 {
		t.Fatalf("marks after the backlog = %d, want 2 (10:09 and 10:10)", n)
	}

	written, _, err := r.Pass(t.Context(), atSec(10, 21, 5))
	if err != nil || written != 2 {
		t.Fatalf("pass after the backlog = %d written, %v; want 2, nil", written, err)
	}
	if got := mustMinute(t, pool, "drn-a", atSec(10, 9, 0)); got.samples != 3 || got.tempMax != 95 || got.tempAvg != 65 {
		t.Errorf("10:09 after the backlog = %+v, want 3 samples, max 95, avg 65", got)
	}
	if got := otherExtremes(t, pool, "drn-a", atSec(10, 9, 0)); got[1] != 40 {
		t.Errorf("10:09 temperature min after the backlog = %v, want 40", got[1])
	}
	if got := mustMinute(t, pool, "drn-a", atSec(10, 10, 0)); got.samples != 1 || got.tempMax != 50 {
		t.Errorf("10:10 after the backlog = %+v, want 1 sample, max 50", got)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 0 {
		t.Errorf("marks left after the pass = %d, want 0", n)
	}
}

// A minute marked again while a pass recomputes it keeps its mark for the
// next pass, which may be the first to see the frame that marked it.
func TestRollupKeepsAMinuteMarkedAgainMidPass(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 30, 0)), &testutil.SyncBuffer{})
	frame(t, pool, "drn-a", 1, atSec(10, 5, 0), 80, 40, -60)
	frame(t, pool, "drn-b", 1, atSec(10, 5, 0), 80, 70, -60)
	mustExec(t, pool, `INSERT INTO rollup_dirty (drone_id, bucket) VALUES ('drn-a', $1), ('drn-b', $1)`, atSec(10, 5, 0))
	// While the pass writes drn-a's minute, a writer marks it again.
	mustExec(t, pool, `CREATE FUNCTION remark() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		UPDATE rollup_dirty SET mark = nextval('rollup_dirty_mark') WHERE drone_id = 'drn-a'; RETURN NEW; END $$`)
	mustExec(t, pool, `CREATE TRIGGER remark AFTER INSERT ON telemetry_1m FOR EACH STATEMENT EXECUTE FUNCTION remark()`)
	if _, _, err := r.Pass(t.Context(), atSec(10, 30, 0)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty WHERE drone_id = 'drn-a'`); n != 1 {
		t.Errorf("drn-a's renewed marks = %d, want 1", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty WHERE drone_id = 'drn-b'`); n != 0 {
		t.Errorf("drn-b's marks = %d, want 0", n)
	}
	mustExec(t, pool, `DROP TRIGGER remark ON telemetry_1m`)
	if _, _, err := r.Pass(t.Context(), atSec(10, 31, 0)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 0 {
		t.Errorf("marks after the next pass = %d, want 0", n)
	}
	// A marked minute with no frames left (its partition dropped) is
	// unmarked and writes nothing.
	mustExec(t, pool, `INSERT INTO rollup_dirty (drone_id, bucket) VALUES ('drn-a', '2026-12-09 09:00Z')`)
	written, _, err := r.Pass(t.Context(), atSec(10, 32, 0))
	if err != nil || written != 0 || count(t, pool, `SELECT count(*) FROM rollup_dirty`) != 0 {
		t.Errorf("pass over an empty marked minute = %d written, %v, %d marks left; want 0, nil, 0",
			written, err, count(t, pool, `SELECT count(*) FROM rollup_dirty`))
	}
}

// A pass whose marked-minute step fails reports which part failed and
// keeps the marks it did not finish.
func TestRollupMarkedMinuteErrors(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 30, 0)), &testutil.SyncBuffer{})
	frame(t, pool, "drn-a", 1, atSec(10, 5, 0), 80, 40, -60)
	mustExec(t, pool, `INSERT INTO rollup_dirty (drone_id, bucket) VALUES ('drn-a', $1)`, atSec(10, 5, 0))
	mustExec(t, pool, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)

	mustExec(t, pool, `CREATE TRIGGER no_unmark BEFORE DELETE ON rollup_dirty FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	written, _, err := r.Pass(t.Context(), atSec(10, 30, 0))
	if err == nil || !strings.Contains(err.Error(), "rollup unmark") || written != 1 {
		t.Errorf("pass with a failing unmark = %d written, %v; want 1 and an unmark error", written, err)
	}
	mustExec(t, pool, `DROP TRIGGER no_unmark ON rollup_dirty`)

	mustExec(t, pool, `CREATE TRIGGER no_late BEFORE INSERT ON telemetry_1m FOR EACH ROW
		WHEN (NEW.bucket < '2026-12-09 10:20Z') EXECUTE FUNCTION refuse()`)
	if _, _, err = r.Pass(t.Context(), atSec(10, 30, 0)); err == nil || !strings.Contains(err.Error(), "rollup late minutes") {
		t.Errorf("pass with a failing recompute: err = %v, want a late-minutes error", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 1 {
		t.Errorf("marks after failed passes = %d, want 1", n)
	}

	mustExec(t, pool, `ALTER TABLE rollup_dirty RENAME TO rollup_dirty_gone`)
	if _, _, err = r.Pass(t.Context(), atSec(10, 30, 0)); err == nil || !strings.Contains(err.Error(), "rollup marks") {
		t.Errorf("pass without rollup_dirty: err = %v, want a marks error", err)
	}
}

// LateAfter is the window less one interval.
func TestRollupLateAfter(t *testing.T) {
	t.Parallel()
	r := Rollup{Interval: time.Minute, Window: 3 * time.Minute}
	if got := r.LateAfter(); got != 2*time.Minute {
		t.Errorf("LateAfter = %v, want 2m", got)
	}
}

// A frame exactly LateAfter old when written is on time; one a moment
// older is late.
func TestWriterMarksFromLateAfterOn(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	clk := testutil.NewFakeClock(atSec(10, 30, 0))
	w := startWriter(t, pool, WriterConfig{Clock: clk, LateAfter: 2 * time.Minute})
	w.AddTelemetry(lateFrame(1, atSec(10, 28, 0), 40))
	w.AddTelemetry(lateFrame(2, atSec(10, 27, 59).Add(999*time.Millisecond), 40))
	waitForStats(t, w, 2, 0)
	rows, _ := pool.Query(t.Context(), `SELECT bucket FROM rollup_dirty ORDER BY bucket`)
	marked, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(marked) != 1 || !marked[0].Equal(atSec(10, 27, 0)) {
		t.Errorf("marked minutes = %v, %v; want only 10:27", marked, err)
	}
}

// steppingClock moves on by step each time it is read, as if each step of
// a write took that long.
type steppingClock struct {
	*testutil.FakeClock
	step time.Duration
}

func (c steppingClock) Now() time.Time {
	now := c.FakeClock.Now()
	c.Advance(c.step)
	return now
}

// A frame that turns late while its write is under way, and so may have
// been missed by a pass that read raw telemetry before the commit, is
// marked once the write is done.
func TestWriterMarksRowsThatTurnedLateDuringTheWrite(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	// Every read of the clock is a minute later: the write is judged at
	// 10:30 and done at 10:31.
	clk := steppingClock{testutil.NewFakeClock(atSec(10, 30, 0)), time.Minute}
	w := startWriter(t, pool, WriterConfig{Clock: clk, LateAfter: 2 * time.Minute})
	w.AddTelemetry(lateFrame(1, atSec(10, 28, 30), 40)) // late only by 10:31
	w.AddTelemetry(lateFrame(2, atSec(10, 29, 30), 40)) // on time even then
	waitForStats(t, w, 2, 0)
	rows, _ := pool.Query(t.Context(), `SELECT bucket FROM rollup_dirty ORDER BY bucket`)
	marked, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(marked) != 1 || !marked[0].Equal(atSec(10, 28, 0)) {
		t.Errorf("marked minutes = %v, %v; want only 10:28", marked, err)
	}
}

// A late mark that fails after the commit sends the rows back, and their
// repeat marks them.
func TestWriterRetriesALateMarkThatFailed(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	clk := steppingClock{testutil.NewFakeClock(atSec(10, 30, 0)), time.Minute}
	// A sequence counts the marks tried, as a rollback does not undo it.
	mustExec(t, pool, `CREATE SEQUENCE tries`)
	mustExec(t, pool, `CREATE FUNCTION refuse_once() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF nextval('tries') = 1 THEN RAISE EXCEPTION 'refused' USING ERRCODE = '53000'; END IF;
		RETURN NULL; END $$`)
	mustExec(t, pool, `CREATE TRIGGER refuse_once AFTER INSERT ON rollup_dirty FOR EACH ROW EXECUTE FUNCTION refuse_once()`)
	w := startWriter(t, pool, WriterConfig{Clock: clk, LateAfter: 2 * time.Minute, FlushInterval: 10 * time.Millisecond})
	w.AddTelemetry(lateFrame(1, atSec(10, 28, 30), 40))
	// Stored by the first try, the frame counts as a repeat, as after an
	// unknown commit.
	waitForStats(t, w, 0, 1)
	if st := w.Stats().Telemetry; st.Retries == 0 {
		t.Errorf("writer stats = %+v, want a retry", st)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 1 {
		t.Errorf("marks = %d, want 1", n)
	}
}

// More marks than one chunk are all recomputed and unmarked, a chunk at a
// time.
func TestRollupRecomputesMarksInChunks(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	r := newRollup(pool, testutil.NewFakeClock(atSec(10, 30, 0)), &testutil.SyncBuffer{})
	// 1,000 empty minutes of drn-a fill the first chunk; drn-b's, with a
	// frame, comes in the second.
	mustExec(t, pool, `INSERT INTO rollup_dirty (drone_id, bucket)
		SELECT 'drn-a', TIMESTAMPTZ '2026-12-08 00:00Z' + n * INTERVAL '1 minute' FROM generate_series(1, 1000) n`)
	frame(t, pool, "drn-b", 1, atSec(10, 5, 0), 80, 40, -60)
	mustExec(t, pool, `INSERT INTO rollup_dirty (drone_id, bucket) VALUES ('drn-b', $1)`, atSec(10, 5, 0))
	written, _, err := r.Pass(t.Context(), atSec(10, 30, 0))
	if err != nil || written != 1 {
		t.Fatalf("pass = %d written, %v; want 1, nil", written, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM rollup_dirty`); n != 0 {
		t.Errorf("marks left = %d, want 0", n)
	}
	mustMinute(t, pool, "drn-b", atSec(10, 5, 0))
}
