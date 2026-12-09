package agent

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/internal/contract"
)

var allLevels = []string{
	contract.LevelDebug, contract.LevelInfo, contract.LevelWarn,
	contract.LevelError, contract.LevelCritical, contract.LevelUnknown,
}

// modelRing is the obvious slice-based queue the rings are checked against.
type modelRing struct {
	cap    int
	items  []contract.LogEntry
	pos    []uint64 // absolute position of each item
	next   uint64
	peeked uint64 // position after the last entry peeked
}

// push returns the entry it overwrote, and whether that entry had been
// peeked (so it is in flight, not lost).
func (m *modelRing) push(l contract.LogEntry) (evicted *contract.LogEntry, inFlight bool) {
	if len(m.items) == m.cap {
		e := m.items[0]
		evicted, inFlight = &e, m.pos[0] < m.peeked
		m.items, m.pos = m.items[1:], m.pos[1:]
	}
	m.items, m.pos = append(m.items, l), append(m.pos, m.next)
	m.next++
	return evicted, inFlight
}

func (m *modelRing) commit(upTo uint64) []contract.LogEntry {
	var removed []contract.LogEntry
	for len(m.pos) > 0 && m.pos[0] < upTo {
		removed = append(removed, m.items[0])
		m.items, m.pos = m.items[1:], m.pos[1:]
	}
	return removed
}

// Any mix of pushes, peeks and commits (with pushes between a peek and its
// commit) keeps the rings equal to the model, drops only what the rules say,
// and every log pushed is either still buffered, committed, overwritten in
// flight (peeked, so already in a send) or counted as dropped, per level. No
// ERROR, CRITICAL or UNKNOWN is dropped while the high ring has room.
func TestBuffersFollowTheDropRules(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		highCap, lowCap := rapid.IntRange(1, 12).Draw(t, "high"), rapid.IntRange(1, 12).Draw(t, "low")
		pct := rapid.IntRange(1, 100).Draw(t, "pct")
		b := newBuffers(highCap, lowCap, 1, pct)
		models := map[*ring[logItem]]*modelRing{b.high: {cap: highCap}, b.low: {cap: lowCap}}
		pushed, committed, dropped, inFlight := map[string]int64{}, map[string]int64{}, map[string]int64{}, map[string]int64{}
		type peeked struct {
			r  *ring[logItem]
			at uint64
			n  int
		}
		var pending []peeked
		var highOverwrites int64

		for i := range rapid.IntRange(0, 200).Draw(t, "steps") {
			switch rapid.IntRange(0, 3).Draw(t, "op") {
			case 0, 1: // push, twice as often as the rest
				level := rapid.SampledFrom(allLevels).Draw(t, "level")
				l := contract.LogEntry{Level: level, Message: strconv.Itoa(i)}
				r := b.low
				if highPriority(level) {
					r = b.high
				}
				m := models[r]
				refuse := level == contract.LevelDebug && len(m.items)*100 > pct*lowCap
				room := len(m.items) < m.cap
				if stored := b.pushLog(l); stored == refuse {
					t.Fatalf("push %d (%s) stored=%v with %d of %d in the ring", i, level, stored, len(m.items), m.cap)
				}
				pushed[level]++
				switch {
				case refuse:
					dropped[level]++
				default:
					switch e, peeked := m.push(l); {
					case e == nil:
					case peeked:
						inFlight[e.Level]++
					default:
						if room {
							t.Fatal("model overwrote with room left")
						}
						dropped[e.Level]++
						if r == b.high {
							highOverwrites++
						}
					}
				}
			case 2: // peek some entries of one ring
				r := rapid.SampledFrom([]*ring[logItem]{b.high, b.low}).Draw(t, "peek ring")
				limit := rapid.IntRange(0, 12).Draw(t, "limit")
				peekedItems, at := r.peek(nil, limit, nil)
				got := decodeItems(t, peekedItems)
				m := models[r]
				want := m.items[:min(limit, len(m.items))]
				if len(want) > 0 {
					m.peeked = max(m.peeked, m.pos[len(want)-1]+1)
				}
				if len(got) != len(want) || (len(m.pos) > 0 && at != m.pos[0]) {
					t.Fatalf("peek %d = %d entries at %d; model has %d at %v", limit, len(got), at, len(want), m.pos)
				}
				for j := range got {
					if got[j] != want[j] {
						t.Fatalf("peek entry %d = %+v, want %+v", j, got[j], want[j])
					}
				}
				pending = append(pending, peeked{r, at, rapid.IntRange(0, len(got)).Draw(t, "send")})
			case 3: // commit the oldest outstanding peek
				if len(pending) == 0 {
					continue
				}
				p := pending[0]
				pending = pending[1:]
				p.r.commit(p.at + uint64(p.n))                             //nolint:gosec // n >= 0
				for _, l := range models[p.r].commit(p.at + uint64(p.n)) { //nolint:gosec // n >= 0
					committed[l.Level]++
				}
			}
			for r, m := range models {
				if r.count() != len(m.items) {
					t.Fatalf("step %d: ring holds %d, model %d", i, r.count(), len(m.items))
				}
			}
			for _, level := range []string{contract.LevelError, contract.LevelCritical, contract.LevelUnknown} {
				if got := b.droppedLogs()[level]; got != dropped[level] {
					t.Fatalf("step %d: %d %s dropped, want %d", i, got, level, dropped[level])
				}
			}
		}

		got := b.droppedLogs()
		for _, level := range allLevels {
			if got[level] != dropped[level] {
				t.Fatalf("%s dropped = %d, want %d", level, got[level], dropped[level])
			}
			buffered := int64(0)
			for _, m := range models {
				for _, l := range m.items { //nolint:gocritic // small test entries
					if l.Level == level {
						buffered++
					}
				}
			}
			if pushed[level] != buffered+committed[level]+inFlight[level]+got[level] {
				t.Fatalf("%s: pushed %d != buffered %d + committed %d + in flight %d + dropped %d",
					level, pushed[level], buffered, committed[level], inFlight[level], got[level])
			}
		}
		if n := b.takeOverwritesToReport(); n != highOverwrites || b.takeOverwritesToReport() != 0 {
			t.Fatalf("high overwrites = %d, want %d once", n, highOverwrites)
		}
	})
}

