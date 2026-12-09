package alerts

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
)

// testRules are the design's three rules.
var testRules = func() []Rule {
	rules, err := Parse([]byte(`rules:
  - {id: low_battery, metric: battery_pct, breach: "< 20", clear: ">= 25", severity: WARN}
  - {id: motor_overheat, metric: motor_temp_c, breach: "> 85", clear: "<= 80", severity: CRITICAL}
  - {id: weak_signal, metric: signal_dbm, breach: "< -100", clear: ">= -95", for: 5s, severity: WARN}
`))
	if err != nil {
		panic(err)
	}
	return rules
}()

var t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// at is t0 plus s seconds.
func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

// reading is a frame's three metrics; zero fields take nominal values.
type reading struct{ bat, temp, sig float64 }

func frame(s int, r reading) *contract.TelemetryFrame {
	if r.bat == 0 {
		r.bat = 80
	}
	if r.temp == 0 {
		r.temp = 40
	}
	if r.sig == 0 {
		r.sig = -60
	}
	return &contract.TelemetryFrame{Seq: int64(s), Timestamp: contract.NewTimestamp(at(s)), BatteryPct: r.bat, MotorTempC: r.temp, SignalDBm: r.sig}
}

// step is a frame of a class, or (with ack set) an acknowledgement.
type step struct {
	s    int
	kind Kind // zero value is Ignored; Fresh is the usual one
	r    reading
	ack  string // acknowledge this alert ID at second s
}

// cur is a Current frame at second s.
func cur(s int, r reading) step { return step{s: s, kind: Fresh, r: r} }

// ids names alerts a1, a2, … in the order they open.
func ids() func() string {
	n := 0
	return func() string { n++; return fmt.Sprintf("a%d", n) }
}

// run feeds steps to a fresh drone and returns every change, and every
// acknowledgement's result as a change (Acknowledged when it changed
// something, Updated when it was a repeat) or an error.
func run(t *testing.T, steps []step) (*Drone, []Change, []error) {
	t.Helper()
	d := NewDrone("drn-0001", testRules, ids())
	var changes []Change
	var errs []error
	for _, st := range steps {
		if st.ack != "" {
			a, changed, err := d.Acknowledge(st.ack, at(st.s))
			errs = append(errs, err)
			if err == nil {
				ev := Acknowledged
				if !changed {
					ev = Updated
				}
				changes = append(changes, Change{ev, a})
			}
			continue
		}
		changes = append(changes, d.Observe(st.kind, frame(st.s, st.r), at(st.s))...)
	}
	return d, changes, errs
}

// alert is an expected alert, filled in from its rule.
func alert(id, rule string, status Status, opened, lastBreach int, first, last, peak float64, count int) Alert {
	a := Alert{ID: id, DroneID: "drn-0001", Rule: rule, Status: status, OpenedAt: at(opened), LastBreachAt: at(lastBreach),
		FirstValue: first, LastValue: last, PeakValue: peak, BreachCount: count}
	for _, r := range testRules {
		if r.ID == rule {
			a.Severity = r.Severity
		}
	}
	return a
}

// same compares alerts but for their versions, which TestVersion covers.
func same(a, b Alert) bool {
	a.Version, b.Version = time.Time{}, time.Time{}
	return a == b
}

func sameChange(a, b Change) bool { return a.Event == b.Event && same(a.Alert, b.Alert) }

func resolved(a Alert, s int) Alert { a.Status, a.ResolvedAt = StatusResolved, at(s); return a }
func acked(a Alert, s int) Alert    { a.Status, a.AcknowledgedAt = StatusAcknowledged, at(s); return a }

