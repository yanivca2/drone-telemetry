package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/wstest"
)

func newTestBroker(t *testing.T, buffer int) (*Broker, string) {
	b := New(Config{ClientBuffer: buffer, Logger: slog.New(slog.DiscardHandler)})
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	return b, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestEveryClientGetsEveryMessageWithItsOwnSeq(t *testing.T) {
	b, url := newTestBroker(t, 16)
	first := wstest.Dial(t, url)
	// Dial returns before the broker registers the client; publish only after.
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })
	b.Publish("logs", map[string]int{"n": 1})
	var m Message
	first.ReadJSON(&m)

	second := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 2 })
	b.Publish("telemetry", map[string]int{"n": 2})

	first.ReadJSON(&m)
	if m.Seq != 2 || m.Stream != "telemetry" || string(m.Data) != `{"n":2}` {
		t.Fatalf("first client's second message = %+v", m)
	}
	second.ReadJSON(&m)
	if m.Seq != 1 || m.Type != "event" {
		t.Fatalf("second client's first message = %+v; seq counts per connection", m)
	}
}

// writerHarness runs writeLoop with a write function that hands each message
// to the test and blocks until the test takes it, so the test controls exactly
// when the writer is busy.
type writerHarness struct {
	b       *Broker
	c       *client
	writes  chan Message
	entered chan struct{} // signaled when the writer starts writing a message
}