// While the high ring has room, no ERROR or CRITICAL is dropped, however much
// low-priority traffic surrounds it.
func TestNoImportantLogIsDroppedWhileThereIsRoom(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		highCap := rapid.IntRange(1, 50).Draw(t, "high")
		b := newBuffers(highCap, rapid.IntRange(1, 20).Draw(t, "low"), 1, DefaultRingLowDebugPct)
		important := 0
		for important < highCap {
			level := rapid.SampledFrom(allLevels).Draw(t, "level")
			if highPriority(level) {
				important++
			}
			b.pushLog(contract.LogEntry{Level: level})
		}
		got := b.droppedLogs()
		for _, level := range []string{contract.LevelError, contract.LevelCritical, contract.LevelUnknown} {
			if got[level] != 0 {
				t.Fatalf("%d %s dropped with room in the high ring", got[level], level)
			}
		}
		if b.high.count() != highCap {
			t.Fatalf("high ring holds %d, want %d", b.high.count(), highCap)
		}
	})
}

func TestLowRingRefusesDebugAboveItsThreshold(t *testing.T) {
	b := newBuffers(1, 10, 1, 80)
	for range 9 { // the ninth enters at exactly 80%
		if !b.pushLog(contract.LogEntry{Level: contract.LevelDebug}) {
			t.Fatal("DEBUG refused at or below 80%")
		}
	}
	if b.pushLog(contract.LogEntry{Level: contract.LevelDebug}) {
		t.Fatal("DEBUG stored at 90%")
	}
	for range 3 { // INFO and WARN still enter, overwriting the oldest two at 100%
		if !b.pushLog(contract.LogEntry{Level: contract.LevelInfo}) {
			t.Fatal("INFO refused")
		}
	}
	if got := b.droppedLogs(); got[contract.LevelDebug] != 3 || len(got) != 1 {
		t.Fatalf("dropped = %v; want 1 DEBUG refused and 2 overwritten", got)
	}
	if b.takeOverwritesToReport() != 0 {
		t.Fatal("low-ring drops counted as high overwrites")
	}
}

