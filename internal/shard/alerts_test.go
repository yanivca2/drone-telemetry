package shard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

// testRules are the design's three alert rules.
var testRules = func() []alerts.Rule {
	rules, err := alerts.Parse([]byte(`rules:
  - {id: low_battery, metric: battery_pct, breach: "< 20", clear: ">= 25", severity: WARN}
  - {id: motor_overheat, metric: motor_temp_c, breach: "> 85", clear: "<= 80", severity: CRITICAL}
  - {id: weak_signal, metric: signal_dbm, breach: "< -100", clear: ">= -95", for: 5s, severity: WARN}
`))
	if err != nil {
		panic(err)
	}
	return rules
}()

// seqIDs names alerts a1, a2, … in the order they open.
func seqIDs() func() string {
	var mu sync.Mutex
	n := 0
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return fmt.Sprintf("a%d", n)
	}
}

// alertShards starts one worker with the alert rules on a fake clock at t0:
// the row ticker every 1 s, OFFLINE_AFTER 10 s, updates published at most
// every 5 s. It waits until the worker's tickers run.
func alertShards(t *testing.T, rec *recorder, known ...KnownDrone) (*Shards, *testutil.FakeClock) {
	t.Helper()
	clk := testutil.NewFakeClock(t0)
	s := New(Config{Count: 1, Inbox: 16, StaleAfter: 30 * time.Second, RowInterval: 5 * time.Second, OfflineAfter: 10 * time.Second,
		Rules: testRules, NewAlertID: seqIDs(), AlertPublishInterval: 5 * time.Second,
		Known: known, Sink: rec, Publisher: rec, Clock: clk})
	t.Cleanup(func() { _ = s.Close(t.Context()) })
	clk.WaitForWaiters(t, 2, 5*time.Second)
	return s, clk
}

// reading is one frame's time after t0 and metrics; zero metrics are
// nominal.
type reading struct {
	at             time.Duration
	bat, temp, sig float64
}

// readings is a batch of frames from seq 0 (or first) on.
func readings(drone, boot string, batchSeq, first int64, rs ...reading) *contract.DecodedBatch {
	b := batchOf(drone, boot, batchSeq, nil, nil)
	for i, r := range rs {
		f := contract.TelemetryFrame{Seq: first + int64(i), Timestamp: contract.NewTimestamp(t0.Add(r.at)), Status: contract.StatusFlying,
			BatteryPct: 80, MotorTempC: 40, SignalDBm: -60}
		if r.bat != 0 {
			f.BatteryPct = r.bat
		}
		if r.temp != 0 {
			f.MotorTempC = r.temp
		}
		if r.sig != 0 {
			f.SignalDBm = r.sig
		}
		b.Telemetry = append(b.Telemetry, f)
	}
	return b
}

// alertLog lists alert changes as "event id rule last/peak/count".
func alertLog(cs []alerts.Change) []string {
	var out []string
	for _, c := range cs {
		out = append(out, fmt.Sprintf("%s %s %s %v/%v/%d", c.Event, c.Alert.ID, c.Alert.Rule, c.Alert.LastValue, c.Alert.PeakValue, c.Alert.BreachCount))
	}
	return out
}

// publishedAlerts lists the alerts stream's events the same way.
func publishedAlerts(rec *recorder) []string {
	_, _, published := rec.snapshot()
	var out []string
	for _, e := range eventsOf[AlertEvent](published) {
		out = append(out, fmt.Sprintf("%s %s %s %v/%v/%d", e.Event, e.AlertID, e.Rule, e.LastValue, e.PeakValue, e.BreachCount))
	}
	return out
}

// lastDelta returns the newest fleet delta of drone.
func lastDelta(t *testing.T, rec *recorder, drone string) DroneDelta {
	t.Helper()
	_, _, published := rec.snapshot()
	deltas := eventsOf[DroneDelta](published)
	for i := len(deltas) - 1; i >= 0; i-- {
		if deltas[i].DroneID == drone {
			return deltas[i]
		}
	}
	t.Fatalf("no delta of %s", drone)
	return DroneDelta{}
}

