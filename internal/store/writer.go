package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

// WriterConfig sets the batch writer's limits (central server design,
// "Concurrency model"; data layer design, "Write paths and idempotency").
type WriterConfig struct {
	// FlushInterval is the longest a row waits before a flush (DB_FLUSH_INTERVAL).
	FlushInterval time.Duration
	// FlushRows is the most rows one flush writes, and the queue length that
	// starts a flush early (DB_FLUSH_ROWS).
	FlushRows int
	// QueueRows bounds each table's queue (DB_QUEUE_ROWS). When it is full,
	// INFO log rows are shed first; see Writer.
	QueueRows int
	// Retention drops rows outside the window the partitions cover (older
	// than retention, or too far ahead) before they are queued. A zero
	// retention keeps every row.
	Retention Retention
	// Coverage, if set, also drops rows the partitions the keeper actually
	// made do not cover, say while upkeep keeps failing: the safety net
	// that keeps such a row from failing a whole flush.
	Coverage *Coverage
	// LateAfter, if positive, marks in rollup_dirty each (drone, minute) of
	// a frame older than LateAfter when it is written, a repeat included:
	// the rollup's window has passed that minute, so its pass would not fold
	// the frame in. A frame that turned that old while its write was under
	// way is marked just after the commit.
	LateAfter time.Duration
	Clock     clock.Clock // defaults to the real clock
	Logger    *slog.Logger
}

// TableStats counts one table's rows since the writer started.
type TableStats struct {
	Queued     int   // waiting to be written now
	Written    int64 // inserted
	Duplicates int64 // skipped by the table's unique key: already stored
	Shed       int64 // dropped because the queue was full
	Rejected   int64 // not storable: a boot_id that is not a UUID, or a DEBUG or unknown level
	OutOfRange int64 // no partition to hold it, when added or when flushed: older than retention, too far ahead, or not covered by the partitions made
	Failed     int64 // refused by the database for their data (each found by halving the flush), and dropped
	Retries    int64 // flushes that failed for a connection or server-side reason, to be tried again
}

// WriterStats counts the writer's rows per table.
type WriterStats struct {
	Telemetry, Logs TableStats
}

// Writer stores telemetry and log rows in batches. Each table has a bounded
// queue and its own goroutine, which flushes every FlushInterval, or sooner
// once FlushRows rows wait: COPY into an unlogged staging table, then
// INSERT ... SELECT ... ON CONFLICT DO NOTHING, in one transaction. Writing
// the same row twice therefore stores it once.
//
// Adding never blocks. When a queue is full, an INFO log row is shed, and a
// higher-priority row (telemetry, or WARN and above) takes the place of the
// newest queued INFO row; with no INFO row left to give way, the new row is
// shed. DEBUG rows are never stored.
//
// A flush that fails for a connection or server-side reason keeps its rows
// and is retried on the next tick (never sooner, so an outage is not met with
// a storm of reconnects). A flush the database refuses for its data is split
// in halves until the refused rows are found; only those are dropped and
// counted, so one bad row cannot stall the table or take others with it.
type Writer struct {
	telemetry, logs *tableWriter
}

// NewWriter returns a writer on pool; call Start, then Close.
func NewWriter(pool *pgxpool.Pool, cfg WriterConfig) *Writer {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	return &Writer{
		telemetry: newTableWriter(pool, cfg, "telemetry", TelemetryColumns, cfg.Retention.Telemetry, cfg.LateAfter),
		logs:      newTableWriter(pool, cfg, "logs", LogColumns, cfg.Retention.Logs, 0),
	}
}

// Start starts the flushing goroutines. Database calls keep ctx's values
// but not its cancellation: the writer stops only through Close, so a
// shutdown can still write what is queued.
func (w *Writer) Start(ctx context.Context) {
	for _, t := range []*tableWriter{w.telemetry, w.logs} {
		flushCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		t.mu.Lock()
		t.cancelFlush = cancel
		t.mu.Unlock()
		go t.run(flushCtx)
	}
}

// AddTelemetry queues a frame.
func (w *Writer) AddTelemetry(r TelemetryRow) {
	values, err := r.Values()
	w.telemetry.add(values, err, false, r.Timestamp.Time)
}

