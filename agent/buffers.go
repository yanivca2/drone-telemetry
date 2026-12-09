package agent

import (
	"encoding/json"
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

// logItem is a buffered log, already encoded as JSON, with its level for
// drop accounting.
type logItem struct {
	level string
	json  json.RawMessage
}

// frameItem is a buffered telemetry frame, already encoded as JSON, with its
// logs_dropped: if the frame is lost, that count passes to the next frame.
type frameItem struct {
	json        json.RawMessage
	logsDropped int64
}

func logItemSize(l logItem) int { return len(l.json) }
func frameSize(f frameItem) int { return len(f.json) }

// buffers are one drone's three rings: high-priority logs (ERROR, CRITICAL,
// UNKNOWN), low-priority logs (DEBUG, INFO, WARN) and telemetry frames.
// Memory stays bounded however long the server is away: under pressure DEBUG
// goes first, then the oldest INFO and WARN, and ERROR and CRITICAL are kept
// while the high ring has room.
//
// Items are stored encoded, so the shipper knows the size of what is waiting
// and a batch is built from the same bytes every time.
//
// Every drop is counted: logs per level, frames on their own. A drop is a
// DEBUG log refused because the low ring is more than lowDebugPct full, the
// oldest entry of a full ring overwritten by a new one before the shipper
// took it, or an item that cannot be encoded.
type buffers struct {
	high, low *ring[logItem]
	frames    *ring[frameItem]
	// refuseDebug refuses DEBUG logs while the low ring is more than lowDebugPct full.
	refuseDebug func(n, capacity uint64) bool
	// ready wakes the shipper when an item arrives; it holds at most one signal.
	ready chan struct{}

	mu              sync.Mutex
	logged          map[string]int64 // logs offered to the rings per level, since the agent started
	sent            map[string]int64 // logs the server took (2xx) per level
	dropped         map[string]int64 // logs per level, since the agent started
	framesDropped   int64
	highOverwritten int64 // high-priority logs overwritten since takeHighOverwritten
	sinceFrame      int64 // logs dropped since takeDroppedSinceFrame
}

func newBuffers(high, low, frames, lowDebugPct int) *buffers {
	return &buffers{
		high: newRing(high, logItemSize), low: newRing(low, logItemSize),
		frames: newRing(frames, frameSize),
		refuseDebug: func(n, capacity uint64) bool {
			return n*100 > capacity*uint64(lowDebugPct) //nolint:gosec // G115: checked to be 1–100.
		},
		ready:   make(chan struct{}, 1),
		logged:  make(map[string]int64),
		sent:    make(map[string]int64),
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
	b.mu.Lock()
	b.logged[l.Level]++
	b.mu.Unlock()
	data, err := json.Marshal(l)
	if err != nil { // a value JSON cannot hold, such as a NaN location
		b.countLog(l.Level, false)
		return false
	}
	r, refuse := b.low, func(uint64, uint64) bool { return false }
	if highPriority(l.Level) {
		r = b.high
	} else if l.Level == contract.LevelDebug {
		refuse = b.refuseDebug
	}
	stored, evicted, overwrote := r.push(logItem{l.Level, data}, refuse)
	switch {
	case !stored:
		b.countLog(l.Level, false)
	case overwrote:
		b.countLog(evicted.level, report && r == b.high)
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
	b.sinceFrame++
	if high {
		b.highOverwritten++
	}
}

// pushFrame stores f, overwriting the oldest frame if the ring is full, so the
// newest state always survives. A frame lost this way, or one that cannot be
// encoded, hands its logs_dropped on to the next frame.
func (b *buffers) pushFrame(f contract.TelemetryFrame) {
	lost := frameItem{logsDropped: f.LogsDropped}
	data, err := json.Marshal(f)
	overwrote := err != nil // a value JSON cannot hold, such as a NaN reading
	if !overwrote {
		_, lost, overwrote = b.frames.push(frameItem{data, f.LogsDropped}, nil)
		b.wake()
	}
	if overwrote {
		b.mu.Lock()
		b.framesDropped++
		b.sinceFrame += lost.logsDropped
		b.mu.Unlock()
	}
}

func (b *buffers) wake() {
	select {
	case b.ready <- struct{}{}:
	default: // a wake-up is already pending
	}
}

// pending returns the number of buffered items and their encoded size.
func (b *buffers) pending() (n, bytes int) {
	for _, r := range []interface{ len() (int, int) }{b.high, b.frames, b.low} {
		rn, rb := r.len()
		n, bytes = n+rn, bytes+rb
	}
	return n, bytes
}

// take peeks the next batch's items: the oldest high-priority logs, then
// frames, then low-priority logs, stopping at maxItems or at the first item
// that would take the items past maxBytes (counting a comma per item). The
// first item is always taken, however large, so one big item cannot stall
// the drone. commit removes the taken items from their rings.
func (b *buffers) take(maxItems, maxBytes int) taken {
	n, size, full := 0, 0, false
	fits := func(data []byte) bool {
		if full || n == maxItems || (n > 0 && size+len(data)+1 > maxBytes) {
			full = true
			return false
		}
		n, size = n+1, size+len(data)+1
		return true
	}
	fitsLog := func(l logItem) bool { return fits(l.json) }
	fitsFrame := func(f frameItem) bool { return fits(f.json) }

	high, highAt := b.high.peek(nil, maxItems, fitsLog)
	frameItems, framesAt := b.frames.peek(nil, maxItems, fitsFrame)
	low, lowAt := b.low.peek(nil, maxItems, fitsLog)
	frames := make([]json.RawMessage, len(frameItems))
	t := taken{frames: frames, logs: make([]json.RawMessage, 0, len(high)+len(low)), levels: make([]string, 0, len(high)+len(low))}
	for i, f := range frameItems {
		frames[i] = f.json
		t.logsDropped += f.logsDropped
	}
	for _, l := range append(high, low...) {
		t.logs, t.levels = append(t.logs, l.json), append(t.levels, l.level)
	}
	nh, nf, nl := uint64(len(high)), uint64(len(frames)), uint64(len(low))
	t.commit = func() {
		b.high.commit(highAt + nh)
		b.frames.commit(framesAt + nf)
		b.low.commit(lowAt + nl)
	}
	return t
}

// taken is the content of one batch, peeked from the rings.
type taken struct {
	logs, frames []json.RawMessage
	levels       []string // each log's level
	logsDropped  int64    // the frames' logs_dropped, summed
	commit       func()   // removes the items from their rings
}

// countSent records that the server took a batch's logs.
func (b *buffers) countSent(t taken) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, level := range t.levels {
		b.sent[level]++
	}
}

// LevelCount is what became of one level's logs since the agent started:
// every log is logged, then sent (the server answered 2xx), dropped, or still
// buffered.
type LevelCount struct {
	Logged  int64 `json:"logged"`
	Sent    int64 `json:"sent"`
	Dropped int64 `json:"dropped"`
}

// levelCounts returns each level's counts.
func (b *buffers) levelCounts() map[string]LevelCount {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]LevelCount, len(b.logged))
	for level, n := range b.logged {
		out[level] = LevelCount{Logged: n, Sent: b.sent[level], Dropped: b.dropped[level]}
	}
	return out
}

// countRejected counts the items of a batch the server refused as dropped;
// like a lost frame, a refused frame hands its logs_dropped on to the next.
func (b *buffers) countRejected(t taken) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, level := range t.levels {
		b.dropped[level]++
		b.sinceFrame++
	}
	b.framesDropped += int64(len(t.frames))
	b.sinceFrame += t.logsDropped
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

// takeDroppedSinceFrame returns how many logs were dropped since the last
// call, for a telemetry frame's logs_dropped.
func (b *buffers) takeDroppedSinceFrame() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.sinceFrame
	b.sinceFrame = 0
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