func TestTelemetryRingKeepsTheNewestFrames(t *testing.T) {
	b := newBuffers(1, 1, 3, 80)
	for i := range 5 {
		b.pushFrame(contract.TelemetryFrame{Seq: int64(i)})
	}
	raw, at := b.frames.peek(nil, 10, nil)
	frames := decodeFrames(t, raw)
	if len(frames) != 3 || frames[0].Seq != 2 || frames[2].Seq != 4 || at != 2 {
		t.Fatalf("frames %+v at %d; want seq 2–4 at 2", frames, at)
	}
	if b.droppedTotal() != 2 || len(b.droppedLogs()) != 0 {
		t.Fatalf("dropped total %d, logs %v; want 2 frames", b.droppedTotal(), b.droppedLogs())
	}
}

// A commit after the producer overwrote some peeked entries removes only
// entries up to the peeked ones, never newer entries.
func TestCommitAfterOverwriteKeepsNewerEntries(t *testing.T) {
	r := newRing[int](3, nil)
	for i := range 3 {
		r.push(i, nil)
	}
	peeked, at := r.peek(nil, 2, nil) // 0, 1
	r.push(3, nil)                    // overwrites 0
	r.push(4, nil)                    // overwrites 1
	r.commit(at + uint64(len(peeked)))
	if got, _ := r.peek(nil, 10, nil); len(got) != 3 || got[0] != 2 || got[2] != 4 {
		t.Fatalf("after commit: %v, want [2 3 4]", got)
	}
	r.commit(100) // past the end: removes everything there is
	if r.count() != 0 {
		t.Fatalf("len = %d after committing everything", r.count())
	}
	r.push(5, nil)
	if got, at := r.peek(nil, 1, nil); len(got) != 1 || got[0] != 5 || at != 5 {
		t.Fatalf("peek after reuse = %v at %d", got, at)
	}
}

// Overwriting an entry the shipper has peeked is not a drop: the entry is
// already in a send.
func TestOverwritingAPeekedEntryIsNotADrop(t *testing.T) {
	b := newBuffers(2, 1, 1, 80)
	b.pushLog(contract.LogEntry{Level: contract.LevelError, Message: "a"})
	b.pushLog(contract.LogEntry{Level: contract.LevelError, Message: "b"})
	if got, _ := b.high.peek(nil, 1, nil); len(got) != 1 || decodeItems(t, got)[0].Message != "a" {
		t.Fatalf("peek = %+v", got)
	}
	b.pushLog(contract.LogEntry{Level: contract.LevelError, Message: "c"}) // overwrites the peeked "a"
	if b.droppedTotal() != 0 || b.takeOverwritesToReport() != 0 {
		t.Fatalf("in-flight overwrite counted: %v", b.droppedLogs())
	}
	b.pushLog(contract.LogEntry{Level: contract.LevelError, Message: "d"}) // overwrites "b", never peeked
	if got := b.droppedLogs(); got[contract.LevelError] != 1 || b.takeOverwritesToReport() != 1 {
		t.Fatalf("dropped = %v; want the unpeeked ERROR", got)
	}
}

// One producer and one consumer at once: the consumer receives entries in
// order, the newest entry always survives, and every entry is received or
// overwritten; go test -race checks the locking.
func TestRingWithConcurrentProducerAndConsumer(t *testing.T) {
	const total = 20000
	r := newRing[int](64, nil)
	var overwritten int
	produced := make(chan struct{})
	go func() {
		defer close(produced)
		for i := range total {
			if _, _, over := r.push(i, nil); over {
				overwritten++
			}
		}
	}()
	var received []int
	for finished := false; ; {
		select {
		case <-produced:
			finished = true
		default:
		}
		batch, at := r.peek(nil, 16, nil)
		received = append(received, batch...)
		r.commit(at + uint64(len(batch)))
		if finished && r.count() == 0 {
			break
		}
	}
	for i := 1; i < len(received); i++ {
		if received[i] <= received[i-1] {
			t.Fatalf("received %d after %d", received[i], received[i-1])
		}
	}
	if received[len(received)-1] != total-1 || len(received)+overwritten < total {
		t.Fatalf("received %d entries ending at %d, %d overwritten, of %d", len(received), received[len(received)-1], overwritten, total)
	}
}

