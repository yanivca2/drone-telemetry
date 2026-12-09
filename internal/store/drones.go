package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
)

// DroneUpdate is a change to one drone's row (data layer design, "Write
// paths and idempotency": drone rows).
type DroneUpdate struct {
	DroneID string
	// Create makes the row from FirmwareVer and Home unless it exists;
	// Home is never written otherwise, so a seeded drone keeps its home.
	Create bool
	Home   contract.Location
	// FirmwareVer is the firmware a created row starts with, and with
	// UpdateFirmware is written where the stored value differs.
	FirmwareVer    string
	UpdateFirmware bool
	// Latest, if set, becomes the drone's latest state and location.
	Latest *LatestState
}

// LatestState is a drone's newest applied frame.
type LatestState struct {
	BootID string `json:"boot_id"`
	contract.TelemetryFrame
}

// merge folds a newer update into u.
func (u *DroneUpdate) merge(newer *DroneUpdate) {
	if newer.Create {
		u.Create, u.Home = true, newer.Home
		if !u.UpdateFirmware {
			u.FirmwareVer = newer.FirmwareVer
		}
	}
	if newer.UpdateFirmware {
		u.FirmwareVer, u.UpdateFirmware = newer.FirmwareVer, true
	}
	if newer.Latest != nil {
		u.Latest = newer.Latest
	}
}

// DroneWriter writes drone rows in batches. Updates are merged per drone, so
// it holds at most one pending change per drone and adding never blocks.
// Every FlushInterval the pending changes go out in one round trip; a flush
// that fails for a connection or server-side reason is retried with the
// next. A flush the database refuses is written again drone by drone, so
// only the drones whose change is refused lose it; they are logged.
type DroneWriter struct {
	pool     *pgxpool.Pool
	interval time.Duration
	logger   *slog.Logger
	send     func(context.Context, map[string]*DroneUpdate) error // write; replaced in tests

	mu      sync.Mutex
	pending map[string]*DroneUpdate
	written int64 // updates written
	failed  int64 // updates dropped with a refused flush

	closing chan struct{}
	done    chan struct{}
	once    sync.Once
	cancel  context.CancelFunc
}

// NewDroneWriter returns a writer that flushes every interval; call Start,
// then Close.
func NewDroneWriter(pool *pgxpool.Pool, interval time.Duration, logger *slog.Logger) *DroneWriter {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	w := &DroneWriter{pool: pool, interval: interval, logger: logger, pending: map[string]*DroneUpdate{},
		closing: make(chan struct{}), done: make(chan struct{})}
	w.send = w.write
	return w
}

// Add queues u, merged with any change of the same drone still pending.
func (w *DroneWriter) Add(u DroneUpdate) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if p := w.pending[u.DroneID]; p != nil {
		p.merge(&u)
		return
	}
	w.pending[u.DroneID] = &u
}

// DroneStats counts the writer's updates.
type DroneStats struct {
	Pending         int
	Written, Failed int64
}

// Stats returns the writer's counts so far.
func (w *DroneWriter) Stats() DroneStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return DroneStats{Pending: len(w.pending), Written: w.written, Failed: w.failed}
}

// Start starts flushing. Database calls keep ctx's values but not its
// cancellation; the writer stops through Close.
func (w *DroneWriter) Start(ctx context.Context) {
	ctx, w.cancel = context.WithCancel(context.WithoutCancel(ctx))
	go w.run(ctx)
}

func (w *DroneWriter) run(ctx context.Context) {
	defer close(w.done)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			w.flush(ctx)
		case <-w.closing:
			for !w.flush(ctx) {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return
				}
			}
			return
		}
	}
}

// flush writes what is pending and reports false if it must be retried.
func (w *DroneWriter) flush(ctx context.Context) bool {
	w.mu.Lock()
	taken := w.pending
	w.pending = map[string]*DroneUpdate{}
	w.mu.Unlock()
	if len(taken) == 0 {
		return true
	}
	var written, refused int64
	err := w.send(ctx, taken)
	switch {
	case err == nil:
		written, taken = int64(len(taken)), nil
	case !retryable(err):
		// The batch is one transaction, so one refused change undid them
		// all: write each drone alone, and drop only the refused.
		err = nil
		for id, u := range taken {
			switch e := w.send(ctx, map[string]*DroneUpdate{id: u}); {
			case e == nil:
				written++
				delete(taken, id)
			case retryable(e):
				err = e
			default:
				refused++
				delete(taken, id)
				w.logger.Error("store: drone row refused, dropped", "drone_id", id, "err", e)
			}
		}
	}
	w.mu.Lock()
	w.written += written
	w.failed += refused
	for id, u := range taken { // changes added meanwhile are newer
		if newer := w.pending[id]; newer != nil {
			u.merge(newer)
		}
		w.pending[id] = u
	}
	w.mu.Unlock()
	if err != nil {
		w.logger.Warn("store: drone rows not written, retrying", "drones", len(taken), "err", err)
		return false
	}
	return true
}

const (
	createDrone = `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ($1, $2, $3)
		ON CONFLICT (drone_id) DO NOTHING`
	updateFirmware = `UPDATE drones SET firmware_ver = $2, updated_at = now()
		WHERE drone_id = $1 AND firmware_ver IS DISTINCT FROM $2`
	updateLatest = `UPDATE drones SET location = $2, location_at = $3, boot_id = $4, last_seq = $5, latest = $6, updated_at = now()
		WHERE drone_id = $1`
)

// write sends every update in one batch, in one implicit transaction.
func (w *DroneWriter) write(ctx context.Context, updates map[string]*DroneUpdate) error {
	var b pgx.Batch
	for _, u := range updates {
		if u.Create {
			b.Queue(createDrone, u.DroneID, u.FirmwareVer, point(u.Home))
		}
		if u.UpdateFirmware {
			b.Queue(updateFirmware, u.DroneID, u.FirmwareVer)
		}
		if l := u.Latest; l != nil {
			boot, err := parseUUID(l.BootID)
			if err != nil { // ingest lets no such boot through; never retry it
				w.logger.Error("store: drone latest state not written", "drone_id", u.DroneID, "err", err)
				continue
			}
			latest, _ := json.Marshal(l) //nolint:errchkjson // plain values; timestamps in range
			b.Queue(updateLatest, u.DroneID, point(l.Location), l.Timestamp.Time, boot, l.Seq, latest)
		}
	}
	return w.pool.SendBatch(ctx, &b).Close()
}

// Close stops the writer after writing what is pending, or when ctx ends,
// reporting the drones whose changes were not written.
func (w *DroneWriter) Close(ctx context.Context) error {
	w.once.Do(func() { close(w.closing) })
	if w.cancel != nil {
		select {
		case <-w.done:
		case <-ctx.Done():
			w.cancel()
			<-w.done
		}
		w.cancel()
	}
	if left := w.Stats().Pending; left > 0 {
		return errors.Join(fmt.Errorf("store: %d drones' row changes not written", left), context.Cause(ctx))
	}
	return nil
}
