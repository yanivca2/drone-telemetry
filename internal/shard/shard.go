// Package shard runs the workers that own drone state (central server
// design, "Concurrency model"). Each drone belongs to one worker, picked by
// fnv32a(drone_id), and only that worker changes its state, so ordering per
// drone needs no locks. Workers never block on their outputs.
package shard

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
)

// Sink takes the rows to store: every telemetry frame and log line that is
// not a duplicate, and changes to drones' rows. It must not block.
type Sink interface {
	Telemetry(droneID string, f *fleet.Frame, receivedAt time.Time)
	Log(droneID, bootID string, l *contract.LogEntry, receivedAt time.Time)
	Drone(r DroneRow)
	// Alert takes every alert change, to write at once.
	Alert(c alerts.Change)
}

// DroneRow is a change to a drone's row in the database.
type DroneRow struct {
	DroneID string
	// Create is set the first time this server sees the drone: the row is
	// made from FirmwareVer and Home, unless it exists (a seeded drone, or
	// one seen before a restart), and Home is never written again.
	Create bool
	Home   contract.Location
	// FirmwareVer is the batch's firmware. A created row starts with it, and
	// with FirmwareChanged (set only for the boot holding the latest frame)
	// it is written where the stored value differs.
	FirmwareVer     string
	FirmwareChanged bool
	// Latest is the newest applied frame, to write as the drone's latest
	// state and location; nil when unchanged. OldBoots, the boots the drone
	// has left (newest first), go with it, so a restarted server keeps their
	// late frames as history.
	Latest   *fleet.Frame
	OldBoots []string
	// Status, when set, is the drone's new presence.
	Status fleet.Presence
	// LastSeenAt is when the drone's last batch arrived (zero if never),
	// written with Status and with Latest.
	LastSeenAt time.Time
}

// Publisher takes live events; it must not block.
type Publisher interface {
	Publish(stream string, data any)
}

// Stream names used with Publisher.
const (
	StreamLogs      = "logs"
	StreamTelemetry = "telemetry"
	StreamFleet     = "fleet"
	StreamAlerts    = "alerts"
)

// Kinds of fleet stream data.
const (
	KindDrone   = "drone"
	KindSummary = "summary"
	KindAlert   = "alert"
)

// DroneDelta is a drone's newest state as the fleet stream carries it,
// published after each batch and each presence flip. Consumers keep only
// the newest per drone.
type DroneDelta struct {
	Kind          string         `json:"kind"` // KindDrone
	DroneID       string         `json:"drone_id"`
	Status        fleet.Presence `json:"status"`
	FlightStatus  string         `json:"flight_status,omitempty"` // from the latest frame
	BatteryPct    *float64       `json:"battery_pct,omitempty"`   // nil before the first frame
	MotorTempC    *float64       `json:"motor_temp_c,omitempty"`
	OpenAlerts    int            `json:"open_alerts"`              // Active and Acknowledged
	WorstSeverity string         `json:"worst_severity,omitempty"` // of the open alerts: CRITICAL or WARN; absent with none
	LastSeenAt    *time.Time     `json:"last_seen_at,omitempty"`   // nil if never seen
	Version       time.Time      `json:"version"`                  // the view's UpdatedAt
}

// FilterFields gives the live stream's filters the delta's drone.
func (e DroneDelta) FilterFields() (droneID, level, source string) { return e.DroneID, "", "" }

// DeltaOf returns v as a fleet stream delta.
func DeltaOf(v *fleet.DroneView) DroneDelta {
	d := DroneDelta{Kind: KindDrone, DroneID: v.DroneID, Status: v.Presence, Version: v.UpdatedAt,
		OpenAlerts: v.OpenAlerts(), WorstSeverity: v.WorstSeverity()}
	if !v.LastSeenAt.IsZero() {
		seen := wallUTC(v.LastSeenAt)
		d.LastSeenAt = &seen
	}
	if f := v.Latest; f != nil {
		d.FlightStatus, d.BatteryPct, d.MotorTempC = f.Status, &f.BatteryPct, &f.MotorTempC
	}
	return d
}

// FleetSummary is the fleet's counts, as the fleet stream carries them
// every FLEET_SUMMARY_INTERVAL and the summary endpoint returns them.
type FleetSummary struct {
	Kind    string `json:"kind"` // KindSummary
	Total   int    `json:"total"`
	Online  int    `json:"online"`
	Offline int    `json:"offline"`
	Unknown int    `json:"unknown"`
	// OpenAlerts counts the fleet's open alerts, Active and Acknowledged;
	// UnacknowledgedAlerts those still Active.
	OpenAlerts           int       `json:"open_alerts"`
	UnacknowledgedAlerts int       `json:"unacknowledged_alerts"`
	At                   time.Time `json:"at"`
}