// AddLog queues a log line; DEBUG lines are skipped.
func (w *Writer) AddLog(r LogRow) {
	if r.Level == contract.LevelDebug {
		return
	}
	values, err := r.Values()
	w.logs.add(values, err, r.Level == contract.LevelInfo, r.Timestamp.Time)
}

// Full reports whether a table's queue is full with no INFO row left to
// give way: new telemetry and WARN-and-above rows would be shed, so ingest
// should turn batches away (503) until the database catches up. While INFO
// rows can still be shed the writer absorbs the pressure itself.
func (w *Writer) Full() bool { return w.telemetry.full.Load() || w.logs.full.Load() }

// Failing reports whether a table's last flush failed for a reason worth
// retrying, such as a database that cannot be reached: its rows wait.
func (w *Writer) Failing() bool { return w.telemetry.isFailing() || w.logs.isFailing() }

func (t *tableWriter) isFailing() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.failing
}

// held counts the rows the writer holds: queued, and taken by the flush in
// progress, which a failed flush puts back. QueueRows bounds them all, so a
// row accepted while a flush is in flight still has room if it fails.
// t.mu must be held.
func (t *tableWriter) held() int { return len(t.high) + len(t.low) + t.inFlight }

// updateFullLocked refreshes full after the queue changed. t.mu must be held.
func (t *tableWriter) updateFullLocked() {
	t.full.Store(t.held() >= t.cfg.QueueRows && len(t.low) == 0)
}

// Lags returns, per table, how long the oldest row held (queued, or in the
// flush under way) has waited since the server received it; zero when none
// is. Apart from Stats, which leaves the clock alone.
func (w *Writer) Lags() (telemetry, logs time.Duration) {
	now := w.telemetry.cfg.Clock.Now()
	return w.telemetry.lag(now), w.logs.lag(now)
}

// Lag returns the larger of the two tables' Lags.
func (w *Writer) Lag() time.Duration {
	return max(w.Lags())
}

// Stats returns the writer's counts so far.
func (w *Writer) Stats() WriterStats {
	return WriterStats{Telemetry: w.telemetry.stats(), Logs: w.logs.stats()}
}

