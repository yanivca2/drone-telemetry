//go:build integration

package store

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

var testRetention = Retention{Telemetry: 6 * time.Hour, Logs: 2 * time.Hour, Ahead: 3}

// partitionsOf lists table's partitions, sorted.
func partitionsOf(t *testing.T, pool *pgxpool.Pool, table string) []string {
	t.Helper()
	return queryStrings(t, pool, `SELECT c.relname::text FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = '`+table+`'::regclass`)
}

// hourly names table's partitions for the UTC hours first to last on 2026-12-09.
func hourly(table string, first, last int) []string {
	var out []string
	for h := first; h <= last; h++ {
		out = append(out, partitionName(table, time.Date(2026, 12, 9, h, 0, 0, 0, time.UTC)))
	}
	return out
}

func at(h, m int) time.Time { return time.Date(2026, 12, 9, h, m, 0, 0, time.UTC) }

// newKeeper returns a keeper on pool with a fake clock at start, logging to logs at debug level.
func newKeeper(pool *pgxpool.Pool, start time.Time, logs *testutil.SyncBuffer) (*PartitionKeeper, *testutil.FakeClock) {
	clk := testutil.NewFakeClock(start)
	return &PartitionKeeper{
		Pool: pool, Retention: testRetention, Interval: 5 * time.Minute, LockTimeout: 200 * time.Millisecond, Clock: clk,
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}, clk
}

// runKeeper runs k until the test ends.
func runKeeper(t *testing.T, k *PartitionKeeper, clk *testutil.FakeClock) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { k.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	clk.WaitForWaiters(t, 1, 5*time.Second)
}

func TestUpkeepCoversRetentionAndTheHoursAhead(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	k, _ := newKeeper(pool, at(10, 20), &testutil.SyncBuffer{})
	if err := k.Upkeep(t.Context(), at(10, 20)); err != nil {
		t.Fatal(err)
	}
	// Telemetry keeps 6 h: from 04:20, so hours 04 to 10, plus the 3 hours
	// ahead (11 to 13). Logs keep 2 h: hours 08 to 13.
	if got, want := partitionsOf(t, pool, "telemetry"), hourly("telemetry", 4, 13); !slices.Equal(got, want) {
		t.Errorf("telemetry partitions = %v, want %v", got, want)
	}
	if got, want := partitionsOf(t, pool, "logs"), hourly("logs", 8, 13); !slices.Equal(got, want) {
		t.Errorf("logs partitions = %v, want %v", got, want)
	}
	// A second pass at the same time changes nothing.
	if err := k.Upkeep(t.Context(), at(10, 20)); err != nil {
		t.Fatal(err)
	}
	if got := len(partitionsOf(t, pool, "telemetry")); got != 10 {
		t.Errorf("telemetry partitions after a repeat = %d, want 10", got)
	}
}

