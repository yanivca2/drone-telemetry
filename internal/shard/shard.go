// Package shard runs the workers that own drone state (central server
// design, "Concurrency model"). Each drone belongs to one worker, picked by
// fnv32a(drone_id), and only that worker changes its state, so ordering per
// drone needs no locks. Workers never block on their outputs.
package shard

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
)

// Sink takes the rows to store: every telemetry frame and log line that is
// not a duplicate. It must not block.
type Sink interface {
	Telemetry(droneID string, f *fleet.Frame, receivedAt time.Time)
	Log(droneID, bootID string, l *contract.LogEntry, receivedAt time.Time)
}

// Publisher takes live events; it must not block.
type Publisher interface {
	Publish(stream string, data any)
}

// Stream names used with Publisher.
const (
	StreamLogs      = "logs"
	StreamTelemetry = "telemetry"
)

// LogEvent is a log line as streamed live.
type LogEvent struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.LogEntry
	// Late marks a line older than STALE_AFTER when it arrived, typically
	// from a backlog after a reconnect.
	Late bool `json:"late,omitempty"`
}

// FrameEvent is a telemetry frame that became a drone's latest state.
type FrameEvent struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.TelemetryFrame
}

// Config sets up the shards.
type Config struct {
	Count      int           // SHARD_COUNT
	Inbox      int           // SHARD_INBOX: batches each worker queues
	StaleAfter time.Duration // STALE_AFTER: frames older than this skip alerts
	DedupKeys  int           // keys remembered per drone and stream for dedup
	Sink       Sink
	Publisher  Publisher
	Clock      clock.Clock
	Logger     *slog.Logger
}

// DefaultDedupKeys is how many (boot_id, seq) keys each drone remembers per
// stream (central server design, "Three layers of dedup").
const DefaultDedupKeys = 2048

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
}

type message struct {
	batch      *contract.DecodedBatch
	receivedAt time.Time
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
}

type worker struct {
	s      *Shards
	inbox  chan message
	drones map[string]*fleet.DroneState
}

// New starts cfg.Count workers.
func New(cfg Config) *Shards {
	if cfg.DedupKeys <= 0 {
		cfg.DedupKeys = DefaultDedupKeys
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Shards{cfg: cfg}
	for range cfg.Count {
		w := &worker{s: s, inbox: make(chan message, cfg.Inbox), drones: make(map[string]*fleet.DroneState)}
		s.workers = append(s.workers, w)
		s.wg.Go(w.run)
	}
	return s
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

// View returns the newest view of a drone, or false if it has not been seen.
func (s *Shards) View(droneID string) (*fleet.DroneView, bool) {
	p, ok := s.views.Load(droneID)
	if !ok {
		return nil, false
	}
	return p.(*atomic.Pointer[fleet.DroneView]).Load(), true //nolint:forcetypeassert // only these are stored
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
	return st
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
	for m := range w.inbox {
		w.process(m)
	}
}

// process applies one batch to its drone: batch dedup, then each log and
// frame in order.
func (w *worker) process(m message) {
	s, b := w.s, m.batch
	d := w.drones[b.DroneID]
	if d == nil {
		d = fleet.NewDroneState(b.DroneID, s.cfg.DedupKeys)
		w.drones[b.DroneID] = d
		// Readers only ever find a published view, never an empty pointer.
		p := new(atomic.Pointer[fleet.DroneView])
		p.Store(d.View())
		s.views.Store(b.DroneID, p)
	}
	// Counted once done, so Stats shows only batches fully applied.
	defer s.batches.Add(1)
	if !d.AcceptBatch(b.BootID, b.BatchSeq, m.receivedAt) {
		s.dupBatches.Add(1)
		w.publishView(d)
		return
	}
	d.NoteDropped(b.BootID, b.Dropped)

	now := s.cfg.Clock.Now()
	for i := range b.Logs {
		l := &b.Logs[i]
		if !d.AcceptLog(b.BootID, l.Seq) {
			s.logsDuplicate.Add(1)
			continue
		}
		s.logsAccepted.Add(1)
		s.cfg.Sink.Log(b.DroneID, b.BootID, l, m.receivedAt)
		s.cfg.Publisher.Publish(StreamLogs, LogEvent{
			DroneID: b.DroneID, BootID: b.BootID, LogEntry: *l, Late: now.Sub(l.Timestamp.Time) > s.cfg.StaleAfter,
		})
	}
	for i := range b.Telemetry {
		f := &fleet.Frame{BootID: b.BootID, TelemetryFrame: b.Telemetry[i]}
		class := d.Observe(f, now, s.cfg.StaleAfter)
		s.frames[class].Add(1)
		if class == fleet.Duplicate {
			continue
		}
		s.cfg.Sink.Telemetry(b.DroneID, f, m.receivedAt)
		if class == fleet.CurrentButStale || class == fleet.Current {
			s.cfg.Publisher.Publish(StreamTelemetry, FrameEvent{DroneID: b.DroneID, BootID: b.BootID, TelemetryFrame: f.TelemetryFrame})
		}
	}
	w.publishView(d)
}

func (w *worker) publishView(d *fleet.DroneState) {
	v := d.View()
	p, _ := w.s.views.Load(v.DroneID)
	p.(*atomic.Pointer[fleet.DroneView]).Store(v) //nolint:forcetypeassert // only these are stored
}