// Close stops taking rows, writes every queued row and returns once done, or
// when ctx ends with an error counting the rows left unwritten. Rows added
// after Close are shed.
func (w *Writer) Close(ctx context.Context) error {
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, t := range []*tableWriter{w.telemetry, w.logs} {
		wg.Go(func() { errs[i] = t.close(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// tableWriter queues and flushes one table's rows.
type tableWriter struct {
	table, insert string
	columns       []string
	retention     time.Duration
	lateAfter     time.Duration // see WriterConfig.LateAfter; insert marks late minutes when positive
	pool          *pgxpool.Pool
	cfg           WriterConfig

	kick    chan struct{} // a flush is due before the next tick
	closing chan struct{} // closed by close
	done    chan struct{} // closed when run returns

	mu        sync.Mutex
	high, low [][]any // queued rows; low holds INFO log rows
	inFlight  int     // rows taken by the flush in progress
	// inFlightSince is when the server received the oldest row inFlight
	// counts; zero when it counts none.
	inFlightSince time.Time
	full          atomic.Bool // see Writer.Full; read without the lock on every ingest request
	closed        bool
	failing       bool // the last flush failed and will be retried
	// cancelFlush cancels the database calls of run's context; set by Start
	// (nil until then), called by close once its ctx ends.
	cancelFlush context.CancelFunc
	st          TableStats
}

func newTableWriter(pool *pgxpool.Pool, cfg WriterConfig, table string, columns []string, retention, lateAfter time.Duration) *tableWriter {
	cols := pgx.Identifier{columns[0]}.Sanitize()
	for _, c := range columns[1:] {
		cols += ", " + pgx.Identifier{c}.Sanitize()
	}
	staging := table + "_staging"
	// The staged rows are moved and deleted in one statement; the transaction
	// never commits them, so concurrent writers stay out of each other's way.
	insert := fmt.Sprintf(`WITH staged AS (DELETE FROM %s RETURNING %s) INSERT INTO %s (%s) SELECT %s FROM staged ON CONFLICT DO NOTHING`,
		staging, cols, table, cols, cols)
	if lateAfter > 0 {
		// The same move, which also marks the minutes of the rows older than
		// $1 for the rollup and returns how many rows it inserted. Repeats are
		// marked too, so a batch retried after an unknown commit marks again.
		// A mark made again takes a new number (see migration 000005); the
		// rows go in key order so two statements lock them in the same order.
		insert = fmt.Sprintf(`WITH staged AS (DELETE FROM %s RETURNING %s),
inserted AS (INSERT INTO %s (%s) SELECT %s FROM staged ON CONFLICT DO NOTHING RETURNING 1),
marked AS (`+markLateSQL+` FROM staged WHERE timestamp < $1 ORDER BY 1, 2`+onMarkedSQL+`)
SELECT count(*) FROM inserted`, staging, cols, table, cols, cols)
	}
	return &tableWriter{
		table: table, insert: insert, columns: columns, retention: retention, lateAfter: lateAfter, pool: pool, cfg: cfg,
		kick: make(chan struct{}, 1), closing: make(chan struct{}), done: make(chan struct{}),
	}
}

// markLateSQL and onMarkedSQL frame the marking of late minutes: a SELECT's
// FROM and WHERE go between them.
const (
	markLateSQL = `INSERT INTO rollup_dirty (drone_id, bucket)
  SELECT DISTINCT drone_id, date_bin('1 minute', timestamp, TIMESTAMPTZ '2000-01-01 00:00:00Z')`
	onMarkedSQL = `
  ON CONFLICT (drone_id, bucket) DO UPDATE SET mark = EXCLUDED.mark`
)

func (t *tableWriter) stats() TableStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.st
	st.Queued = len(t.high) + len(t.low) + t.inFlight
	return st
}

// lag returns the age at now of the oldest row held: each queue holds its
// rows in the order they came, so it is the oldest of the queues' first rows
// and the flush under way.
func (t *tableWriter) lag(now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	oldest := t.inFlightSince
	for _, q := range [][][]any{t.high, t.low} {
		if len(q) > 0 {
			oldest = earliest(oldest, receivedAt(q[0]))
		}
	}
	if oldest.IsZero() {
		return 0
	}
	return max(now.Sub(oldest), 0)
}

// receivedAtColumn is the index of received_at in TelemetryColumns and
// LogColumns.
const receivedAtColumn = 4

// earliest returns the earlier of a and b, ignoring a zero a.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func receivedAt(row []any) time.Time {
	return row[receivedAtColumn].(time.Time) //nolint:forcetypeassert // set by Values()
}

// inWindow reports whether a row at ts has a partition to go to.
func (t *tableWriter) inWindow(ts time.Time) bool {
	if t.cfg.Coverage != nil && !t.cfg.Coverage.Covers(t.table, ts) {
		return false
	}
	if t.retention <= 0 {
		return true
	}
	from, to := t.cfg.Retention.window(t.retention, t.cfg.Clock.Now())
	return !ts.Before(from) && ts.Before(to)
}

func (t *tableWriter) add(values []any, err error, low bool, ts time.Time) {
	inWindow := err == nil && t.inWindow(ts)
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case err != nil:
		t.st.Rejected++
		return
	case !inWindow:
		t.st.OutOfRange++
		return
	case t.closed:
		t.st.Shed++
		return
	case t.held() >= t.cfg.QueueRows:
		if low || len(t.low) == 0 {
			t.st.Shed++
			return
		}
		t.low[len(t.low)-1] = nil
		t.low = t.low[:len(t.low)-1] // the newest INFO row gives way
		t.st.Shed++
	}
	if low {
		t.low = append(t.low, values)
	} else {
		t.high = append(t.high, values)
	}
	t.updateFullLocked()
	if len(t.high)+len(t.low) >= t.cfg.FlushRows && !t.failing {
		select {
		case t.kick <- struct{}{}:
		default:
		}
	}
}

// take removes up to FlushRows rows from the queue, high-priority ones first.
func (t *tableWriter) take() (high, low [][]any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := min(len(t.high), t.cfg.FlushRows)
	high, t.high = t.high[:n:n], t.high[n:]
	m := min(len(t.low), t.cfg.FlushRows-n)
	low, t.low = t.low[:m:m], t.low[m:]
	// A row can expire while it waits, for example through retries; its
	// partition may be gone by now.
	high, low = t.dropExpiredLocked(high), t.dropExpiredLocked(low)
	t.inFlight = len(high) + len(low)
	t.inFlightSince = time.Time{}
	for _, q := range [][][]any{high, low} {
		if len(q) > 0 {
			t.inFlightSince = earliest(t.inFlightSince, receivedAt(q[0]))
		}
	}
	t.updateFullLocked()
	return high, low
}

// timestampColumn is the index of timestamp in TelemetryColumns and LogColumns.
const timestampColumn = 3

// dropExpiredLocked removes, in place, the rows now outside the window and
// counts them. t.mu must be held.
func (t *tableWriter) dropExpiredLocked(rows [][]any) [][]any {
	kept := rows[:0]
	for _, row := range rows {
		if t.inWindow(row[timestampColumn].(time.Time)) { //nolint:forcetypeassert // set by Values()
			kept = append(kept, row)
		} else {
			t.st.OutOfRange++
		}
	}
	return kept
}

// putBackLocked returns rows a failed flush took to the front of the queue.
// They always fit: rows added meanwhile counted them against QueueRows.
// t.mu must be held.
func (t *tableWriter) putBackLocked(high, low [][]any) {
	t.inFlight, t.inFlightSince = 0, time.Time{}
	t.high = append(high, t.high...)
	t.low = append(low, t.low...)
	t.updateFullLocked()
}

func (t *tableWriter) run(ctx context.Context) {
	defer close(t.done)
	ticker := time.NewTicker(t.cfg.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-t.kick:
		case <-t.closing:
			// Write what is left, retrying failed flushes until close gives up.
			for !t.flushAll(ctx) {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return
				}
			}
			return
		}
		t.flushAll(ctx)
	}
}