// AlertState is an alert as the API and the alerts stream show it.
type AlertState struct {
	AlertID        string        `json:"alert_id"`
	DroneID        string        `json:"drone_id"`
	Rule           string        `json:"rule"`
	Severity       string        `json:"severity"`
	Status         alerts.Status `json:"status"`
	OpenedAt       time.Time     `json:"opened_at"`
	AcknowledgedAt *time.Time    `json:"acknowledged_at"` // null until acknowledged
	ResolvedAt     *time.Time    `json:"resolved_at"`     // null until resolved
	FirstValue     float64       `json:"first_value"`
	LastValue      float64       `json:"last_value"`
	PeakValue      float64       `json:"peak_value"`
	BreachCount    int           `json:"breach_count"`
	LastBreachAt   time.Time     `json:"last_breach_at"`
	// Version only increases per alert: a client keeps the newer of two
	// copies. Absent for an alert that has not changed since the server
	// started.
	Version *time.Time `json:"version,omitempty"`
}

// AlertStateOf returns a as the API and the alerts stream show it.
func AlertStateOf(a *alerts.Alert) AlertState {
	st := AlertState{
		AlertID: a.ID, DroneID: a.DroneID, Rule: a.Rule, Severity: a.Severity, Status: a.Status,
		OpenedAt: wallUTC(a.OpenedAt), FirstValue: a.FirstValue, LastValue: a.LastValue, PeakValue: a.PeakValue,
		BreachCount: a.BreachCount, LastBreachAt: wallUTC(a.LastBreachAt),
		AcknowledgedAt: timeOrNil(a.AcknowledgedAt), ResolvedAt: timeOrNil(a.ResolvedAt), Version: timeOrNil(a.Version),
	}
	return st
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = wallUTC(t)
	return &t
}

// EventReplaced is the alerts stream's event for an alert merged into the
// open alert the database already held for its drone and rule: clients
// drop it, and the other alert's update follows.
const EventReplaced = "replaced"

// AlertEvent is an alert change on the alerts stream.
type AlertEvent struct {
	Kind  string `json:"kind"`  // KindAlert
	Event string `json:"event"` // opened, updated, acknowledged, resolved or replaced
	AlertState
}

// FilterFields gives the live stream's filters the alert's drone.
func (e AlertEvent) FilterFields() (droneID, level, source string) { return e.DroneID, "", "" }

// LogEvent is a log line as streamed live.
type LogEvent struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.LogEntry
	// Late marks a line older than STALE_AFTER when it arrived, typically
	// from a backlog after a reconnect.
	Late bool `json:"late,omitempty"`
}

// FilterFields gives the live stream's filters the line's drone, level and
// source.
func (e LogEvent) FilterFields() (droneID, level, source string) { return e.DroneID, e.Level, e.Source }

// FrameEvent is an accepted telemetry frame on the telemetry stream.
type FrameEvent struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.TelemetryFrame
	// Class is the shard's classification: current, stale or history. The
	// Inspector's cards take current and stale frames; its chart takes all,
	// each at its timestamp.
	Class string `json:"class"`
}

// FilterFields gives the live stream's filters the frame's drone.
func (e FrameEvent) FilterFields() (droneID, level, source string) { return e.DroneID, "", "" }

// Config sets up the shards.
type Config struct {
	Count      int           // SHARD_COUNT
	Inbox      int           // SHARD_INBOX: batches each worker queues
	StaleAfter time.Duration // STALE_AFTER: frames older than this skip alerts
	// RowInterval is the least time between two writes of a drone's latest
	// state to its row (DRONE_ROW_INTERVAL). Workers also check their drones
	// this often, so a drone that falls quiet still gets its newest state
	// written, and at shutdown it is written in any case. Default 5 s.
	RowInterval time.Duration
	// ClockSkewLogInterval is the least time between two clock skew logs of
	// one drone (CLOCK_SKEW_LOG_INTERVAL): a drone with a stuck clock sends
	// skewed items in every batch. Default 1 h.
	ClockSkewLogInterval time.Duration
	DedupKeys            int // keys remembered per drone and stream for dedup
	// OfflineAfter is the silence, by server receive time, after which a
	// drone is Offline (OFFLINE_AFTER). Default 10 s.
	OfflineAfter time.Duration
	// SweepInterval is how often each worker looks for drones gone silent
	// (the design's 1 s presence sweep). Default 1 s.
	SweepInterval time.Duration
	// Known are the drones the database holds when the server starts. They
	// begin Unknown with their stored state, and go Offline OfflineAfter
	// after New unless they report first.
	Known []KnownDrone
	// Rules are the alert rules every drone is checked against.
	Rules []alerts.Rule
	// NewAlertID names each alert opened. Default: a random UUID.
	NewAlertID func() string
	// AlertPublishInterval is the least time between two published updates
	// of one open alert (ALERT_PUBLISH_INTERVAL); opening, acknowledging and
	// resolving are published at once. Default 5 s.
	AlertPublishInterval time.Duration
	// ProcessTime, if set, is told how long each batch took its worker to
	// apply (shard_process_seconds).
	ProcessTime func(time.Duration)
	Sink        Sink
	Publisher   Publisher
	Clock       clock.Clock
	Logger      *slog.Logger
}

// KnownDrone is a drone's row as stored before the server started.
type KnownDrone struct {
	DroneID     string
	FirmwareVer string
	LastSeenAt  time.Time    // zero if never seen
	Latest      *fleet.Frame // nil if no frame was ever applied
	OldBoots    []string     // the boots it had left, newest first
	Offline     bool         // it starts Offline: a seeded Offline drone, on the start that wrote the seed
	// OpenAlerts are its open alerts as stored: the alert engine carries on
	// from them.
	OpenAlerts []alerts.Alert
}

