// Package fleet is the drone state model and its ordering rules (central
// server design, "Idempotency and ordering"). It does no I/O: a shard worker
// owns each DroneState and feeds it what arrives.
package fleet

import (
	"maps"
	"slices"
	"time"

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
	return &DroneState{id: id, frames: newRecentKeys(keys), logs: newRecentKeys(keys)}
}

// AcceptBatch records a batch received at receivedAt and reports false if it
// is an exact repeat of the last batch accepted, to be skipped whole.
func (d *DroneState) AcceptBatch(bootID string, batchSeq int64, receivedAt time.Time) bool {
	d.lastSeenAt = receivedAt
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
// still end at the right values.
func (d *DroneState) NoteDropped(bootID string, dropped map[string]int64) {
	i := slices.IndexFunc(d.drops, func(b BootDrops) bool { return b.BootID == bootID })
	if i < 0 {
		if slices.Contains(d.oldBoots, bootID) {
			return
		}
		d.drops = slices.Insert(d.drops, 0, BootDrops{BootID: bootID, Levels: map[string]int64{}})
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
		d.drops[i].Levels[level] = max(d.drops[i].Levels[level], n)
	}
}

// DroneView is an immutable copy of a drone's state, for readers outside its
// shard worker.
type DroneView struct {
	DroneID string
	// Latest is the newest applied frame; nil before the first.
	Latest     *Frame
	LastSeenAt time.Time
	// Dropped is the agent's drop totals for the current boot: the boot of
	// the latest frame, or before the first frame the newest boot seen. Nil
	// before the first batch.
	Dropped *BootDrops
}

// View returns a copy of the state that shares nothing with it.
func (d *DroneState) View() *DroneView {
	v := &DroneView{DroneID: d.id, LastSeenAt: d.lastSeenAt}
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
