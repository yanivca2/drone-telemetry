//go:build integration

package store

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/testutil"
)

type storedAlert struct {
	status     string
	acked      *time.Time
	resolved   *time.Time
	last, peak float32
	count      int
}

func readAlert(t *testing.T, w *AlertWriter, id string) storedAlert {
	t.Helper()
	var a storedAlert
	if err := w.pool.QueryRow(t.Context(), `SELECT status, acknowledged_at, resolved_at, last_value, peak_value, breach_count
		FROM alerts WHERE alert_id = $1`, id).Scan(&a.status, &a.acked, &a.resolved, &a.last, &a.peak, &a.count); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return a
}

var at0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func hot(id string, status alerts.Status, last float64, count int) alerts.Alert {
	a := alerts.Alert{ID: id, DroneID: "drn-0001", Rule: "motor_overheat", Severity: alerts.SeverityCritical, Status: status,
		OpenedAt: at0, FirstValue: 86, LastValue: last, PeakValue: max(last, 90), BreachCount: count, LastBreachAt: at0.Add(time.Duration(count) * time.Second)}
	if status != alerts.StatusActive {
		a.AcknowledgedAt = at0.Add(time.Minute)
	}
	if status == alerts.StatusResolved {
		a.ResolvedAt = at0.Add(2 * time.Minute)
	}
	return a
}

const (
	idA = "6f1c1f5e-0000-4000-8000-0000000000a1"
	idB = "6f1c1f5e-0000-4000-8000-0000000000a2"
	idC = "6f1c1f5e-0000-4000-8000-0000000000a3"
)

// An alert's life in the database: inserted once, updated, acknowledged,
// resolved; a resolved alert never changes again; repeating a write changes
// nothing; the next breach of the rule is a new row.
func TestAlertWriterRows(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.8, 52.3))`)
	w := NewAlertWriter(pool, time.Hour, nil)
	flush := func(cs ...alerts.Change) {
		t.Helper()
		for _, c := range cs {
			w.Add(c)
		}
		if !w.flush(t.Context()) {
			t.Fatal("flush failed")
		}
	}
	flush(alerts.Change{Event: alerts.Opened, Alert: hot(idA, alerts.StatusActive, 86, 1)})
	flush(alerts.Change{Event: alerts.Opened, Alert: hot(idA, alerts.StatusActive, 86, 1)}) // a repeat: nothing new
	flush(alerts.Change{Event: alerts.Updated, Alert: hot(idA, alerts.StatusActive, 95, 2)})
	if a := readAlert(t, w, idA); a.status != "ACTIVE" || a.last != 95 || a.peak != 95 || a.count != 2 || a.acked != nil {
		t.Fatalf("updated: %+v", a)
	}
	flush(alerts.Change{Event: alerts.Acknowledged, Alert: hot(idA, alerts.StatusAcknowledged, 95, 2)})
	if a := readAlert(t, w, idA); a.status != "ACKNOWLEDGED" || a.acked == nil || !a.acked.Equal(at0.Add(time.Minute)) {
		t.Fatalf("acknowledged: %+v", a)
	}
	// Resolved, then the next breach opens a new alert, in one flush: the
	// resolve goes first, so the new row does not meet the old one.
	flush(alerts.Change{Event: alerts.Resolved, Alert: hot(idA, alerts.StatusResolved, 95, 2)},
		alerts.Change{Event: alerts.Opened, Alert: hot(idB, alerts.StatusActive, 88, 1)})
	flush(alerts.Change{Event: alerts.Updated, Alert: hot(idA, alerts.StatusActive, 99, 9)}) // a resolved alert never changes
	if a := readAlert(t, w, idA); a.status != "RESOLVED" || a.resolved == nil || a.last != 95 || a.count != 2 {
		t.Fatalf("resolved: %+v", a)
	}
	if a := readAlert(t, w, idB); a.status != "ACTIVE" || a.last != 88 {
		t.Fatalf("re-opened: %+v", a)
	}
	// A new alert seen first already resolved is inserted as it is.
	resolvedC := hot(idC, alerts.StatusResolved, 87, 3)
	resolvedC.Rule = "low_battery"
	flush(alerts.Change{Event: alerts.Opened, Alert: resolvedC})
	if a := readAlert(t, w, idC); a.status != "RESOLVED" {
		t.Fatalf("inserted resolved: %+v", a)
	}
	if st := w.Stats(); st.Pending != 0 || st.Written != 8 {
		t.Fatalf("stats %+v", st)
	}

	open, err := LoadOpenAlerts(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	want := hot(idB, alerts.StatusActive, 88, 1)
	if len(open) != 1 || len(open["drn-0001"]) != 1 || open["drn-0001"][0] != want {
		t.Fatalf("open alerts = %+v, want %+v", open, want)
	}
}

// An insert that meets another open alert of the drone and rule hands that
// alert to Conflict; an alert of a drone whose row is not there yet waits
// for it.
func TestAlertWriterConflictsAndMissingDrones(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.8, 52.3))`)
	w := NewAlertWriter(pool, 10*time.Millisecond, nil)
	var mu sync.Mutex
	var met []alerts.Alert
	w.Conflict = func(a alerts.Alert) { mu.Lock(); met = append(met, a); mu.Unlock() }
	w.Add(alerts.Change{Event: alerts.Opened, Alert: hot(idA, alerts.StatusAcknowledged, 90, 4)})
	if !w.flush(t.Context()) {
		t.Fatal("flush failed")
	}
	w.Add(alerts.Change{Event: alerts.Opened, Alert: hot(idB, alerts.StatusActive, 91, 1)})
	if !w.flush(t.Context()) {
		t.Fatal("flush failed")
	}
	if len(met) != 1 || met[0] != hot(idA, alerts.StatusAcknowledged, 90, 4) {
		t.Fatalf("met = %+v", met)
	}
	if n := count(t, pool, `SELECT count(*) FROM alerts`); n != 1 {
		t.Fatalf("%d alerts stored", n)
	}

	other := hot(idC, alerts.StatusActive, 90, 1)
	other.DroneID = "drn-0002"
	var fkTries atomic.Int32
	w.send = func(ctx context.Context, ws []*alertWrite) ([]*alertWrite, error) {
		met, err := w.write(ctx, ws)
		if isForeignKey(err) {
			fkTries.Add(1)
		}
		return met, err
	}
	w.Start(t.Context())
	w.Add(alerts.Change{Event: alerts.Opened, Alert: other})
	// Flushes go on failing while the drone's row is missing.
	testutil.Eventually(t, 5*time.Second, func() bool { return fkTries.Load() >= 2 })
	if n := count(t, pool, `SELECT count(*) FROM alerts WHERE drone_id = 'drn-0002'`); n != 0 || w.Stats().Written != 1 {
		t.Fatalf("%d alerts of drn-0002 written before its row, stats %+v", n, w.Stats())
	}
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0002', '1.0', point(4.8, 52.3))`)
	testutil.Eventually(t, 5*time.Second, func() bool { return w.Stats().Pending == 0 })
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := readAlert(t, w, idC); a.status != "ACTIVE" {
		t.Fatalf("waited alert: %+v", a)
	}
}

