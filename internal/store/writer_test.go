package store

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

const testBoot = "6f1c1f5e-0000-4000-8000-000000000001"

func testFrame(seq int64) TelemetryRow {
	return TelemetryRow{DroneID: "drn-0001", BootID: testBoot, ReceivedAt: time.Now(), TelemetryFrame: contract.TelemetryFrame{
		Seq: seq, Timestamp: contract.NewTimestamp(time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC).Add(time.Duration(seq) * time.Second)),
		Location: contract.Location{Lat: 52.37, Lon: 4.89}, BatteryPct: 80, SignalDBm: -60, MotorTempC: 40, Status: contract.StatusFlying,
	}}
}

func testLog(seq int64, level string) LogRow {
	return LogRow{DroneID: "drn-0001", BootID: testBoot, ReceivedAt: time.Now(), LogEntry: contract.LogEntry{
		Seq: seq, Source: contract.SourceKernel, Level: level, Message: "m",
		Timestamp: contract.NewTimestamp(time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC).Add(time.Duration(seq) * time.Millisecond)),
	}}
}

// queueWriter is a writer that is never started, for checking its queues.
func queueWriter(queueRows, flushRows int) *Writer {
	return NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: flushRows, QueueRows: queueRows})
}

func TestWriterShedsInfoRowsFirst(t *testing.T) {
	t.Parallel()
	w := queueWriter(3, 100)
	w.AddLog(testLog(0, contract.LevelInfo))
	w.AddLog(testLog(1, contract.LevelInfo))
	w.AddLog(testLog(2, contract.LevelWarn)) // full now: INFO, INFO, WARN
	if w.Full() {
		t.Fatal("full while INFO rows can still give way")
	}
	w.AddLog(testLog(3, contract.LevelInfo)) // an INFO row is shed
	w.AddLog(testLog(4, contract.LevelError))
	w.AddLog(testLog(5, contract.LevelCritical)) // each takes a queued INFO row's place
	w.AddLog(testLog(6, contract.LevelError))    // no INFO left to give way: shed

	st := w.Stats().Logs
	if st.Queued != 3 || st.Shed != 4 {
		t.Fatalf("stats = %+v, want 3 queued and 4 shed", st)
	}
	if !w.Full() {
		t.Fatal("a full queue with no INFO left is not full")
	}
	high, low := w.logs.take()
	if len(high) != 3 || len(low) != 0 {
		t.Fatalf("queued %d high and %d INFO rows, want 3 and 0", len(high), len(low))
	}
	for i, wantSeq := range []int64{2, 4, 5} {
		if got := high[i][2]; got != wantSeq {
			t.Errorf("queued row %d has seq %v, want %d", i, got, wantSeq)
		}
	}
}

func TestWriterShedsNewTelemetryWhenFull(t *testing.T) {
	t.Parallel()
	w := queueWriter(2, 100)
	if w.Full() {
		t.Fatal("an empty writer is full")
	}
	for seq := range int64(3) {
		w.AddTelemetry(testFrame(seq))
	}
	if st := w.Stats().Telemetry; st.Queued != 2 || st.Shed != 1 {
		t.Fatalf("stats = %+v, want 2 queued and 1 shed", st)
	}
	if !w.Full() {
		t.Fatal("a writer with a full queue is not full")
	}
}

