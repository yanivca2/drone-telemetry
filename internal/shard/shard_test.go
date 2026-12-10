package shard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

const (
	bootA = "aaaaaaaa-0000-4000-8000-000000000001"
	bootB = "bbbbbbbb-0000-4000-8000-000000000002"
)

var (
	t0       = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	testHome = contract.Location{Lat: 52.3, Lon: 4.8}
)

// recorder is a Sink and a Publisher that records what it gets. A non-nil
// gate makes it wait on each call, to hold a worker busy.
type recorder struct {
	mu        sync.Mutex
	gate      chan struct{}
	frames    []string // "drone/boot/seq"
	logs      []string
	published []any
	rows      []DroneRow
	alerts    []alerts.Change
}

func (r *recorder) Alert(c alerts.Change) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.alerts = append(r.alerts, c)
}

func (r *recorder) alertChanges() []alerts.Change {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]alerts.Change(nil), r.alerts...)
}

func (r *recorder) Drone(row DroneRow) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, row)
}

func (r *recorder) droneRows() []DroneRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]DroneRow(nil), r.rows...)
}

func (r *recorder) wait() {
	if r.gate != nil {
		<-r.gate
	}
}

func (r *recorder) Telemetry(droneID string, f *fleet.Frame, _ time.Time) {
	r.wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frames = append(r.frames, fmt.Sprintf("%s/%s/%d", droneID, f.BootID[:1], f.Seq))
}

func (r *recorder) Log(droneID, bootID string, l *contract.LogEntry, _ time.Time) {
	r.wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprintf("%s/%s/%d", droneID, bootID[:1], l.Seq))
}

func (r *recorder) Publish(_ string, data any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, data)
}

func (r *recorder) snapshot() (frames, logs []string, published []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.frames...), append([]string(nil), r.logs...), append([]any(nil), r.published...)
}

// eventsOf returns the published events of type E, in order.
func eventsOf[E any](published []any) []E {
	var out []E
	for _, p := range published {
		if e, ok := p.(E); ok {
			out = append(out, e)
		}
	}
	return out
}

func newShards(t *testing.T, rec *recorder, clk *testutil.FakeClock, count, inbox int) *Shards {
	t.Helper()
	s := New(Config{Count: count, Inbox: inbox, StaleAfter: 30 * time.Second, Sink: rec, Publisher: rec, Clock: clk})
	t.Cleanup(func() {
		if rec.gate != nil {
			close(rec.gate)
		}
		_ = s.Close(context.Background())
	})
	return s
}

type item struct {
	seq int64
	at  time.Duration // timestamp, after t0
}

func batchOf(drone, boot string, batchSeq int64, logs, frames []item) *contract.DecodedBatch {
	b := &contract.DecodedBatch{Batch: contract.Batch{V: 1, DroneID: drone, BootID: boot, BatchSeq: batchSeq,
		FirmwareVer: "1.0.0", HomeLocation: testHome}}
	for _, l := range logs {
		b.Logs = append(b.Logs, contract.LogEntry{Seq: l.seq, Source: contract.SourceKernel, Level: contract.LevelInfo,
			Timestamp: contract.NewTimestamp(t0.Add(l.at)), Message: "m"})
	}
	for _, f := range frames {
		b.Telemetry = append(b.Telemetry, contract.TelemetryFrame{Seq: f.seq, Timestamp: contract.NewTimestamp(t0.Add(f.at)), Status: contract.StatusFlying})
	}
	return b
}

func route(t *testing.T, s *Shards, b *contract.DecodedBatch) {
	t.Helper()
	if err := s.Route(b); err != nil {
		t.Fatalf("Route: %v", err)
	}
}

// drain waits until every routed batch has been processed.
func drain(t *testing.T, s *Shards, batches int64) {
	t.Helper()
	testutil.Eventually(t, 5*time.Second, func() bool { return s.Stats().Batches == batches })
}

