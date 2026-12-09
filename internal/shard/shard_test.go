package shard

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

const (
	bootA = "aaaaaaaa-0000-4000-8000-000000000001"
	bootB = "bbbbbbbb-0000-4000-8000-000000000002"
)

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// recorder is a Sink and a Publisher that records what it gets. A non-nil
// gate makes it wait on each call, to hold a worker busy.
type recorder struct {
	mu        sync.Mutex
	gate      chan struct{}
	frames    []string // "drone/boot/seq"
	logs      []string
	published []any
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
	b := &contract.DecodedBatch{Batch: contract.Batch{V: 1, DroneID: drone, BootID: boot, BatchSeq: batchSeq}}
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
	// and 2, then log 2; the late frame 1 is history only.
	var got []string
	for _, p := range published {
		switch e := p.(type) {
		case LogEvent:
			got = append(got, fmt.Sprintf("log%d late=%v", e.Seq, e.Late))
		case FrameEvent:
			got = append(got, fmt.Sprintf("frame%d", e.Seq))
		}
	}
	if want := "[log0 late=true log1 late=false frame0 frame2 log2 late=false]"; fmt.Sprint(got) != want {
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
	if _, _, published := rec.snapshot(); len(published) != 1 {
		t.Fatalf("published %v, want the stale frame", published)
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