func TestWriterSkipsDebugAndRejectsUnstorableRows(t *testing.T) {
	t.Parallel()
	w := queueWriter(10, 100)
	w.AddLog(testLog(0, contract.LevelDebug)) // live-only: not stored, not counted
	w.AddLog(testLog(1, "TRACE"))
	badBoot := testLog(2, contract.LevelInfo)
	badBoot.BootID = "boot-1"
	w.AddLog(badBoot)
	badSource := testLog(3, contract.LevelInfo)
	badSource.Source = "cloud"
	w.AddLog(badSource)
	nul := testLog(4, contract.LevelInfo)
	nul.Message = "a\x00b"
	w.AddLog(nul)
	badFrame := testFrame(0)
	badFrame.BootID = ""
	w.AddTelemetry(badFrame)
	nulFrame := testFrame(1)
	nulFrame.Status = "FLY\x00"
	w.AddTelemetry(nulFrame)

	st := w.Stats()
	if st.Logs.Queued != 0 || st.Logs.Rejected != 4 || st.Logs.Shed != 0 || st.Telemetry.Rejected != 2 {
		t.Fatalf("stats = %+v, want 4 log and 2 telemetry rows rejected, none queued", st)
	}
}

func TestWriterTakesAtMostFlushRowsHighFirst(t *testing.T) {
	t.Parallel()
	w := queueWriter(10, 3)
	w.AddLog(testLog(0, contract.LevelInfo))
	w.AddLog(testLog(1, contract.LevelWarn))
	w.AddLog(testLog(2, contract.LevelInfo))
	w.AddLog(testLog(3, contract.LevelWarn))
	select {
	case <-w.logs.kick:
	default:
		t.Fatal("reaching FlushRows did not ask for a flush")
	}
	high, low := w.logs.take()
	if len(high) != 2 || len(low) != 1 || low[0][2] != int64(0) {
		t.Fatalf("took %d high and %d INFO rows, want 2 and the oldest INFO", len(high), len(low))
	}
	// Taken rows count as queued until they are written.
	if st := w.Stats().Logs; st.Queued != 4 {
		t.Fatalf("queued = %d, want 4", st.Queued)
	}
}

// The rows of a flush in flight still count against QueueRows: while they
// are out, the writer is full and sheds new rows (ingest answers 503), so a
// failed flush always fits back, in order, and no row ingest was told it
// took is shed for it.
func TestWriterKeepsRoomForTheRowsInFlight(t *testing.T) {
	t.Parallel()
	w := queueWriter(4, 10)
	for seq := range int64(4) {
		w.AddLog(testLog(seq, []string{contract.LevelInfo, contract.LevelWarn}[seq%2]))
	}
	high, low := w.logs.take() // 2 WARN, 2 INFO in flight
	if !w.Full() {
		t.Fatal("not full with the whole queue in flight")
	}
	w.AddLog(testLog(10, contract.LevelError))
	w.AddLog(testLog(11, contract.LevelInfo))
	if st := w.Stats().Logs; st.Queued != 4 || st.Shed != 2 {
		t.Fatalf("stats = %+v, want the 4 in flight and the 2 new rows shed", st)
	}

	w.logs.mu.Lock()
	w.logs.putBackLocked(high, low)
	w.logs.mu.Unlock()
	if st := w.Stats().Logs; st.Queued != 4 || st.Shed != 2 {
		t.Fatalf("stats = %+v, want the 4 back and nothing more shed", st)
	}
	high, low = w.logs.take()
	if len(high) != 2 || len(low) != 2 || high[0][2] != int64(1) || low[0][2] != int64(0) {
		t.Fatalf("after put back: %d high, %d INFO, want the same rows in order", len(high), len(low))
	}

	// With part of the queue in flight, new rows fill only what is left.
	w.logs.mu.Lock()
	w.logs.putBackLocked(high[:1], nil)
	w.logs.mu.Unlock()
	w.AddLog(testLog(20, contract.LevelError))
	if st := w.Stats().Logs; st.Queued != 2 || w.Full() {
		t.Fatalf("stats = %+v, full %v, want 2 queued and room left", st, w.Full())
	}
}

// A writer whose failed rows have all left (expired while it retried) has
// nothing left to fail on: it stops reporting failing at its next pass.
func TestWriterWithNothingLeftIsNotFailing(t *testing.T) {
	t.Parallel()
	w := queueWriter(4, 10)
	w.logs.mu.Lock()
	w.logs.failing = true
	w.logs.mu.Unlock()
	if !w.Failing() {
		t.Fatal("not failing")
	}
	if !w.logs.flushAll(t.Context()) || w.Failing() {
		t.Fatal("still failing with nothing to write")
	}
}