// moves lists the alert transitions counted so far as "from>to n", leaving
// out those not made.
func moves(s *Shards) []string {
	var out []string
	for _, t := range Transitions() {
		if n := s.Stats().AlertTransitions[t]; n > 0 {
			out = append(out, fmt.Sprintf("%s>%s %d", t.From, t.To, n))
		}
	}
	return out
}

// counts returns the summary's alert counts as "open/unacknowledged".
func counts(s *Shards) string {
	sum := s.Summary()
	return fmt.Sprintf("%d/%d", sum.OpenAlerts, sum.UnacknowledgedAlerts)
}

// Each change is written at once. Opening and resolving are published at
// once, updates at most every 5 s per alert, the newest held back going out
// once due. The drone's view, its deltas and the summary count its open
// alerts.
func TestAlertEngineInTheShards(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := alertShards(t, rec)

	route(t, s, readings("drn-0001", bootA, 0, 0, reading{at: 0, temp: 90}))
	drain(t, s, 1)
	waitFor(t, "written", func() []string { return alertLog(rec.alertChanges()) }, "opened a1 motor_overheat 90/90/1")
	waitFor(t, "published", func() []string { return publishedAlerts(rec) }, "opened a1 motor_overheat 90/90/1")
	if d := lastDelta(t, rec, "drn-0001"); d.OpenAlerts != 1 || d.WorstSeverity != alerts.SeverityCritical {
		t.Fatalf("delta = %+v", d)
	}
	if v, _ := s.View("drn-0001"); len(v.Alerts) != 1 || v.Alerts[0].ID != "a1" || counts(s) != "1/1" {
		t.Fatalf("view alerts = %+v, counts %s", v.Alerts, counts(s))
	}

	// Two updates within 5 s: both written, neither published yet.
	route(t, s, readings("drn-0001", bootA, 1, 1, reading{at: time.Second, temp: 95}))
	route(t, s, readings("drn-0001", bootA, 2, 2, reading{at: 2 * time.Second, temp: 92}))
	drain(t, s, 3)
	waitFor(t, "written", func() []string { return alertLog(rec.alertChanges()) },
		"opened a1 motor_overheat 90/90/1", "updated a1 motor_overheat 95/95/2", "updated a1 motor_overheat 92/95/3")
	clk.Advance(4 * time.Second)
	if got := publishedAlerts(rec); len(got) != 1 {
		t.Fatalf("published before 5 s: %v", got)
	}
	// Once due, the newest goes out, once.
	clk.Advance(time.Second)
	waitFor(t, "published", func() []string { return publishedAlerts(rec) },
		"opened a1 motor_overheat 90/90/1", "updated a1 motor_overheat 92/95/3")
	clk.Advance(5 * time.Second)

	// Resolving is published at once, and the counts drop.
	route(t, s, readings("drn-0001", bootA, 3, 3, reading{at: 3 * time.Second, temp: 70}))
	drain(t, s, 4)
	waitFor(t, "published", func() []string { return publishedAlerts(rec) },
		"opened a1 motor_overheat 90/90/1", "updated a1 motor_overheat 92/95/3", "resolved a1 motor_overheat 92/95/3")
	if d := lastDelta(t, rec, "drn-0001"); d.OpenAlerts != 0 || d.WorstSeverity != "" || counts(s) != "0/0" {
		t.Fatalf("after the resolve: delta %+v, counts %s", d, counts(s))
	}
	// An update right after an alert opens waits its turn, and a resolve
	// before then takes its place.
	route(t, s, readings("drn-0001", bootA, 4, 4, reading{at: 4 * time.Second, bat: 10}, reading{at: 5 * time.Second, bat: 9},
		reading{at: 6 * time.Second, bat: 30}))
	drain(t, s, 5)
	clk.Advance(10 * time.Second)
	waitFor(t, "published", func() []string { return publishedAlerts(rec)[3:] },
		"opened a2 low_battery 10/10/1", "resolved a2 low_battery 9/9/2")
	// Updates move no alert between states.
	if got := moves(s); !slices.Equal(got, []string{">ACTIVE 2", "ACTIVE>RESOLVED 2"}) {
		t.Fatalf("transitions = %v", got)
	}
}