// DefaultAlertPublishInterval is the least time between two published
// updates of one open alert.
const DefaultAlertPublishInterval = 5 * time.Second

// DefaultOfflineAfter is the silence before a drone is Offline.
const DefaultOfflineAfter = 10 * time.Second

// DefaultSweepInterval is how often workers check presence.
const DefaultSweepInterval = time.Second

// DefaultDedupKeys is how many (boot_id, seq) keys each drone remembers per
// stream (central server design, "Three layers of dedup").
const DefaultDedupKeys = 2048

// DefaultRowInterval is the least time between writes of a drone's latest
// state (data layer design: "every 5 s at most").
const DefaultRowInterval = 5 * time.Second

// DefaultClockSkewLogInterval is the least time between two clock skew logs
// of one drone.
const DefaultClockSkewLogInterval = time.Hour

// rowTicks is how many times per RowInterval a worker looks for drone rows
// that are due.
const rowTicks = 5

// ErrBusy is Route's answer when the drone's shard inbox is full.
var ErrBusy = errors.New("shard: inbox full")

// ErrClosed is Route's answer once Close has begun.
var ErrClosed = errors.New("shard: closed")

// Item results, as counted in Stats.
const (
	ResultAccepted  = "accepted"  // a new log line
	ResultCurrent   = "current"   // a frame applied as the latest state
	ResultStale     = "stale"     // applied, but too old for alerts
	ResultHistory   = "history"   // stored, not applied
	ResultDuplicate = "duplicate" // dropped
)

// Stats counts what the workers did.
type Stats struct {
	Batches          int64 // batches fully processed
	DuplicateBatches int64 // exact repeats skipped whole
	Logs             map[string]int64
	Telemetry        map[string]int64
	// AlertTransitions counts the alerts that moved between states.
	AlertTransitions map[Transition]int64
	// AgentDrops counts, by level, the logs the agents reported dropping:
	// what their totals grew by (see fleet.DroneState.NoteDropped).
	AgentDrops map[string]int64
}

// Transition is an alert's move from one state to another; From is empty
// for an alert opening.
type Transition struct {
	From, To alerts.Status
}

// transitions are the moves an alert can make, as counted in Stats.
var transitions = [...]Transition{
	{"", alerts.StatusActive},
	{alerts.StatusActive, alerts.StatusAcknowledged},
	{alerts.StatusActive, alerts.StatusResolved},
	{alerts.StatusAcknowledged, alerts.StatusResolved},
}

// Transitions lists the moves an alert can make.
func Transitions() []Transition { return slices.Clone(transitions[:]) }

// dropLevels are the levels agents report drops for, as counted in Stats.
var dropLevels = [...]string{contract.LevelDebug, contract.LevelInfo, contract.LevelWarn, contract.LevelError, contract.LevelCritical, contract.LevelUnknown}

// DropLevels lists the levels of the agents' drop counts.
func DropLevels() []string { return slices.Clone(dropLevels[:]) }

// message is a batch for a worker, or (with do set) an operation on one of
// its drones, such as adopting an alert.
type message struct {
	batch      *contract.DecodedBatch
	receivedAt time.Time
	do         func(w *worker)
}

// Shards routes batches to their drones' workers.
type Shards struct {
	cfg     Config
	workers []*worker
	views   sync.Map // drone ID → *atomic.Pointer[fleet.DroneView]

	mu     sync.RWMutex // guards closed against sends on closed inboxes
	closed bool
	wg     sync.WaitGroup

	batches, dupBatches         atomic.Int64
	logsAccepted, logsDuplicate atomic.Int64
	frames                      [4]atomic.Int64 // by fleet.Class
	moves                       [len(transitions)]atomic.Int64
	drops                       [len(dropLevels)]atomic.Int64
}

type worker struct {
	s     *Shards
	inbox chan message
	// busySince is when the worker took the message or tick it is on, in
	// Unix nanoseconds by the real clock; zero while it waits for one.
	busySince atomic.Int64
	drones    map[string]*drone
	// open is an immutable snapshot of the worker's drones' open alerts,
	// for readers outside it; rebuilt when alertsChanged is set.
	open          atomic.Pointer[[]alerts.Alert]
	alertsChanged bool
	// resolved holds the IDs of each drone's last resolved alert per rule,
	// published with open, so an acknowledgement that comes just after an
	// alert resolved is answered as such even before its row is written.
	resolved atomic.Pointer[map[string]bool]
}

// refreshOpen rebuilds the worker's snapshot of open alerts if they changed.
func (w *worker) refreshOpen() {
	if !w.alertsChanged {
		return
	}
	w.alertsChanged = false
	var open []alerts.Alert
	resolved := map[string]bool{}
	for _, d := range w.drones {
		open = append(open, d.alerts.Open()...)
		for _, id := range d.alerts.Resolved() {
			resolved[id] = true
		}
	}
	w.resolved.Store(&resolved)
	w.open.Store(&open)
}

