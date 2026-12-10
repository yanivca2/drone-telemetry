// Package fleet is the drone state model and its ordering rules (central
// server design, "Idempotency and ordering"). It does no I/O: a shard worker
// owns each DroneState and feeds it what arrives.
package fleet

import (
	"maps"
	"slices"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
)

// Class is what a telemetry frame is to its drone's state.
type Class int

const (
	// Duplicate frames were seen before; they are dropped.
	Duplicate Class = iota
	// HistoryOnly frames are older than the latest state: stored and charted,
	// never applied.
	HistoryOnly
	// CurrentButStale frames become the latest state but are older than
	// staleAfter, so they skip alert evaluation.
	CurrentButStale
	// Current frames become the latest state and are checked for alerts.
	Current
)

func (c Class) String() string {
	return [...]string{"duplicate", "history", "stale", "current"}[c]
}

// Presence is whether the server hears from a drone (central server design,
// "Presence"). The values are those of drones.status in the database.
type Presence string

const (
	// Unknown: not heard from since the server started.
	Unknown Presence = "UNKNOWN"
	// Online: a batch arrived within the offline threshold.
	Online Presence = "ONLINE"
	// Offline: silent for at least the offline threshold.
	Offline Presence = "OFFLINE"
)

// Frame is a telemetry frame with the boot it came from.
type Frame struct {
	BootID string
	contract.TelemetryFrame
}

// Key returns the frame's dedup key.
func (f *Frame) Key() Key { return Key{f.BootID, f.Seq} }

// Limits of the per-drone memory.
const (
	// keptOldBoots is how many earlier boot IDs a drone remembers, so late
	// frames of a boot it has left are history, whatever their timestamp.
	keptOldBoots = 16
	// keptDropBoots is how many boots' drop totals a drone keeps: the
	// current boot's always, and the newest others by arrival.
	keptDropBoots = 4
)

// DroneState is one drone's live state. Only its shard worker touches it.
type DroneState struct {
	id         string
	latest     Frame
	hasLatest  bool
	oldBoots   []string // newest first
	frames     *recentKeys
	logs       *recentKeys
	lastBatch  Key // the last accepted (boot_id, batch_seq)
	hasBatch   bool
	lastSeenAt time.Time
	drops      []BootDrops // newest by arrival first
	// baseline is the restored latest frame's boot until its first batch:
	// that batch's drop totals were counted before the restart, so they set
	// where its growth counts from rather than counting as growth.
	baseline string
	presence Presence
	// watchFrom is when the server began listening for this drone: a drone
	// not heard from since goes Offline that long after it, not at once.
	watchFrom time.Time
}

// BootDrops is how many logs, per level, a drone's agent dropped during one
// boot: the highest totals its batches reported.
type BootDrops struct {
	BootID string
	Levels map[string]int64
}

// NewDroneState returns the state of a drone not heard from yet; it
// remembers the last keys items of each stream for dedup.
func NewDroneState(id string, keys int) *DroneState {
	return &DroneState{id: id, frames: newRecentKeys(keys), logs: newRecentKeys(keys), presence: Unknown}
}

// Restored is what the server knew of a drone before it started: the
// drone's row in the database.
type Restored struct {
	// Latest is the newest applied frame, if any; the ordering rules carry on
	// from it, so late frames of its boot stay history.
	Latest *Frame
	// OldBoots are the boots the drone had left, newest first, so their
	// late frames stay history too, whatever their timestamps.
	OldBoots   []string
	LastSeenAt time.Time // zero if never seen
	// Offline starts the drone Offline rather than Unknown: a seeded Offline
	// drone, on the start that wrote the seed.
	Offline bool
}