// An insert that did nothing, of an alert the database holds resolved
// while memory has it open, meets no other open alert: the write is retried,
// never counted as done.
func TestAlertWriterRetriesAnInsertThatMetNothing(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.8, 52.3))`)
	w := NewAlertWriter(pool, time.Hour, nil)
	w.Add(alerts.Change{Event: alerts.Opened, Alert: hot(idA, alerts.StatusResolved, 90, 1)})
	if !w.flush(t.Context()) {
		t.Fatal("flush failed")
	}
	w.Add(alerts.Change{Event: alerts.Opened, Alert: hot(idA, alerts.StatusActive, 91, 2)})
	if w.flush(t.Context()) || w.Stats().Pending != 1 || w.Stats().Written != 1 {
		t.Fatalf("stats %+v", w.Stats())
	}
}

// Resolved alerts page newest opened first, ties broken by ID, without
// skipping or repeating one; AlertStatus tells a resolved alert from a
// missing one.
func TestReadResolvedAlertsAndStatus(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.8, 52.3))`)
	w := NewAlertWriter(pool, time.Hour, nil)
	// Five resolved alerts, two opened at the same time, and an open one.
	ids := []string{idA, idB, idC, "6f1c1f5e-0000-4000-8000-0000000000a4", "6f1c1f5e-0000-4000-8000-0000000000a5"}
	for i, id := range ids {
		a := hot(id, alerts.StatusResolved, 90, 1)
		a.OpenedAt = at0.Add(time.Duration(min(i, 3)) * time.Minute) // a4 and a5 opened together
		w.Add(alerts.Change{Event: alerts.Opened, Alert: a})
	}
	w.Add(alerts.Change{Event: alerts.Opened, Alert: hot("6f1c1f5e-0000-4000-8000-0000000000a6", alerts.StatusActive, 90, 1)})
	if !w.flush(t.Context()) {
		t.Fatal("flush failed")
	}
	var got []string
	// One a page, so a cursor falls between the two opened together.
	q := AlertPage{Limit: 1}
	for range 6 {
		page, err := ReadResolvedAlerts(t.Context(), pool, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range page {
			if a.Status != alerts.StatusResolved || a.ResolvedAt.IsZero() || a.ResolvedAt.Location() != time.UTC {
				t.Fatalf("not a resolved alert: %+v", a)
			}
			got = append(got, a.ID[len(a.ID)-2:])
		}
		if len(page) < q.Limit {
			break
		}
		q.After, q.AfterID = page[len(page)-1].OpenedAt, page[len(page)-1].ID
	}
	if want := []string{"a5", "a4", "a3", "a2", "a1"}; !slices.Equal(got, want) {
		t.Fatalf("pages = %v, want %v", got, want)
	}

	if s, ok, err := AlertStatus(t.Context(), pool, idA); err != nil || !ok || s != alerts.StatusResolved {
		t.Fatalf("status of a resolved alert: %q %v %v", s, ok, err)
	}
	if _, ok, err := AlertStatus(t.Context(), pool, "6f1c1f5e-0000-4000-8000-0000000000ff"); err != nil || ok {
		t.Fatalf("status of a missing alert: %v %v", ok, err)
	}
	pool.Close()
	if _, _, err := AlertStatus(t.Context(), pool, idA); err == nil {
		t.Fatal("status on a closed pool")
	}
	if _, err := ReadResolvedAlerts(t.Context(), pool, AlertPage{Limit: 1}); err == nil {
		t.Fatal("read on a closed pool")
	}
}
