package alerts

import (
	"errors"
	"maps"
	"slices"
	"time"

	"drone-telemetry/internal/contract"
)

// Status is where an alert is in its lifecycle. The values are those of
// alerts.status in the database.
type Status string

// The alert lifecycle: Active, then Acknowledged by an operator (optional),
// then Resolved once readings are safe again.
const (
	StatusActive       Status = "ACTIVE"
	StatusAcknowledged Status = "ACKNOWLEDGED"
	StatusResolved     Status = "RESOLVED"
)

// Open reports whether an alert with this status is still open.
func (s Status) Open() bool { return s == StatusActive || s == StatusAcknowledged }

// Alert is one incident: a drone breaching one rule, from the breach until a
// reading meets the rule's clear threshold.
type Alert struct {
	ID       string
	DroneID  string
	Rule     string
	Severity string
	Status   Status
	// OpenedAt and ResolvedAt are the device times of the frames that opened
	// and resolved the alert; AcknowledgedAt is the server time of the
	// operator's acknowledgement. Each is zero until it happens.
	OpenedAt       time.Time
	AcknowledgedAt time.Time
	ResolvedAt     time.Time
	// FirstValue is the reading that started the breach; LastValue the
	// latest breaching reading; PeakValue the worst (the highest for a rule
	// that breaches high, the lowest for one that breaches low).
	FirstValue float64
	LastValue  float64
	PeakValue  float64
	// BreachCount counts breaching frames, those that waited out the rule's
	// `for` included; LastBreachAt is the device time of the latest.
	BreachCount  int
	LastBreachAt time.Time
	// Version is the server time of the alert's last change, strictly
	// increasing per alert, so a client can keep the newer of two copies.
	// Zero for an alert restored from the database until it changes.
	Version time.Time
}

// stamp sets the alert's version to now, or just past its last version if
// the clock has not moved on.
func (a *Alert) stamp(now time.Time) {
	if !now.After(a.Version) {
		now = a.Version.Add(time.Nanosecond)
	}
	a.Version = now
}

// Event is what a frame or an acknowledgement did to an alert.
type Event int

// Opened, Acknowledged and Resolved move an alert between states; Updated
// changes only its values.
const (
	Opened Event = iota + 1
	Updated
	Acknowledged
	Resolved
)

func (e Event) String() string {
	return [...]string{"", "opened", "updated", "acknowledged", "resolved"}[e]
}

// Change is an event and the alert as it stands after it.
type Change struct {
	Event Event
	Alert Alert
}

// ErrNotOpen is returned when acknowledging an alert the drone has no open
// alert for: it resolved, or never existed.
var ErrNotOpen = errors.New("alert is not open")

// Kind is what a frame is to the alerts: the shard's classification
// (fleet.Class) as far as alerts care.
type Kind int

const (
	// Ignored frames (duplicates, history) never touch alerts.
	Ignored Kind = iota
	// Stale frames became the latest state but are too old for alerts; they
	// end any breach waiting out its `for`.
	Stale
	// Fresh frames (fleet.Current) are checked against the rules.
	Fresh
)

// Value returns the rule's metric from a frame.
func (r *Rule) Value(f *contract.TelemetryFrame) float64 {
	switch r.Metric {
	case "battery_pct":
		return f.BatteryPct
	case "motor_temp_c":
		return f.MotorTempC
	default: // signal_dbm; Parse allows nothing else
		return f.SignalDBm
	}
}

// worse reports whether reading a is worse than b under the rule.
func (r *Rule) worse(a, b float64) bool {
	if r.Breach.Op.low() {
		return a < b
	}
	return a > b
}

// breachRun is a breach that has not lasted the rule's `for` yet.
type breachRun struct {
	since time.Time // device time of its first frame
	first float64
	peak  float64
	count int
}