// drone is a worker's record of one drone: its state, and what its row in
// the database last received.
type drone struct {
	version  time.Time // UpdatedAt of the last published view
	state    *fleet.DroneState
	firmware string
	rowAt    time.Time // when the latest state was last written
	dirty    bool      // a frame applied since then
	skewAt   time.Time // when the last clock skew log was written
	alerts   *alerts.Drone
	// held are open alerts' updates not yet published, by alert ID, and
	// when each alert was last published.
	held map[string]*heldAlert
}

// heldAlert is an open alert's publishing state: when it was last
// published, and its newest update held back since, if any.
type heldAlert struct {
	publishedAt time.Time
	update      *alerts.Change
}

// ClockSkewMessage starts the CRITICAL log the server writes for a drone
// whose items it rejected for their timestamps; the reasons follow.
const ClockSkewMessage = "clock skew: timestamps rejected"

// RestartMessage starts the WARN log the server writes when a drone's boot
// changes (the restart marker); the old and new boot IDs follow.
const RestartMessage = "drone restarted: data buffered before the restart may be lost"

// The reasons a clock skew log names.
const (
	SkewAheadText  = "timestamps ahead of server time"
	SkewTooOldText = "older than the retention window"
)

// New starts cfg.Count workers.
func New(cfg Config) *Shards {
	if cfg.DedupKeys <= 0 {
		cfg.DedupKeys = DefaultDedupKeys
	}
	if cfg.RowInterval <= 0 {
		cfg.RowInterval = DefaultRowInterval
	}
	if cfg.ClockSkewLogInterval <= 0 {
		cfg.ClockSkewLogInterval = DefaultClockSkewLogInterval
	}
	if cfg.OfflineAfter <= 0 {
		cfg.OfflineAfter = DefaultOfflineAfter
	}
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = DefaultSweepInterval
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.NewAlertID == nil {
		cfg.NewAlertID = uuid.NewString
	}
	if cfg.AlertPublishInterval <= 0 {
		cfg.AlertPublishInterval = DefaultAlertPublishInterval
	}
	s := &Shards{cfg: cfg}
	for range cfg.Count {
		s.workers = append(s.workers, &worker{s: s, inbox: make(chan message, cfg.Inbox), drones: make(map[string]*drone)})
	}
	// Known drones are in place before any batch can arrive. Their rows
	// exist, so they are never created again.
	started := wallUTC(cfg.Clock.Now())
	for _, k := range cfg.Known {
		state := fleet.RestoreDroneState(k.DroneID, cfg.DedupKeys, fleet.Restored{Latest: k.Latest, OldBoots: k.OldBoots, LastSeenAt: k.LastSeenAt, Offline: k.Offline}, started)
		d := s.newDrone(k.DroneID, state)
		d.firmware, d.version = k.FirmwareVer, started
		for _, a := range k.OpenAlerts {
			d.alerts.Restore(a)
		}
		w := s.workers[shardOf(k.DroneID, cfg.Count)]
		w.drones[k.DroneID] = d
		w.alertsChanged = w.alertsChanged || len(k.OpenAlerts) > 0
		v := state.View()
		v.UpdatedAt, v.FirmwareVer, v.Alerts = started, k.FirmwareVer, d.alerts.Open()
		s.storeView(v)
	}
	s.cfg.Known = nil // loaded; let the rows go
	for _, w := range s.workers {
		// Every worker's open alerts are in place before New returns.
		w.open.Store(&[]alerts.Alert{})
		w.resolved.Store(&map[string]bool{})
		w.refreshOpen()
		s.wg.Go(w.run)
	}
	return s
}

// newDrone returns a worker's record of a drone with the given state.
func (s *Shards) newDrone(id string, state *fleet.DroneState) *drone {
	return &drone{state: state, alerts: alerts.NewDrone(id, s.cfg.Rules, s.cfg.NewAlertID), held: map[string]*heldAlert{}}
}

// shardOf returns the index of the worker that owns droneID.
func shardOf(droneID string, n int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(droneID))
	return int(h.Sum32() % uint32(n)) //nolint:gosec // n is a small positive count
}

// Route queues the batch for its drone's worker without waiting: ErrBusy if
// the inbox is full, ErrClosed once Close has begun.
func (s *Shards) Route(b *contract.DecodedBatch) error {
	m := message{batch: b, receivedAt: s.cfg.Clock.Now()}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ErrClosed
	}
	select {
	case s.workers[shardOf(b.DroneID, len(s.workers))].inbox <- m:
		return nil
	default:
		return ErrBusy
	}
}

// Adopt hands existing, an open alert the database holds, to its drone's
// worker, after the insert of an alert the worker opened met it (see
// alerts.Drone.Adopt). It waits for room in the inbox, so call it from a
// writer, never from a worker; after Close it does nothing.
func (s *Shards) Adopt(existing alerts.Alert) {
	s.send(existing.DroneID, func(w *worker) {
		d := w.drones[existing.DroneID]
		if d == nil {
			return // not a drone this server knows: nothing in memory to merge
		}
		now := w.s.cfg.Clock.Now()
		before := d.alerts.Open()
		if c, ok := d.alerts.Adopt(existing, wallUTC(now)); ok {
			// The memory alert merged into existing is gone: clients that
			// saw it open drop it (it never had a row, so nothing is
			// written), and so does its publishing state.
			for i := range before {
				if m := &before[i]; m.Rule == existing.Rule && m.ID != existing.ID {
					w.s.cfg.Publisher.Publish(StreamAlerts, AlertEvent{Kind: KindAlert, Event: EventReplaced, AlertState: AlertStateOf(m)})
					delete(d.held, m.ID)
				}
			}
			w.alertChanged(d, c, now)
			w.s.cfg.Publisher.Publish(StreamFleet, DeltaOf(w.publishView(d, now)))
		}
	})
}