func TestWorkersStoreDedupAndPublish(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	clk := testutil.NewFakeClock(t0.Add(time.Minute))
	s := newShards(t, rec, clk, 4, 16)

	route(t, s, batchOf("drn-0001", bootA, 0, []item{{0, 29 * time.Second}, {1, 40 * time.Second}}, []item{{0, 50 * time.Second}, {2, 55 * time.Second}}))
	route(t, s, batchOf("drn-0001", bootA, 0, []item{{0, 29 * time.Second}}, []item{{9, 59 * time.Second}})) // exact repeat: skipped whole
	// A resent mix: log 1 and frame 2 again, frame 1 late, log 2 new.
	route(t, s, batchOf("drn-0001", bootA, 1, []item{{1, 40 * time.Second}, {2, 45 * time.Second}}, []item{{2, 55 * time.Second}, {1, 52 * time.Second}}))
	drain(t, s, 3)

	frames, logs, published := rec.snapshot()
	if want := "[drn-0001/a/0 drn-0001/a/2 drn-0001/a/1]"; fmt.Sprint(frames) != want {
		t.Errorf("stored frames = %v, want %s", frames, want)
	}
	if want := "[drn-0001/a/0 drn-0001/a/1 drn-0001/a/2]"; fmt.Sprint(logs) != want {
		t.Errorf("stored logs = %v, want %s", logs, want)
	}
	// Published: logs 0 and 1 (log 0 is 31 s old at 10:01: late), frames 0
	// and 2, then log 2 and the late frame 1 as history; the repeated frame 2
	// not at all.
	var got []string
	for _, p := range published {
		switch e := p.(type) {
		case LogEvent:
			got = append(got, fmt.Sprintf("log%d late=%v", e.Seq, e.Late))
		case FrameEvent:
			got = append(got, fmt.Sprintf("frame%d %s", e.Seq, e.Class))
		}
	}
	if want := "[log0 late=true log1 late=false frame0 current frame2 current log2 late=false frame1 history]"; fmt.Sprint(got) != want {
		t.Errorf("published %v, want %s", got, want)
	}

	st := s.Stats()
	if st.Batches != 3 || st.DuplicateBatches != 1 ||
		st.Logs[ResultAccepted] != 3 || st.Logs[ResultDuplicate] != 1 ||
		st.Telemetry[ResultCurrent] != 2 || st.Telemetry[ResultHistory] != 1 || st.Telemetry[ResultDuplicate] != 1 || st.Telemetry[ResultStale] != 0 {
		t.Errorf("stats = %+v", st)
	}

	v, ok := s.View("drn-0001")
	if !ok || v.Latest == nil || v.Latest.Seq != 2 || !v.LastSeenAt.Equal(clk.Now()) {
		t.Fatalf("view = %+v, %v", v, ok)
	}
	if _, ok := s.View("drn-0002"); ok {
		t.Fatal("a view for a drone never seen")
	}
}

func TestStaleFramesAreAppliedAndCounted(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := newShards(t, rec, testutil.NewFakeClock(t0.Add(time.Hour)), 1, 4)
	route(t, s, batchOf("drn-0001", bootA, 0, nil, []item{{0, 0}}))
	drain(t, s, 1)
	if st := s.Stats(); st.Telemetry[ResultStale] != 1 {
		t.Fatalf("stats = %+v", st)
	}
	_, _, published := rec.snapshot()
	if frames := eventsOf[FrameEvent](published); len(frames) != 1 || frames[0].Class != "stale" {
		t.Fatalf("published frames %v, want the stale frame", frames)
	}
}

func TestARebootKeepsTheNewBootCurrent(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := newShards(t, rec, testutil.NewFakeClock(t0.Add(time.Minute)), 2, 8)
	route(t, s, batchOf("drn-0001", bootA, 5, nil, []item{{40, 10 * time.Second}}))
	route(t, s, batchOf("drn-0001", bootB, 0, nil, []item{{0, 20 * time.Second}}))
	route(t, s, batchOf("drn-0001", bootA, 6, nil, []item{{41, 30 * time.Second}})) // late, from the old boot
	drain(t, s, 3)
	v, _ := s.View("drn-0001")
	if v.Latest.BootID != bootB || v.Latest.Seq != 0 {
		t.Fatalf("latest = %s/%d, want the new boot's frame", v.Latest.BootID[:1], v.Latest.Seq)
	}
	if frames, _, _ := rec.snapshot(); len(frames) != 3 {
		t.Fatalf("stored frames = %v, want all 3", frames)
	}
}