// Drone runs the alert rules for one drone. Only the drone's shard worker
// touches it; it does no I/O.
type Drone struct {
	id      string
	rules   []Rule
	open    map[string]*Alert     // by rule ID
	pending map[string]*breachRun // by rule ID: breaches waiting out `for`
	// resolved is the last alert resolved per rule, so an acknowledgement
	// that comes just after can be told apart from one of an unknown alert.
	resolved map[string]string
	newID    func() string
}

// NewDrone returns the alert state of a drone with no open alert. newID
// names each alert it opens (a UUID in production).
func NewDrone(droneID string, rules []Rule, newID func() string) *Drone {
	return &Drone{id: droneID, rules: rules, open: map[string]*Alert{}, pending: map[string]*breachRun{}, resolved: map[string]string{}, newID: newID}
}

// Restore adds an open alert loaded from the database at start-up; later
// frames update and resolve it as if it had never left memory. An alert for
// a rule no longer configured is kept as it is: no frame can move it, and an
// operator can still acknowledge it.
// A resolved alert is ignored: it can never change again.
func (d *Drone) Restore(a Alert) {
	if a.Status.Open() {
		d.open[a.Rule] = &a
	}
}

// Interrupt ends every breach still waiting out its rule's `for`: the shard
// calls it when the drone goes Offline or reboots, since the breach can no
// longer be known to have lasted.
func (d *Drone) Interrupt() { clear(d.pending) }

// Adopt takes over existing, an open alert the database already holds for
// one of the drone's rules, after the insert of the alert opened in memory
// for that rule hit it (data layer design, "Write paths": the existing open
// alert is loaded and updated instead). The memory alert's readings are
// merged in: existing keeps its ID, opening and acknowledgement; the latest
// breach comes from memory, the peak is the worse of the two and the breach
// counts add up. The result is an Updated change to write. If the memory
// alert has resolved meanwhile, existing resolves at now. It returns false
// when there is nothing to do: existing is not open, or is the memory
// alert itself.
func (d *Drone) Adopt(existing Alert, now time.Time) (Change, bool) {
	if !existing.Status.Open() {
		return Change{}, false
	}
	mine, ok := d.open[existing.Rule]
	switch {
	case !ok:
		existing.Status, existing.ResolvedAt = StatusResolved, now
		existing.stamp(now)
		d.resolved[existing.Rule] = existing.ID
		return Change{Resolved, existing}, true
	case mine.ID == existing.ID:
		return Change{}, false
	}
	merged := existing
	merged.LastValue, merged.LastBreachAt = mine.LastValue, later(mine.LastBreachAt, existing.LastBreachAt)
	merged.BreachCount += mine.BreachCount
	// An operator's acknowledgement of the memory alert stands.
	if mine.Status == StatusAcknowledged && existing.Status == StatusActive {
		merged.Status, merged.AcknowledgedAt = StatusAcknowledged, mine.AcknowledgedAt
	}
	if r := d.rule(existing.Rule); r != nil && r.worse(mine.PeakValue, existing.PeakValue) {
		merged.PeakValue = mine.PeakValue
	}
	merged.Version = mine.Version
	merged.stamp(now)
	d.open[existing.Rule] = &merged
	return Change{Updated, merged}, true
}

func (d *Drone) rule(id string) *Rule {
	for i := range d.rules {
		if d.rules[i].ID == id {
			return &d.rules[i]
		}
	}
	return nil
}

// later returns the later of two times.
func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// Open returns copies of the drone's open alerts, by rule ID.
func (d *Drone) Open() []Alert {
	out := make([]Alert, 0, len(d.open))
	for _, id := range slices.Sorted(maps.Keys(d.open)) {
		out = append(out, *d.open[id])
	}
	return out
}

