package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// A batch is the longest prefix of high-priority logs, then frames, then
// low-priority logs that fits maxItems and maxBytes (at least one item), and
// committing it removes exactly those items.
func TestTakeFillsInPriorityOrderWithinTheLimits(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		b := newBuffers(100, 100, 100, 100)
		var order []string // every buffered item's JSON, in fill order
		var highs, lows []string
		msg := rapid.StringMatching(`[a-z]{0,40}`)
		for range rapid.IntRange(0, 30).Draw(t, "high") {
			l := contract.LogEntry{Level: contract.LevelError, Message: msg.Draw(t, "msg")}
			b.pushLog(l)
			data, _ := json.Marshal(l)
			highs = append(highs, string(data))
		}
		for i := range rapid.IntRange(0, 30).Draw(t, "frames") {
			f := contract.TelemetryFrame{Seq: int64(i), Status: msg.Draw(t, "status")}
			b.pushFrame(f)
			data, _ := json.Marshal(f)
			order = append(order, string(data))
		}
		for range rapid.IntRange(0, 30).Draw(t, "low") {
			l := contract.LogEntry{Level: contract.LevelInfo, Message: msg.Draw(t, "msg")}
			b.pushLog(l)
			data, _ := json.Marshal(l)
			lows = append(lows, string(data))
		}
		order = append(append(highs, order...), lows...)
		maxItems := rapid.IntRange(1, 100).Draw(t, "max items")
		maxBytes := rapid.IntRange(1, 4000).Draw(t, "max bytes")

		tk := b.take(maxItems, maxBytes)
		logs, frames, commit := tk.logs, tk.frames, tk.commit
		// Rebuild the batch in fill order: high logs, frames, low logs.
		nHigh := min(len(logs), len(highs))
		var got []string
		for _, l := range logs[:nHigh] {
			got = append(got, string(l))
		}
		for _, f := range frames {
			got = append(got, string(f))
		}
		for _, l := range logs[nHigh:] {
			got = append(got, string(l))
		}
		size := 0
		for i, item := range got {
			if item != order[i] {
				t.Fatalf("item %d = %s, want %s", i, item, order[i])
			}
			size += len(item) + 1
		}
		if len(got) > maxItems || (len(got) > 1 && size > maxBytes) {
			t.Fatalf("%d items, %d bytes; limits %d, %d", len(got), size, maxItems, maxBytes)
		}
		if len(got) < len(order) && len(got) < maxItems && (len(got) == 0 || size+len(order[len(got)])+1 <= maxBytes) {
			t.Fatalf("stopped after %d items, %d bytes, though the next fits (limits %d, %d)", len(got), size, maxItems, maxBytes)
		}
		commit()
		if n, bytes := b.pending(); n != len(order)-len(got) || (n == 0) != (bytes == 0) {
			t.Fatalf("after commit: %d items, %d bytes pending; want %d items", n, bytes, len(order)-len(got))
		}
	})
}

// shipperRig runs an agent whose kernel source never delivers, so the test
// feeds the buffers directly.
type shipperRig struct {
	agent  *Agent
	server *ingestServer
	clock  *testutil.FakeClock
	stop   func()       // stops the agent and waits for Run; later calls do nothing
	idle   atomic.Int64 // items waiting when the shipper last chose to wait
}

func startShipper(t *testing.T, mutate func(*Config)) *shipperRig {
	t.Helper()
	rig := &shipperRig{server: newIngestServer(t), clock: testutil.NewFakeClock(time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC))}
	cfg := Config{
		DroneID: "drn-0001", ServerURL: rig.server.url, TelemetryInterval: time.Hour, RequestTimeout: 5 * time.Second,
		Clock: rig.clock, Logger: slog.New(slog.DiscardHandler), Sensors: idleSensors,
		KernelSource: func(ctx context.Context) (io.ReadCloser, error) {
			r, w := io.Pipe()
			context.AfterFunc(ctx, func() { _ = w.Close() })
			return r, nil
		},
	}
	mutate(&cfg)
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rig.agent = a
	a.onShipperIdle = func(n int) { rig.idle.Store(int64(n)) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	var once sync.Once
	rig.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run = %v", err)
			}
		})
	}
	t.Cleanup(rig.stop)
	return rig
}

func (r *shipperRig) log(level, msg string) {
	e := &Event{Level: level, Timestamp: r.clock.Now()}
	e.msgLen = copy(e.msg[:], msg)
	r.agent.enqueueLog(e)
}

// sizes returns the number of items in each batch received so far.
func (r *shipperRig) sizes() []int {
	var out []int
	for _, b := range r.server.received() {
		out = append(out, len(b.Logs)+len(b.Telemetry))
	}
	return out
}

