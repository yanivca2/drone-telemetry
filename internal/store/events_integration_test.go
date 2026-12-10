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

	"drone-telemetry/internal/testutil"
)

// eventsNow is the fake clock's time in the retention tests.
var eventsNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// eventsDB returns a migrated database holding, for one drone, alerts and
// commands of every kind and age around the 30-day retention.
func eventsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '0.1.0', point(4.9, 52.4))`)
	alert := func(id, status string, opened time.Time, resolved *time.Time) {
		mustExec(t, pool, `INSERT INTO alerts (alert_id, drone_id, rule, severity, status, opened_at, resolved_at,
			first_value, last_value, peak_value, last_breach_at)
			VALUES ($1, 'drn-0001', $2, 'WARN', $3, $4, $5, 1, 1, 1, $4)`, id, "rule_"+id[:1], status, opened, resolved)
	}
	at := func(ago time.Duration) *time.Time { t := eventsNow.Add(-ago); return &t }
	alert("a0000000-0000-4000-8000-000000000001", "RESOLVED", *at(40 * day), at(31*day)) // old: goes
	alert("b0000000-0000-4000-8000-000000000002", "RESOLVED", *at(40 * day), at(29*day)) // resolved recently: stays
	alert("c0000000-0000-4000-8000-000000000003", "ACTIVE", *at(60 * day), nil)          // open: stays however old
	alert("d0000000-0000-4000-8000-000000000004", "ACKNOWLEDGED", *at(60 * day), nil)    // open: stays
	command := func(id, status string, finishedAgo time.Duration) {
		created := eventsNow.Add(-finishedAgo - time.Minute)
		var finished *time.Time
		if status != "PENDING" {
			finished = at(finishedAgo)
		}
		mustExec(t, pool, `INSERT INTO commands (command_id, drone_id, type, status, created_at, expires_at, finished_at)
			VALUES ($1, 'drn-0001', 'RETURN_TO_BASE', $2, $3, $4, $5)`, id, status, created, created.Add(30*time.Second), finished)
	}
	command("10000000-0000-4000-8000-000000000001", "COMPLETED", 31*day) // goes
	command("20000000-0000-4000-8000-000000000002", "FAILED", 32*day)    // goes
	command("30000000-0000-4000-8000-000000000003", "TIMED_OUT", 45*day) // goes
	command("40000000-0000-4000-8000-000000000004", "COMPLETED", 29*day) // stays
	command("50000000-0000-4000-8000-000000000005", "PENDING", 60*day)   // never finished: stays
	return pool
}

func ids(t *testing.T, pool *pgxpool.Pool, table, column string) []string {
	t.Helper()
	got := queryStrings(t, pool, `SELECT `+column+`::text FROM `+table)
	slices.Sort(got)
	return got
}

func newEventRetention(pool *pgxpool.Pool, clk *testutil.FakeClock, logs *testutil.SyncBuffer) *EventRetention {
	return &EventRetention{Pool: pool, Retention: DefaultEventRetention, Interval: DefaultEventInterval, Clock: clk,
		Logger: slog.New(slog.NewTextHandler(logs, nil))}
}

// The "Done when" check: with a fake clock, a pass removes only events that
// ended more than EVENT_RETENTION ago; open alerts stay however old.
func TestEventRetentionRemovesOnlyOldEvents(t *testing.T) {
	t.Parallel()
	pool := eventsDB(t)
	r := newEventRetention(pool, testutil.NewFakeClock(eventsNow), &testutil.SyncBuffer{})
	alerts, commands, err := r.Pass(t.Context(), eventsNow)
	if err != nil || alerts != 1 || commands != 3 {
		t.Fatalf("deleted %d alerts, %d commands, err %v", alerts, commands, err)
	}
	if got := ids(t, pool, "alerts", "alert_id"); strings.Join(got, ",") !=
		"b0000000-0000-4000-8000-000000000002,c0000000-0000-4000-8000-000000000003,d0000000-0000-4000-8000-000000000004" {
		t.Errorf("alerts left %v", got)
	}
	if got := ids(t, pool, "commands", "command_id"); strings.Join(got, ",") !=
		"40000000-0000-4000-8000-000000000004,50000000-0000-4000-8000-000000000005" {
		t.Errorf("commands left %v", got)
	}
	// Again: nothing more is old.
	if alerts, commands, err = r.Pass(t.Context(), eventsNow); err != nil || alerts+commands != 0 {
		t.Fatalf("second pass deleted %d, %d (err %v)", alerts, commands, err)
	}
}

// Run passes at start and then every interval; a day later, the events
// that have since aged out go too. A failed pass is logged and retried.
func TestEventRetentionRunsDaily(t *testing.T) {
	t.Parallel()
	pool := eventsDB(t)
	clk := testutil.NewFakeClock(eventsNow)
	logs := &testutil.SyncBuffer{}
	r := newEventRetention(pool, clk, logs)
	// Each Advance follows the log of the pass before it; the ticker's
	// buffered tick then wakes the next pass.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Contains(logs.String(), "alerts=1 commands=3") })

	// A failing delete is logged, and the next day tries again.
	mustExec(t, pool, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	mustExec(t, pool, `CREATE TRIGGER no_delete BEFORE DELETE ON commands FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	clk.Advance(day)
	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Contains(logs.String(), "delete old commands") })
	mustExec(t, pool, `CREATE TRIGGER no_delete_alerts BEFORE DELETE ON alerts FOR EACH STATEMENT EXECUTE FUNCTION refuse()`)
	clk.Advance(day)
	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Contains(logs.String(), "delete old alerts") })

	// Two days on, the alert resolved 29 days ago and the command finished
	// 29 days ago are old too.
	mustExec(t, pool, `DROP TRIGGER no_delete ON commands`)
	mustExec(t, pool, `DROP TRIGGER no_delete_alerts ON alerts`)
	clk.Advance(day)
	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Contains(logs.String(), "alerts=1 commands=1") })
	if got := ids(t, pool, "alerts", "status"); strings.Join(got, ",") != "ACKNOWLEDGED,ACTIVE" {
		t.Errorf("alerts left %v", got)
	}
	if got := ids(t, pool, "commands", "status"); strings.Join(got, ",") != "PENDING" {
		t.Errorf("commands left %v", got)
	}
}

// Run returns at once when its context has already ended.
func TestEventRetentionRunStops(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() {
		newEventRetention(pool, testutil.NewFakeClock(eventsNow), &testutil.SyncBuffer{}).Run(canceled)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run with an ended context did not return")
	}
}