// RestoreDroneState returns the state of a drone known from before the
// server started (watchFrom). Its presence is Unknown until it reports, or
// until it has been silent for the offline threshold since watchFrom.
func RestoreDroneState(id string, keys int, r Restored, watchFrom time.Time) *DroneState {
	d := NewDroneState(id, keys)
	d.lastSeenAt, d.watchFrom = r.LastSeenAt, watchFrom
	if r.Latest != nil {
		d.latest, d.hasLatest = *r.Latest, true
		d.baseline = r.Latest.BootID
	}
	d.oldBoots = slices.Clone(r.OldBoots[:min(len(r.OldBoots), keptOldBoots)])
	if r.Offline {
		d.presence = Offline
	}
	return d
}

// OldBoots returns the boots the drone has left, newest first (at most the
// last 16), to be stored with its latest frame for a restart.
func (d *DroneState) OldBoots() []string { return slices.Clone(d.oldBoots) }

// LatestBoot returns the boot of the latest applied frame, or false before
// the first.
func (d *DroneState) LatestBoot() (string, bool) { return d.latest.BootID, d.hasLatest }

// Presence returns whether the drone is Online, Offline or Unknown.
func (d *DroneState) Presence() Presence { return d.presence }

// Sweep marks the drone Offline if nothing came from it for offlineAfter
// before now, counted from its last batch or, if it has not reported since
// the server started, from then. It reports whether the presence changed.
func (d *DroneState) Sweep(now time.Time, offlineAfter time.Duration) bool {
	if d.presence == Offline {
		return false
	}
	since := d.lastSeenAt
	if d.presence == Unknown && d.watchFrom.After(since) {
		since = d.watchFrom
	}
	if now.Sub(since) < offlineAfter {
		return false
	}
	d.presence = Offline
	return true
}

// AcceptBatch records a batch received at receivedAt and reports false if it
// is an exact repeat of the last batch accepted, to be skipped whole. Either
// way the drone is Online: any batch, even all backlog or a repeat, shows it
// is reachable.
func (d *DroneState) AcceptBatch(bootID string, batchSeq int64, receivedAt time.Time) bool {
	d.lastSeenAt, d.presence = receivedAt, Online
	k := Key{bootID, batchSeq}
	if d.hasBatch && d.lastBatch == k {
		return false
	}
	d.lastBatch, d.hasBatch = k, true
	return true
}

// Classify says what f is to the drone, without changing anything.
func (d *DroneState) Classify(f *Frame, now time.Time, staleAfter time.Duration) Class {
	if d.frames.contains(f.Key()) {
		return Duplicate
	}
	newer := !d.hasLatest ||
		f.BootID == d.latest.BootID && f.Seq > d.latest.Seq ||
		f.BootID != d.latest.BootID && !slices.Contains(d.oldBoots, f.BootID) && f.Timestamp.After(d.latest.Timestamp.Time)
	switch {
	case !newer:
		return HistoryOnly
	case now.Sub(f.Timestamp.Time) > staleAfter:
		return CurrentButStale
	default:
		return Current
	}
}

// Observe classifies f and records it: a frame that is not a duplicate is
// remembered, and a current one becomes the latest state. A newer frame from
// another boot means the agent restarted; the boot it left becomes old, so
// its late frames are history only.
func (d *DroneState) Observe(f *Frame, now time.Time, staleAfter time.Duration) Class {
	class := d.Classify(f, now, staleAfter)
	d.frames.see(f.Key()) // a duplicate counts as seen again
	if class == Duplicate || class == HistoryOnly {
		return class
	}
	if d.hasLatest && f.BootID != d.latest.BootID {
		d.oldBoots = slices.Insert(d.oldBoots, 0, d.latest.BootID)
		d.oldBoots = d.oldBoots[:min(len(d.oldBoots), keptOldBoots)]
	}
	d.latest, d.hasLatest = *f, true
	return class
}

// AcceptLog records a log line and reports false if it is a duplicate.
func (d *DroneState) AcceptLog(bootID string, seq int64) bool {
	return !d.logs.see(Key{bootID, seq})
}