func startWriter(t *testing.T, buffer int) *writerHarness {
	h := &writerHarness{b: New(Config{ClientBuffer: buffer}), c: newClient(nil, buffer),
		writes: make(chan Message), entered: make(chan struct{}, 1000)}
	h.b.clients[h.c] = struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.b.writeLoop(ctx, h.c, func(m Message) error {
			h.entered <- struct{}{}
			select {
			case h.writes <- m:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return h
}

// next returns the writer's next message.
func (h *writerHarness) next(t *testing.T) Message {
	t.Helper()
	select {
	case m := <-h.writes:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("the writer sent nothing")
		return Message{}
	}
}

func (h *writerHarness) expectNothing(t *testing.T) {
	t.Helper()
	select {
	case m := <-h.writes:
		t.Fatalf("unexpected message %+v", m)
	case <-time.After(50 * time.Millisecond):
	}
}

func describe(m Message) string {
	if m.Type == TypeEvent {
		return fmt.Sprintf("%d %s event %s", m.Seq, m.Stream, m.Data)
	}
	return fmt.Sprintf("%d %s %s %d", m.Seq, m.Stream, m.Type, m.Count)
}

// busy publishes an event and waits until the writer is inside the write of
// it (its pending markers already collected), so the next publishes fill the
// buffer and their drops become new markers.
func (h *writerHarness) busy(t *testing.T, stream string, data any) {
	t.Helper()
	for len(h.entered) > 0 {
		<-h.entered // signals from earlier writes
	}
	h.b.Publish(stream, data)
	select {
	case <-h.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the writer did not start writing")
	}
}

func (h *writerHarness) read(t *testing.T, n int) []string {
	t.Helper()
	got := make([]string, n)
	for i := range got {
		got[i] = describe(h.next(t))
	}
	return got
}

// A drop on a quiet state stream is followed by a resync in the next writer
// cycle, before the events still queued, with nothing more published.
func TestResyncFollowsAStateStreamDropWithinOneWriterCycle(t *testing.T) {
	h := startWriter(t, 1)
	h.busy(t, "fleet", 0)
	h.b.Publish("fleet", 1) // fills the buffer
	h.b.Publish("fleet", 2) // dropped
	h.b.Publish("fleet", 3) // dropped: coalesced into the same resync

	got := h.read(t, 3)
	want := []string{"1 fleet event 0", "2 fleet resync 0", "3 fleet event 1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	h.expectNothing(t)
}

// Drops on logs and telemetry are counted into skipped markers sent before
// any later event, and each marker counts the drops since the previous one.
func TestSkippedCountsTheDropsSinceThePreviousMarker(t *testing.T) {
	h := startWriter(t, 1)
	h.busy(t, "logs", 0)
	h.b.Publish("logs", 1) // fills the buffer
	for i := 2; i <= 4; i++ {
		h.b.Publish("logs", i) // dropped
	}
	h.b.Publish("telemetry", 0) // dropped

	got := h.read(t, 4)
	want := []string{"1 logs event 0", "2 logs skipped 3", "3 telemetry skipped 1", "4 logs event 1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	h.expectNothing(t)

	// A second burst is counted from zero again.
	h.busy(t, "logs", 5)
	h.b.Publish("logs", 6) // fills the buffer
	h.b.Publish("logs", 7) // dropped
	got = h.read(t, 3)
	want = []string{"5 logs event 5", "6 logs skipped 1", "7 logs event 6"}
	if !slices.Equal(got, want) {
		t.Fatalf("second burst: got %q\nwant %q", got, want)
	}
	h.expectNothing(t)
}

// The writer stops when a write fails, whether it was writing a marker or an event.
func TestWriterStopsWhenAWriteFails(t *testing.T) {
	for _, failOn := range []string{TypeEvent, TypeSkipped} {
		t.Run(failOn, func(t *testing.T) {
			b := New(Config{ClientBuffer: 4})
			c := newClient(nil, 4)
			b.clients[c] = struct{}{}
			c.enqueue("logs", json.RawMessage(`1`))
			c.skipped["logs"] = 2 // as if two earlier events were dropped
			done := make(chan struct{})
			go func() {
				defer close(done)
				b.writeLoop(t.Context(), c, func(m Message) error {
					if m.Type == failOn {
						return errors.New("connection reset")
					}
					return nil
				})
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("writer kept going after a failed write")
			}
		})
	}
}

// Under a flood, on a real connection: seq never jumps, skipped counts add up
// exactly to the drops of each stream, every drop is reported before any
// later event of its stream, and a state stream's drops are always followed
// by a resync, even when nothing more is published on it.
func TestFloodedClientIsToldAboutEveryDrop(t *testing.T) {
	b, url := newTestBroker(t, 1)
	conn, resp, err := websocket.Dial(t.Context(), url, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(1 << 20)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })

	// Read from the start, so only the broker's buffer is ever full. The
	// reader stops when the connection closes at the end of the test.
	var mu sync.Mutex
	var got []Message
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var m Message
			if json.Unmarshal(data, &m) != nil {
				return
			}
			mu.Lock()
			got = append(got, m)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = conn.CloseNow()
		<-readerDone
	})

	const perStream = 3_000
	streams := []string{"logs", "telemetry", "fleet"}
	for i := range perStream {
		for _, s := range streams {
			b.Publish(s, i)
		}
	}
	// Wait until the connection goes quiet; nothing more is published.
	var n int
	for {
		time.Sleep(200 * time.Millisecond)
		mu.Lock()
		quiet := len(got) == n
		n = len(got)
		mu.Unlock()
		if quiet {
			break
		}
	}

	mu.Lock()
	defer mu.Unlock()
	delivered := map[string]int{} // events delivered so far, per stream
	nextIndex := map[string]int{} // the lowest event index not yet seen, per stream
	reported := map[string]int{}  // drops reported by skipped markers so far
	type fleetEvent struct{ pos, index int }
	var fleetEvents []fleetEvent
	var resyncs []int // positions of fleet resyncs
	for k, m := range got {
		if m.Seq != int64(k+1) {
			t.Fatalf("message %d has seq %d: seq jumped", k, m.Seq)
		}
		switch m.Type {
		case TypeSkipped:
			reported[m.Stream] += int(m.Count)
		case TypeResync:
			resyncs = append(resyncs, k)
		case TypeEvent:
			var i int
			if err := json.Unmarshal(m.Data, &i); err != nil {
				t.Fatal(err)
			}
			if i < nextIndex[m.Stream] {
				t.Fatalf("seq %d: %s event %d out of order", m.Seq, m.Stream, i)
			}
			if m.Stream == "fleet" {
				fleetEvents = append(fleetEvents, fleetEvent{k, i})
			} else if dropsBefore := i - delivered[m.Stream]; reported[m.Stream] < dropsBefore {
				t.Fatalf("seq %d: %s event %d arrived before the marker for %d earlier drops (reported %d)",
					m.Seq, m.Stream, i, dropsBefore, reported[m.Stream])
			}
			delivered[m.Stream]++
			nextIndex[m.Stream] = i + 1
		}
	}
	for _, s := range []string{"logs", "telemetry"} {
		if drops := perStream - delivered[s]; reported[s] != drops {
			t.Errorf("%s: %d dropped but skipped markers report %d", s, drops, reported[s])
		}
	}

	// Each fleet gap needs a resync sent after the drop and before the next
	// fleet event. With a one-message buffer, when an event is dropped the
	// writer holds at most one earlier event and one more is queued, so the
	// resync must come after the fleet event two before the gap.
	resyncBetween := func(after, before int) bool {
		for _, r := range resyncs {
			if r > after && r < before {
				return true
			}
		}
		return false
	}
	lowerBound := func(j int) int { // position of the fleet event two before fleetEvents[j]
		if j >= 2 {
			return fleetEvents[j-2].pos
		}
		return -1
	}
	prevIndex := -1
	for j, e := range fleetEvents {
		if e.index > prevIndex+1 && !resyncBetween(lowerBound(j), e.pos) {
			t.Fatalf("fleet events %d..%d were dropped, but no resync came before event %d", prevIndex+1, e.index-1, e.index)
		}
		prevIndex = e.index
	}
	if prevIndex < perStream-1 && !resyncBetween(lowerBound(len(fleetEvents)), len(got)) {
		t.Fatalf("fleet events %d..%d were dropped at the end, but no resync followed", prevIndex+1, perStream-1)
	}
	if delivered["logs"] == perStream && delivered["telemetry"] == perStream && delivered["fleet"] == perStream {
		t.Fatal("nothing was dropped, so the test did not exercise a full buffer")
	}
}

func TestPublishSkipsDataThatCannotBeEncoded(t *testing.T) {
	b, url := newTestBroker(t, 4)
	ws := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })
	b.Publish("logs", make(chan int))
	ws.ExpectNoMessage(100 * time.Millisecond)
}

