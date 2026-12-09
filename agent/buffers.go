package agent

import (
	"maps"
	"sync"

	"drone-telemetry/internal/contract"
)

// Ring defaults (RING_HIGH, RING_LOW, RING_TELEMETRY, RING_LOW_DEBUG_PCT).
const (
	DefaultRingHigh        = 50000
	DefaultRingLow         = 10000
	DefaultRingTelemetry   = 600 // 10 minutes at 1 Hz
	DefaultRingLowDebugPct = 80
)

// buffers are one drone's three rings: high-priority logs (ERROR, CRITICAL,
// UNKNOWN), low-priority logs (DEBUG, INFO, WARN) and telemetry frames.
// Memory stays bounded however long the server is away: under pressure DEBUG
// goes first, then the oldest INFO and WARN, and ERROR and CRITICAL are kept
// while the high ring has room.
//
// Every drop is counted: logs per level, frames on their own. A drop is a
// DEBUG log refused because the low ring is more than lowDebugPct full, or
// the oldest entry of a full ring overwritten by a new one before the shipper
// took it.
type buffers struct {
	high, low *ring[contract.LogEntry]
	frames    *ring[contract.TelemetryFrame]
	// refuseDebug refuses DEBUG logs while the low ring is more than lowDebugPct full.
	refuseDebug func(n, capacity uint64) bool
	// ready wakes the shipper when an item arrives; it holds at most one signal.
	ready chan struct{}

	mu              sync.Mutex
	dropped         map[string]int64 // logs per level
	framesDropped   int64
	highOverwritten int64 // high-priority logs overwritten since takeHighOverwritten
}

func newBuffers(high, low, frames, lowDebugPct int) *buffers {
	return &buffers{
		high: newRing[contract.LogEntry](high), low: newRing[contract.LogEntry](low),
		frames: newRing[contract.TelemetryFrame](frames),
		refuseDebug: func(n, capacity uint64) bool {
			return n*100 > capacity*uint64(lowDebugPct) //nolint:gosec // G115: checked to be 1–100.
		},
		ready:   make(chan struct{}, 1),
		dropped: make(map[string]int64),
	}
}

// highPriority says whether a log of this level goes to the high ring. A
// level the agent doesn't know is treated as important, like UNKNOWN.
func highPriority(level string) bool {
	switch level {
	case contract.LevelDebug, contract.LevelInfo, contract.LevelWarn:
		return false
	}
	return true
}

// pushLog stores l in its ring and reports whether it was stored; only a
// DEBUG log in a nearly full low ring is refused.
func (b *buffers) pushLog(l contract.LogEntry) bool { return b.push(l, true) }

// pushReport stores the agent's report of overwritten high-priority logs.
// What it overwrites is counted as dropped but not reported again, so a full
// ring does not keep reporting the reports' own overwrites.
func (b *buffers) pushReport(l contract.LogEntry) bool { return b.push(l, false) }

func (b *buffers) push(l contract.LogEntry, report bool) bool {
	r, refuse := b.low, func(uint64, uint64) bool { return false }
	if highPriority(l.Level) {
		r = b.high
	} else if l.Level == contract.LevelDebug {
		refuse = b.refuseDebug
	}
	stored, evicted, overwrote := r.push(l, refuse)
	switch {
	case !stored:
		b.countLog(l.Level, false)
	case overwrote:
		b.countLog(evicted.Level, report && r == b.high)
	}
	if stored {
		b.wake()
	}
	return stored
}

func (b *buffers) countLog(level string, high bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dropped[level]++
	if high {
		b.highOverwritten++
	}
}

// pushFrame stores f, overwriting the oldest frame if the ring is full, so the
// newest state always survives.
func (b *buffers) pushFrame(f contract.TelemetryFrame) {
	if _, _, overwrote := b.frames.push(f, nil); overwrote {
		b.mu.Lock()
		b.framesDropped++
		b.mu.Unlock()
	}
	b.wake()
}

func (b *buffers) wake() {
	select {
	case b.ready <- struct{}{}:
	default: // a wake-up is already pending
	}
}

// droppedLogs returns the logs dropped so far, per level.
func (b *buffers) droppedLogs() map[string]int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.dropped)
}

// droppedTotal returns every log and frame dropped so far.
func (b *buffers) droppedTotal() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.framesDropped
	for _, c := range b.dropped {
		n += c
	}
	return n
}

// takeHighOverwritten returns how many high-priority logs were overwritten
// since the last call.
func (b *buffers) takeHighOverwritten() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.highOverwritten
	b.highOverwritten = 0
	return n
}