// Observe runs the rules over a frame and returns what changed, in rule
// order. Only Fresh frames move alerts: duplicates, history and stale
// frames (a backlog after a reconnect) return nothing, so an episode that
// ended minutes ago cannot open or resolve anything now. A stale frame does
// end any breach waiting out its `for`: the readings it skipped may have
// been safe.
// now is the server time, which versions the changes.
func (d *Drone) Observe(kind Kind, f *contract.TelemetryFrame, now time.Time) []Change {
	if kind == Stale {
		d.Interrupt()
	}
	if kind != Fresh {
		return nil
	}
	at := f.Timestamp.Time
	var changes []Change
	for i := range d.rules {
		r := &d.rules[i]
		v := r.Value(f)
		var c Change
		var ok bool
		if a, isOpen := d.open[r.ID]; isOpen {
			c, ok = d.observeOpen(r, a, v, at, now)
		} else {
			c, ok = d.observeClosed(r, v, at, now)
		}
		if ok {
			changes = append(changes, c)
		}
	}
	return changes
}

// observeOpen applies a reading to an open alert: a breach updates its
// latest and peak values, a reading at the clear threshold resolves it, and
// a reading between the two (the hysteresis band) changes nothing.
func (d *Drone) observeOpen(r *Rule, a *Alert, v float64, at, now time.Time) (Change, bool) {
	// Frames of one boot are ordered by seq; a device clock stepping back
	// must not move the alert's times back.
	at = later(at, a.LastBreachAt)
	switch {
	case r.Clear.Holds(v):
		a.Status, a.ResolvedAt = StatusResolved, at
		a.stamp(now)
		delete(d.open, r.ID)
		d.resolved[r.ID] = a.ID
		return Change{Resolved, *a}, true
	case r.Breach.Holds(v):
		a.LastValue, a.LastBreachAt = v, at
		a.BreachCount++
		if r.worse(v, a.PeakValue) {
			a.PeakValue = v
		}
		a.stamp(now)
		return Change{Updated, *a}, true
	default:
		return Change{}, false
	}
}

// observeClosed opens an alert once a breach has lasted the rule's `for`
// (at once without one). A reading that is not a breach ends a waiting
// breach.
func (d *Drone) observeClosed(r *Rule, v float64, at, now time.Time) (Change, bool) {
	if !r.Breach.Holds(v) {
		delete(d.pending, r.ID)
		return Change{}, false
	}
	run, ok := d.pending[r.ID]
	if ok {
		at = later(at, run.since)
	}
	if !ok {
		run = &breachRun{since: at, first: v, peak: v}
		d.pending[r.ID] = run
	} else if r.worse(v, run.peak) {
		run.peak = v
	}
	run.count++
	if at.Sub(run.since) < r.For {
		return Change{}, false
	}
	delete(d.pending, r.ID)
	a := &Alert{
		ID: d.newID(), DroneID: d.id, Rule: r.ID, Severity: r.Severity, Status: StatusActive,
		OpenedAt: at, FirstValue: run.first, LastValue: v, PeakValue: run.peak,
		BreachCount: run.count, LastBreachAt: at, Version: now,
	}
	d.open[r.ID] = a
	return Change{Opened, *a}, true
}

// Resolved returns the IDs of the last alert each rule resolved.
func (d *Drone) Resolved() []string {
	return slices.Sorted(maps.Values(d.resolved))
}

// Acknowledge moves the drone's open alert alertID to Acknowledged at now
// (server time). Acknowledging it again changes nothing and returns it with
// changed false. ErrNotOpen means the drone has no such open alert.
func (d *Drone) Acknowledge(alertID string, now time.Time) (a Alert, changed bool, err error) {
	i := slices.IndexFunc(d.Open(), func(a Alert) bool { return a.ID == alertID })
	if i < 0 {
		return Alert{}, false, ErrNotOpen
	}
	open := d.open[d.Open()[i].Rule]
	if open.Status == StatusAcknowledged {
		return *open, false, nil
	}
	open.Status, open.AcknowledgedAt = StatusAcknowledged, now
	open.stamp(now)
	return *open, true, nil
}