// expectBatches waits until the server has the batches in want (their sizes)
// and the shipper has chosen to wait with pending items left, then checks
// that no other batch came.
func (r *shipperRig) expectBatches(t *testing.T, pending int, want ...int) {
	t.Helper()
	testutil.Eventually(t, 2*time.Second, func() bool {
		return len(r.sizes()) >= len(want) && r.idle.Load() == int64(pending)
	})
	if got := r.sizes(); !slices.Equal(got, want) {
		t.Fatalf("batch sizes = %v, want %v", got, want)
	}
}

func TestShipperFlushesAtMaxItems(t *testing.T) {
	r := startShipper(t, func(c *Config) { c.BatchMaxItems, c.BatchMaxWait = 3, time.Hour })
	r.log(contract.LevelInfo, "first") // after a quiet spell, the first item goes at once
	r.expectBatches(t, 0, 1)
	r.log(contract.LevelInfo, "a")
	r.log(contract.LevelInfo, "b")
	r.expectBatches(t, 2, 1) // two waiting: below every limit
	r.log(contract.LevelInfo, "c")
	r.expectBatches(t, 0, 1, 3)
	if b := r.server.received()[1]; b.BatchSeq != 1 || b.Logs[0].Message != "a" || b.Logs[2].Message != "c" {
		t.Fatalf("second batch = %+v", b)
	}
}