// flushAll flushes until the queue is empty and reports true, or until a
// flush fails in a way worth retrying and reports false. Nothing left to
// write (the rows a failed flush kept may all have expired) is no longer
// failing.
func (t *tableWriter) flushAll(ctx context.Context) bool {
	for {
		high, low := t.take()
		if len(high)+len(low) == 0 {
			t.mu.Lock()
			t.failing = false
			t.mu.Unlock()
			return true
		}
		if !t.flush(ctx, high, low) {
			return false
		}
	}
}

// flush writes one batch and reports false if it should be retried.
func (t *tableWriter) flush(ctx context.Context, high, low [][]any) bool {
	var res splitResult
	res.write(ctx, t, append(high, low...))
	t.mu.Lock()
	defer t.mu.Unlock()
	t.inFlight, t.inFlightSince = 0, time.Time{}
	t.st.Written += res.inserted
	t.st.Failed += res.refused
	t.st.Duplicates += int64(res.done) - res.inserted - res.refused
	if res.refused > 0 {
		t.cfg.Logger.Error("store: rows refused by the database, dropped", "table", t.table, "rows", res.refused, "err", res.firstRefusal)
	}
	if res.err != nil {
		if !t.failing {
			t.cfg.Logger.Warn("store: flush failed, retrying", "table", t.table, "rows", len(high)+len(low)-res.done, "err", res.err)
		}
		t.failing = true
		t.st.Retries++
		// Rows are written in order, high-priority ones first, so the rows
		// left are the batch's tail.
		t.putBackLocked(high[min(res.done, len(high)):], low[max(res.done-len(high), 0):])
		return false
	}
	if t.failing {
		t.cfg.Logger.Info("store: writes recovered", "table", t.table)
	}
	t.failing = false
	return true
}

// splitResult accumulates one flush written in halves.
type splitResult struct {
	inserted, refused int64
	done              int   // rows from the start of the batch that were written or refused
	firstRefusal      error // why the first refused row was refused
	err               error // a retryable error that stopped the flush at done
}