// Stale frames (a backlog) never open an alert, and a stale frame breaks a
// breach waiting out its `for`.
func TestStaleFramesMoveNoAlert(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := alertShards(t, rec)
	clk.Advance(time.Hour)
	route(t, s, readings("drn-0001", bootA, 0, 0, reading{at: 0, temp: 99, bat: 5, sig: -120}))
	drain(t, s, 1)
	if got := rec.alertChanges(); len(got) != 0 {
		t.Fatalf("stale frames moved alerts: %v", alertLog(got))
	}
}

// A reboot or an Offline flip ends a breach waiting out its `for`: it must
// last 5 s again.
func TestForWaitEndsAtRebootAndOffline(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := alertShards(t, rec)
	weak := func(at time.Duration) reading { return reading{at: at, sig: -101} }

	// drn-0001 reboots 5 s into the breach: nothing opens until 5 s after.
	route(t, s, readings("drn-0001", bootA, 0, 0, weak(0)))
	route(t, s, readings("drn-0001", bootB, 0, 0, weak(5*time.Second), weak(9*time.Second)))
	route(t, s, readings("drn-0001", bootB, 1, 2, weak(10*time.Second)))
	drain(t, s, 3)
	waitFor(t, "written", func() []string { return alertLog(rec.alertChanges()) }, "opened a1 weak_signal -101/-101/3")
	if got := rec.alertChanges()[0].Alert.OpenedAt; !got.Equal(t0.Add(10 * time.Second)) {
		t.Fatalf("opened at %v", got)
	}

	// drn-0002 goes Offline 5 s into the breach.
	route(t, s, readings("drn-0002", bootA, 0, 0, weak(0)))
	drain(t, s, 4)
	clk.Advance(11 * time.Second)
	waitFor(t, "offline", func() []string { return []string{string(lastDelta(t, rec, "drn-0002").Status)} }, "OFFLINE")
	route(t, s, readings("drn-0002", bootA, 1, 1, weak(12*time.Second)))
	drain(t, s, 5)
	if got := alertLog(rec.alertChanges()); len(got) != 1 {
		t.Fatalf("opened across an Offline flip: %v", got)
	}
}

// A drone known from the database keeps its open alerts: its view counts
// them from the start, and its frames carry on with the same alerts.
func TestKnownDronesKeepTheirAlerts(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	hot := alerts.Alert{ID: "db1", DroneID: "drn-0001", Rule: "motor_overheat", Severity: alerts.SeverityCritical, Status: alerts.StatusAcknowledged,
		OpenedAt: t0.Add(-time.Hour), AcknowledgedAt: t0.Add(-time.Minute), FirstValue: 86, LastValue: 88, PeakValue: 93, BreachCount: 7, LastBreachAt: t0.Add(-time.Minute)}
	low := alerts.Alert{ID: "db2", DroneID: "drn-0001", Rule: "low_battery", Severity: alerts.SeverityWarn, Status: alerts.StatusActive,
		OpenedAt: t0.Add(-time.Hour), FirstValue: 19, LastValue: 18, PeakValue: 17, BreachCount: 3, LastBreachAt: t0.Add(-time.Minute)}
	s, _ := alertShards(t, rec, KnownDrone{DroneID: "drn-0001", OpenAlerts: []alerts.Alert{hot, low}})
	v, _ := s.View("drn-0001")
	if len(v.Alerts) != 2 || v.WorstSeverity() != alerts.SeverityCritical || counts(s) != "2/1" {
		t.Fatalf("at start: %+v, counts %s", v.Alerts, counts(s))
	}
	route(t, s, readings("drn-0001", bootA, 0, 0, reading{at: 0, temp: 90, bat: 30}))
	drain(t, s, 1)
	waitFor(t, "written", func() []string { return alertLog(rec.alertChanges()) },
		"resolved db2 low_battery 18/17/3", "updated db1 motor_overheat 90/93/8")
	// Resolving the Active one lowered both counts; the Acknowledged one is open still.
	if counts(s) != "1/0" {
		t.Fatalf("counts %s", counts(s))
	}
}