func TestTransitions(t *testing.T) {
	hot := func(s int, temp float64) step { return cur(s, reading{temp: temp}) }
	for _, tc := range []struct {
		name  string
		steps []step
		want  []Change
		open  int // open alerts at the end
	}{
		{
			name:  "nominal readings open nothing",
			steps: []step{cur(0, reading{}), hot(1, 85), cur(2, reading{bat: 20, sig: -100})}, // thresholds are strict
		},
		{
			name:  "a breach opens an Active alert",
			steps: []step{hot(0, 86)},
			want:  []Change{{Opened, alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1)}},
			open:  1,
		},
		{
			name:  "repeated breaches update the one alert: latest, peak and count",
			steps: []step{hot(0, 86), hot(1, 90), hot(2, 88)},
			want: []Change{
				{Opened, alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1)},
				{Updated, alert("a1", "motor_overheat", StatusActive, 0, 1, 86, 90, 90, 2)},
				{Updated, alert("a1", "motor_overheat", StatusActive, 0, 2, 86, 88, 90, 3)},
			},
			open: 1,
		},
		{
			name:  "a low rule's peak is its lowest reading",
			steps: []step{cur(0, reading{bat: 19}), cur(1, reading{bat: 15}), cur(2, reading{bat: 18})},
			want: []Change{
				{Opened, alert("a1", "low_battery", StatusActive, 0, 0, 19, 19, 19, 1)},
				{Updated, alert("a1", "low_battery", StatusActive, 0, 1, 19, 15, 15, 2)},
				{Updated, alert("a1", "low_battery", StatusActive, 0, 2, 19, 18, 15, 3)},
			},
			open: 1,
		},
		{
			name:  "hysteresis: readings between the thresholds change nothing; the clear threshold resolves",
			steps: []step{hot(0, 86), hot(1, 85), hot(2, 82), hot(3, 80.5), hot(4, 80)},
			want: []Change{
				{Opened, alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1)},
				{Resolved, resolved(alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), 4)},
			},
		},
		{
			name:  "a value hovering at the breach line opens once and never flaps",
			steps: []step{hot(0, 86), hot(1, 84), hot(2, 86), hot(3, 84), hot(4, 86)},
			want: []Change{
				{Opened, alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1)},
				{Updated, alert("a1", "motor_overheat", StatusActive, 0, 2, 86, 86, 86, 2)},
				{Updated, alert("a1", "motor_overheat", StatusActive, 0, 4, 86, 86, 86, 3)},
			},
			open: 1,
		},
		{
			name:  "re-opening after a resolve is a new alert",
			steps: []step{hot(0, 86), hot(1, 79), hot(2, 95)},
			want: []Change{
				{Opened, alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1)},
				{Resolved, resolved(alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), 1)},
				{Opened, alert("a2", "motor_overheat", StatusActive, 2, 2, 95, 95, 95, 1)},
			},
			open: 1,
		},
		{
			name:  "acknowledge, acknowledge again, keep updating, resolve while acknowledged",
			steps: []step{hot(0, 86), {s: 1, ack: "a1"}, {s: 2, ack: "a1"}, hot(3, 91), hot(4, 70)},
			want: []Change{
				{Opened, alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1)},
				{Acknowledged, acked(alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), 1)},
				{Updated, acked(alert("a1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), 1)}, // the repeat: no change
				{Updated, acked(alert("a1", "motor_overheat", StatusActive, 0, 3, 86, 91, 91, 2), 1)},
				{Resolved, resolved(acked(alert("a1", "motor_overheat", StatusActive, 0, 3, 86, 91, 91, 2), 1), 4)},
			},
		},
		{
			name: "ignored (duplicate, history) and stale frames never move an alert",
			steps: []step{
				{s: 0, kind: Ignored, r: reading{temp: 99}}, {s: 1, kind: Ignored, r: reading{temp: 99}},
				{s: 2, kind: Stale, r: reading{temp: 99}},
				hot(3, 86),
				{s: 4, kind: Stale, r: reading{temp: 99}}, {s: 5, kind: Ignored, r: reading{temp: 20}},
				{s: 6, kind: Stale, r: reading{temp: 20}},
			},
			want: []Change{{Opened, alert("a1", "motor_overheat", StatusActive, 3, 3, 86, 86, 86, 1)}},
			open: 1,
		},
		{
			name: "for: a breach opens once it has lasted 5 s, counted from its first frame",
			steps: []step{
				cur(0, reading{sig: -101}), cur(2, reading{sig: -110}), cur(4, reading{sig: -102}), cur(5, reading{sig: -103}),
				cur(6, reading{sig: -104}),
			},
			want: []Change{
				{Opened, alert("a1", "weak_signal", StatusActive, 5, 5, -101, -103, -110, 4)},
				{Updated, alert("a1", "weak_signal", StatusActive, 5, 6, -101, -104, -110, 5)},
			},
			open: 1,
		},
		{
			name: "for: a reading that is not a breach starts the wait over",
			steps: []step{
				cur(0, reading{sig: -101}), cur(4, reading{sig: -98}), cur(5, reading{sig: -101}), cur(9, reading{sig: -101}),
				cur(10, reading{sig: -101}),
			},
			want: []Change{{Opened, alert("a1", "weak_signal", StatusActive, 10, 10, -101, -101, -101, 3)}},
			open: 1,
		},
		{
			name: "for: a stale frame starts the wait over; an ignored frame does not",
			steps: []step{
				cur(0, reading{sig: -101}), {s: 3, kind: Stale, r: reading{sig: -101}}, cur(5, reading{sig: -101}),
				{s: 1, kind: Ignored, r: reading{sig: -60}}, cur(10, reading{sig: -101}),
			},
			want: []Change{{Opened, alert("a1", "weak_signal", StatusActive, 10, 10, -101, -101, -101, 2)}},
			open: 1,
		},
		{
			name: "a device clock stepping back never moves an alert's times back",
			steps: []step{
				cur(10, reading{sig: -101}), cur(4, reading{sig: -102}), cur(15, reading{sig: -101}), // for: waits from 10 to 15
				cur(20, reading{temp: 90, sig: -101}), cur(12, reading{temp: 91, sig: -101}), cur(13, reading{temp: 70, sig: -101}),
			},
			want: []Change{
				{Opened, alert("a1", "weak_signal", StatusActive, 15, 15, -101, -101, -102, 3)},
				{Opened, alert("a2", "motor_overheat", StatusActive, 20, 20, 90, 90, 90, 1)},
				{Updated, alert("a1", "weak_signal", StatusActive, 15, 20, -101, -101, -102, 4)},
				{Updated, alert("a2", "motor_overheat", StatusActive, 20, 20, 90, 91, 91, 2)},
				{Updated, alert("a1", "weak_signal", StatusActive, 15, 20, -101, -101, -102, 5)},
				{Resolved, resolved(alert("a2", "motor_overheat", StatusActive, 20, 20, 90, 91, 91, 2), 20)},
				{Updated, alert("a1", "weak_signal", StatusActive, 15, 20, -101, -101, -102, 6)},
			},
			open: 1,
		},
		{
			name:  "one frame moves several rules, in rule order",
			steps: []step{cur(0, reading{bat: 10, temp: 90}), cur(1, reading{bat: 30, temp: 95})},
			want: []Change{
				{Opened, alert("a1", "low_battery", StatusActive, 0, 0, 10, 10, 10, 1)},
				{Opened, alert("a2", "motor_overheat", StatusActive, 0, 0, 90, 90, 90, 1)},
				{Resolved, resolved(alert("a1", "low_battery", StatusActive, 0, 0, 10, 10, 10, 1), 1)},
				{Updated, alert("a2", "motor_overheat", StatusActive, 0, 1, 90, 95, 95, 2)},
			},
			open: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, got, errs := run(t, tc.steps)
			for _, err := range errs {
				if err != nil {
					t.Fatalf("acknowledge: %v", err)
				}
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d changes, want %d:\n%+v", len(got), len(tc.want), got)
			}
			for i := range got {
				if !sameChange(got[i], tc.want[i]) {
					t.Errorf("change %d:\n got %v %+v\nwant %v %+v", i, got[i].Event, got[i].Alert, tc.want[i].Event, tc.want[i].Alert)
				}
			}
			if n := len(d.Open()); n != tc.open {
				t.Errorf("%d open alerts, want %d", n, tc.open)
			}
		})
	}
}

