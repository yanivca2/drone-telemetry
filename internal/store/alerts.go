package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/alerts"
)

// alertWrite is one alert's pending change: its newest state, and whether
// its row may not exist yet.
type alertWrite struct {
	alert  alerts.Alert
	insert bool
}

// AlertWriter writes alert changes (data layer design, "Write paths and
// idempotency": alerts). Changes are merged per alert, so it holds at most
// one pending write per alert and adding never blocks; they go out in the
// order their alerts first changed, so a resolve lands before the next
// alert of the same drone and rule opens. Alerts are always kept: a failed
// flush is retried with the next, every FlushInterval. A new alert's row
// is inserted with ON CONFLICT DO NOTHING against alerts_one_open; every
// later change is an UPDATE guarded by the alert's open status, so a
// resolved alert never changes again. An insert that meets another open
// alert of the drone and rule passes that alert to Conflict, for the shard
// to adopt.
type AlertWriter struct {
	pool     *pgxpool.Pool
	interval time.Duration
	logger   *slog.Logger
	// Conflict is called, from the writer's goroutine, with the open alert
	// the database already held when an insert met it. Set before Start.
	Conflict func(existing alerts.Alert)
	send     func(context.Context, []*alertWrite) ([]*alertWrite, error) // write; replaced in tests
	lookup   func(context.Context, *alertWrite) (alerts.Alert, error)    // openAlertMet; replaced in tests

	mu      sync.Mutex
	order   []string // alert IDs pending, in the order they first changed
	pending map[string]*alertWrite
	written int64

	closing chan struct{}
	done    chan struct{}
	once    sync.Once
	cancel  context.CancelFunc
}

// NewAlertWriter returns a writer that flushes every interval; call Start,
// then Close.
func NewAlertWriter(pool *pgxpool.Pool, interval time.Duration, logger *slog.Logger) *AlertWriter {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	w := &AlertWriter{pool: pool, interval: interval, logger: logger, pending: map[string]*alertWrite{},
		closing: make(chan struct{}), done: make(chan struct{})}
	w.send, w.lookup = w.write, w.openAlertMet
	return w
}

// Add queues an alert change, merged with any change of the same alert
// still pending.
func (w *AlertWriter) Add(c alerts.Change) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if p := w.pending[c.Alert.ID]; p != nil {
		p.alert = c.Alert
		p.insert = p.insert || c.Event == alerts.Opened
		return
	}
	w.order = append(w.order, c.Alert.ID)
	w.pending[c.Alert.ID] = &alertWrite{alert: c.Alert, insert: c.Event == alerts.Opened}
}

// AlertStats counts the writer's changes.
type AlertStats struct {
	Pending int
	Written int64
}

// Stats returns the writer's counts so far.
func (w *AlertWriter) Stats() AlertStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return AlertStats{Pending: len(w.pending), Written: w.written}
}

// Start starts flushing. Database calls keep ctx's values but not its
// cancellation; the writer stops through Close.
func (w *AlertWriter) Start(ctx context.Context) {
	ctx, w.cancel = context.WithCancel(context.WithoutCancel(ctx))
	go w.run(ctx)
}

func (w *AlertWriter) run(ctx context.Context) {
	defer close(w.done)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			w.flush(ctx)
		case <-w.closing:
			for !w.flush(ctx) {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return
				}
			}
			return
		}
	}
}

// flush writes what is pending and reports false if it must be retried.
func (w *AlertWriter) flush(ctx context.Context) bool {
	w.mu.Lock()
	taken := make([]*alertWrite, 0, len(w.order))
	for _, id := range w.order {
		taken = append(taken, w.pending[id])
	}
	w.order, w.pending = nil, map[string]*alertWrite{}
	w.mu.Unlock()
	if len(taken) == 0 {
		return true
	}
	met, err := w.send(ctx, taken)
	var written, refused int
	switch {
	case err == nil:
		written, taken = len(taken), nil
	case !retryable(err):
		// The batch is one transaction, so one change refused, or waiting
		// for its drone's row, undid them all: write each alert alone, in
		// order. A refused change is dropped. A change waiting for its
		// drone's row holds back that drone's later changes only, so one
		// drone never stalls the fleet's alerts. A reason worth retrying
		// (the connection) holds back the rest.
		err = nil
		var left []*alertWrite
		waiting := map[string]bool{} // drones whose changes wait
		for i, wr := range taken {
			if waiting[wr.alert.DroneID] {
				left = append(left, wr)
				continue
			}
			m, e := w.send(ctx, []*alertWrite{wr})
			switch {
			case e == nil:
				written++
				met = append(met, m...)
			case isForeignKey(e):
				err = e
				waiting[wr.alert.DroneID] = true
				left = append(left, wr)
			case retryable(e):
				err = e
				left = append(left, taken[i:]...)
			default:
				refused++
				w.logger.Error("store: alert change refused, dropped", "alert_id", wr.alert.ID, "err", e)
			}
			if err != nil && retryable(err) {
				break
			}
		}
		taken = left
	}
	// Each insert that met another open alert hands that one over to be
	// adopted; one whose lookup fails is tried again, as an insert.
	for _, m := range met {
		existing, e := w.lookup(ctx, m)
		if e != nil {
			err = e
			taken = append(taken, m)
			continue
		}
		w.logger.Warn("store: an alert's insert met another open alert of its drone and rule; adopting that one",
			"alert_id", m.alert.ID, "existing", existing.ID, "drone_id", m.alert.DroneID, "rule", m.alert.Rule)
		if w.Conflict != nil {
			w.Conflict(existing)
		}
	}
	w.requeue(taken)
	w.mu.Lock()
	w.written += int64(written - len(met))
	w.mu.Unlock()
	switch {
	case err == nil:
		return true
	case isForeignKey(err):
		// The drone's row is not written yet; the drone writer is on it.
		w.logger.Debug("store: alerts wait for their drone's row", "alerts", len(taken))
	default:
		w.logger.Warn("store: alerts not written, retrying", "alerts", len(taken), "err", err)
	}
	return false
}