// An open alert the database holds is adopted in place of the one the
// worker opened: the view, its deltas and the counts follow (an
// acknowledged alert lowers the unacknowledged count, not the open one).
func TestAdoptAnAlertTheDatabaseHolds(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, _ := alertShards(t, rec)
	route(t, s, readings("drn-0001", bootA, 0, 0, reading{at: 0, temp: 90}))
	drain(t, s, 1)
	if counts(s) != "1/1" {
		t.Fatalf("counts %s", counts(s))
	}
	stored := alerts.Alert{ID: "db1", DroneID: "drn-0001", Rule: "motor_overheat", Severity: alerts.SeverityCritical, Status: alerts.StatusAcknowledged,
		OpenedAt: t0.Add(-time.Hour), AcknowledgedAt: t0.Add(-time.Minute), FirstValue: 86, LastValue: 88, PeakValue: 95, BreachCount: 7,
		LastBreachAt: t0.Add(-time.Minute)}
	s.Adopt(stored)
	s.Adopt(alerts.Alert{ID: "db2", DroneID: "drn-0999", Rule: "motor_overheat", Status: alerts.StatusActive}) // a drone it does not know
	waitFor(t, "written", func() []string { return alertLog(rec.alertChanges()) },
		"opened a1 motor_overheat 90/90/1", "updated db1 motor_overheat 90/95/8")
	waitFor(t, "published", func() []string { return publishedAlerts(rec) },
		"opened a1 motor_overheat 90/90/1", "replaced a1 motor_overheat 90/90/1", "updated db1 motor_overheat 90/95/8")
	testutil.Eventually(t, 5*time.Second, func() bool { return counts(s) == "1/0" })
	if d := lastDelta(t, rec, "drn-0001"); d.OpenAlerts != 1 {
		t.Fatalf("delta %+v", d)
	}
	// Further frames update the adopted alert.
	route(t, s, readings("drn-0001", bootA, 1, 1, reading{at: time.Second, temp: 70}))
	drain(t, s, 2)
	waitFor(t, "written", func() []string { return alertLog(rec.alertChanges())[2:] }, "resolved db1 motor_overheat 90/95/8")

	// After Close, Adopt does nothing and does not wait.
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Adopt(stored)
}

// The alerts stream's events name their drone for subscription filters.
func TestAlertEventFilterFields(t *testing.T) {
	e := AlertEvent{AlertState: AlertState{DroneID: "drn-0001"}}
	if id, level, source := e.FilterFields(); id != "drn-0001" || level != "" || source != "" {
		t.Fatalf("%q %q %q", id, level, source)
	}
	if got := alertKind(fleet.HistoryOnly); got != alerts.Ignored {
		t.Fatalf("history = %v", got)
	}
}

// openIDs returns the fleet's open alerts as sorted "id status" strings.
func openIDs(s *Shards) []string {
	var out []string
	for _, a := range s.OpenAlerts() {
		out = append(out, a.ID+" "+string(a.Status))
	}
	slices.Sort(out)
	return out
}