// send queues an operation for droneID's worker, waiting for room; after
// Close it does nothing.
func (s *Shards) send(droneID string, do func(w *worker)) {
	_ = s.sendCtx(context.Background(), droneID, do)
}

// sendCtx queues an operation for droneID's worker, waiting for room until
// ctx ends: ErrClosed once Close has begun.
func (s *Shards) sendCtx(ctx context.Context, droneID string, do func(w *worker)) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ErrClosed
	}
	select {
	case s.workers[shardOf(droneID, len(s.workers))].inbox <- message{do: do}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// OpenAlerts returns every open alert (Active or Acknowledged) of the fleet,
// merged from the workers' snapshots, in no particular order. It never waits
// on a worker.
func (s *Shards) OpenAlerts() []alerts.Alert {
	var open []alerts.Alert
	for _, w := range s.workers {
		open = append(open, *w.open.Load()...)
	}
	return open
}

// RecentlyResolved reports whether alertID is a drone's last resolved alert
// of its rule, without waiting on a worker.
func (s *Shards) RecentlyResolved(alertID string) bool {
	for _, w := range s.workers {
		if (*w.resolved.Load())[alertID] {
			return true
		}
	}
	return false
}

// Acknowledge acknowledges droneID's open alert alertID through the drone's
// worker, so it never races with the drone's telemetry, and returns the
// alert. Acknowledging it again returns it unchanged. alerts.ErrNotOpen
// means the drone has no such open alert; ErrClosed that the shards are
// stopping; ctx's error that it ended first. When it returns, the drone's
// view, the summary and OpenAlerts all show the acknowledgement.
func (s *Shards) Acknowledge(ctx context.Context, droneID, alertID string) (alerts.Alert, error) {
	type result struct {
		a   alerts.Alert
		err error
	}
	reply := make(chan result, 1)
	err := s.sendCtx(ctx, droneID, func(w *worker) {
		if ctx.Err() != nil {
			return // the caller gave up: answered unavailable, so never applied
		}
		d := w.drones[droneID]
		if d == nil {
			reply <- result{err: alerts.ErrNotOpen}
			return
		}
		now := w.s.cfg.Clock.Now()
		a, changed, err := d.alerts.Acknowledge(alertID, wallUTC(now))
		if changed {
			w.alertChanged(d, alerts.Change{Event: alerts.Acknowledged, Alert: a}, now)
			w.s.cfg.Publisher.Publish(StreamFleet, DeltaOf(w.publishView(d, now)))
			w.refreshOpen()
		}
		reply <- result{a, err}
	})
	if err != nil {
		return alerts.Alert{}, err
	}
	select {
	case r := <-reply:
		return r.a, r.err
	case <-ctx.Done():
		return alerts.Alert{}, ctx.Err()
	}
}

// View returns the newest view of a drone, or false if it has not been seen.
func (s *Shards) View(droneID string) (*fleet.DroneView, bool) {
	p, ok := s.views.Load(droneID)
	if !ok {
		return nil, false
	}
	return p.(*atomic.Pointer[fleet.DroneView]).Load(), true //nolint:forcetypeassert // only these are stored
}

// Views returns the newest view of every drone, in drone ID order.
func (s *Shards) Views() []*fleet.DroneView {
	var views []*fleet.DroneView
	s.views.Range(func(_, p any) bool {
		views = append(views, p.(*atomic.Pointer[fleet.DroneView]).Load()) //nolint:forcetypeassert // only these are stored
		return true
	})
	slices.SortFunc(views, func(a, b *fleet.DroneView) int { return strings.Compare(a.DroneID, b.DroneID) })
	return views
}

// Summary counts the fleet from the drones' views.
func (s *Shards) Summary() FleetSummary {
	sum := FleetSummary{Kind: KindSummary, At: wallUTC(s.cfg.Clock.Now())}
	s.views.Range(func(_, p any) bool {
		v := p.(*atomic.Pointer[fleet.DroneView]).Load() //nolint:forcetypeassert // only these are stored
		sum.Total++
		sum.OpenAlerts += v.OpenAlerts()
		sum.UnacknowledgedAlerts += v.UnacknowledgedAlerts()
		switch v.Presence {
		case fleet.Online:
			sum.Online++
		case fleet.Offline:
			sum.Offline++
		default:
			sum.Unknown++
		}
		return true
	})
	return sum
}

// Stats returns the counts so far.
func (s *Shards) Stats() Stats {
	st := Stats{
		Batches: s.batches.Load(), DuplicateBatches: s.dupBatches.Load(),
		Logs:      map[string]int64{ResultAccepted: s.logsAccepted.Load(), ResultDuplicate: s.logsDuplicate.Load()},
		Telemetry: map[string]int64{},
	}
	for c, name := range []string{ResultDuplicate, ResultHistory, ResultStale, ResultCurrent} {
		st.Telemetry[name] = s.frames[c].Load()
	}
	st.AlertTransitions = make(map[Transition]int64, len(transitions))
	for i, t := range transitions {
		st.AlertTransitions[t] = s.moves[i].Load()
	}
	st.AgentDrops = make(map[string]int64, len(dropLevels))
	for i, l := range dropLevels {
		st.AgentDrops[l] = s.drops[i].Load()
	}
	return st
}

// InboxDepths returns how many messages each worker has queued, in worker
// order (shard_inbox_depth).
func (s *Shards) InboxDepths() []int {
	depths := make([]int, len(s.workers))
	for i, w := range s.workers {
		depths[i] = len(w.inbox)
	}
	return depths
}

// Stalled reports whether a worker has been on one message (or one tick of
// its row writes or presence sweep) for longer than
// after, by the real clock: a batch takes a worker microseconds, so one that
// takes that long is stuck, and its drones' state with it (/readyz).
func (s *Shards) Stalled(after time.Duration) bool {
	for _, w := range s.workers {
		if since := w.busySince.Load(); since != 0 && time.Since(time.Unix(0, since)) > after {
			return true
		}
	}
	return false
}

// countDrops counts a level's growth in the agents' drop totals; levels
// ingest does not let through are never reported.
func (s *Shards) countDrops(level string, by int64) {
	if i := slices.Index(dropLevels[:], level); i >= 0 {
		s.drops[i].Add(by)
	}
}

// countMove counts the state change an alert change made, if any.
func (s *Shards) countMove(c *alerts.Change) {
	var t Transition
	switch c.Event {
	case alerts.Opened:
		t = Transition{"", alerts.StatusActive}
	case alerts.Acknowledged:
		t = Transition{alerts.StatusActive, alerts.StatusAcknowledged}
	case alerts.Resolved:
		t = Transition{alerts.StatusActive, alerts.StatusResolved}
		if !c.Alert.AcknowledgedAt.IsZero() {
			t.From = alerts.StatusAcknowledged
		}
	default: // Updated: its values only
		return
	}
	s.moves[slices.Index(transitions[:], t)].Add(1)
}

// Close stops taking batches, lets the workers finish what is queued and
// returns when they have, or when ctx ends.
func (s *Shards) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		for _, w := range s.workers {
			close(w.inbox)
		}
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *worker) run() {
	// Ticking a few times per RowInterval writes a quiet drone's state soon
	// after it falls due, so a row lags its drone by little over RowInterval.
	ticker := w.s.cfg.Clock.NewTicker(max(w.s.cfg.RowInterval/rowTicks, 1))
	defer ticker.Stop()
	sweep := w.s.cfg.Clock.NewTicker(w.s.cfg.SweepInterval)
	defer sweep.Stop()
	for {
		select {
		case m, ok := <-w.inbox:
			if !ok {
				w.writeLatest(time.Time{}) // shutting down: everything not written yet
				return
			}
			start := time.Now()
			w.busySince.Store(start.UnixNano())
			if m.do != nil {
				m.do(w)
			} else {
				w.process(m)
				if w.s.cfg.ProcessTime != nil {
					w.s.cfg.ProcessTime(time.Since(start))
				}
			}
			w.refreshOpen()
			w.busySince.Store(0)
		case <-ticker.C():
			w.busySince.Store(time.Now().UnixNano())
			now := w.s.cfg.Clock.Now()
			w.writeLatest(now)
			w.publishHeldAlerts(now)
			w.busySince.Store(0)
		case <-sweep.C():
			w.busySince.Store(time.Now().UnixNano())
			w.sweep(w.s.cfg.Clock.Now())
			w.busySince.Store(0)
		}
	}
}

