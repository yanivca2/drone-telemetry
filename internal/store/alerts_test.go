package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/testutil"
)

func change(ev alerts.Event, id string, status alerts.Status, last float64) alerts.Change {
	return alerts.Change{Event: ev, Alert: alerts.Alert{ID: id, DroneID: "drn-0001", Rule: "r-" + id, Status: status, LastValue: last}}
}

// pendingIDs returns the pending alerts in write order, as "id:insert:last".
func pendingIDs(w *AlertWriter) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, id := range w.order {
		p := w.pending[id]
		ins := "update"
		if p.insert {
			ins = "insert"
		}
		out = append(out, fmt.Sprintf("%s:%s:%v", id, ins, p.alert.LastValue))
	}
	return out
}

// Changes merge per alert, keeping the order their alerts first changed
// and the need to insert a new alert's row.
func TestAlertWriterMergesInOrder(t *testing.T) {
	t.Parallel()
	w := NewAlertWriter(nil, time.Hour, nil)
	w.Add(change(alerts.Resolved, "a1", alerts.StatusResolved, 1))
	w.Add(change(alerts.Opened, "a2", alerts.StatusActive, 2))
	w.Add(change(alerts.Updated, "a2", alerts.StatusActive, 3))
	w.Add(change(alerts.Updated, "a1", alerts.StatusResolved, 4)) // not possible, but merged all the same
	if got := pendingIDs(w); !slices.Equal(got, []string{"a1:update:4", "a2:insert:3"}) {
		t.Fatalf("pending = %v", got)
	}
	var sent [][]string
	w.send = func(_ context.Context, ws []*alertWrite) ([]*alertWrite, error) {
		var ids []string
		for _, x := range ws {
			ids = append(ids, x.alert.ID)
		}
		sent = append(sent, ids)
		return nil, nil
	}
	if !w.flush(t.Context()) || len(sent) != 1 || !slices.Equal(sent[0], []string{"a1", "a2"}) || w.Stats() != (AlertStats{Written: 2}) {
		t.Fatalf("sent %v, stats %+v", sent, w.Stats())
	}
	if !w.flush(t.Context()) || len(sent) != 1 {
		t.Fatal("an empty flush sent something")
	}
}