// Open alerts are readable from the workers' snapshots, known ones from the
// start; acknowledging goes through the drone's worker, and when it returns
// the snapshot, the view and the summary all show it.
func TestAcknowledgeThroughTheWorker(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	low := alerts.Alert{ID: "db1", DroneID: "drn-0002", Rule: "low_battery", Severity: alerts.SeverityWarn, Status: alerts.StatusActive,
		OpenedAt: t0.Add(-time.Hour), FirstValue: 19, LastValue: 18, PeakValue: 17, BreachCount: 3, LastBreachAt: t0.Add(-time.Minute)}
	s, clk := alertShards(t, rec, KnownDrone{DroneID: "drn-0002", OpenAlerts: []alerts.Alert{low}})
	if got := openIDs(s); !slices.Equal(got, []string{"db1 ACTIVE"}) {
		t.Fatalf("at start: %v", got)
	}
	route(t, s, readings("drn-0001", bootA, 0, 0, reading{at: 0, temp: 90}))
	drain(t, s, 1)
	testutil.Eventually(t, 5*time.Second, func() bool { return len(s.OpenAlerts()) == 2 })

	clk.Advance(time.Second)
	a, err := s.Acknowledge(t.Context(), "drn-0001", "a1")
	if err != nil || a.Status != alerts.StatusAcknowledged || !a.AcknowledgedAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("acknowledge: %+v, %v", a, err)
	}
	// Already true when Acknowledge returns, no waiting.
	if got := openIDs(s); !slices.Equal(got, []string{"a1 ACKNOWLEDGED", "db1 ACTIVE"}) || counts(s) != "2/1" {
		t.Fatalf("after: %v, counts %s", got, counts(s))
	}
	if v, _ := s.View("drn-0001"); v.Alerts[0].Status != alerts.StatusAcknowledged {
		t.Fatalf("view: %+v", v.Alerts)
	}
	waitFor(t, "published", func() []string { return publishedAlerts(rec) },
		"opened a1 motor_overheat 90/90/1", "acknowledged a1 motor_overheat 90/90/1")
	if got := alertLog(rec.alertChanges()); !slices.Equal(got, []string{"opened a1 motor_overheat 90/90/1", "acknowledged a1 motor_overheat 90/90/1"}) {
		t.Fatalf("written: %v", got)
	}
	// Again: the same alert, unchanged, nothing written or published.
	again, err := s.Acknowledge(t.Context(), "drn-0001", "a1")
	if err != nil || again.AcknowledgedAt != a.AcknowledgedAt || len(rec.alertChanges()) != 2 {
		t.Fatalf("again: %+v, %v", again, err)
	}
	// Not open: resolved, never opened, or a drone the shards do not know.
	route(t, s, readings("drn-0001", bootA, 1, 1, reading{at: time.Second, temp: 70}))
	drain(t, s, 2)
	if !s.RecentlyResolved("a1") || s.RecentlyResolved("db1") || s.RecentlyResolved("nope") {
		t.Fatal("recently resolved")
	}
	for _, c := range [][2]string{{"drn-0001", "a1"}, {"drn-0002", "nope"}, {"drn-0404", "a1"}} {
		if _, err := s.Acknowledge(t.Context(), c[0], c[1]); !errors.Is(err, alerts.ErrNotOpen) {
			t.Errorf("%v: %v, want ErrNotOpen", c, err)
		}
	}
	// The known alert was open already: only a1's moves count.
	if got := moves(s); !slices.Equal(got, []string{">ACTIVE 1", "ACTIVE>ACKNOWLEDGED 1", "ACKNOWLEDGED>RESOLVED 1"}) {
		t.Fatalf("transitions = %v", got)
	}
}

// Acknowledge gives up when its context ends, waiting for room in a full
// inbox or for the worker's answer, and once the shards are closing.
func TestAcknowledgeGivesUp(t *testing.T) {
	t.Parallel()
	rec := &recorder{gate: make(chan struct{})}
	s := newShards(t, rec, testutil.NewFakeClock(t0), 1, 1)
	// The worker is stuck storing a frame; the next batch fills the inbox.
	route(t, s, readings("drn-0001", bootA, 0, 0, reading{}))
	testutil.Eventually(t, 5*time.Second, func() bool { return len(s.workers[0].inbox) == 0 })
	route(t, s, readings("drn-0001", bootA, 1, 1, reading{}))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Acknowledge(ctx, "drn-0001", "a1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("full inbox: %v", err)
	}
	// Room in the inbox, but the worker never gets to it.
	s2 := newShards(t, &recorder{gate: make(chan struct{})}, testutil.NewFakeClock(t0), 1, 4)
	route(t, s2, readings("drn-0001", bootA, 0, 0, reading{}))
	ctx2, cancel2 := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel2()
	if _, err := s2.Acknowledge(ctx2, "drn-0001", "a1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy worker: %v", err)
	}
	s3 := New(Config{Count: 1, Inbox: 1, Sink: &recorder{}, Publisher: &recorder{}})
	if err := s3.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s3.Acknowledge(t.Context(), "drn-0001", "a1"); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}