// NoteDropped records a batch's drop totals. They are the agent's totals
// since its boot started, so a repeated or late batch must not add to them:
// per boot each level keeps its highest value. Batches of a boot the frames
// have left are ignored. The current boot's totals are never let go; when
// more boots arrive, the oldest others by arrival are. A boot let go and
// heard from again starts over from its batch's totals, which, being totals,
// still end at the right values. grew, if set, is told how much each level's
// total grew (agent_logs_dropped_total). The first totals of the boot the
// drone was restored with are not growth: they were counted before the
// server restarted. A boot let go and heard from again grows from zero, so
// its drops count twice there.
func (d *DroneState) NoteDropped(bootID string, dropped map[string]int64, grew func(level string, by int64)) {
	i := slices.IndexFunc(d.drops, func(b BootDrops) bool { return b.BootID == bootID })
	if i < 0 {
		if slices.Contains(d.oldBoots, bootID) {
			return
		}
		d.drops = slices.Insert(d.drops, 0, BootDrops{BootID: bootID, Levels: map[string]int64{}})
		if bootID == d.baseline {
			grew, d.baseline = nil, ""
		}
		if len(d.drops) > keptDropBoots {
			// Let go of the oldest arrival that is not the current boot.
			last := len(d.drops) - 1
			if d.hasLatest && d.drops[last].BootID == d.latest.BootID {
				last--
			}
			d.drops = slices.Delete(d.drops, last, last+1)
		}
		i = 0
	}
	for level, n := range dropped {
		if was := d.drops[i].Levels[level]; n > was {
			d.drops[i].Levels[level] = n
			if grew != nil {
				grew(level, n-was)
			}
		}
	}
}

// DroneView is an immutable copy of a drone's state, for readers outside its
// shard worker.
type DroneView struct {
	DroneID string
	// Latest is the newest applied frame; nil before the first.
	Latest     *Frame
	LastSeenAt time.Time // when the last batch arrived; zero if never
	Presence   Presence
	// FirmwareVer is the firmware the drone reports, from the boot holding
	// its latest frame; set by its shard worker.
	FirmwareVer string
	// UpdatedAt is the view's version: the server time its shard worker
	// published it, strictly increasing per drone. Clients compare it to
	// keep an older snapshot or event from overwriting a newer one.
	UpdatedAt time.Time
	// Dropped is the agent's drop totals for the current boot: the boot of
	// the latest frame, or before the first frame the newest boot seen. Nil
	// before the first batch.
	Dropped *BootDrops
	// Alerts are the drone's open alerts (Active or Acknowledged), by rule;
	// set by its shard worker.
	Alerts []alerts.Alert
}

// OpenAlerts returns how many open alerts the drone has.
func (v *DroneView) OpenAlerts() int { return len(v.Alerts) }

// UnacknowledgedAlerts returns how many of the drone's open alerts are
// still Active.
func (v *DroneView) UnacknowledgedAlerts() int {
	n := 0
	for i := range v.Alerts {
		if v.Alerts[i].Status == alerts.StatusActive {
			n++
		}
	}
	return n
}

// WorstSeverity returns the most severe of the drone's open alerts'
// severities, or "" with none open.
func (v *DroneView) WorstSeverity() string {
	worst := ""
	for i := range v.Alerts {
		if alerts.SeverityRank(v.Alerts[i].Severity) > alerts.SeverityRank(worst) {
			worst = v.Alerts[i].Severity
		}
	}
	return worst
}

// View returns a copy of the state that shares nothing with it.
func (d *DroneState) View() *DroneView {
	v := &DroneView{DroneID: d.id, LastSeenAt: d.lastSeenAt, Presence: d.presence}
	if d.hasLatest {
		latest := d.latest
		v.Latest = &latest
	}
	// Batches arrive in any order, so the newest boot by arrival may be an
	// old one; the frames' ordering rules say which boot is current.
	i := 0
	if d.hasLatest {
		i = slices.IndexFunc(d.drops, func(b BootDrops) bool { return b.BootID == d.latest.BootID })
	}
	if i >= 0 && len(d.drops) > 0 {
		v.Dropped = &BootDrops{BootID: d.drops[i].BootID, Levels: maps.Clone(d.drops[i].Levels)}
	}
	return v
}