// write writes rows in one transaction. If the database refuses them for
// their data, it writes each half in turn, down to single rows, so only the
// rows at fault are refused. It stops at the first retryable error.
func (r *splitResult) write(ctx context.Context, t *tableWriter, rows [][]any) {
	inserted, err := t.write(ctx, rows)
	switch {
	case err == nil:
		r.inserted += inserted
		r.done += len(rows)
	case retryable(err):
		r.err = err
	case len(rows) == 1:
		r.refused++
		r.done++
		if r.firstRefusal == nil {
			r.firstRefusal = err
		}
	default:
		mid := len(rows) / 2
		if r.write(ctx, t, rows[:mid]); r.err == nil {
			r.write(ctx, t, rows[mid:])
		}
	}
}

// write copies rows into the staging table and moves the new ones across in
// one transaction, returning how many were inserted.
func (t *tableWriter) write(ctx context.Context, rows [][]any) (int64, error) {
	tx, err := t.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{t.table + "_staging"}, t.columns, pgx.CopyFromRows(rows)); err != nil {
		return 0, err
	}
	var inserted int64
	var cutoff time.Time
	if t.lateAfter > 0 {
		// Late is judged now, when the row is written, however long it waited.
		cutoff = t.cfg.Clock.Now().Add(-t.lateAfter)
		err = tx.QueryRow(ctx, t.insert, cutoff).Scan(&inserted)
	} else {
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, t.insert)
		inserted = tag.RowsAffected()
	}
	if err != nil {
		return 0, err
	}
	// When the connection drops during Commit the outcome is unknown; the rows
	// are retried, and if they had been committed they count as duplicates.
	if err = tx.Commit(ctx); err != nil || t.lateAfter <= 0 {
		return inserted, err // flush ignores the count on an error
	}
	return inserted, t.markLateSince(ctx, rows, cutoff)
}

// markLateSince marks the minutes of the rows that turned late while their
// write was under way: older than LateAfter now, but not at cutoff. A pass
// may have read raw telemetry before they were committed, after its window
// had passed them. On an error the rows are retried, and their repeat marks
// them.
func (t *tableWriter) markLateSince(ctx context.Context, rows [][]any, cutoff time.Time) error {
	now := t.cfg.Clock.Now().Add(-t.lateAfter)
	var drones []string
	var stamps []time.Time
	for _, row := range rows {
		ts := row[timestampColumn].(time.Time) //nolint:forcetypeassert // set by Values()
		if !ts.Before(cutoff) && ts.Before(now) {
			drones, stamps = append(drones, row[0].(string)), append(stamps, ts) //nolint:forcetypeassert // set by Values()
		}
	}
	if len(drones) == 0 {
		return nil
	}
	_, err := t.pool.Exec(ctx, markLateSQL+` FROM unnest($1::text[], $2::timestamptz[]) AS r(drone_id, timestamp) ORDER BY 1, 2`+onMarkedSQL, drones, stamps)
	return err
}

// retryable reports whether a failed flush may succeed later unchanged: a
// lost connection, a canceled call, or a server-side condition (connection
// exceptions, transaction rollbacks such as deadlocks, insufficient
// resources, operator intervention, system errors). Anything else is about
// the rows themselves, such as a timestamp with no partition.
func retryable(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return true
	}
	switch pgErr.Code[:2] {
	case "08", "40", "53", "57", "58":
		return true
	}
	return false
}

// close stops taking rows and waits for run to write the rest. When ctx ends
// first it cancels the flush in progress and reports the rows left.
func (t *tableWriter) close(ctx context.Context) error {
	t.mu.Lock()
	if !t.closed {
		t.closed = true
		close(t.closing)
	}
	started := t.cancelFlush != nil
	t.mu.Unlock()
	if started {
		select {
		case <-t.done:
		case <-ctx.Done():
			t.cancelFlush()
			<-t.done
		}
		t.cancelFlush()
	}
	if left := t.stats().Queued; left > 0 {
		return errors.Join(fmt.Errorf("store: %d %s rows not written", left, t.table), context.Cause(ctx))
	}
	return nil
}
