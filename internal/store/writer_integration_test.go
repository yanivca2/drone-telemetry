//go:build integration

package store

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// writerDB returns a migrated database with partitions for 2026-12-09 10:00
// to 11:00 (testFrame and testLog's hour) and a pool on it.
func writerDB(t *testing.T, params string) (*pgxpool.Pool, string) {
	t.Helper()
	pool, url := migrated(t)
	mustExec(t, pool, `CREATE TABLE telemetry_h PARTITION OF telemetry FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
	mustExec(t, pool, `CREATE TABLE logs_h PARTITION OF logs FOR VALUES FROM ('2026-12-09 10:00Z') TO ('2026-12-09 11:00Z')`)
	if params == "" {
		return pool, url
	}
	tuned, err := pgxpool.New(t.Context(), url+"&"+params)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tuned.Close)
	return tuned, url
}

func testLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

func startWriter(t *testing.T, pool *pgxpool.Pool, cfg WriterConfig) *Writer {
	t.Helper()
	if cfg.FlushInterval == 0 {
		cfg.FlushInterval = 20 * time.Millisecond
	}
	if cfg.FlushRows == 0 {
		cfg.FlushRows = 5000
	}
	if cfg.QueueRows == 0 {
		cfg.QueueRows = 50000
	}
	w := NewWriter(pool, cfg)
	w.Start(t.Context())
	t.Cleanup(func() { _ = w.Close(context.Background()) })
	return w
}

func addBatch(w *Writer, frames, logs int) {
	for seq := range int64(frames) {
		w.AddTelemetry(testFrame(seq))
	}
	for seq := range int64(logs) {
		w.AddLog(testLog(seq, contract.LevelWarn))
	}
}

// The "Done when" check: the same batch written twice is stored once.
func TestWriterStoresARepeatedBatchOnce(t *testing.T) {
	t.Parallel()
	pool, _ := writerDB(t, "")
	w := startWriter(t, pool, WriterConfig{})

	addBatch(w, 100, 200)
	testutil.Eventually(t, 10*time.Second, func() bool { return w.Stats().Logs.Written == 200 && w.Stats().Telemetry.Written == 100 })
	addBatch(w, 100, 200)
	testutil.Eventually(t, 10*time.Second, func() bool { return w.Stats().Logs.Duplicates == 200 && w.Stats().Telemetry.Duplicates == 100 })

	if n := count(t, pool, `SELECT count(*) FROM telemetry`); n != 100 {
		t.Errorf("telemetry rows = %d, want 100", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM logs`); n != 200 {
		t.Errorf("log rows = %d, want 200", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM (SELECT 1 FROM telemetry_staging UNION ALL SELECT 1 FROM logs_staging) s`); n != 0 {
		t.Errorf("rows left in staging = %d, want 0", n)
	}

	// A repeat inside one flush is stored once too.
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	w = startWriter(t, pool, WriterConfig{FlushInterval: time.Hour})
	for range 2 {
		w.AddTelemetry(testFrame(500))
	}
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := w.Stats().Telemetry; st.Written != 1 || st.Duplicates != 1 {
		t.Errorf("one flush with a repeat: %+v, want 1 written and 1 duplicate", st)
	}
}

func TestWriterStoresEveryColumn(t *testing.T) {
	t.Parallel()
	pool, _ := writerDB(t, "")
	w := startWriter(t, pool, WriterConfig{FlushInterval: time.Hour})

	w.AddTelemetry(testFrame(1))
	kernel := testLog(1, contract.LevelCritical)
	kernel.ErrorCode, kernel.FlowID = 1201, 4_000_000_000
	kernel.Location = &contract.Location{Lat: 52.37, Lon: 4.89}
	kernel.FirmwareVer = "1.2.3"
	w.AddLog(kernel)
	marker := testLog(contract.ServerSeq, contract.LevelWarn) // a server log: no location or firmware
	marker.Source = contract.SourceServer
	w.AddLog(marker)
	if err := w.Close(t.Context()); err != nil { // writes what is queued
		t.Fatal(err)
	}

	var (
		drone, boot, status        string
		seq                        int64
		ts, received               time.Time
		lon, lat                   float64
		battery, signal, temp      float32
		source, message, firmware  string
		level                      int16
		errorCode                  int32
		flow                       int64
		nullLocation, nullFirmware bool
	)
	if err := pool.QueryRow(t.Context(), `SELECT drone_id, boot_id::text, seq, timestamp, received_at, location[0], location[1],
		battery_pct, signal_dbm, motor_temp_c, status FROM telemetry`).Scan(
		&drone, &boot, &seq, &ts, &received, &lon, &lat, &battery, &signal, &temp, &status); err != nil {
		t.Fatal(err)
	}
	f := testFrame(1)
	if drone != f.DroneID || boot != testBoot || seq != 1 || !ts.Equal(f.Timestamp.Time) || received.IsZero() ||
		lon != 4.89 || lat != 52.37 || battery != 80 || signal != -60 || temp != 40 || status != contract.StatusFlying {
		t.Errorf("telemetry row = %v %v %v %v %v (%v, %v) %v %v %v %v", drone, boot, seq, ts, received, lon, lat, battery, signal, temp, status)
	}

	if err := pool.QueryRow(t.Context(), `SELECT source, level, error_code, flow_id, message, location[0], location[1], firmware_ver
		FROM logs WHERE seq = 1`).Scan(&source, &level, &errorCode, &flow, &message, &lon, &lat, &firmware); err != nil {
		t.Fatal(err)
	}
	if source != "kernel" || level != 4 || errorCode != 1201 || flow != 4_000_000_000 || message != "m" ||
		lon != 4.89 || lat != 52.37 || firmware != "1.2.3" {
		t.Errorf("kernel log row = %v %v %v %v %v (%v, %v) %v", source, level, errorCode, flow, message, lon, lat, firmware)
	}
	if err := pool.QueryRow(t.Context(), `SELECT source, level, location IS NULL, firmware_ver IS NULL FROM logs WHERE seq = -1`).Scan(
		&source, &level, &nullLocation, &nullFirmware); err != nil {
		t.Fatal(err)
	}
	if source != "server" || level != 2 || !nullLocation || !nullFirmware {
		t.Errorf("server log row = %v %v location null %v firmware null %v", source, level, nullLocation, nullFirmware)
	}
}

func TestWriterFlushesEarlyOnceFlushRowsWait(t *testing.T) {
	t.Parallel()
	pool, _ := writerDB(t, "")
	w := startWriter(t, pool, WriterConfig{FlushInterval: time.Hour, FlushRows: 50})
	addBatch(w, 49, 0)
	if len(w.telemetry.kick) != 0 {
		t.Fatal("a flush was asked for below FlushRows")
	}
	addBatch(w, 120, 0) // seqs 0..48 repeat
	// Reaching FlushRows starts flushing, 50 rows at a time, until the queue
	// is empty; the hourly tick never comes.
	testutil.Eventually(t, 10*time.Second, func() bool { st := w.Stats().Telemetry; return st.Written+st.Duplicates == 169 })
	if st := w.Stats().Telemetry; st.Written != 120 || st.Duplicates != 49 || st.Queued != 0 {
		t.Fatalf("after early flushes: %+v, want 120 written and 49 duplicates", st)
	}
}

// A row the database refuses is found by halving the flush; the others in
// the flush are written.
func TestWriterDropsOnlyTheRowsTheDatabaseRefuses(t *testing.T) {
	t.Parallel()
	pool, _ := writerDB(t, "")
	var logs testutil.SyncBuffer
	w := startWriter(t, pool, WriterConfig{FlushInterval: time.Hour, Logger: testLogger(&logs)})

	for seq := range int64(100) {
		f := testFrame(seq)
		if seq == 37 || seq == 80 {
			f.Timestamp = contract.NewTimestamp(f.Timestamp.Add(-24 * time.Hour)) // no partition holds it
		}
		w.AddTelemetry(f)
	}
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := w.Stats().Telemetry; st.Failed != 2 || st.Written != 98 || st.Duplicates != 0 || st.Queued != 0 {
		t.Fatalf("stats = %+v, want 98 written and the 2 bad rows failed", st)
	}
	if n := count(t, pool, `SELECT count(*) FROM telemetry WHERE seq IN (37, 80)`); n != 0 {
		t.Fatalf("bad rows stored: %d", n)
	}
	if !strings.Contains(logs.String(), "rows refused by the database") || !strings.Contains(logs.String(), "rows=2") {
		t.Errorf("refusal not logged once with its count:\n%s", logs.String())
	}
}

// lockStaging holds an exclusive lock on table's staging table until the
// returned function is called, so flushes wait on it.
func lockStaging(t *testing.T, url, table string) (unlock func()) {
	t.Helper()
	conn := openConn(t, url)
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "LOCK TABLE "+table+"_staging IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback(context.Background()) }
}

func TestWriterRetriesAFailedFlushKeepingItsRows(t *testing.T) {
	t.Parallel()
	// Statements give up after 100 ms, so a locked staging table fails each
	// flush with query_canceled, a retryable error.
	pool, url := writerDB(t, "statement_timeout=100")
	var logs testutil.SyncBuffer
	w := startWriter(t, pool, WriterConfig{Logger: testLogger(&logs)})

	unlock := lockStaging(t, url, "logs")
	addBatch(w, 0, 30)
	testutil.Eventually(t, 10*time.Second, func() bool { return strings.Contains(logs.String(), "retrying") })
	if st := w.Stats().Logs; st.Written != 0 || st.Queued != 30 || st.Failed != 0 {
		t.Fatalf("while failing: %+v, want all 30 rows kept", st)
	}
	if !w.Failing() {
		t.Fatal("not reported failing while flushes fail")
	}
	addBatch(w, 5, 0) // telemetry flushes on its own meanwhile
	testutil.Eventually(t, 10*time.Second, func() bool { return w.Stats().Telemetry.Written == 5 })

	unlock()
	testutil.Eventually(t, 10*time.Second, func() bool { return w.Stats().Logs.Written == 30 })
	if w.Failing() {
		t.Error("still reported failing after the writes recovered")
	}
	if !strings.Contains(logs.String(), "writes recovered") {
		t.Errorf("recovery not logged:\n%s", logs.String())
	}
	if strings.Count(logs.String(), "retrying") != 1 {
		t.Errorf("want one retry warning per outage, got:\n%s", logs.String())
	}
}

func TestWriterCloseGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	pool, url := writerDB(t, "")
	w := startWriter(t, pool, WriterConfig{FlushInterval: time.Hour})
	unlock := lockStaging(t, url, "telemetry")
	defer unlock()

	addBatch(w, 10, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := w.Close(ctx)
	if err == nil || !strings.Contains(err.Error(), "10 telemetry rows not written") {
		t.Fatalf("Close = %v, want 10 rows reported unwritten", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Close took %v after its deadline", d)
	}

	w.AddTelemetry(testFrame(99)) // after Close: shed
	if st := w.Stats().Telemetry; st.Shed != 1 {
		t.Fatalf("row added after Close: %+v, want it shed", st)
	}
	if err := w.Close(t.Context()); err == nil {
		t.Fatal("second Close forgot the unwritten rows")
	}
}
