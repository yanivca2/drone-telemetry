package store

import (
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

func TestPartitionNames(t *testing.T) {
	t.Parallel()
	hour := time.Date(2026, 12, 9, 10, 0, 0, 0, time.FixedZone("CET", 3600)) // 09:00 UTC
	name := partitionName("logs", hour)
	if name != "logs_p2026120909" {
		t.Fatalf("partitionName = %q", name)
	}
	if got, ok := partitionHour("logs", name); !ok || !got.Equal(hour) {
		t.Fatalf("partitionHour(%q) = %v, %v", name, got, ok)
	}
	for _, other := range []string{"logs_other", "logs_p20261209", "telemetry_p2026120909", "logs_staging"} {
		if _, ok := partitionHour("logs", other); ok {
			t.Errorf("partitionHour(logs, %q) parsed", other)
		}
	}
}

func TestWriterDropsRowsOutsideTheWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC)
	w := NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: 100, QueueRows: 100,
		Retention: Retention{Telemetry: 6 * time.Hour, Logs: 2 * time.Hour, Ahead: 3}, Clock: testutil.NewFakeClock(now)})
	frame := func(ts time.Time) TelemetryRow { f := testFrame(0); f.Timestamp = contract.NewTimestamp(ts); return f }
	logAt := func(ts time.Time) LogRow {
		l := testLog(0, contract.LevelWarn)
		l.Timestamp = contract.NewTimestamp(ts)
		return l
	}

	w.AddTelemetry(frame(now.Add(-6 * time.Hour)))                         // the oldest kept
	w.AddTelemetry(frame(now.Add(-6*time.Hour - time.Millisecond)))        // past retention
	w.AddTelemetry(frame(time.Date(2026, 12, 9, 12, 59, 59, 0, time.UTC))) // ahead, inside
	w.AddTelemetry(frame(time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)))   // too far ahead
	w.AddLog(logAt(now.Add(-2 * time.Hour)))
	w.AddLog(logAt(now.Add(-3 * time.Hour))) // kept by telemetry, not by logs

	st := w.Stats()
	if st.Telemetry.Queued != 2 || st.Telemetry.OutOfRange != 2 || st.Logs.Queued != 1 || st.Logs.OutOfRange != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

// The writer's window must stay inside what the last pass made and kept, at
// any moment until the next pass, as long as passes are under an hour apart.
func TestWriterWindowStaysInsidePartitionCoverage(t *testing.T) {
	t.Parallel()
	r := Retention{Telemetry: 6 * time.Hour, Logs: 2 * time.Hour, Ahead: 3}
	const interval = 59 * time.Minute
	start := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for pass := start; pass.Before(start.Add(3 * time.Hour)); pass = pass.Add(7 * time.Minute) {
		for _, retention := range []time.Duration{r.Telemetry, r.Logs} {
			// What the pass at `pass` leaves: hours from floor(pass-retention)
			// up to floor(pass)+Ahead, inclusive.
			passFrom, passTo := r.window(retention, pass)
			coveredFrom := passFrom.Truncate(time.Hour)
			coveredTo := passTo.Add(time.Hour)
			for w := pass; w.Before(pass.Add(interval)); w = w.Add(time.Second * 59) {
				from, to := r.window(retention, w)
				if from.Before(coveredFrom) || to.After(coveredTo) {
					t.Fatalf("pass at %v covers [%v, %v); writer at %v accepts [%v, %v)", pass, coveredFrom, coveredTo, w, from, to)
				}
			}
		}
	}
}

func TestWriterDropsRowsThatExpireWhileQueued(t *testing.T) {
	t.Parallel()
	clk := testutil.NewFakeClock(time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC))
	w := NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: 100, QueueRows: 100,
		Retention: Retention{Telemetry: 6 * time.Hour, Logs: 2 * time.Hour, Ahead: 3}, Clock: clk})
	old := testLog(0, contract.LevelWarn)
	old.Timestamp = contract.NewTimestamp(clk.Now().Add(-2*time.Hour + time.Minute))
	w.AddLog(old)
	w.AddLog(testLog(1, contract.LevelInfo)) // 10:30, stays
	clk.Advance(2 * time.Minute)             // the first row is now past retention
	high, low := w.logs.take()
	if len(high) != 0 || len(low) != 1 {
		t.Fatalf("took %d high and %d INFO rows, want only the INFO row", len(high), len(low))
	}
	if st := w.Stats().Logs; st.OutOfRange != 1 || st.Queued != 1 {
		t.Fatalf("stats = %+v, want 1 out of range and 1 in flight", st)
	}
}

func TestCoverage(t *testing.T) {
	t.Parallel()
	c := NewCoverage()
	if c.Covers("logs", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)) {
		t.Fatal("a table no pass made covers a row")
	}
	c.set("logs", time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	for ts, want := range map[time.Time]bool{
		time.Date(2026, 12, 9, 7, 59, 59, 0, time.UTC):  false,
		time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC):    true,
		time.Date(2026, 12, 9, 11, 59, 59, 0, time.UTC): true,
		time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC):   false,
		time.Unix(0, 0): false,
	} {
		if got := c.Covers("logs", ts); got != want {
			t.Errorf("Covers(logs, %v) = %v, want %v", ts, got, want)
		}
	}
	if c.Covers("telemetry", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)) || c.CoversAll(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)) {
		t.Fatal("one table's coverage counted for another")
	}
	c.set("telemetry", time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	if !c.CoversAll(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)) {
		t.Fatal("both tables covered, CoversAll says no")
	}
}

// Inside the retention window but past the partitions actually made (upkeep
// failing for hours, say), a row is dropped and counted, not sent.
func TestWriterDropsRowsThePartitionsDoNotCover(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC)
	c := NewCoverage()
	c.set("telemetry", time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC))
	w := NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: 100, QueueRows: 100,
		Retention: Retention{Telemetry: 6 * time.Hour, Logs: 2 * time.Hour, Ahead: 3}, Coverage: c, Clock: testutil.NewFakeClock(now)})
	frame := func(ts time.Time) TelemetryRow { f := testFrame(0); f.Timestamp = contract.NewTimestamp(ts); return f }
	w.AddTelemetry(frame(now))                       // covered
	w.AddTelemetry(frame(now.Add(45 * time.Minute))) // in the window, not covered
	w.AddLog(testLog(0, contract.LevelWarn))         // logs: nothing covered yet
	if st := w.Stats(); st.Telemetry.Queued != 1 || st.Telemetry.OutOfRange != 1 || st.Logs.Queued != 0 || st.Logs.OutOfRange != 1 {
		t.Fatalf("stats = %+v", st)
	}
	// With no retention set, coverage still applies.
	open := NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: 100, QueueRows: 100, Coverage: c, Clock: testutil.NewFakeClock(now)})
	open.AddTelemetry(frame(now.Add(45 * time.Minute)))
	if st := open.Stats().Telemetry; st.Queued != 0 || st.OutOfRange != 1 {
		t.Fatalf("no retention: stats = %+v", st)
	}
}