// When a drone's boot changes, the worker stores and streams one restart
// marker: a WARN server log keyed by the new boot with seq -1, naming both
// boots. The server sees the new boot many times (a repeated batch, later
// batches, a late batch of the old boot in between) and still marks it once;
// a drone's first boot, and a new boot heard from only through logs, are
// not marked.
func TestARestartIsMarkedOnce(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	clk := testutil.NewFakeClock(t0.Add(time.Minute))
	s := newShards(t, rec, clk, 1, 16)
	steps := []*contract.DecodedBatch{
		batchOf("drn-0001", bootA, 0, []item{{0, 0}}, []item{{0, 0}}),     // first boot: no marker
		batchOf("drn-0001", bootB, 0, []item{{0, 15 * time.Second}}, nil), // logs only: not yet
		batchOf("drn-0001", bootB, 1, nil, []item{{0, 20 * time.Second}}), // B takes over: marked
		batchOf("drn-0001", bootB, 1, nil, []item{{0, 20 * time.Second}}), // a repeat
		batchOf("drn-0001", bootA, 1, nil, []item{{1, 25 * time.Second}}), // late, from the old boot
		batchOf("drn-0001", bootB, 2, nil, []item{{1, 30 * time.Second}}), // B again
		batchOf("drn-0002", bootB, 0, nil, []item{{0, 30 * time.Second}}), // another drone's first boot
		batchOf("drn-0001", bootB, 3, []item{{1, 31 * time.Second}}, []item{{2, 31 * time.Second}}),
	}
	for i, b := range steps {
		route(t, s, b)
		drain(t, s, int64(i+1))
		clk.Advance(time.Second)
	}
	_, logs, published := rec.snapshot()
	if fmt.Sprint(logs) != "[drn-0001/a/0 drn-0001/b/0 drn-0001/b/-1 drn-0001/b/1]" {
		t.Fatalf("stored logs = %v, want one marker, after B took over", logs)
	}
	var marks []LogEvent
	for _, e := range eventsOf[LogEvent](published) {
		if e.Source == contract.SourceServer {
			marks = append(marks, e)
		}
	}
	if len(marks) != 1 {
		t.Fatalf("streamed %d markers, want 1", len(marks))
	}
	// The new boot's row is written at once, though RowInterval (the
	// default, 5 s) has not passed since the first boot's: a server
	// restarted from the row must not see the restart again.
	var latest []string
	for _, r := range rec.droneRows() {
		if r.DroneID == "drn-0001" && r.Latest != nil {
			latest = append(latest, r.Latest.BootID[:1]+fmt.Sprint(r.OldBoots))
		}
	}
	// With the boot it left, so a restarted server keeps that boot's late
	// frames as history (E11.4).
	if len(latest) < 2 || fmt.Sprint(latest[:2]) != "[a[] b["+bootA+"]]" {
		t.Fatalf("drone rows with a latest frame: %v, want the first boot's, then the new boot's at once with the old boot", latest)
	}
	m := marks[0]
	if m.DroneID != "drn-0001" || m.BootID != bootB || m.Seq != contract.ServerSeq || m.Level != contract.LevelWarn ||
		m.FirmwareVer != "1.0.0" || !m.Timestamp.Equal(t0.Add(time.Minute+2*time.Second)) ||
		m.Message != RestartMessage+"; previous boot "+bootA+", new boot "+bootB {
		t.Fatalf("marker = %+v", m)
	}
}