// Acknowledging an alert the drone has no open alert for is an error: it
// resolved, or never existed.
func TestAcknowledgeNotOpen(t *testing.T) {
	_, _, errs := run(t, []step{{s: 0, ack: "a1"}, cur(1, reading{temp: 90}), cur(2, reading{temp: 70}), {s: 3, ack: "a1"}})
	for i, err := range errs {
		if !errors.Is(err, ErrNotOpen) {
			t.Errorf("acknowledgement %d: %v, want ErrNotOpen", i, err)
		}
	}
}

// Alerts restored at start-up carry on as if they had never left memory; one
// whose rule is no longer configured stays open and can still be
// acknowledged.
func TestRestore(t *testing.T) {
	d := NewDrone("drn-0001", testRules, ids())
	hot := alert("r1", "motor_overheat", StatusAcknowledged, 0, 0, 86, 86, 90, 4)
	hot.AcknowledgedAt = at(1)
	gone := alert("r2", "altitude", StatusActive, 0, 0, 1, 1, 1, 1)
	d.Restore(gone)
	d.Restore(hot)
	d.Restore(resolved(alert("r3", "low_battery", StatusActive, 0, 0, 10, 10, 10, 1), 1)) // resolved: ignored
	if open := d.Open(); len(open) != 2 || !same(open[0], gone) || !same(open[1], hot) {
		t.Fatalf("open = %+v", open)
	}
	got := d.Observe(Fresh, frame(10, reading{temp: 88}), at(10))
	want := hot
	want.LastValue, want.BreachCount, want.LastBreachAt = 88, 5, at(10)
	if len(got) != 1 || !sameChange(got[0], Change{Updated, want}) {
		t.Fatalf("update = %+v", got)
	}
	got = d.Observe(Fresh, frame(11, reading{temp: 60}), at(11))
	if len(got) != 1 || !sameChange(got[0], Change{Resolved, resolved(want, 11)}) {
		t.Fatalf("resolve = %+v", got)
	}
	if a, changed, err := d.Acknowledge("r2", at(12)); err != nil || !changed || !same(a, acked(gone, 12)) {
		t.Fatalf("acknowledge an alert of a rule gone: %+v %v %v", a, changed, err)
	}
	if open := d.Open(); len(open) != 1 || open[0].ID != "r2" {
		t.Fatalf("open = %+v", open)
	}
}