// count returns the number of entries.
func (r *ring[T]) count() int {
	n, _ := r.len()
	return n
}

// decodeItems decodes buffered logs.
func decodeItems(t interface {
	Helper()
	Fatalf(string, ...any)
}, items []logItem) []contract.LogEntry {
	t.Helper()
	out := make([]contract.LogEntry, len(items))
	for i, l := range items {
		if err := json.Unmarshal(l.json, &out[i]); err != nil {
			t.Fatalf("buffered log %d: %v", i, err)
		}
		if out[i].Level != l.level {
			t.Fatalf("buffered log %d has level %s, item says %s", i, out[i].Level, l.level)
		}
	}
	return out
}

// decodeFrames decodes buffered frames.
func decodeFrames(t interface {
	Helper()
	Fatalf(string, ...any)
}, raw []frameItem) []contract.TelemetryFrame {
	t.Helper()
	out := make([]contract.TelemetryFrame, len(raw))
	for i, f := range raw {
		if err := json.Unmarshal(f.json, &out[i]); err != nil {
			t.Fatalf("buffered frame %d: %v", i, err)
		}
	}
	return out
}

// items returns every entry without marking it peeked.
func (r *ring[T]) items() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []T
	for p := r.start; p < r.end; p++ {
		out = append(out, r.buf[p%r.cap])
	}
	return out
}

// An item JSON cannot encode is dropped and counted, not buffered.
func TestUnencodableItemsAreCountedAsDropped(t *testing.T) {
	b := newBuffers(1, 1, 1, 80)
	tooFar := contract.NewTimestamp(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)) // past RFC 3339
	if b.pushLog(contract.LogEntry{Level: contract.LevelError, Timestamp: tooFar}) {
		t.Fatal("unencodable log stored")
	}
	b.pushFrame(contract.TelemetryFrame{Timestamp: tooFar})
	if n, _ := b.pending(); n != 0 || b.droppedTotal() != 2 || b.droppedLogs()[contract.LevelError] != 1 {
		t.Fatalf("pending %d, dropped %d %v", n, b.droppedTotal(), b.droppedLogs())
	}
	if b.takeOverwritesToReport() != 0 || b.takeDroppedSinceFrame() != 1 || b.takeDroppedSinceFrame() != 0 {
		t.Fatal("unencodable log miscounted")
	}
}

// A frame that is overwritten, or cannot be encoded, passes its logs_dropped
// on to the next frame, so the frames delivered still add up.
func TestALostFrameHandsItsLogsDroppedOn(t *testing.T) {
	b := newBuffers(1, 1, 1, 80)
	b.pushFrame(contract.TelemetryFrame{Seq: 0, LogsDropped: 3})
	b.pushFrame(contract.TelemetryFrame{Seq: 1, LogsDropped: 4}) // overwrites frame 0
	tooFar := contract.NewTimestamp(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
	b.pushFrame(contract.TelemetryFrame{Seq: 2, Timestamp: tooFar, LogsDropped: 5}) // cannot be encoded
	if got := b.takeDroppedSinceFrame(); got != 8 {
		t.Fatalf("passed on %d, want 3 + 5", got)
	}
	if b.droppedTotal() != 2 {
		t.Fatalf("frames dropped = %d, want 2", b.droppedTotal())
	}
}

// The report slot holds one report; one that cannot be encoded is dropped.
func TestReportSlotHoldsOneReport(t *testing.T) {
	b := newBuffers(1, 1, 1, 80)
	tooFar := contract.NewTimestamp(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
	if b.putReport(contract.LogEntry{Level: contract.LevelCritical, Timestamp: tooFar}) {
		t.Fatal("unencodable report stored")
	}
	if !b.putReport(contract.LogEntry{Level: contract.LevelCritical, Message: "first"}) ||
		b.putReport(contract.LogEntry{Level: contract.LevelCritical, Message: "second"}) {
		t.Fatal("the slot should take the first report only")
	}
	bl := b.backlog()
	if c := bl.Levels[contract.LevelCritical]; c.Logged != 2 || c.Dropped != 1 || bl.BufferedHigh != 1 || bl.Buffered != 1 {
		t.Fatalf("backlog = %+v", bl)
	}
}