func TestDropTotalsReachTheView(t *testing.T) {
	t.Parallel()
	s := newShards(t, &recorder{}, testutil.NewFakeClock(t0), 1, 4)
	b := batchOf("drn-0001", bootA, 0, nil, nil)
	b.Dropped = map[string]int64{"DEBUG": 7}
	route(t, s, b)
	drain(t, s, 1)
	if v, _ := s.View("drn-0001"); v.Dropped == nil || v.Dropped.Levels["DEBUG"] != 7 {
		t.Fatalf("view drops = %+v", v.Dropped)
	}
	// The agents' drops count what the totals grew by; a level no agent
	// reports (ingest turns it away) is not counted.
	b = batchOf("drn-0001", bootA, 1, nil, nil)
	b.Dropped = map[string]int64{"DEBUG": 9, "ERROR": 1, "TRACE": 5}
	route(t, s, b)
	drain(t, s, 2)
	want := map[string]int64{"DEBUG": 9, "INFO": 0, "WARN": 0, "ERROR": 1, "CRITICAL": 0, "UNKNOWN": 0}
	if got := s.Stats().AgentDrops; !maps.Equal(got, want) {
		t.Fatalf("agent drops = %v, want %v", got, want)
	}
	if got := dropLevels[:]; !slices.Equal(got, []string{"DEBUG", "INFO", "WARN", "ERROR", "CRITICAL", "UNKNOWN"}) {
		t.Fatalf("drop levels = %v", got)
	}
}

// A worker held on one message longer than the allowance is stalled; once
// it moves on, it is not.
func TestAWorkerHeldOnOneBatchIsStalled(t *testing.T) {
	t.Parallel()
	rec := &recorder{gate: make(chan struct{})}
	s := New(Config{Count: 2, Inbox: 4, StaleAfter: 30 * time.Second, Sink: rec, Publisher: rec, Clock: testutil.NewFakeClock(t0)})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if s.Stalled(0) {
		t.Fatal("idle workers stalled")
	}
	route(t, s, batchOf("drn-0001", bootA, 0, []item{{0, 0}}, nil)) // the worker waits in the sink
	testutil.Eventually(t, 5*time.Second, func() bool { return s.Stalled(10 * time.Millisecond) })
	if s.Stalled(time.Hour) {
		t.Fatal("stalled within the allowance")
	}
	close(rec.gate)
	drain(t, s, 1)
	testutil.Eventually(t, 5*time.Second, func() bool { return !s.Stalled(0) })
}

// Each batch's processing time is reported, and each worker's inbox depth
// can be read.
func TestProcessTimesAndInboxDepths(t *testing.T) {
	t.Parallel()
	rec := &recorder{gate: make(chan struct{})}
	var times atomic.Int64
	s := New(Config{Count: 2, Inbox: 4, StaleAfter: 30 * time.Second, Sink: rec, Publisher: rec, Clock: testutil.NewFakeClock(t0),
		ProcessTime: func(time.Duration) { times.Add(1) }})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if got := s.InboxDepths(); !slices.Equal(got, []int{0, 0}) {
		t.Fatalf("depths = %v", got)
	}
	// The worker takes the first batch and waits in the sink; two more queue.
	w := shardOf("drn-0001", 2)
	for i := range int64(3) {
		route(t, s, batchOf("drn-0001", bootA, i, []item{{i, 0}}, nil))
		if i == 0 {
			testutil.Eventually(t, 5*time.Second, func() bool { return len(s.workers[w].inbox) == 0 })
		}
	}
	if got := s.InboxDepths(); got[w] != 2 || got[1-w] != 0 {
		t.Fatalf("depths = %v, want 2 in worker %d", got, w)
	}
	close(rec.gate)
	drain(t, s, 3)
	testutil.Eventually(t, 5*time.Second, func() bool { return times.Load() == 3 })
}

func TestEachDroneBelongsToOneWorker(t *testing.T) {
	t.Parallel()
	// fnv32a: "" hashes to the offset basis 2166136261, "drn-0042" to 1523266964.
	for id, want := range map[string]int{"": 2166136261 % 32, "drn-0042": 1523266964 % 32, "drn-0001": 3587502481 % 32} {
		if got := shardOf(id, 32); got != want {
			t.Errorf("shardOf(%q) = %d, want %d", id, got, want)
		}
	}
	used := map[int]bool{}
	for i := range 1000 {
		n := shardOf(fmt.Sprintf("drn-%04d", i+1), 32)
		if n < 0 || n >= 32 {
			t.Fatalf("shard %d out of range", n)
		}
		used[n] = true
	}
	if len(used) != 32 {
		t.Fatalf("1,000 drones use %d of 32 shards", len(used))
	}
}