// A database that cannot be reached fails the ping, and leaves no
// connection behind.
func TestPingerFailsWhenTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()
	p := NewPinger("postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err := p.Ping(t.Context()); err == nil || p.conn != nil {
		t.Fatalf("ping = %v, conn %v", err, p.conn)
	}
	p.Close(t.Context())
}

func TestRetryable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{io.ErrUnexpectedEOF, true},
		{context.Canceled, true},
		{&pgconn.PgError{Code: "08006"}, true},  // connection failure
		{&pgconn.PgError{Code: "40P01"}, true},  // deadlock
		{&pgconn.PgError{Code: "53300"}, true},  // too many connections
		{&pgconn.PgError{Code: "57014"}, true},  // query canceled
		{&pgconn.PgError{Code: "57P01"}, true},  // admin shutdown
		{&pgconn.PgError{Code: "58030"}, true},  // I/O error
		{&pgconn.PgError{Code: "23514"}, false}, // no partition for the row
		{&pgconn.PgError{Code: "22P02"}, false}, // invalid text
		{&pgconn.PgError{Code: "42P01"}, false}, // missing table
	} {
		if got := retryable(tc.err); got != tc.want {
			t.Errorf("retryable(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestRowValues(t *testing.T) {
	t.Parallel()
	l := testLog(1, contract.LevelUnknown)
	l.Location = &contract.Location{Lat: 52.37, Lon: 4.89}
	l.FirmwareVer = "1.2.3"
	l.FlowID = 4_000_000_000
	values, err := l.Values()
	if err != nil || len(values) != len(LogColumns) {
		t.Fatalf("values = %v, %v", values, err)
	}
	if values[6] != int16(9) || values[8] != int64(4_000_000_000) {
		t.Errorf("level, flow_id = %v, %v; want 9, 4000000000", values[6], values[8])
	}
	frame := testFrame(0)
	if f, err := frame.Values(); err != nil || len(f) != len(TelemetryColumns) {
		t.Fatalf("frame values = %v, %v", f, err)
	}
	if _, err := parseUUID("nope"); err == nil || !strings.Contains(err.Error(), "not a UUID") {
		t.Fatalf("parseUUID(nope) = %v", err)
	}
}

// With the database unreachable every flush fails and is retried; Close
// stops retrying when its context ends and reports what is left.
func TestWriterKeepsRowsWhileTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w := NewWriter(pool, WriterConfig{FlushInterval: 10 * time.Millisecond, FlushRows: 100, QueueRows: 100})
	w.Start(t.Context())
	w.AddTelemetry(testFrame(0))
	w.AddLog(testLog(0, contract.LevelInfo))

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err = w.Close(ctx)
	if err == nil || !strings.Contains(err.Error(), "1 telemetry rows not written") ||
		!strings.Contains(err.Error(), "1 logs rows not written") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, want both rows reported unwritten after the deadline", err)
	}
	if st := w.Stats(); st.Telemetry.Failed != 0 || st.Logs.Failed != 0 {
		t.Fatalf("stats = %+v, want nothing dropped as failed", st)
	}
}

// Failing holds while flushes fail, for /readyz (E11.3); a writer with
// nothing to write is not failing.
func TestWriterReportsFailingWhileTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w := NewWriter(pool, WriterConfig{FlushInterval: 10 * time.Millisecond, FlushRows: 100, QueueRows: 100})
	w.Start(t.Context())
	defer func() {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_ = w.Close(ctx)
	}()
	if w.Failing() {
		t.Fatal("failing with nothing to write")
	}
	w.AddLog(testLog(0, contract.LevelInfo))
	testutil.Eventually(t, 10*time.Second, w.Failing)
}