// sweep marks the worker's drones that have gone silent Offline, storing
// and publishing each flip.
func (w *worker) sweep(now time.Time) {
	for id, d := range w.drones {
		if d.state.Sweep(now, w.s.cfg.OfflineAfter) {
			// A breach waiting out its `for` cannot be known to have lasted.
			d.alerts.Interrupt()
			v := w.publishView(d, now)
			w.s.cfg.Sink.Drone(DroneRow{DroneID: id, Status: fleet.Offline, LastSeenAt: v.LastSeenAt})
			w.s.cfg.Publisher.Publish(StreamFleet, DeltaOf(v))
		}
	}
}

// writeLatest writes the newest state of each drone with one not yet
// written whose last write is at least RowInterval before now; a zero now
// writes them all.
func (w *worker) writeLatest(now time.Time) {
	for id, d := range w.drones {
		if d.dirty && (now.IsZero() || now.Sub(d.rowAt) >= w.s.cfg.RowInterval) {
			v := d.state.View()
			w.s.cfg.Sink.Drone(DroneRow{DroneID: id, FirmwareVer: d.firmware, Latest: v.Latest, OldBoots: d.state.OldBoots(), LastSeenAt: v.LastSeenAt})
			d.rowAt, d.dirty = now, false
		}
	}
}