func TestOriginsOutsideTheAllowListAreRefused(t *testing.T) {
	b := New(Config{ClientBuffer: 1, AllowedOrigins: []string{"localhost:3000"}})
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http")

	for origin, wantOK := range map[string]bool{"http://localhost:3000": true, "http://evil.example": false} {
		conn, resp, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if (err == nil) != wantOK {
			t.Errorf("origin %s: err = %v, want allowed=%v", origin, err, wantOK)
		}
		if conn != nil {
			_ = conn.CloseNow()
		}
	}
}

func TestCloseDisconnectsClientsAndRefusesNewOnes(t *testing.T) {
	b, url := newTestBroker(t, 4)
	ws := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })

	b.Close(t.Context())
	if code := ws.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("close code = %v, want 1001", code)
	}
	late := wstest.Dial(t, url)
	if code := late.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("late client close code = %v, want 1001", code)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 0 })
}

// A client that never answers the close handshake cannot hold up Close past its deadline.
func TestCloseReturnsByTheDeadline(t *testing.T) {
	b, url := newTestBroker(t, 4)
	conn, resp, err := websocket.Dial(t.Context(), url, nil) // never reads, so never answers the close
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	b.Close(ctx)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Close took %v; want it bounded by the 200ms deadline", took)
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	b := New(Config{})
	if b.cfg.ClientBuffer != 1 || b.log == nil {
		t.Fatalf("defaults not applied: %+v", b.cfg)
	}
}