// While flushes fail, reaching FlushRows does not start one: retries wait for
// the tick, so an outage is not met with a reconnect storm.
func TestWriterRetriesOnlyOnTheTickWhileFailing(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w := NewWriter(pool, WriterConfig{FlushInterval: time.Hour, FlushRows: 1, QueueRows: 1000})
	w.Start(t.Context())
	w.AddTelemetry(testFrame(0)) // reaches FlushRows: one attempt, which fails
	testutil.Eventually(t, 10*time.Second, func() bool { return w.Stats().Telemetry.Retries == 1 })
	for seq := range int64(50) {
		w.AddTelemetry(testFrame(seq + 1))
	}
	// Close tries once more, then waits for the hourly tick until its deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil {
		t.Fatal("Close reported every row written")
	}
	if st := w.Stats().Telemetry; st.Retries != 2 || st.Queued != 51 {
		t.Fatalf("stats = %+v, want 2 attempts in all and 51 rows kept", st)
	}
}

func TestWriterCloseWithoutStart(t *testing.T) {
	t.Parallel()
	w := queueWriter(10, 10)
	if err := w.Close(t.Context()); err != nil {
		t.Fatalf("Close of an empty writer = %v", err)
	}
	w = queueWriter(10, 10)
	w.AddTelemetry(testFrame(0))
	if err := w.Close(t.Context()); err == nil || !strings.Contains(err.Error(), "1 telemetry rows not written") {
		t.Fatalf("Close = %v, want the queued row reported", err)
	}
}

// Lag is the age of the oldest row held, by its receive time: queued, or in
// the flush under way, and zero once none is (db_write_lag_seconds; /readyz).
func TestWriterLagIsTheOldestHeldRowsAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 10, 31, 0, 0, time.UTC)
	clk := testutil.NewFakeClock(now)
	w := NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: 100, QueueRows: 100, Clock: clk})
	if tl, ll := w.Lags(); w.Lag() != 0 || tl != 0 || ll != 0 {
		t.Fatal("an empty writer lags")
	}
	received := func(seq int64, level string, ago time.Duration) LogRow {
		r := testLog(seq, level)
		r.ReceivedAt = now.Add(-ago)
		return r
	}
	w.AddLog(received(0, contract.LevelInfo, 3*time.Second))
	w.AddLog(received(1, contract.LevelWarn, 2*time.Second))
	f := testFrame(0)
	f.ReceivedAt = now.Add(-time.Second)
	w.AddTelemetry(f)
	if tl, ll := w.Lags(); ll != 3*time.Second || tl != time.Second || w.Lag() != 3*time.Second {
		t.Fatalf("lags = %v / %v, Lag %v, want 3s / 1s, 3s", ll, tl, w.Lag())
	}

	// Taken by a flush, the rows still count; a newer row queued meanwhile
	// does not make the lag smaller.
	high, low := w.logs.take()
	w.AddLog(received(2, contract.LevelError, 0))
	clk.Advance(time.Second)
	if _, lag := w.Lags(); lag != 4*time.Second {
		t.Fatalf("lag with the rows in flight = %v, want 4s", lag)
	}
	w.logs.mu.Lock()
	w.logs.putBackLocked(high, low)
	w.logs.mu.Unlock()
	if _, lag := w.Lags(); lag != 4*time.Second {
		t.Fatalf("lag with the rows put back = %v, want 4s", lag)
	}

	// A row whose receive time is ahead of the writer's clock lags by nothing.
	ahead := NewWriter(nil, WriterConfig{FlushInterval: time.Hour, FlushRows: 100, QueueRows: 100, Clock: clk})
	ahead.AddLog(received(0, contract.LevelInfo, -time.Minute))
	if lag := ahead.Lag(); lag != 0 {
		t.Fatalf("lag of a row from the future = %v, want 0", lag)
	}
}
