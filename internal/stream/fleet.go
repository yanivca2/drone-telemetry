package stream

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"drone-telemetry/internal/clock"
)

// Defaults for FleetConfig (central server design, "Streams": fleet).
const (
	DefaultDeltaInterval   = 250 * time.Millisecond
	DefaultSummaryInterval = time.Second
)

// FleetConfig configures a FleetFeed.
type FleetConfig struct {
	// DeltaInterval is how often the newest delta of each changed drone is
	// published (FLEET_DELTA_INTERVAL). Default 250 ms.
	DeltaInterval time.Duration
	// SummaryInterval is how often Summary's counts are published
	// (FLEET_SUMMARY_INTERVAL). Default 1 s.
	SummaryInterval time.Duration
	// Summary returns the fleet's counts; nil publishes none.
	Summary func() any
	Clock   clock.Clock
}

// FleetFeed publishes the fleet stream. It takes the shards' drone deltas,
// keeps only the newest of each drone, and publishes those every
// DeltaInterval, so a client gets at most one delta per drone per interval
// however often the drone changes: as one batch event to subscriptions that
// take every drone, as single deltas to those for one drone. Every SummaryInterval it publishes the
// fleet's counts. Everything else passes straight to the broker.
type FleetFeed struct {
	b   *Broker
	cfg FleetConfig

	mu      sync.Mutex
	pending map[string]any // drone ID → newest delta since the last flush
}

// NewFleetFeed returns a feed publishing to b; call Run.
func NewFleetFeed(b *Broker, cfg FleetConfig) *FleetFeed {
	if cfg.DeltaInterval <= 0 {
		cfg.DeltaInterval = DefaultDeltaInterval
	}
	if cfg.SummaryInterval <= 0 {
		cfg.SummaryInterval = DefaultSummaryInterval
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	return &FleetFeed{b: b, cfg: cfg, pending: make(map[string]any)}
}

// Publish takes the shards' output without blocking. Fleet data that names
// its drone (Filterable) waits for the next flush, replacing that drone's
// earlier delta; anything else goes to the broker at once.
func (f *FleetFeed) Publish(stream string, data any) {
	if stream == StreamFleet {
		if fd, ok := data.(Filterable); ok {
			if id, _, _ := fd.FilterFields(); id != "" {
				f.mu.Lock()
				f.pending[id] = data
				f.mu.Unlock()
				return
			}
		}
	}
	f.b.Publish(stream, data)
}

// Run publishes deltas and summaries until ctx ends, then flushes the
// deltas still pending.
func (f *FleetFeed) Run(ctx context.Context) {
	deltas := f.cfg.Clock.NewTicker(f.cfg.DeltaInterval)
	defer deltas.Stop()
	summaries := f.cfg.Clock.NewTicker(f.cfg.SummaryInterval)
	defer summaries.Stop()
	for {
		select {
		case <-ctx.Done():
			f.flush()
			return
		case <-deltas.C():
			f.flush()
		case <-summaries.C():
			if f.cfg.Summary != nil {
				f.b.Publish(StreamFleet, f.cfg.Summary())
			}
		}
	}
}

// KindDrones marks a flush's deltas, as one fleet event for the
// subscriptions that take every drone.
const KindDrones = "drones"

// DroneBatch is one flush's deltas, in drone order.
type DroneBatch struct {
	Kind   string `json:"kind"` // KindDrones
	Drones []any  `json:"drones"`
}

// flush publishes the pending deltas: to subscriptions that take every drone
// as one event, however many drones changed, so a whole-fleet tick costs a
// client one buffer slot; to a subscription for one drone, that drone's
// delta alone.
func (f *FleetFeed) flush() {
	f.mu.Lock()
	pending := f.pending
	f.pending = make(map[string]any, len(pending))
	f.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(pending))
	batch := DroneBatch{Kind: KindDrones, Drones: make([]any, 0, len(ids))}
	for _, id := range ids {
		batch.Drones = append(batch.Drones, pending[id])
		f.b.publishTo(StreamFleet, []string{id}, "", "", pending[id])
	}
	f.b.publishTo(StreamFleet, []string{""}, "", "", batch)
}