func TestStatusAndEvent(t *testing.T) {
	if !StatusActive.Open() || !StatusAcknowledged.Open() || StatusResolved.Open() {
		t.Error("Open")
	}
	for e, want := range map[Event]string{Opened: "opened", Updated: "updated", Acknowledged: "acknowledged", Resolved: "resolved"} {
		if e.String() != want {
			t.Errorf("%d = %q", e, e)
		}
	}
}

func TestRuleValue(t *testing.T) {
	f := frame(0, reading{bat: 1, temp: 2, sig: 3})
	for i, want := range []float64{1, 2, 3} {
		if got := testRules[i].Value(f); got != want {
			t.Errorf("%s = %v, want %v", testRules[i].Metric, got, want)
		}
	}
}

// With several alerts open, acknowledging one leaves the others alone.
func TestAcknowledgeOneOfSeveral(t *testing.T) {
	d, _, errs := run(t, []step{cur(0, reading{bat: 10, temp: 90}), {s: 1, ack: "a2"}})
	open := d.Open()
	if errs[0] != nil || len(open) != 2 || open[0].Status != StatusActive || !same(open[1], acked(alert("a2", "motor_overheat", StatusActive, 0, 0, 90, 90, 90, 1), 1)) {
		t.Fatalf("open = %+v, %v", open, errs)
	}
}

// Interrupt ends a breach waiting out its `for` (the drone went Offline or
// rebooted): the wait starts over.
func TestInterrupt(t *testing.T) {
	d := NewDrone("drn-0001", testRules, ids())
	d.Observe(Fresh, frame(0, reading{sig: -101}), at(0))
	d.Interrupt()
	if c := d.Observe(Fresh, frame(5, reading{sig: -101}), at(5)); len(c) != 0 {
		t.Fatalf("opened across an interruption: %+v", c)
	}
	if c := d.Observe(Fresh, frame(10, reading{sig: -101}), at(10)); len(c) != 1 || c[0].Alert.OpenedAt != at(10) {
		t.Fatalf("after the wait: %+v", c)
	}
}

// Adopt takes over the database's open alert when the memory one's insert
// hit it.
func TestAdopt(t *testing.T) {
	stored := alert("db1", "motor_overheat", StatusActive, 0, 1, 86, 87, 95, 3)
	stored = acked(stored, 2)

	d := NewDrone("drn-0001", testRules, ids())
	d.Observe(Fresh, frame(10, reading{temp: 90}), at(10))
	d.Observe(Fresh, frame(11, reading{temp: 97}), at(11))
	c, ok := d.Adopt(stored, at(12))
	want := stored
	want.LastValue, want.LastBreachAt, want.PeakValue, want.BreachCount = 97, at(11), 97, 5
	if !ok || !sameChange(c, Change{Updated, want}) {
		t.Fatalf("merge: %v %+v", ok, c)
	}
	if open := d.Open(); len(open) != 1 || !same(open[0], want) {
		t.Fatalf("open = %+v", open)
	}
	// Adopting it again, or a resolved alert, does nothing.
	if _, ok := d.Adopt(d.Open()[0], at(13)); ok {
		t.Error("adopted itself")
	}
	if _, ok := d.Adopt(resolved(stored, 3), at(13)); ok {
		t.Error("adopted a resolved alert")
	}
	// The memory peak is kept when it is the worse one.
	d = NewDrone("drn-0001", testRules, ids())
	d.Observe(Fresh, frame(10, reading{temp: 90}), at(10))
	if c, _ := d.Adopt(stored, at(12)); c.Alert.PeakValue != 95 || c.Alert.LastValue != 90 {
		t.Errorf("peak: %+v", c.Alert)
	}
	// The memory alert resolved meanwhile: the stored one resolves too.
	d = NewDrone("drn-0001", testRules, ids())
	d.Observe(Fresh, frame(10, reading{temp: 90}), at(10))
	d.Observe(Fresh, frame(11, reading{temp: 70}), at(11))
	if c, ok := d.Adopt(stored, at(12)); !ok || !sameChange(c, Change{Resolved, resolved(stored, 12)}) {
		t.Fatalf("resolve: %v %+v", ok, c)
	}
	// An alert of a rule no longer configured keeps its own peak.
	d = NewDrone("drn-0001", testRules, ids())
	d.Restore(alert("m1", "altitude", StatusActive, 0, 0, 1, 1, 1, 1))
	gone := alert("db2", "altitude", StatusActive, 0, 0, 5, 5, 5, 2)
	if c, ok := d.Adopt(gone, at(12)); !ok || c.Alert.PeakValue != 5 || c.Alert.BreachCount != 3 {
		t.Fatalf("unconfigured rule: %v %+v", ok, c)
	}
}