// process applies one batch to its drone: its row, batch dedup, then each
// log and frame in order.
func (w *worker) process(m message) {
	s, b := w.s, m.batch
	now := s.cfg.Clock.Now()
	row := DroneRow{DroneID: b.DroneID, FirmwareVer: b.FirmwareVer, LastSeenAt: m.receivedAt}
	d := w.drones[b.DroneID]
	if d == nil {
		d = s.newDrone(b.DroneID, fleet.NewDroneState(b.DroneID, s.cfg.DedupKeys))
		w.drones[b.DroneID] = d
		// Readers only ever find a published view, never an empty pointer.
		v := d.state.View()
		d.version = wallUTC(now)
		v.UpdatedAt = d.version
		s.storeView(v)
		row.Create, row.Home = true, b.HomeLocation
	}
	// Counted once done, so Stats shows only batches fully applied.
	defer s.batches.Add(1)
	wasOnline := d.state.Presence() == fleet.Online
	accepted := d.state.AcceptBatch(b.BootID, b.BatchSeq, m.receivedAt)
	if !wasOnline {
		// Any batch, a repeat or all backlog included, brings it Online.
		row.Status = fleet.Online
	}
	if !accepted {
		s.dupBatches.Add(1)
		v := w.publishView(d, now)
		w.writeRow(row)
		s.cfg.Publisher.Publish(StreamFleet, DeltaOf(v)) // its last seen time moved
		return
	}
	d.state.NoteDropped(b.BootID, b.Dropped, s.countDrops)
	if b.ClockSkewed() > 0 && (d.skewAt.IsZero() || now.Sub(d.skewAt) >= s.cfg.ClockSkewLogInterval) {
		d.skewAt = now
		w.logClockSkew(b, m.receivedAt)
	}

	for i := range b.Logs {
		l := &b.Logs[i]
		if !d.state.AcceptLog(b.BootID, l.Seq) {
			s.logsDuplicate.Add(1)
			continue
		}
		s.logsAccepted.Add(1)
		s.cfg.Sink.Log(b.DroneID, b.BootID, l, m.receivedAt)
		s.cfg.Publisher.Publish(StreamLogs, LogEvent{
			DroneID: b.DroneID, BootID: b.BootID, LogEntry: *l, Late: now.Sub(l.Timestamp.Time) > s.cfg.StaleAfter,
		})
	}
	rebooted := false
	for i := range b.Telemetry {
		f := &fleet.Frame{BootID: b.BootID, TelemetryFrame: b.Telemetry[i]}
		prevBoot, hadLatest := d.state.LatestBoot()
		class := d.state.Observe(f, now, s.cfg.StaleAfter)
		s.frames[class].Add(1)
		if class == fleet.Duplicate {
			continue
		}
		s.cfg.Sink.Telemetry(b.DroneID, f, m.receivedAt)
		// Every accepted frame is streamed, late ones too; only duplicates
		// are not.
		s.cfg.Publisher.Publish(StreamTelemetry, FrameEvent{DroneID: b.DroneID, BootID: b.BootID, TelemetryFrame: f.TelemetryFrame, Class: class.String()})
		if class == fleet.CurrentButStale || class == fleet.Current {
			d.dirty = true
			if hadLatest && prevBoot != f.BootID {
				// A reboot: a breach waiting out its `for` cannot be known
				// to have lasted.
				d.alerts.Interrupt()
				// Once left, a boot is old: its frames are history only, so
				// a boot takes over the latest state, and is marked, once.
				w.logRestart(b, prevBoot, m.receivedAt)
				rebooted = true
			}
		}
		for _, c := range d.alerts.Observe(alertKind(class), &f.TelemetryFrame, wallUTC(now)) {
			w.alertChanged(d, c, now)
		}
	}
	// Only the boot holding the latest frame speaks for the firmware: a late
	// batch of a boot left behind carries the old one.
	if boot, ok := d.state.LatestBoot(); (!ok || boot == b.BootID) && b.FirmwareVer != d.firmware {
		d.firmware, row.FirmwareChanged = b.FirmwareVer, true
	}
	v := w.publishView(d, now)
	// The new boot is written at once: a server restarted from an older row
	// would see the restart again, and mark it again.
	if d.dirty && (rebooted || now.Sub(d.rowAt) >= s.cfg.RowInterval) {
		row.Latest, row.OldBoots, d.rowAt, d.dirty = v.Latest, d.state.OldBoots(), now, false
	}
	w.writeRow(row)
	s.cfg.Publisher.Publish(StreamFleet, DeltaOf(v))
}

// alertKind is what a frame of class c is to the alert engine.
func alertKind(c fleet.Class) alerts.Kind {
	switch c {
	case fleet.Current:
		return alerts.Fresh
	case fleet.CurrentButStale:
		return alerts.Stale
	default:
		return alerts.Ignored
	}
}