// The "Done when" check: with a fake clock, the keeper creates and drops
// partitions on schedule.
func TestPartitionKeeperCreatesAndDropsOnSchedule(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	var logs testutil.SyncBuffer
	k, clk := newKeeper(pool, at(10, 20), &logs)
	if err := k.Upkeep(t.Context(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	// A row in the oldest telemetry hour, gone with its partition.
	mustExec(t, pool, `INSERT INTO telemetry (drone_id, boot_id, seq, timestamp, received_at) VALUES ('drn-0001', $1, 1, $2, now())`,
		testBoot, at(4, 30))
	runKeeper(t, k, clk)

	passes := 0
	// tick advances one interval and waits for that pass to finish.
	tick := func() {
		t.Helper()
		clk.Advance(5 * time.Minute)
		passes++
		testutil.Eventually(t, 10*time.Second, func() bool { return strings.Count(logs.String(), "partitions kept") == passes })
	}
	expect := func(telemetry, logs []string) {
		t.Helper()
		if got := partitionsOf(t, pool, "telemetry"); !slices.Equal(got, telemetry) {
			t.Fatalf("at %v telemetry partitions = %v, want %v", clk.Now(), got, telemetry)
		}
		if got := partitionsOf(t, pool, "logs"); !slices.Equal(got, logs) {
			t.Fatalf("at %v logs partitions = %v, want %v", clk.Now(), got, logs)
		}
	}
	// Every 5 minutes up to 10:55 a pass runs and nothing is due.
	for range 7 {
		tick()
		expect(hourly("telemetry", 4, 13), hourly("logs", 8, 13))
	}
	// At 11:00 hour 14 is made, and 04:00-05:00 (telemetry) and 08:00-09:00
	// (logs) fall out of retention.
	tick()
	expect(hourly("telemetry", 5, 14), hourly("logs", 9, 14))
	if n := count(t, pool, `SELECT count(*) FROM telemetry`); n != 0 {
		t.Errorf("rows left from the dropped hour = %d", n)
	}
	// An hour on, by the same steps.
	for range 12 {
		tick()
	}
	expect(hourly("telemetry", 6, 15), hourly("logs", 10, 15))
}

func TestUpkeepLeavesOtherPartitionsAlone(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `CREATE TABLE telemetry_archive PARTITION OF telemetry FOR VALUES FROM ('2020-01-01Z') TO ('2020-01-02Z')`)
	k, _ := newKeeper(pool, at(10, 20), &testutil.SyncBuffer{})
	if err := k.Upkeep(t.Context(), at(10, 20)); err != nil {
		t.Fatal(err)
	}
	if got := partitionsOf(t, pool, "telemetry"); !slices.Contains(got, "telemetry_archive") {
		t.Fatalf("telemetry_archive dropped: %v", got)
	}
}

// A partition held by a reader cannot be dropped: the pass gives up after
// its lock timeout instead of stalling the table, and still makes the new
// hours' partitions.
func TestUpkeepMakesPartitionsWhenADropCannotLock(t *testing.T) {
	t.Parallel()
	pool, url := migrated(t)
	k, _ := newKeeper(pool, at(10, 20), &testutil.SyncBuffer{})
	k.Coverage = NewCoverage()
	if err := k.Upkeep(t.Context(), at(10, 20)); err != nil {
		t.Fatal(err)
	}
	conn := openConn(t, url)
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = tx.Exec(t.Context(), "LOCK TABLE logs_p2026120908 IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err = k.Upkeep(t.Context(), at(11, 0))
	if err == nil || !strings.Contains(err.Error(), "partitions of logs") || !strings.Contains(err.Error(), "lock timeout") {
		t.Fatalf("err = %v, want a lock timeout on logs", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("upkeep waited %v for the lock", d)
	}
	if got, want := partitionsOf(t, pool, "logs"), hourly("logs", 8, 14); !slices.Equal(got, want) {
		t.Fatalf("logs partitions = %v, want hour 14 made and 08 kept: %v", got, want)
	}
	if got, want := partitionsOf(t, pool, "telemetry"), hourly("telemetry", 5, 14); !slices.Equal(got, want) {
		t.Fatalf("telemetry partitions = %v, want %v", got, want)
	} // The creates went through, so the writer may use the new hour.
	if !k.Coverage.Covers("logs", at(14, 59)) || k.Coverage.Covers("logs", at(15, 0)) {
		t.Fatal("coverage did not follow the partitions made")
	}
}

func TestUpkeepReportsFailures(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	// A partition under another name already holds 10:00-11:00, and one
	// from 00:00 is past retention.
	mustExec(t, pool, `CREATE TABLE logs_other PARTITION OF logs FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
	mustExec(t, pool, `CREATE TABLE logs_p2026120900 PARTITION OF logs FOR VALUES FROM ('2026-12-09 00:00Z') TO ('2026-12-09 01:00Z')`)
	var logs testutil.SyncBuffer
	k, clk := newKeeper(pool, at(10, 20), &logs)
	k.Coverage = NewCoverage()
	err := k.Upkeep(t.Context(), at(10, 20))
	if err == nil || !strings.Contains(err.Error(), "partitions of logs") || strings.Contains(err.Error(), "partitions of telemetry") {
		t.Fatalf("err = %v, want a logs failure only", err)
	}
	// Logs' partitions were not made, so the writer keeps every log row out.
	if k.Coverage.Covers("logs", at(10, 20)) || !k.Coverage.Covers("telemetry", at(10, 20)) || k.Coverage.CoversAll(at(10, 20)) {
		t.Fatal("coverage counts a pass whose creates failed")
	}
	// A pass whose creates failed drops nothing.
	if !slices.Contains(partitionsOf(t, pool, "logs"), "logs_p2026120900") {
		t.Fatal("a pass whose creates failed dropped an old partition")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := k.Upkeep(ctx, at(10, 20)); err == nil {
		t.Fatal("upkeep with a canceled context succeeded")
	}

	// The keeper logs a failed pass and carries on.
	runKeeper(t, k, clk)
	clk.Advance(5 * time.Minute)
	testutil.Eventually(t, 10*time.Second, func() bool { return strings.Contains(logs.String(), "partition upkeep failed") })
	if strings.Contains(logs.String(), "partitions kept") {
		t.Fatal("a failed pass was logged as kept")
	}
}

// A batch mixing valid rows with rows no partition holds: the valid rows are
// stored, the others dropped and counted, and none fails the flush. Upkeep
// here made partitions only 1 hour ahead, while the writer's window reaches
// 3, so one row falls in the gap; another is from 1970.
func TestWriterStoresTheValidRowsOfAMixedBatch(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	k, _ := newKeeper(pool, at(10, 20), &testutil.SyncBuffer{})
	k.Retention.Ahead = 1
	k.Coverage = NewCoverage()
	if err := k.Upkeep(t.Context(), at(10, 20)); err != nil {
		t.Fatal(err)
	}
	w := startWriter(t, pool, WriterConfig{Retention: testRetention, Coverage: k.Coverage, Clock: testutil.NewFakeClock(at(10, 20))})
	for seq, ts := range []time.Time{at(10, 0), at(12, 30), at(10, 1), time.Unix(5, 0).UTC(), at(11, 59)} {
		f := testFrame(int64(seq))
		f.Timestamp = contract.NewTimestamp(ts)
		w.AddTelemetry(f)
	}
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := w.Stats().Telemetry; st.Written != 3 || st.OutOfRange != 2 || st.Failed != 0 || st.Retries != 0 {
		t.Fatalf("stats = %+v, want 3 written and 2 out of range", st)
	}
	if got := queryStrings(t, pool, `SELECT seq::text FROM telemetry ORDER BY seq`); !slices.Equal(got, []string{"0", "2", "4"}) {
		t.Fatalf("stored seqs = %v", got)
	}
}
