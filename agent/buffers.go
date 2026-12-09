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
// UNKNOWN), low-priority logs (DEBUG, INFO, WARN) and telemetry frames, plus
// a reserved slot for the agent's report of overwritten high-priority logs.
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
// took it, an item that cannot be encoded, or an item of a batch the server
// rejected.
//
// mu is held across every push and every settled batch, so the counts, the
// rings' contents and the batch in flight always agree: see backlog.
type buffers struct {
	high, low *ring[logItem]
	frames    *ring[frameItem]
	// refuseDebug refuses DEBUG logs while the low ring is more than lowDebugPct full.
	refuseDebug func(n, capacity uint64) bool
	// ready wakes the shipper when an item arrives; it holds at most one signal.
	ready chan struct{}

	mu sync.Mutex
	// report is the overwrite report waiting to be sent, or in flight; it is
	// outside the high ring, so nothing can overwrite it, and goes first in
	// the next batch.
	report          *logItem
	inFlight        int              // items in the batch being posted
	logged          map[string]int64 // logs offered to the buffers per level, since the agent started
	sent            map[string]int64 // logs the server took (2xx) per level
	dropped         map[string]int64 // logs dropped per level, since the agent started
	framesDropped   int64
	highOverwritten int64 // high-priority logs overwritten and not yet reported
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
func (b *buffers) pushLog(l contract.LogEntry) bool {
	data, err := json.Marshal(l)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logged[l.Level]++
	if err != nil { // a value JSON cannot hold, such as a NaN location
		b.dropLocked(l.Level)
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
		b.dropLocked(l.Level)
	case overwrote:
		b.dropLocked(evicted.level)
		if r == b.high {
			b.highOverwritten++
		}
	}
	if stored {
		b.wake()
	}
	return stored
}

// dropLocked counts a dropped log, under mu.
func (b *buffers) dropLocked(level string) {
	b.dropped[level]++
	b.sinceFrame++
}

// takeOverwritesToReport returns how many high-priority logs were overwritten
// since the last report, and starts counting again, if no report is waiting
// or in flight; otherwise it returns 0 and keeps counting, so the next report
// covers them.
func (b *buffers) takeOverwritesToReport() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.report != nil {
		return 0
	}
	n := b.highOverwritten
	b.highOverwritten = 0
	return n
}

// putReport stores the agent's overwrite report in the reserved slot and
// reports whether it did; it does not while another report is there.
func (b *buffers) putReport(l contract.LogEntry) bool {
	data, err := json.Marshal(l)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.report != nil {
		return false
	}
	b.logged[l.Level]++
	if err != nil {
		b.dropLocked(l.Level)
		return false
	}
	b.report = &logItem{l.Level, data}
	b.wake()
	return true
}