// alertChanged writes an alert change at once and publishes it: opening,
// acknowledging and resolving at once, an update at most every
// AlertPublishInterval per alert (the newest held back is published by the
// worker's ticker once due).
func (w *worker) alertChanged(d *drone, c alerts.Change, now time.Time) {
	w.alertsChanged = true
	w.s.countMove(&c)
	w.s.cfg.Sink.Alert(c)
	h := d.held[c.Alert.ID]
	if c.Event == alerts.Updated && h != nil && now.Sub(h.publishedAt) < w.s.cfg.AlertPublishInterval {
		h.update = &c
		return
	}
	w.publishAlert(c)
	if c.Event == alerts.Resolved {
		delete(d.held, c.Alert.ID)
		return
	}
	d.held[c.Alert.ID] = &heldAlert{publishedAt: now}
}

func (w *worker) publishAlert(c alerts.Change) {
	w.s.cfg.Publisher.Publish(StreamAlerts, AlertEvent{Kind: KindAlert, Event: c.Event.String(), AlertState: AlertStateOf(&c.Alert)})
}

// publishHeldAlerts publishes the held-back updates that are due.
func (w *worker) publishHeldAlerts(now time.Time) {
	for _, d := range w.drones {
		for _, h := range d.held {
			if h.update != nil && now.Sub(h.publishedAt) >= w.s.cfg.AlertPublishInterval {
				w.publishAlert(*h.update)
				h.publishedAt, h.update = now, nil
			}
		}
	}
}

// logClockSkew stores and streams a CRITICAL server log for b's drone:
// some of its items were dropped for their timestamps (ingest's clock skew
// check): more than CLOCK_SKEW_MAX ahead of the server, or older than
// TELEMETRY_RETENTION, as a backlog from a long outage can be too. It is
// keyed by the batch's boot with its own seq, -2, and timed by the server's
// clock.
func (w *worker) logClockSkew(b *contract.DecodedBatch, receivedAt time.Time) {
	var reasons []string
	for _, r := range []struct {
		items contract.SkewedItems
		text  string
	}{{b.ClockAhead, SkewAheadText}, {b.ClockTooOld, SkewTooOldText}} {
		if r.items.Count > 0 {
			reasons = append(reasons, fmt.Sprintf("%d %s (e.g. %s)", r.items.Count, r.text, r.items.Example.Format(time.RFC3339Nano)))
		}
	}
	l := contract.LogEntry{
		Seq: contract.ServerSeqClockSkew, Source: contract.SourceServer, Level: contract.LevelCritical,
		Timestamp: contract.NewTimestamp(receivedAt), FirmwareVer: b.FirmwareVer,
		Message: fmt.Sprintf("%s: boot %s: %s; server time %s",
			ClockSkewMessage, b.BootID, strings.Join(reasons, ", "), receivedAt.UTC().Format(time.RFC3339Nano)),
	}
	w.s.cfg.Sink.Log(b.DroneID, b.BootID, &l, receivedAt)
	w.s.cfg.Publisher.Publish(StreamLogs, LogEvent{DroneID: b.DroneID, BootID: b.BootID, LogEntry: l})
}

// logRestart stores and streams the restart marker: a WARN server log for
// b's drone, whose boot changed from oldBoot to b's. Its agent cannot report
// what it lost in the restart, as its buffers went with it. It is keyed by
// the new boot with seq -1 and timed by the server's clock.
func (w *worker) logRestart(b *contract.DecodedBatch, oldBoot string, receivedAt time.Time) {
	l := contract.LogEntry{
		Seq: contract.ServerSeq, Source: contract.SourceServer, Level: contract.LevelWarn,
		Timestamp: contract.NewTimestamp(receivedAt), FirmwareVer: b.FirmwareVer,
		Message: fmt.Sprintf("%s; previous boot %s, new boot %s", RestartMessage, oldBoot, b.BootID),
	}
	w.s.cfg.Sink.Log(b.DroneID, b.BootID, &l, receivedAt)
	w.s.cfg.Publisher.Publish(StreamLogs, LogEvent{DroneID: b.DroneID, BootID: b.BootID, LogEntry: l})
}

// writeRow passes row to the sink if it changes anything.
func (w *worker) writeRow(row DroneRow) {
	if row.Create || row.FirmwareChanged || row.Latest != nil || row.Status != "" {
		w.s.cfg.Sink.Drone(row)
	}
}

// publishView makes d's current state its readers' view, with a version
// after the previous one: now, or just past the previous version if the
// clock has not moved on.
func (w *worker) publishView(d *drone, now time.Time) *fleet.DroneView {
	// Compared and sent as wall time in UTC: a version must keep increasing
	// as clients see it, even if the wall clock steps back.
	now = wallUTC(now)
	if !now.After(d.version) {
		now = d.version.Add(time.Nanosecond)
	}
	d.version = now
	v := d.state.View()
	v.UpdatedAt, v.FirmwareVer, v.Alerts = now, d.firmware, d.alerts.Open()
	p, _ := w.s.views.Load(v.DroneID)
	p.(*atomic.Pointer[fleet.DroneView]).Store(v) //nolint:forcetypeassert // only these are stored
	return v
}

// wallUTC returns t's wall time in UTC, without the monotonic reading.
func wallUTC(t time.Time) time.Time { return t.Round(0).UTC() }

// storeView makes v the first view of its drone.
func (s *Shards) storeView(v *fleet.DroneView) {
	p := new(atomic.Pointer[fleet.DroneView])
	p.Store(v)
	s.views.Store(v.DroneID, p)
}