// Every change versions its alert with the server time, strictly
// increasing even when the clock does not move on.
func TestVersion(t *testing.T) {
	d := NewDrone("drn-0001", testRules, ids())
	now := at(100)
	opened := d.Observe(Fresh, frame(0, reading{temp: 90}), now)[0].Alert
	updated := d.Observe(Fresh, frame(1, reading{temp: 91}), now)[0].Alert // the clock has not moved
	acknowledged, _, _ := d.Acknowledge("a1", now.Add(-time.Second))       // nor here: it stepped back
	resolvedA := d.Observe(Fresh, frame(2, reading{temp: 70}), now.Add(time.Minute))[0].Alert
	if opened.Version != now || updated.Version != now.Add(1) || acknowledged.Version != now.Add(2) || resolvedA.Version != now.Add(time.Minute) {
		t.Fatalf("versions: %v %v %v %v", opened.Version, updated.Version, acknowledged.Version, resolvedA.Version)
	}
	// A restored alert has none until it changes; adopting continues from the memory alert's.
	d = NewDrone("drn-0001", testRules, ids())
	mine := d.Observe(Fresh, frame(0, reading{temp: 90}), now)[0].Alert
	c, _ := d.Adopt(alert("db1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), now)
	if c.Alert.Version != mine.Version.Add(1) {
		t.Fatalf("adopted version %v, memory %v", c.Alert.Version, mine.Version)
	}
	d = NewDrone("drn-0001", testRules, ids())
	c, _ = d.Adopt(alert("db1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), now)
	if c.Event != Resolved || c.Alert.Version != now {
		t.Fatalf("resolved on adopt: %+v", c)
	}
}

// A drone remembers the last alert each rule resolved, adopted ones too.
func TestResolvedRemembersTheLastPerRule(t *testing.T) {
	d := NewDrone("drn-0001", testRules, ids())
	d.Observe(Fresh, frame(0, reading{temp: 90}), at(0))
	d.Observe(Fresh, frame(1, reading{temp: 70}), at(1)) // a1 resolves
	d.Observe(Fresh, frame(2, reading{temp: 90}), at(2))
	d.Observe(Fresh, frame(3, reading{temp: 70}), at(3))                           // a2 resolves: a1 is forgotten
	d.Adopt(alert("db1", "low_battery", StatusActive, 0, 0, 10, 10, 10, 1), at(4)) // nothing open: resolves
	if got := d.Resolved(); !slices.Equal(got, []string{"a2", "db1"}) {
		t.Fatalf("resolved = %v", got)
	}
}

// Adopting keeps an operator's acknowledgement of the memory alert.
func TestAdoptKeepsTheAcknowledgement(t *testing.T) {
	d := NewDrone("drn-0001", testRules, ids())
	d.Observe(Fresh, frame(0, reading{temp: 90}), at(0))
	if _, _, err := d.Acknowledge("a1", at(1)); err != nil {
		t.Fatal(err)
	}
	c, ok := d.Adopt(alert("db1", "motor_overheat", StatusActive, 0, 0, 86, 86, 86, 1), at(2))
	if !ok || c.Alert.Status != StatusAcknowledged || !c.Alert.AcknowledgedAt.Equal(at(1)) || c.Alert.ID != "db1" {
		t.Fatalf("adopted: %+v", c.Alert)
	}
}