func TestAFullInboxIsBusy(t *testing.T) {
	t.Parallel()
	rec := &recorder{gate: make(chan struct{})}
	s := newShards(t, rec, testutil.NewFakeClock(t0), 1, 2)
	// The worker takes the first batch and waits in the sink; two more fill the inbox.
	for i := range int64(3) {
		route(t, s, batchOf("drn-0001", bootA, i, []item{{i, 0}}, nil))
		if i == 0 {
			testutil.Eventually(t, 5*time.Second, func() bool { return len(s.workers[0].inbox) == 0 })
		}
	}
	if err := s.Route(batchOf("drn-0001", bootA, 3, nil, nil)); !errors.Is(err, ErrBusy) {
		t.Fatalf("Route on a full inbox = %v, want ErrBusy", err)
	}
}

func TestCloseDrainsTheInboxesThenRefuses(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := New(Config{Count: 4, Inbox: 64, StaleAfter: time.Minute, Sink: rec, Publisher: rec})
	for i := range int64(50) {
		route(t, s, batchOf(fmt.Sprintf("drn-%04d", i), bootA, 0, []item{{0, 0}}, nil))
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, logs, _ := rec.snapshot(); len(logs) != 50 {
		t.Fatalf("stored %d logs after Close, want all 50", len(logs))
	}
	if err := s.Route(batchOf("drn-0001", bootA, 1, nil, nil)); !errors.Is(err, ErrClosed) {
		t.Fatalf("Route after Close = %v, want ErrClosed", err)
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestCloseGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	rec := &recorder{gate: make(chan struct{})}
	s := New(Config{Count: 1, Inbox: 4, Sink: rec, Publisher: rec})
	route(t, s, batchOf("drn-0001", bootA, 0, []item{{0, 0}}, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, want DeadlineExceeded", err)
	}
	close(rec.gate)
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("Close after the worker finished = %v", err)
	}
}

// Route from many goroutines while Close runs: no send on a closed inbox,
// and every batch routed before Close took effect is processed.
func TestRouteRacesClose(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := New(Config{Count: 4, Inbox: 1024, Sink: rec, Publisher: rec})
	var wg sync.WaitGroup
	var routed atomic.Int64
	for g := range 8 {
		wg.Go(func() {
			for i := range int64(200) {
				err := s.Route(batchOf(fmt.Sprintf("drn-%04d", g), bootA, i, []item{{i, 0}}, nil))
				switch {
				case err == nil:
					routed.Add(1)
				case errors.Is(err, ErrClosed):
					return
				case !errors.Is(err, ErrBusy):
					t.Errorf("Route = %v", err)
					return
				}
			}
		})
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if got := s.Stats().Batches; got != routed.Load() {
		t.Fatalf("processed %d batches, routed %d", got, routed.Load())
	}
}

// A drone's view is published before anyone can find it.
func TestViewsAreNeverEmpty(t *testing.T) {
	t.Parallel()
	rec := &recorder{gate: make(chan struct{})}
	s := newShards(t, rec, testutil.NewFakeClock(t0), 1, 4)
	route(t, s, batchOf("drn-0001", bootA, 0, []item{{0, 0}}, nil)) // the worker waits in the sink
	testutil.Eventually(t, 5*time.Second, func() bool { _, ok := s.View("drn-0001"); return ok })
	if v, _ := s.View("drn-0001"); v == nil || v.DroneID != "drn-0001" {
		t.Fatalf("view while the first batch is processed = %+v", v)
	}
}

func rowSummary(r DroneRow) string {
	out := r.DroneID
	if r.Create {
		out += fmt.Sprintf(" create(%v,%v)", r.Home.Lat, r.FirmwareVer)
	}
	if r.FirmwareChanged {
		out += " firmware=" + r.FirmwareVer
	}
	if r.Latest != nil {
		out += fmt.Sprintf(" latest=%s/%d", r.Latest.BootID[:1], r.Latest.Seq)
	}
	if r.Status != "" {
		out += fmt.Sprintf(" status=%s", r.Status)
		if !r.LastSeenAt.IsZero() {
			out += " seen=" + r.LastSeenAt.Format("15:04:05")
		}
	}
	return out
}

// Drone rows: created on first sight with the batch's firmware and home,
// firmware written when it changes (not from a boot left behind), and the
// latest state at most every RowInterval: on a batch when due, on the
// worker's ticker for a drone gone quiet, and at Close for what is left;
// a new boot's at once.
func TestDroneRows(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	clk := testutil.NewFakeClock(t0.Add(time.Minute))
	s := New(Config{Count: 1, Inbox: 16, StaleAfter: time.Minute, RowInterval: 5 * time.Second, Sink: rec, Publisher: rec, Clock: clk})
	clk.WaitForWaiters(t, 2, 5*time.Second) // the worker's row ticker (10:01:05, :10, ...) and presence sweep
	rows := func() int { return len(rec.droneRows()) }
	step := func(b *contract.DecodedBatch) {
		t.Helper()
		next := s.Stats().Batches + 1 // read first: the worker may finish b before route returns
		route(t, s, b)
		drain(t, s, next)
	}
	bootBBatch := func(seq int64, f item) *contract.DecodedBatch {
		b := batchOf("drn-0001", bootB, seq, nil, []item{f})
		b.FirmwareVer = "2.0.0" // the new boot runs new firmware
		return b
	}

	step(batchOf("drn-0001", bootA, 0, nil, []item{{0, 0}})) // 10:01:00: create, first write
	step(batchOf("drn-0001", bootA, 0, nil, []item{{0, 0}})) // a repeat: nothing new
	clk.Advance(2 * time.Second)
	moved := batchOf("drn-0001", bootA, 1, nil, []item{{1, time.Second}})
	moved.HomeLocation = contract.Location{Lat: 10, Lon: 10} // ignored: home is written once
	step(moved)                                              // 10:01:02: applied, not due
	// Quiet until the ticker at 10:01:05, which writes it.
	clk.Advance(3 * time.Second)
	testutil.Eventually(t, 5*time.Second, func() bool { return rows() == 2 })
	clk.Advance(time.Second)
	step(bootBBatch(0, item{0, 2 * time.Second})) // 10:01:06: new firmware; a new boot's state is written at once
	late := batchOf("drn-0001", bootA, 2, nil, []item{{2, 3 * time.Second}})
	step(late) // old boot, old firmware: history only, no change
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range rec.droneRows() {
		got = append(got, rowSummary(r))
	}
	want := []string{
		"drn-0001 create(52.3,1.0.0) firmware=1.0.0 latest=a/0 status=ONLINE seen=10:01:00",
		"drn-0001 latest=a/1",                // by the ticker
		"drn-0001 firmware=2.0.0 latest=b/0", // nothing left for Close
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows =\n%v\nwant\n%v", got, want)
	}
}

// After a restart the server may meet a drone's new boot first: a late batch
// of the older boot, which never held the latest frame here, does not set
// the firmware back, and neither does a drone first met through such a batch
// once its current boot is known.
func TestFirmwareFollowsTheCurrentBoot(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := New(Config{Count: 1, Inbox: 16, StaleAfter: time.Minute, RowInterval: time.Hour, Sink: rec, Publisher: rec,
		Clock: testutil.NewFakeClock(t0.Add(time.Minute))})
	current := batchOf("drn-0001", bootB, 0, nil, []item{{0, 10 * time.Second}})
	current.FirmwareVer = "2.0.0"
	route(t, s, current)
	route(t, s, batchOf("drn-0001", bootA, 5, nil, []item{{7, 0}})) // the old boot, earlier frames
	drain(t, s, 2)
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rec.droneRows() {
		got = append(got, rowSummary(r))
	}
	if want := []string{"drn-0001 create(52.3,2.0.0) firmware=2.0.0 latest=b/0 status=ONLINE seen=10:01:00"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
}

// A drone reboots and its new boot's clock starts at 1970: ingest drops the
// new boot's items for their timestamps, so the drone's state stays on the
// old boot, and the worker stores and streams a CRITICAL server log naming
// the reason, at most once per drone per ClockSkewLogInterval. Two such logs
// an interval apart in the same boot share seq -2 but are both stored and
// both streamed: server logs never pass the agents' duplicate filter, and
// that filter still takes the boot's own seqs afterwards.
func TestClockSkewIsLoggedOncePerIntervalPerDrone(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	clk := testutil.NewFakeClock(t0.Add(time.Minute))
	s := New(Config{Count: 1, Inbox: 16, StaleAfter: time.Minute, RowInterval: time.Hour, ClockSkewLogInterval: 10 * time.Minute,
		Sink: rec, Publisher: rec, Clock: clk})
	epoch := contract.NewTimestamp(time.Unix(5, 0))
	ahead := contract.NewTimestamp(t0.Add(time.Hour))
	skewed := func(seq int64, tooOld, aheadN int) *contract.DecodedBatch {
		b := batchOf("drn-0001", bootB, seq, nil, nil) // its frames all dropped at ingest
		for range tooOld {
			b.ClockTooOld.Add(epoch)
		}
		for range aheadN {
			b.ClockAhead.Add(ahead)
		}
		return b
	}
	step := func(b *contract.DecodedBatch) {
		t.Helper()
		next := s.Stats().Batches + 1 // read first: the worker may finish b before route returns
		route(t, s, b)
		drain(t, s, next)
	}
	step(batchOf("drn-0001", bootA, 0, nil, []item{{0, 0}, {1, time.Second}}))
	step(skewed(0, 3, 0))
	clk.Advance(9 * time.Minute)
	step(skewed(1, 3, 0)) // within the interval: no second log
	clk.Advance(time.Minute)
	step(skewed(2, 3, 1))                                    // an interval on: logged again, both reasons
	step(batchOf("drn-0001", bootB, 3, []item{{0, 0}}, nil)) // the boot's own log seq 0: still taken
	step(batchOf("drn-0002", bootB, 0, nil, nil))            // another drone, no skew: nothing

	var skewLogs []LogEvent
	rec.mu.Lock()
	for _, p := range rec.published {
		if e, ok := p.(LogEvent); ok && e.Source == contract.SourceServer {
			skewLogs = append(skewLogs, e)
		}
	}
	stored := append([]string(nil), rec.logs...)
	rec.mu.Unlock()
	if len(skewLogs) != 2 || fmt.Sprint(stored) != "[drn-0001/b/-2 drn-0001/b/-2 drn-0001/b/0]" {
		t.Fatalf("streamed %d clock skew logs, stored %v; want 2 of them, and the boot's own log", len(skewLogs), stored)
	}
	first, second := skewLogs[0], skewLogs[1]
	if first.DroneID != "drn-0001" || first.BootID != bootB || first.Seq != contract.ServerSeqClockSkew || first.Source != contract.SourceServer ||
		first.Level != contract.LevelCritical || !strings.HasPrefix(first.Message, ClockSkewMessage) ||
		!strings.Contains(first.Message, "3 "+SkewTooOldText+" (e.g. 1970-01-01T00:00:05Z)") || strings.Contains(first.Message, SkewAheadText) ||
		!first.Timestamp.Equal(t0.Add(time.Minute)) {
		t.Fatalf("first clock skew log = %+v", first)
	}
	if second.Seq != first.Seq || second.BootID != first.BootID || !second.Timestamp.Equal(t0.Add(11*time.Minute)) ||
		!strings.Contains(second.Message, "1 "+SkewAheadText+" (e.g. 2026-12-09T11:00:00Z)") || !strings.Contains(second.Message, "3 "+SkewTooOldText) {
		t.Fatalf("second clock skew log = %+v", second)
	}
	// The reset clock froze nothing: the state is the old boot's, as sent.
	if v, _ := s.View("drn-0001"); v.Latest == nil || v.Latest.BootID != bootA || v.Latest.Seq != 1 {
		t.Fatalf("latest = %+v", v.Latest)
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d := New(Config{Count: 1, Inbox: 1, Sink: rec, Publisher: rec}); d.cfg.ClockSkewLogInterval != time.Hour {
		t.Fatalf("default interval = %v", d.cfg.ClockSkewLogInterval)
	} else if err := d.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