// A failed flush keeps its changes ahead of those added meanwhile; a change
// added meanwhile to the same alert is newer and keeps its state, but takes
// on the need to insert.
func TestAlertWriterRequeuesAFailedFlush(t *testing.T) {
	t.Parallel()
	var logs testutil.SyncBuffer
	w := NewAlertWriter(nil, time.Hour, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	w.Add(change(alerts.Opened, "a1", alerts.StatusActive, 1))
	w.Add(change(alerts.Opened, "a2", alerts.StatusActive, 2))
	w.send = func(context.Context, []*alertWrite) ([]*alertWrite, error) {
		w.Add(change(alerts.Opened, "a3", alerts.StatusActive, 3))
		w.Add(change(alerts.Updated, "a2", alerts.StatusActive, 5))
		return nil, &pgconn.PgError{Code: "57014"} // canceled: worth retrying
	}
	if w.flush(t.Context()) {
		t.Fatal("a failed flush reported done")
	}
	if got := pendingIDs(w); !slices.Equal(got, []string{"a1:insert:1", "a2:insert:5", "a3:insert:3"}) {
		t.Fatalf("pending = %v", got)
	}
	if !strings.Contains(logs.String(), "alerts not written, retrying") {
		t.Fatalf("logs:\n%s", logs.String())
	}
	// A drone row not written yet is waited for quietly.
	w.send = func(context.Context, []*alertWrite) ([]*alertWrite, error) {
		return nil, &pgconn.PgError{Code: "23503"}
	}
	if w.flush(t.Context()) || !strings.Contains(logs.String(), "alerts wait for their drone's row") || w.Stats().Pending != 3 {
		t.Fatalf("foreign key: pending %d, logs:\n%s", w.Stats().Pending, logs.String())
	}
}

// A flush the database refuses is written again alert by alert, in order:
// only the refused change is dropped, and from the first change that must
// wait, the rest wait too.
func TestAlertWriterRefusedFlushCostsOnlyTheRefused(t *testing.T) {
	t.Parallel()
	var logs testutil.SyncBuffer
	w := NewAlertWriter(nil, time.Hour, slog.New(slog.NewTextHandler(&logs, nil)))
	var conflicts []string
	w.Conflict = func(a alerts.Alert) { conflicts = append(conflicts, a.ID) }
	refused := &pgconn.PgError{Code: "22021"}
	w.send = func(_ context.Context, ws []*alertWrite) ([]*alertWrite, error) {
		if len(ws) > 1 {
			return nil, refused
		}
		switch ws[0].alert.ID {
		case "bad":
			return nil, refused
		case "met":
			return ws, nil
		case "busy":
			return nil, &pgconn.PgError{Code: "57014"}
		}
		return nil, nil
	}
	w.lookup = func(_ context.Context, wr *alertWrite) (alerts.Alert, error) {
		return alerts.Alert{ID: "existing-of-" + wr.alert.ID}, nil
	}
	for _, id := range []string{"good", "bad", "met", "busy", "after"} {
		w.Add(change(alerts.Opened, id, alerts.StatusActive, 1))
	}
	if w.flush(t.Context()) {
		t.Fatal("flush reported done with changes to retry")
	}
	if got := pendingIDs(w); !slices.Equal(got, []string{"busy:insert:1", "after:insert:1"}) {
		t.Fatalf("pending = %v", got)
	}
	// good was written; met was written but met an open alert, adopted instead.
	if st := w.Stats(); st.Written != 1 || !slices.Equal(conflicts, []string{"existing-of-met"}) {
		t.Fatalf("stats %+v, conflicts %v", st, conflicts)
	}
	if out := logs.String(); !strings.Contains(out, "alert_id=bad") || !strings.Contains(out, "adopting") {
		t.Fatalf("logs:\n%s", out)
	}
	// With nothing to retry the per-alert path finishes the flush.
	w.send = func(_ context.Context, ws []*alertWrite) ([]*alertWrite, error) {
		if len(ws) > 1 {
			return nil, refused
		}
		return nil, nil
	}
	if !w.flush(t.Context()) || w.Stats().Pending != 0 {
		t.Fatalf("second flush: %+v", w.Stats())
	}
}

func TestAlertWriterCloseReportsWhatIsLeft(t *testing.T) {
	t.Parallel()
	w := NewAlertWriter(nil, time.Hour, nil)
	w.Add(change(alerts.Opened, "a1", alerts.StatusActive, 1))
	// Never started: Close reports what is left without waiting.
	if err := w.Close(t.Context()); err == nil || !strings.Contains(err.Error(), "1 alerts") {
		t.Fatalf("Close = %v", err)
	}
	// Started, with nothing to write, it closes at once.
	w = NewAlertWriter(nil, time.Millisecond, nil)
	w.Start(t.Context())
	if err := w.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	// Started, with a write that keeps failing, Close gives up at ctx's end.
	w = NewAlertWriter(nil, 5*time.Millisecond, nil)
	w.send = func(context.Context, []*alertWrite) ([]*alertWrite, error) {
		return nil, &pgconn.PgError{Code: "57014"}
	}
	w.Add(change(alerts.Opened, "a1", alerts.StatusActive, 1))
	w.Start(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil || !strings.Contains(err.Error(), "1 alerts") {
		t.Fatalf("Close = %v", err)
	}
}

// A change waiting for its drone's row holds back only that drone's later
// changes: the other drones' alerts are written.
func TestAlertWriterAWaitingDroneHoldsBackOnlyItself(t *testing.T) {
	t.Parallel()
	w := NewAlertWriter(nil, time.Hour, nil)
	fk := &pgconn.PgError{Code: "23503"}
	var wrote []string
	w.send = func(_ context.Context, ws []*alertWrite) ([]*alertWrite, error) {
		if len(ws) > 1 {
			return nil, fk
		}
		if ws[0].alert.DroneID == "drn-new" {
			return nil, fk
		}
		wrote = append(wrote, ws[0].alert.ID)
		return nil, nil
	}
	add := func(id, drone string) {
		c := change(alerts.Opened, id, alerts.StatusActive, 1)
		c.Alert.DroneID = drone
		w.Add(c)
	}
	add("n1", "drn-new")
	add("o1", "drn-old")
	add("n2", "drn-new")
	add("o2", "drn-old")
	if w.flush(t.Context()) {
		t.Fatal("flush reported done with changes waiting")
	}
	if !slices.Equal(wrote, []string{"o1", "o2"}) || !slices.Equal(pendingIDs(w), []string{"n1:insert:1", "n2:insert:1"}) {
		t.Fatalf("wrote %v, pending %v", wrote, pendingIDs(w))
	}
}

// The database failing between a write and the lookup of the alert its
// insert met: the write is tried again, as an insert.
func TestAlertWriterRetriesWhenTheLookupFails(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	w := NewAlertWriter(pool, time.Hour, nil)
	w.send = func(_ context.Context, ws []*alertWrite) ([]*alertWrite, error) { return ws, nil } // every insert met another alert
	w.Add(change(alerts.Opened, "a1", alerts.StatusActive, 1))
	if w.flush(t.Context()) || !slices.Equal(pendingIDs(w), []string{"a1:insert:1"}) || w.Stats().Written != 0 {
		t.Fatalf("pending %v, stats %+v", pendingIDs(w), w.Stats())
	}
	// The real batch write and loader report a closed pool too.
	if _, err := w.write(t.Context(), []*alertWrite{{alert: alerts.Alert{ID: "a1"}}}); err == nil {
		t.Fatal("write on a closed pool")
	}
	if _, err := LoadOpenAlerts(t.Context(), pool); err == nil || !strings.Contains(err.Error(), "load open alerts") {
		t.Fatalf("LoadOpenAlerts = %v", err)
	}
}