// requeue puts changes not written back ahead of those added meanwhile,
// in their order. A change added meanwhile to the same alert is newer: it
// keeps its state and takes on the need to insert.
func (w *AlertWriter) requeue(taken []*alertWrite) {
	if len(taken) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	order := make([]string, 0, len(taken)+len(w.order))
	for _, t := range taken {
		if newer := w.pending[t.alert.ID]; newer != nil {
			newer.insert = newer.insert || t.insert
		} else {
			w.pending[t.alert.ID] = t
		}
		order = append(order, t.alert.ID)
	}
	for _, id := range w.order {
		if !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	w.order = order
}

// errMetNothing is a write to retry: an insert met another open alert of
// its drone and rule that was gone by the time it was looked up.
var errMetNothing = errors.New("store: an alert's insert met an open alert that is gone; retrying")

// isForeignKey reports whether err is a foreign key violation: an alert of
// a drone whose row is not there yet.
func isForeignKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

const (
	insertAlert = `INSERT INTO alerts (alert_id, drone_id, rule, severity, status, opened_at, acknowledged_at, resolved_at,
		first_value, last_value, peak_value, breach_count, last_breach_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT DO NOTHING`
	// Guarded by the open status: a resolved alert never changes again.
	updateAlert = `UPDATE alerts SET status = $2, acknowledged_at = $3, resolved_at = $4, last_value = $5,
		peak_value = $6, breach_count = $7, last_breach_at = $8
		WHERE alert_id = $1 AND status IN ('ACTIVE', 'ACKNOWLEDGED')`
	// The open alert an insert met: same drone and rule, another ID.
	openAlertOf = `SELECT ` + openAlertColumns + ` FROM alerts
		WHERE drone_id = $1 AND rule = $2 AND status IN ('ACTIVE', 'ACKNOWLEDGED') AND alert_id <> $3`
	// The columns scanAlert reads, of an open alert (no resolved_at).
	openAlertColumns = `alert_id::text, drone_id, rule, severity, status, opened_at, acknowledged_at,
		first_value, last_value, peak_value, breach_count, last_breach_at`
)

// write sends the changes in one batch, in one implicit transaction, and
// returns those whose insert met another open alert of their drone and
// rule.
func (w *AlertWriter) write(ctx context.Context, writes []*alertWrite) ([]*alertWrite, error) {
	var b pgx.Batch
	for _, wr := range writes {
		a := &wr.alert
		if wr.insert {
			b.Queue(insertAlert, a.ID, a.DroneID, a.Rule, a.Severity, a.Status, a.OpenedAt, TimeOrNull(a.AcknowledgedAt),
				TimeOrNull(a.ResolvedAt), a.FirstValue, a.LastValue, a.PeakValue, a.BreachCount, a.LastBreachAt)
		}
		b.Queue(updateAlert, a.ID, a.Status, TimeOrNull(a.AcknowledgedAt), TimeOrNull(a.ResolvedAt), a.LastValue, a.PeakValue,
			a.BreachCount, a.LastBreachAt)
	}
	br := w.pool.SendBatch(ctx, &b)
	met, err := readResults(br, writes)
	if closeErr := br.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return met, nil
}

// readResults reads a batch's results in the order write queued them.
func readResults(br pgx.BatchResults, writes []*alertWrite) ([]*alertWrite, error) {
	var met []*alertWrite
	for _, wr := range writes {
		inserted := false
		if wr.insert {
			tag, err := br.Exec()
			if err != nil {
				return nil, err
			}
			inserted = tag.RowsAffected() == 1
		}
		tag, err := br.Exec()
		if err != nil {
			return nil, err
		}
		// An insert that did nothing, of an alert the guard does not find
		// open either, met another open alert of the drone and rule.
		if wr.insert && !inserted && tag.RowsAffected() == 0 && wr.alert.Status.Open() {
			met = append(met, wr)
		}
	}
	return met, nil
}

// openAlertMet returns the open alert wr's insert met: the open alert of
// its drone and rule with another ID. errMetNothing means it is gone.
func (w *AlertWriter) openAlertMet(ctx context.Context, wr *alertWrite) (alerts.Alert, error) {
	// A failed query reports its error through the rows.
	rows, _ := w.pool.Query(ctx, openAlertOf, wr.alert.DroneID, wr.alert.Rule, wr.alert.ID)
	found, err := pgx.CollectRows(rows, scanAlert)
	switch {
	case err != nil:
		return alerts.Alert{}, err
	case len(found) == 0:
		return alerts.Alert{}, errMetNothing
	}
	return found[0], nil
}

// TimeOrNull is t for a row, or NULL for the zero time.
func TimeOrNull(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// scanAlert reads an open alert's row of openAlertColumns.
func scanAlert(row pgx.CollectableRow) (alerts.Alert, error) {
	var a alerts.Alert
	var acked *time.Time
	var first, last, peak float32
	err := row.Scan(&a.ID, &a.DroneID, &a.Rule, &a.Severity, &a.Status, &a.OpenedAt, &acked,
		&first, &last, &peak, &a.BreachCount, &a.LastBreachAt)
	a.OpenedAt, a.LastBreachAt = a.OpenedAt.UTC(), a.LastBreachAt.UTC()
	if acked != nil {
		a.AcknowledgedAt = acked.UTC()
	}
	a.FirstValue, a.LastValue, a.PeakValue = float64(first), float64(last), float64(peak)
	return a, err
}

// Close stops the writer after writing what is pending, or when ctx ends,
// reporting the alerts whose changes were not written.
func (w *AlertWriter) Close(ctx context.Context) error {
	w.once.Do(func() { close(w.closing) })
	if w.cancel != nil {
		select {
		case <-w.done:
		case <-ctx.Done():
			w.cancel()
			<-w.done
		}
		w.cancel()
	}
	if left := w.Stats().Pending; left > 0 {
		return errors.Join(fmt.Errorf("store: %d alerts' changes not written", left), context.Cause(ctx))
	}
	return nil
}

// LoadOpenAlerts returns every open alert (Active or Acknowledged), by drone,
// for a server that is starting: its shards carry on from them.
func LoadOpenAlerts(ctx context.Context, pool *pgxpool.Pool) (map[string][]alerts.Alert, error) {
	// A failed query reports its error through the rows.
	rows, _ := pool.Query(ctx, `SELECT `+openAlertColumns+` FROM alerts
		WHERE status IN ('ACTIVE', 'ACKNOWLEDGED') ORDER BY drone_id, rule`)
	found, err := pgx.CollectRows(rows, scanAlert)
	if err != nil {
		return nil, fmt.Errorf("store: load open alerts: %w", err)
	}
	out := map[string][]alerts.Alert{}
	for _, a := range found {
		out[a.DroneID] = append(out[a.DroneID], a)
	}
	return out, nil
}

// AlertPage asks for resolved alerts: those opened before After (with
// AfterID breaking a tie), newest first, at most Limit.
type AlertPage struct {
	After   time.Time // zero: from the newest
	AfterID string
	Limit   int
}

// ReadResolvedAlerts returns a page of resolved alerts, newest opened first,
// through alerts (status, opened_at DESC).
func ReadResolvedAlerts(ctx context.Context, pool *pgxpool.Pool, q AlertPage) ([]alerts.Alert, error) {
	var after *time.Time
	if !q.After.IsZero() {
		after = &q.After
	}
	// A failed query reports its error through the rows.
	rows, _ := pool.Query(ctx, `SELECT `+openAlertColumns+`, resolved_at FROM alerts
		WHERE status = 'RESOLVED' AND ($1::timestamptz IS NULL OR (opened_at, alert_id) < ($1, $2::uuid))
		ORDER BY opened_at DESC, alert_id DESC LIMIT $3`, after, orZeroUUID(q.AfterID), q.Limit)
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (alerts.Alert, error) {
		var a alerts.Alert
		var acked *time.Time
		var first, last, peak float32
		err := row.Scan(&a.ID, &a.DroneID, &a.Rule, &a.Severity, &a.Status, &a.OpenedAt, &acked,
			&first, &last, &peak, &a.BreachCount, &a.LastBreachAt, &a.ResolvedAt)
		a.OpenedAt, a.LastBreachAt, a.ResolvedAt = a.OpenedAt.UTC(), a.LastBreachAt.UTC(), a.ResolvedAt.UTC()
		if acked != nil {
			a.AcknowledgedAt = acked.UTC()
		}
		a.FirstValue, a.LastValue, a.PeakValue = float64(first), float64(last), float64(peak)
		return a, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read resolved alerts: %w", err)
	}
	return found, nil
}

func orZeroUUID(id string) string {
	if id == "" {
		return "00000000-0000-0000-0000-000000000000"
	}
	return id
}

// AlertStatus returns the stored status of alert id, and false if the
// database has no such alert.
func AlertStatus(ctx context.Context, pool *pgxpool.Pool, id string) (alerts.Status, bool, error) {
	var status alerts.Status
	err := pool.QueryRow(ctx, `SELECT status FROM alerts WHERE alert_id = $1::uuid`, id).Scan(&status)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("store: alert status: %w", err)
	}
	return status, true, nil
}