// pushFrame stores f, overwriting the oldest frame if the ring is full, so the
// newest state always survives. A frame lost this way, or one that cannot be
// encoded, hands its logs_dropped on to the next frame.
func (b *buffers) pushFrame(f contract.TelemetryFrame) {
	lost := frameItem{logsDropped: f.LogsDropped}
	data, err := json.Marshal(f)
	b.mu.Lock()
	defer b.mu.Unlock()
	overwrote := err != nil // a value JSON cannot hold, such as a NaN reading
	if !overwrote {
		_, lost, overwrote = b.frames.push(frameItem{data, f.LogsDropped}, nil)
		b.wake()
	}
	if overwrote {
		b.framesDropped++
		b.sinceFrame += lost.logsDropped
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
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pendingLocked()
}

func (b *buffers) pendingLocked() (n, bytes int) {
	for _, r := range []interface{ len() (int, int) }{b.high, b.frames, b.low} {
		rn, rb := r.len()
		n, bytes = n+rn, bytes+rb
	}
	if b.report != nil {
		n, bytes = n+1, bytes+len(b.report.json)
	}
	return n, bytes
}

// take peeks the next batch's items: the overwrite report, if any, then the
// oldest high-priority logs, then frames, then low-priority logs, stopping at
// maxItems or at the first item that would take the items past maxBytes
// (counting a comma per item). The first item is always taken, however
// large, so one big item cannot stall the drone. settle ends the batch.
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

	b.mu.Lock()
	defer b.mu.Unlock()
	var t taken
	if b.report != nil && fits(b.report.json) { // always fits: it is first
		t.report = true
		t.logs, t.levels = append(t.logs, b.report.json), append(t.levels, b.report.level)
	}
	high, highAt := b.high.peek(nil, maxItems, fitsLog)
	frameItems, framesAt := b.frames.peek(nil, maxItems, fitsFrame)
	low, lowAt := b.low.peek(nil, maxItems, fitsLog)
	t.frames = make([]json.RawMessage, len(frameItems))
	for i, f := range frameItems {
		t.frames[i] = f.json
		t.logsDropped += f.logsDropped
	}
	for _, l := range append(high, low...) {
		t.logs, t.levels = append(t.logs, l.json), append(t.levels, l.level)
	}
	nh, nf, nl := uint64(len(high)), uint64(len(frameItems)), uint64(len(low))
	t.commit = func() {
		b.high.commit(highAt + nh)
		b.frames.commit(framesAt + nf)
		b.low.commit(lowAt + nl)
	}
	b.inFlight = len(t.logs) + len(t.frames)
	return t
}

// taken is the content of one batch, peeked from the buffers.
type taken struct {
	logs, frames []json.RawMessage
	levels       []string // each log's level
	report       bool     // the first log is the overwrite report
	logsDropped  int64    // the frames' logs_dropped, summed
	commit       func()   // removes the items from their rings; call under mu
}

// settle ends a batch the server answered: it counts its logs as sent if
// the server took them, or as dropped if it rejected them, and removes its
// items from the buffers, all at once. A rejected frame, like a lost one,
// hands its logs_dropped on to the next.
func (b *buffers) settle(t taken, accepted bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, level := range t.levels {
		if accepted {
			b.sent[level]++
		} else {
			b.dropLocked(level)
		}
	}
	if !accepted {
		b.framesDropped += int64(len(t.frames))
		b.sinceFrame += t.logsDropped
	}
	t.commit()
	if t.report {
		b.report = nil
	}
	b.inFlight = 0
}

// LevelCount is what became of one level's logs since the agent started:
// every log is logged, then sent (the server answered 2xx), dropped, or still
// buffered.
type LevelCount struct {
	Logged  int64 `json:"logged"`
	Sent    int64 `json:"sent"`
	Dropped int64 `json:"dropped"`
}

// Backlog is what an agent holds and what became of its logs, all taken at
// one moment. When InFlight is 0, a log counted as logged is in exactly one
// of sent, dropped or the buffers (BufferedHigh for ERROR and CRITICAL).
// While a batch is in flight, an entry of it that a full ring overwrote has
// left the buffers but is not yet sent or dropped: it is counted once the
// batch settles.
type Backlog struct {
	// Buffered is every log and frame in the buffers, those of the batch in
	// flight included unless a full ring overwrote them meanwhile;
	// BufferedHigh, the high-priority logs among them (the overwrite report
	// included).
	Buffered, BufferedHigh int
	// InFlight is the number of items in the batch being posted.
	InFlight int
	Levels   map[string]LevelCount
}

func (b *buffers) backlog() Backlog {
	b.mu.Lock()
	defer b.mu.Unlock()
	bl := Backlog{InFlight: b.inFlight, Levels: make(map[string]LevelCount, len(b.logged))}
	bl.Buffered, _ = b.pendingLocked()
	bl.BufferedHigh, _ = b.high.len()
	if b.report != nil {
		bl.BufferedHigh++
	}
	for level, n := range b.logged {
		bl.Levels[level] = LevelCount{Logged: n, Sent: b.sent[level], Dropped: b.dropped[level]}
	}
	return bl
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