func TestShipperFlushesAtMaxBytes(t *testing.T) {
	long := strings.Repeat("m", 100)
	loc := idleSensors.Location
	one, err := json.Marshal(contract.LogEntry{ // as the agent encodes logs seq 1–4
		Seq: 1, Source: contract.SourceKernel, Level: contract.LevelInfo, Message: long,
		Timestamp: contract.NewTimestamp(time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)), Location: &loc, FirmwareVer: firmwareVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := startShipper(t, func(c *Config) {
		c.BatchMaxWait = time.Hour
		c.BatchMaxBytes = envelopeSize("drn-0001", strings.Repeat("x", 36), testHome) + 3*(len(one)+1) // exactly three logs
	})
	r.log(contract.LevelInfo, "first")
	r.expectBatches(t, 0, 1)
	for range 3 {
		r.log(contract.LevelInfo, long)
	}
	r.expectBatches(t, 3, 1) // three logs fit
	r.log(contract.LevelInfo, long)
	r.expectBatches(t, 1, 1, 3) // the fourth passes the limit: the three that fit go, it waits
}

func TestShipperSendsAnItemLargerThanMaxBytesOnItsOwn(t *testing.T) {
	r := startShipper(t, func(c *Config) { c.BatchMaxBytes, c.BatchMaxWait = 1, time.Hour })
	r.log(contract.LevelInfo, "first")
	r.log(contract.LevelInfo, "second")
	r.expectBatches(t, 0, 1, 1)
}

func TestShipperFlushesAfterMaxWait(t *testing.T) {
	r := startShipper(t, func(c *Config) { c.BatchMaxWait = time.Second })
	r.log(contract.LevelInfo, "first")
	r.expectBatches(t, 0, 1)
	r.log(contract.LevelInfo, "a")
	r.log(contract.LevelWarn, "b")
	r.expectBatches(t, 2, 1) // the flush timer is armed
	r.clock.Advance(999 * time.Millisecond)
	r.expectBatches(t, 2, 1)
	r.clock.Advance(time.Millisecond)
	r.expectBatches(t, 0, 1, 2)
	// A quiet second later, the next item goes at once again.
	r.clock.Advance(time.Second)
	r.log(contract.LevelInfo, "later")
	r.expectBatches(t, 0, 1, 2, 1)
}

// Batches carry the drop totals per level, and frames the logs dropped since
// the previous frame.
func TestBatchesCarryDropCounts(t *testing.T) {
	r := startShipper(t, func(c *Config) {
		c.TelemetryInterval, c.BatchMaxWait = time.Second, time.Hour
		c.BatchMaxItems, c.RingLow, c.RingLowDebugPct = 1, 1, 1
	})
	r.log(contract.LevelInfo, "kept")
	r.expectBatches(t, 0, 1)
	if b := r.server.received()[0]; b.Dropped != nil {
		t.Fatalf("dropped = %v before any drop", b.Dropped)
	}
	// Hold the server so the low ring fills: the INFO waits, two DEBUGs are refused.
	r.server.hold()
	r.log(contract.LevelInfo, "held")
	r.server.waitHeld(t)
	r.log(contract.LevelInfo, "waiting")
	r.log(contract.LevelDebug, "refused 1")
	r.log(contract.LevelDebug, "refused 2")
	r.clock.WaitForWaiters(t, 1, 2*time.Second)
	r.clock.Advance(time.Second) // a frame, with the two drops
	r.server.release()
	testutil.Eventually(t, 2*time.Second, func() bool { return len(r.server.received()) == 4 })
	got := r.server.received()
	var frame contract.TelemetryFrame
	for _, b := range got[2:] {
		if len(b.Telemetry) == 1 {
			frame = b.Telemetry[0]
		}
		if b.Dropped[contract.LevelDebug] != 2 || len(b.Dropped) != 1 {
			t.Fatalf("batch %d dropped = %v; want DEBUG 2", b.BatchSeq, b.Dropped)
		}
	}
	if frame.LogsDropped != 2 {
		t.Fatalf("frame = %+v; want logs_dropped 2", frame)
	}
}

// Stopping the agent during a post ends Run at once and leaves the batch's
// items in the buffers.
func TestStoppingDuringAPostLeavesTheItemsBuffered(t *testing.T) {
	r := startShipper(t, func(*Config) {})
	r.server.hold()
	r.log(contract.LevelError, "in flight")
	r.server.waitHeld(t)
	r.stop()
	r.server.release()
	if n, _ := r.agent.bufs.pending(); n != 1 || r.agent.LogsSent() != 0 {
		t.Fatalf("%d items pending, %d sent; want the log still buffered", n, r.agent.LogsSent())
	}
}

// However full, a batch with the largest batch_seq and drop counts stays
// within BatchMaxBytes, unless it is a single item larger than that.
func TestAFullBatchStaysWithinMaxBytes(t *testing.T) {
	const droneID, bootID = "drn-0001", "5f1c9a3e-7b2d-4c1a-9e8f-0d6b5a4c3b21"
	rapid.Check(t, func(t *rapid.T) {
		b := newBuffers(200, 200, 200, 100)
		for range rapid.IntRange(1, 200).Draw(t, "logs") {
			level := rapid.SampledFrom(allLevels).Draw(t, "level")
			b.pushLog(contract.LogEntry{Level: level, Message: rapid.StringMatching(`[ -~]{0,200}`).Draw(t, "msg")})
		}
		for i := range rapid.IntRange(0, 50).Draw(t, "frames") {
			b.pushFrame(contract.TelemetryFrame{Seq: int64(i), Status: contract.StatusFlying, LogsDropped: math.MaxInt64})
		}
		maxBytes := rapid.IntRange(1, 30000).Draw(t, "max bytes")
		tk := b.take(DefaultBatchMaxItems, max(1, maxBytes-envelopeSize(droneID, bootID, testHome)))
		logs, frames := tk.logs, tk.frames
		dropped := map[string]int64{}
		for _, level := range allLevels {
			dropped[level] = math.MaxInt64
		}
		body, err := json.Marshal(wireBatch{
			V: contract.Version, DroneID: droneID, BootID: bootID, BatchSeq: math.MaxInt64,
			Firmware: firmwareVer, Home: testHome, Dropped: dropped, Logs: logs, Telemetry: frames,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(logs)+len(frames) > 1 && len(body) > maxBytes {
			t.Fatalf("%d items in %d bytes; limit %d", len(logs)+len(frames), len(body), maxBytes)
		}
	})
}

// Batches go out gzipped, from writers the pool reuses.
func TestGzipBodyRoundTrips(t *testing.T) {
	for i := range 3 {
		body := []byte(strings.Repeat(fmt.Sprintf(`{"seq":%d,"message":"same line"}`, i), 200))
		zipped := gzipBody(body)
		if len(zipped) >= len(body)/5 {
			t.Errorf("%d bytes gzipped to %d", len(body), len(zipped))
		}
		zr, err := gzip.NewReader(bytes.NewReader(zipped))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(zr); err != nil || !bytes.Equal(got, body) {
			t.Fatalf("round trip %d: %v", i, err)
		}
	}
}

// Every log is counted as logged, then as sent, dropped or still buffered.
func TestLevelCountsAddUp(t *testing.T) {
	r := startShipper(t, func(c *Config) { c.BatchMaxItems, c.RingLow, c.RingLowDebugPct = 1, 1, 1 })
	r.server.hold()
	r.log(contract.LevelError, "kept")
	r.server.waitHeld(t)
	if r.agent.Backlog().BufferedHigh != 1 {
		t.Fatalf("buffered high = %d while the ERROR is in flight", r.agent.Backlog().BufferedHigh)
	}
	r.server.release()
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.Backlog().Levels[contract.LevelError].Sent == 1 })
	r.server.hold()
	r.log(contract.LevelInfo, "in flight")
	r.server.waitHeld(t)
	r.log(contract.LevelDebug, "refused") // the low ring holds the INFO: refused
	r.server.release()
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.Backlog().Buffered == 0 && r.agent.LogsSent() == 2 })
	if r.agent.Backlog().BufferedHigh != 0 {
		t.Fatalf("high-priority logs still buffered: %d", r.agent.Backlog().BufferedHigh)
	}
	got := r.agent.Backlog().Levels
	want := map[string]LevelCount{
		contract.LevelError: {Logged: 1, Sent: 1},
		contract.LevelInfo:  {Logged: 1, Sent: 1},
		contract.LevelDebug: {Logged: 1, Dropped: 1},
	}
	for level, w := range want {
		if got[level] != w {
			t.Errorf("%s: %+v, want %+v", level, got[level], w)
		}
	}
}
