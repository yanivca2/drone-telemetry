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

func newTestBroker(t *testing.T, cfg Config) (*Broker, string) {
	t.Helper()
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	b := New(cfg)
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	return b, "ws" + strings.TrimPrefix(srv.URL, "http")
}

// dial connects a test client and waits until the broker has registered it.
func dial(t *testing.T, b *Broker, url string) *wstest.Conn {
	t.Helper()
	before := b.Clients()
	ws := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() > before })
	return ws
}

// subscribe subscribes ws and waits until the broker has applied it.
func subscribe(t *testing.T, b *Broker, ws *wstest.Conn, sub, stream string, filter any) {
	t.Helper()
	before := b.Subscriptions(stream)
	ws.Subscribe(sub, stream, filter)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Subscriptions(stream) > before })
}

// logLine is published data that says what it is for filtering.
type logLine struct {
	Drone, Level, Source, Text string
}

func (l logLine) FilterFields() (droneID, level, source string) { return l.Drone, l.Level, l.Source }

func readMessage(t *testing.T, ws *wstest.Conn) Message {
	t.Helper()
	var m Message
	ws.ReadJSON(&m)
	return m
}

func describeEvent(m Message) string {
	if m.Type != TypeEvent {
		return fmt.Sprintf("%d %s %s/%s %d", m.Seq, m.Type, m.Sub, m.Stream, m.Count)
	}
	var l logLine
	if json.Unmarshal(m.Data, &l) == nil && l.Text != "" {
		return fmt.Sprintf("%d %s/%s %s", m.Seq, m.Sub, m.Stream, l.Text)
	}
	return fmt.Sprintf("%d %s/%s %s", m.Seq, m.Sub, m.Stream, m.Data)
}

// Each client gets only what its subscriptions' filters match, numbered by
// one seq per connection across its subscriptions.
func TestSubscriptionsFilterByDroneSeverityAndSource(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 16})
	one := dial(t, b, url)
	subscribe(t, b, one, "warn42", StreamLogs, Filter{DroneID: "drn-0042", Severity: []string{"WARN", "CRITICAL"}, Source: "kernel"})
	subscribe(t, b, one, "fleet", StreamFleet, nil)
	all := dial(t, b, url)
	subscribe(t, b, all, "everything", StreamLogs, nil)

	for _, l := range []logLine{
		{"drn-0042", "WARN", "kernel", "a"},     // both
		{"drn-0042", "INFO", "kernel", "b"},     // too low for one
		{"drn-0042", "WARN", "agent", "c"},      // wrong source for one
		{"drn-0001", "CRITICAL", "kernel", "d"}, // another drone
		{"drn-0042", "CRITICAL", "kernel", "e"}, // both
	} {
		b.Publish(StreamLogs, l)
	}
	b.Publish(StreamFleet, map[string]string{"drone_id": "drn-0001"}) // not Filterable: subscriptions without a drone only
	b.Publish(StreamTelemetry, 1)                                     // nobody subscribed

	var got []string
	for range 3 {
		got = append(got, describeEvent(readMessage(t, one)))
	}
	if want := []string{"1 warn42/logs a", "2 warn42/logs e", `3 fleet/fleet {"drone_id":"drn-0001"}`}; !slices.Equal(got, want) {
		t.Fatalf("filtered client got %q\nwant %q", got, want)
	}
	one.ExpectNoMessage(50 * time.Millisecond)
	got = nil
	for range 5 {
		got = append(got, describeEvent(readMessage(t, all)))
	}
	if want := []string{"1 everything/logs a", "2 everything/logs b", "3 everything/logs c", "4 everything/logs d", "5 everything/logs e"}; !slices.Equal(got, want) {
		t.Fatalf("unfiltered client got %q\nwant %q", got, want)
	}
	all.ExpectNoMessage(50 * time.Millisecond)
}

// After unsubscribe nothing more arrives for that subscription; subscribing
// again with the same ID replaces the old filter.
func TestUnsubscribeAndResubscribe(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 16})
	ws := dial(t, b, url)
	subscribe(t, b, ws, "s1", StreamLogs, Filter{DroneID: "drn-0001"})
	b.Publish(StreamLogs, logLine{Drone: "drn-0001", Text: "first"})
	if got := describeEvent(readMessage(t, ws)); got != "1 s1/logs first" {
		t.Fatalf("got %s", got)
	}

	ws.Subscribe("s1", StreamLogs, Filter{DroneID: "drn-0002"}) // replaces s1
	testutil.Eventually(t, 2*time.Second, func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return len(b.index[StreamLogs]["drn-0002"]) == 1 && len(b.index[StreamLogs]["drn-0001"]) == 0
	})
	b.Publish(StreamLogs, logLine{Drone: "drn-0001", Text: "old filter"})
	b.Publish(StreamLogs, logLine{Drone: "drn-0002", Text: "new filter"})
	if got := describeEvent(readMessage(t, ws)); got != "2 s1/logs new filter" {
		t.Fatalf("got %s", got)
	}

	ws.WriteJSON(map[string]string{"type": "unsubscribe", "sub": "s1"})
	ws.WriteJSON(map[string]string{"type": "unsubscribe", "sub": "never-made"}) // harmless
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Subscriptions(StreamLogs) == 0 })
	b.Publish(StreamLogs, logLine{Drone: "drn-0002", Text: "after"})
	ws.ExpectNoMessage(50 * time.Millisecond)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.index) != 0 {
		t.Fatalf("index not cleaned up: %v", b.index)
	}
}

// Protocol violations close the connection with 1008 and say why.
func TestProtocolViolationsCloseTheConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		msg    string
		reason string
	}{
		"not json":     {`{`, "not valid JSON"},
		"unknown type": {`{"type":"hello"}`, `unknown message type "hello"`},
		"no sub":       {`{"type":"subscribe","stream":"logs"}`, "sub must be"},
		"long sub":     {`{"type":"subscribe","sub":"` + strings.Repeat("x", 65) + `","stream":"logs"}`, "sub must be"},
	} {
		t.Run(name, func(t *testing.T) {
			b, url := newTestBroker(t, Config{ClientBuffer: 4, MaxSubscriptions: 2})
			conn, resp, err := websocket.Dial(t.Context(), url, nil)
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.CloseNow() })
			for line := range strings.SplitSeq(tc.msg, "\n") {
				if werr := conn.Write(t.Context(), websocket.MessageText, []byte(line)); werr != nil {
					t.Fatal(werr)
				}
			}
			_, _, err = conn.Read(t.Context())
			var ce websocket.CloseError
			if !errors.As(err, &ce) || ce.Code != websocket.StatusPolicyViolation || !strings.Contains(ce.Reason, tc.reason) {
				t.Fatalf("read = %v, want a 1008 close saying %q", err, tc.reason)
			}
			testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 0 && len(b.index) == 0 })
		})
	}
}

// A refused subscribe gets an error message naming it; the connection and
// its other subscriptions carry on, and a refusal changes nothing else.
func TestRefusedSubscribesGetAnErrorAndTheConnectionCarriesOn(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 16, MaxSubscriptions: 2})
	ws := dial(t, b, url)
	subscribe(t, b, ws, "f", StreamFleet, nil)
	for _, tc := range []struct{ msg, sub, code, text string }{
		{`{"type":"subscribe","sub":"t","stream":"telemetry"}`, "t", CodeTelemetryRequiresDroneID, "needs filter.drone_id"},
		{`{"type":"subscribe","sub":"w","stream":"weather"}`, "w", CodeUnknownStream, `unknown stream "weather"`},
		{`{"type":"subscribe","sub":"s","stream":"fleet","filter":{"severity":["WARN"]}}`, "s", CodeFilterNotSupported, "no severity or source"},
		{`{"type":"subscribe","sub":"src","stream":"telemetry","filter":{"drone_id":"d","source":"kernel"}}`, "src", CodeFilterNotSupported, "no severity or source"},
		{`{"type":"subscribe","sub":"v","stream":"logs","filter":{"severity":["warn"]}}`, "v", CodeUnknownSeverity, `unknown severity "warn"`},
	} {
		ws.WriteJSON(json.RawMessage(tc.msg))
		m := readMessage(t, ws)
		if m.Type != TypeError || m.Sub != tc.sub || m.Code != tc.code || !strings.Contains(m.Text, tc.text) || m.Seq == 0 {
			t.Fatalf("%s: got %+v", tc.msg, m)
		}
	}

	// One more fits (two in all); a third is refused; replacing an existing
	// one is not a third.
	subscribe(t, b, ws, "l", StreamLogs, nil)
	ws.Subscribe("x", StreamCommands, nil)
	if m := readMessage(t, ws); m.Type != TypeError || m.Sub != "x" || m.Code != CodeTooManySubscriptions {
		t.Fatalf("over the cap: %+v", m)
	}
	ws.Subscribe("l", StreamLogs, Filter{DroneID: "drn-0001"})
	testutil.Eventually(t, 2*time.Second, func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return len(b.index[StreamLogs]["drn-0001"]) == 1
	})

	// The fleet subscription still works, on the same connection.
	b.Publish(StreamFleet, map[string]int{"n": 1})
	if m := readMessage(t, ws); m.Type != TypeEvent || m.Sub != "f" {
		t.Fatalf("after the refusals: %+v", m)
	}
	if b.Clients() != 1 || b.Subscriptions(StreamFleet) != 1 || b.Subscriptions(StreamCommands) != 0 || b.Subscriptions(StreamTelemetry) != 0 {
		t.Fatalf("clients %d, subscriptions changed", b.Clients())
	}
}

// Every PingInterval a client gets a heartbeat, numbered like any message.
func TestHeartbeatsKeepAQuietConnectionVisiblyAlive(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 4, PingInterval: 30 * time.Millisecond})
	ws := dial(t, b, url)
	for want := int64(1); want <= 3; want++ {
		if m := readMessage(t, ws); m.Type != TypeHeartbeat || m.Seq != want || m.Sub != "" || m.Stream != "" {
			t.Fatalf("message %d = %+v, want a heartbeat", want, m)
		}
	}
}

// A heartbeat that cannot be written stops the writer.
func TestWriterStopsWhenAHeartbeatFails(t *testing.T) {
	b := New(Config{ClientBuffer: 1, PingInterval: 10 * time.Millisecond})
	c := newClient(nil, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.writeLoop(t.Context(), c, func(Message) error { return errors.New("connection reset") })
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("writer kept going after a failed heartbeat")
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

// sub subscribes the harness's client to stream as id, taking every drone.
// It is made directly, without the subscribe message's checks, so a test can
// take every drone's telemetry with plain published data.
func (h *writerHarness) sub(t *testing.T, id, stream string) {
	t.Helper()
	s := &subscription{id: id, stream: stream, client: h.c}
	s.active.Store(true)
	if err := h.b.subscribe(h.c, s); err != nil {
		t.Fatal(err)
	}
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
		return fmt.Sprintf("%d %s event %s", m.Seq, m.Sub, m.Data)
	}
	return fmt.Sprintf("%d %s %s %d", m.Seq, m.Sub, m.Type, m.Count)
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

// A drop on a quiet state stream is followed by a resync for that
// subscription in the next writer cycle: it jumps ahead of the older event
// still queued (1), with nothing more published.
func TestResyncFollowsAStateStreamDropWithinOneWriterCycle(t *testing.T) {
	h := startWriter(t, 1)
	h.sub(t, "f", StreamFleet)
	h.busy(t, StreamFleet, 0)
	h.b.Publish(StreamFleet, 1) // fills the buffer
	h.b.Publish(StreamFleet, 2) // dropped
	h.b.Publish(StreamFleet, 3) // dropped: coalesced into the same resync

	got := h.read(t, 3)
	want := []string{"1 f event 0", "2 f resync 0", "3 f event 1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	h.expectNothing(t)
}

// Drops on logs and telemetry are counted per subscription into skipped
// markers that wait their turn: each is queued behind the events queued
// before its drop, as soon as there is room, without anything more being
// published. Each marker counts the drops since that subscription's
// previous one.
func TestSkippedMarkersLandWhereTheDropHappened(t *testing.T) {
	h := startWriter(t, 2)
	h.sub(t, "l", StreamLogs)
	h.busy(t, StreamLogs, 0)
	h.b.Publish(StreamLogs, 1) // queued
	h.b.Publish(StreamLogs, 2) // queued: the buffer is full
	h.b.Publish(StreamLogs, 3) // dropped
	h.b.Publish(StreamLogs, 4) // dropped

	got := h.read(t, 4)
	want := []string{"1 l event 0", "2 l event 1", "3 l event 2", "4 l skipped 2"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	h.expectNothing(t)

	// A second burst is counted from zero again.
	h.busy(t, StreamLogs, 5)
	h.b.Publish(StreamLogs, 6)
	h.b.Publish(StreamLogs, 7) // full
	h.b.Publish(StreamLogs, 8) // dropped
	h.b.Publish(StreamLogs, 9) // dropped
	got = h.read(t, 4)
	want = []string{"5 l event 5", "6 l event 6", "7 l event 7", "8 l skipped 2"}
	if !slices.Equal(got, want) {
		t.Fatalf("second burst: got %q\nwant %q", got, want)
	}
	h.expectNothing(t)
}

// Several subscriptions with drops each get their marker, one per slot as
// the queue drains, in subscription order, each behind its own earlier events.
func TestSkippedMarkersOfSeveralSubscriptions(t *testing.T) {
	h := startWriter(t, 1)
	h.sub(t, "l", StreamLogs)
	h.sub(t, "t", StreamTelemetry)
	h.busy(t, StreamTelemetry, 0)
	h.b.Publish(StreamTelemetry, 1) // queued: full
	h.b.Publish(StreamLogs, 1)      // dropped
	h.b.Publish(StreamLogs, 2)      // dropped
	h.b.Publish(StreamTelemetry, 2) // dropped

	got := h.read(t, 4)
	want := []string{"1 t event 0", "2 t event 1", "3 l skipped 2", "4 t skipped 1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	h.expectNothing(t)
}

// The enqueue side of the marker rule: an event of a subscription that owes
// a marker goes in behind the marker once the queue has drained to half,
// and until then is dropped, adding to the marker's count.
func TestAnEventGoesInBehindItsSubscriptionsOwedMarker(t *testing.T) {
	c := newClient(nil, 2)
	s := &subscription{id: "l", stream: StreamLogs, client: c}
	s.active.Store(true)
	c.skipped[s] = 3
	c.enqueue(s, json.RawMessage(`9`))
	if first, second := <-c.send, <-c.send; first.count != 3 || second.count != 0 || string(second.data) != "9" || len(c.skipped) != 0 {
		t.Fatalf("queued %+v then %+v", first, second)
	}

	c.send <- outgoing{sub: s, data: json.RawMessage(`1`)}
	c.send <- outgoing{sub: s, data: json.RawMessage(`2`)} // full
	c.skipped[s] = 3
	c.enqueue(s, json.RawMessage(`10`))
	if c.skipped[s] != 4 || c.dropped != 1 {
		t.Fatalf("owed %d, dropped %d; want the event counted with the owed drops", c.skipped[s], c.dropped)
	}

	// A free slot is not enough while the queue is more than half full.
	wide := newClient(nil, 4)
	w := &subscription{id: "l", stream: StreamLogs, client: wide}
	w.active.Store(true)
	for range 3 {
		wide.send <- outgoing{sub: w, data: json.RawMessage(`0`)}
	}
	wide.skipped[w] = 1
	wide.enqueue(w, json.RawMessage(`1`))
	if wide.skipped[w] != 2 || len(wide.send) != 3 {
		t.Fatalf("owed %d, queued %d; want the event dropped until the queue drains", wide.skipped[w], len(wide.send))
	}
	if m := wide.afterTake(); len(m) != 0 || len(wide.send) != 3 {
		t.Fatalf("a marker queued above half full: %d queued", len(wide.send))
	}
	<-wide.send // two left: half
	wide.afterTake()
	if len(wide.send) != 3 || wide.skipped[w] != 0 {
		t.Fatalf("queued %d, owed %d; want the marker queued once drained", len(wide.send), wide.skipped[w])
	}
}

// A client overloaded for a while still gets mostly events: each skipped
// marker is followed by up to half a buffer of them, not by more markers.
// The counts still add up to the drops.
func TestAnOverloadedClientStillGetsEvents(t *testing.T) {
	b := New(Config{ClientBuffer: 64, LogRate: 1 << 30}) // the client, not the rate cap, is the limit here
	c := newClient(nil, 64)
	b.clients[c] = struct{}{}
	if err := b.handle(c, []byte(`{"type":"subscribe","sub":"l","stream":"logs"}`)); err != nil {
		t.Fatal(err)
	}
	var events, markers, reported int64
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.writeLoop(ctx, c, func(m Message) error {
			if m.Type == TypeSkipped {
				markers++
				reported += m.Count
			} else {
				events++
			}
			time.Sleep(100 * time.Microsecond) // a slow client
			return nil
		})
	}()
	var published int64
	for start := time.Now(); time.Since(start) < 300*time.Millisecond; published++ {
		b.Publish(StreamLogs, published) // far faster than the client
	}
	// Let the queue drain, then stop the writer.
	testutil.Eventually(t, 5*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.send) == 0 && len(c.skipped) == 0
	})
	time.Sleep(10 * time.Millisecond)
	cancel()
	<-done
	if markers == 0 {
		t.Fatal("nothing was dropped, so the test did not overload the client")
	}
	if events < 10*markers {
		t.Fatalf("%d events and %d markers: an overloaded client gets mostly markers", events, markers)
	}
	if events+reported != published {
		t.Fatalf("%d events + %d reported drops != %d published", events, reported, published)
	}
}

// An unsubscribed subscription's queued events and pending markers are
// never sent, and use no seq.
func TestEndedSubscriptionsSendNothingMore(t *testing.T) {
	h := startWriter(t, 2)
	h.sub(t, "gone", StreamLogs)
	h.sub(t, "kept", StreamFleet)
	h.busy(t, StreamFleet, 0)
	h.b.Publish(StreamLogs, 1) // queued
	h.b.Publish(StreamLogs, 2) // queued
	h.b.Publish(StreamLogs, 3) // dropped: a pending skipped marker
	if err := h.b.handle(h.c, []byte(`{"type":"unsubscribe","sub":"gone"}`)); err != nil {
		t.Fatal(err)
	}
	if got := describe(h.next(t)); got != "1 kept event 0" {
		t.Fatalf("got %s", got)
	}
	// The writer passes over gone's queued events without sending them.
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.c.send) == 0 })
	h.b.Publish(StreamFleet, 4)
	if got := describe(h.next(t)); got != "2 kept event 4" {
		t.Fatalf("got %s, want the next seq", got)
	}
	h.expectNothing(t)
}

// A marker left by a drop that raced an unsubscribe is not sent either.
func TestMarkersOfEndedSubscriptionsAreDropped(t *testing.T) {
	c := newClient(nil, 1)
	s := &subscription{id: "s", stream: StreamFleet, client: c}
	c.resync[s] = true
	c.skipped[s] = 3
	if m := c.afterTake(); len(m) != 0 || len(c.send) != 0 {
		t.Fatalf("markers of an inactive subscription: %+v, queued %d", m, len(c.send))
	}
	if len(c.resync) != 0 || len(c.skipped) != 0 {
		t.Fatal("markers not cleared")
	}
}

// The writer stops when a write fails: an event, a skipped marker, a resync
// it was woken for, or a resync it sends before a queued event.
func TestWriterStopsWhenAWriteFails(t *testing.T) {
	for name, tc := range map[string]struct {
		failOn string
		setup  func(c *client, logs, fleet *subscription)
	}{
		"event": {TypeEvent, func(c *client, logs, _ *subscription) { c.enqueue(logs, json.RawMessage(`1`)) }},
		"skipped": {TypeSkipped, func(c *client, logs, _ *subscription) {
			c.enqueue(logs, json.RawMessage(`1`))
			c.skipped[logs] = 2 // as if two earlier events were dropped
		}},
		"woken resync": {TypeResync, func(c *client, _, fleet *subscription) {
			for range 5 {
				c.enqueue(fleet, json.RawMessage(`1`)) // the fifth is dropped
			}
			for len(c.send) > 0 {
				<-c.send
			}
		}},
		"resync before an event": {TypeResync, func(c *client, logs, fleet *subscription) {
			c.enqueue(logs, json.RawMessage(`1`))
			c.resync[fleet] = true // pending, without a wake-up
		}},
	} {
		t.Run(name, func(t *testing.T) {
			b := New(Config{ClientBuffer: 4})
			c := newClient(nil, 4)
			b.clients[c] = struct{}{}
			for _, sub := range []string{`{"type":"subscribe","sub":"l","stream":"logs"}`, `{"type":"subscribe","sub":"f","stream":"fleet"}`} {
				if err := b.handle(c, []byte(sub)); err != nil {
					t.Fatal(err)
				}
			}
			tc.setup(c, c.subs["l"], c.subs["f"])
			done := make(chan struct{})
			go func() {
				defer close(done)
				b.writeLoop(t.Context(), c, func(m Message) error {
					if m.Type == tc.failOn {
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

// Resyncs of several subscriptions pending at once go out in subscription
// order, all ahead of the queued event.
func TestSeveralResyncsGoOutInOrder(t *testing.T) {
	h := startWriter(t, 1)
	h.sub(t, "a", StreamFleet)
	h.sub(t, "b", StreamAlerts)
	h.busy(t, StreamFleet, 0)
	h.b.Publish(StreamAlerts, 1) // queued: full
	h.b.Publish(StreamFleet, 2)  // dropped
	h.b.Publish(StreamAlerts, 3) // dropped
	got := h.read(t, 4)
	if want := []string{"1 a event 0", "2 a resync 0", "3 b resync 0", "4 b event 1"}; !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// rawClient dials without the wstest reader, so the test decides when (and
// whether) it reads.
func rawClient(t *testing.T, b *Broker, url string) *websocket.Conn {
	t.Helper()
	before := b.Clients()
	conn, resp, err := websocket.Dial(t.Context(), url, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(1 << 20)
	t.Cleanup(func() { _ = conn.CloseNow() })
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() > before })
	return conn
}

// droneFrame is telemetry of drone "d", which rawSubscribe's telemetry
// subscriptions take; it encodes as its number.
type droneFrame int

func (droneFrame) FilterFields() (droneID, level, source string) { return "d", "", "" }

func rawSubscribe(t *testing.T, b *Broker, conn *websocket.Conn, sub, stream string) {
	t.Helper()
	before := b.Subscriptions(stream)
	filter := ""
	if stream == StreamTelemetry {
		filter = `,"filter":{"drone_id":"d"}` // telemetry is one drone per subscription
	}
	msg := fmt.Appendf(nil, `{"type":"subscribe","sub":%q,"stream":%q%s}`, sub, stream, filter)
	if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Subscriptions(stream) > before })
}

// readAll reads from conn in the background until it closes, collecting the
// messages; quiet waits until nothing has arrived for a while.
type collector struct {
	mu   sync.Mutex
	got  []Message
	done chan struct{}
}

func collect(conn *websocket.Conn) *collector {
	c := &collector{done: make(chan struct{})}
	go func() {
		defer close(c.done)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var m Message
			if json.Unmarshal(data, &m) != nil {
				return
			}
			c.mu.Lock()
			c.got = append(c.got, m)
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

func (c *collector) quiet() []Message {
	n := -1
	for {
		time.Sleep(200 * time.Millisecond)
		c.mu.Lock()
		if len(c.got) == n {
			defer c.mu.Unlock()
			return slices.Clone(c.got)
		}
		n = len(c.got)
		c.mu.Unlock()
	}
}

// The "Done when" check: on the same stream, a client that does not read
// falls behind and is sent a resync, while a fast client receives every
// event, in order, with nothing skipped.
func TestASlowClientGetsResyncWhileAFastOneGetsEverything(t *testing.T) {
	// A write blocked on the slow client may wait for as long as the test
	// takes, however slow the machine: the client reads only at the end.
	b, url := newTestBroker(t, Config{ClientBuffer: 16, WriteTimeout: time.Minute})
	fast := rawClient(t, b, url)
	rawSubscribe(t, b, fast, "f", StreamFleet)
	slow := rawClient(t, b, url)
	rawSubscribe(t, b, slow, "f", StreamFleet)
	fastGot := collect(fast)

	// Big events, so the slow client's socket buffers fill and then its
	// 16-message queue; the fast client is kept in step, 10 events at a time.
	const events = 400
	payload := strings.Repeat("x", 64<<10)
	for i := range events {
		b.Publish(StreamFleet, map[string]any{"i": i, "pad": payload})
		if i%10 == 9 {
			testutil.Eventually(t, 5*time.Second, func() bool { return fastGot.count() == i+1 })
		}
	}

	for i, m := range fastGot.quiet() {
		var e struct{ I int }
		if m.Type != TypeEvent || m.Seq != int64(i+1) || json.Unmarshal(m.Data, &e) != nil || e.I != i {
			t.Fatalf("fast client message %d = %s", i, describe(m))
		}
	}

	// The slow client now reads what it was sent: fewer events, a resync
	// after the drops, and seq without a gap.
	slowGot := collect(slow).quiet()
	resyncs, delivered := 0, 0
	for i, m := range slowGot {
		if m.Seq != int64(i+1) {
			t.Fatalf("slow client message %d has seq %d", i, m.Seq)
		}
		switch m.Type {
		case TypeResync:
			resyncs++
			if m.Sub != "f" || m.Stream != StreamFleet {
				t.Fatalf("resync = %+v", m)
			}
		case TypeEvent:
			delivered++
		}
	}
	if resyncs == 0 || delivered >= events {
		t.Fatalf("slow client: %d events and %d resyncs, want drops reported by a resync", delivered, resyncs)
	}
}

// Under a flood, on a real connection: seq never jumps, skipped counts add up
// exactly to the drops of each subscription, each skipped marker sits exactly
// where its drops happened, and a state stream's drops are always followed
// by a resync, even when nothing more is published on it.
func TestFloodedClientIsToldAboutEveryDrop(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 1})
	conn := rawClient(t, b, url)
	streams := []string{StreamLogs, StreamTelemetry, StreamFleet}
	for _, s := range streams {
		rawSubscribe(t, b, conn, s, s) // each subscription named after its stream; telemetry for drone "d"
	}
	// Read from the start, so only the broker's buffer is ever full.
	reader := collect(conn)

	const perStream = 3_000
	for i := range perStream {
		for _, s := range streams {
			if s == StreamTelemetry {
				b.Publish(s, droneFrame(i))
				continue
			}
			b.Publish(s, i)
		}
	}
	got := reader.quiet()

	delivered := map[string]int{} // events delivered so far, per subscription
	nextIndex := map[string]int{} // the lowest event index not yet seen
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
			reported[m.Sub] += int(m.Count)
		case TypeResync:
			resyncs = append(resyncs, k)
		case TypeEvent:
			var i int
			if err := json.Unmarshal(m.Data, &i); err != nil {
				t.Fatal(err)
			}
			if i < nextIndex[m.Sub] {
				t.Fatalf("seq %d: %s event %d out of order", m.Seq, m.Sub, i)
			}
			if m.Sub == StreamFleet {
				fleetEvents = append(fleetEvents, fleetEvent{k, i})
			} else if dropsBefore := i - delivered[m.Sub]; reported[m.Sub] != dropsBefore {
				// The markers sit exactly where the drops happened: before
				// this event, every drop so far has been reported, and none
				// that comes after it.
				t.Fatalf("seq %d: %s event %d follows %d drops, but markers so far report %d",
					m.Seq, m.Sub, i, dropsBefore, reported[m.Sub])
			}
			delivered[m.Sub]++
			nextIndex[m.Sub] = i + 1
		}
	}
	for _, s := range []string{StreamLogs, StreamTelemetry} {
		if drops := perStream - delivered[s]; reported[s] != drops {
			t.Errorf("%s: %d dropped but skipped markers report %d", s, drops, reported[s])
		}
	}
	// The broker counts the same drops, and every resync it sent.
	st := b.Stats()
	if st.Clients != 1 || st.Skipped[StreamLogs] != int64(reported[StreamLogs]) ||
		st.Skipped[StreamTelemetry] != int64(reported[StreamTelemetry]) || st.Resyncs != int64(len(resyncs)) {
		t.Errorf("stats = %+v, want 1 client, skipped %v and %d resyncs", st, reported, len(resyncs))
	}

	// Each fleet gap needs a resync sent after the drop and before the next
	// fleet event. A resync jumps the queue, so it may come ahead of older
	// events not yet sent when the drop happened: with a one-message buffer,
	// the one the writer has taken (it collects pending resyncs after taking
	// a message, before sending it) and the one queued. So the resync must
	// come after the fleet event three before the gap.
	resyncBetween := func(after, before int) bool {
		for _, r := range resyncs {
			if r > after && r < before {
				return true
			}
		}
		return false
	}
	lowerBound := func(j int) int { // position of the fleet event three before fleetEvents[j]
		if j >= 3 {
			return fleetEvents[j-3].pos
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
	if delivered[StreamLogs] == perStream && delivered[StreamTelemetry] == perStream && delivered[StreamFleet] == perStream {
		t.Fatal("nothing was dropped, so the test did not exercise a full buffer")
	}
}

// A client that stops answering pings is disconnected after two missed
// pongs; one that reads (and so answers) stays.
func TestPingsDisconnectAClientThatStopsAnswering(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 4, PingInterval: 50 * time.Millisecond})
	rawClient(t, b, url) // never reads, so never answers a ping
	answering := dial(t, b, url)
	testutil.Eventually(t, 5*time.Second, func() bool { return b.Clients() == 1 })
	// Still connected after several pings: only heartbeats arrive meanwhile.
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
		if m := readMessage(t, answering); m.Type != TypeHeartbeat {
			t.Fatalf("got %+v", m)
		}
	}
	if b.Clients() != 1 {
		t.Fatal("the answering client was disconnected")
	}
}

func TestPublishSkipsDataThatCannotBeEncoded(t *testing.T) {
	var logs testutil.SyncBuffer
	b, url := newTestBroker(t, Config{ClientBuffer: 4, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	b.Publish(StreamLogs, make(chan int)) // nobody subscribed: not even encoded
	if logs.String() != "" {
		t.Fatalf("encoded with no subscriber: %s", logs.String())
	}
	ws := dial(t, b, url)
	subscribe(t, b, ws, "l", StreamLogs, nil)
	b.Publish(StreamLogs, make(chan int))
	ws.ExpectNoMessage(100 * time.Millisecond)
	if !strings.Contains(logs.String(), "cannot encode") {
		t.Fatalf("logs: %s", logs.String())
	}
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
	b, url := newTestBroker(t, Config{ClientBuffer: 4})
	ws := dial(t, b, url)
	subscribe(t, b, ws, "l", StreamLogs, nil)

	b.Close(t.Context())
	if code := ws.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("close code = %v, want 1001", code)
	}
	late := wstest.Dial(t, url)
	if code := late.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("late client close code = %v, want 1001", code)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 0 && b.Subscriptions(StreamLogs) == 0 })

	// A subscribe that races the close is refused.
	c := newClient(nil, 1)
	if err := b.handle(c, []byte(`{"type":"subscribe","sub":"l","stream":"logs"}`)); err == nil {
		t.Fatal("subscribed after Close")
	}
}

// A client that never answers the close handshake cannot hold up Close past its deadline.
func TestCloseReturnsByTheDeadline(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 4})
	rawClient(t, b, url) // never reads, so never answers the close

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	b.Close(ctx)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Close took %v; want it bounded by the 200ms deadline", took)
	}
}

// A client that leaves is forgotten with its subscriptions.
func TestAClientThatLeavesIsForgotten(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 1})
	conn := rawClient(t, b, url)
	rawSubscribe(t, b, conn, "l", StreamLogs)
	_ = conn.CloseNow()
	testutil.Eventually(t, 5*time.Second, func() bool { return b.Clients() == 0 && b.Subscriptions(StreamLogs) == 0 })
}

// A client that missed messages says so in the log when it is removed.
func TestRemovingAClientThatMissedMessagesLogsIt(t *testing.T) {
	var logs testutil.SyncBuffer
	b := New(Config{ClientBuffer: 1, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	c := newClient(nil, 1)
	b.add(c)
	if err := b.handle(c, []byte(`{"type":"subscribe","sub":"l","stream":"logs"}`)); err != nil {
		t.Fatal(err)
	}
	b.Publish(StreamLogs, 1)
	b.Publish(StreamLogs, 2) // dropped
	b.remove(c)
	if b.Clients() != 0 || b.Subscriptions(StreamLogs) != 0 || !strings.Contains(logs.String(), "dropped=1") {
		t.Fatalf("clients %d, subscriptions %d, logs: %s", b.Clients(), b.Subscriptions(StreamLogs), logs.String())
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	b := New(Config{})
	if b.cfg.ClientBuffer != 1 || b.cfg.PingInterval != DefaultPingInterval || b.cfg.MaxSubscriptions != DefaultMaxSubscriptions ||
		b.cfg.WriteTimeout != DefaultWriteTimeout || b.log == nil {
		t.Fatalf("defaults not applied: %+v", b.cfg)
	}
}

// Refusals queued before the writer wakes go out together, in order, ahead
// of pending resyncs.
func TestRefusalsQueuedTogetherGoOutInOrder(t *testing.T) {
	c := newClient(nil, 1)
	s := &subscription{id: "f", stream: StreamFleet, client: c}
	s.active.Store(true)
	c.resync[s] = true
	c.refuse("a", refusal{CodeUnknownStream, "first"}, 4)
	c.refuse("b", refusal{CodeTooManySubscriptions, "second"}, 4) // the writer is already woken
	var got []string
	for _, m := range c.resyncsNow() {
		got = append(got, m.Type+" "+m.Sub+" "+m.Code)
	}
	if want := []string{"error a unknown_stream", "error b too_many_subscriptions", "resync f "}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if len(c.notify) != 1 {
		t.Fatalf("notify holds %d, want one wake-up", len(c.notify))
	}
}

// A refused resubscribe ends the subscription it would have replaced: an
// error for a sub means the sub is not subscribed.
func TestARefusedResubscribeEndsTheOldSubscription(t *testing.T) {
	b, url := newTestBroker(t, Config{ClientBuffer: 16})
	ws := dial(t, b, url)
	subscribe(t, b, ws, "l", StreamLogs, nil)
	subscribe(t, b, ws, "f", StreamFleet, nil)
	ws.Subscribe("l", StreamLogs, Filter{Severity: []string{"warn"}})
	if m := readMessage(t, ws); m.Type != TypeError || m.Sub != "l" || m.Code != CodeUnknownSeverity {
		t.Fatalf("got %+v", m)
	}
	if b.Subscriptions(StreamLogs) != 0 || b.Subscriptions(StreamFleet) != 1 {
		t.Fatalf("logs %d, fleet %d subscriptions", b.Subscriptions(StreamLogs), b.Subscriptions(StreamFleet))
	}
	b.Publish(StreamLogs, logLine{Text: "not for l any more"})
	b.Publish(StreamFleet, 1)
	if m := readMessage(t, ws); m.Sub != "f" {
		t.Fatalf("got %+v, want the fleet event only", m)
	}
}

// Client text echoed in an error is clipped.
func TestRefusalsClipTheClientsText(t *testing.T) {
	if got := clip(strings.Repeat("x", 100)); len(got) != maxSubIDLen+len("…") {
		t.Fatalf("clip = %d bytes", len(got))
	}
	if got := clip("short"); got != "short" {
		t.Fatalf("clip = %q", got)
	}
}

// A client that sends refused subscribes faster than it reads them is
// disconnected once MaxSubscriptions refusals wait unread.
func TestUnreadRefusalsAreBounded(t *testing.T) {
	b := New(Config{ClientBuffer: 4, MaxSubscriptions: 3})
	c := newClient(nil, 4)
	bad := []byte(`{"type":"subscribe","sub":"t","stream":"telemetry"}`)
	for i := range 3 {
		if err := b.handle(c, bad); err != nil {
			t.Fatalf("refusal %d: %v", i, err)
		}
	}
	err := b.handle(c, bad)
	if _, ok := errors.AsType[policyError](err); !ok {
		t.Fatalf("a fourth unread refusal: err = %v, want a policy violation", err)
	}
	c.resyncsNow() // read: room again
	if err := b.handle(c, bad); err != nil {
		t.Fatalf("after reading: %v", err)
	}
}

// The "Done when" check for the rate cap: each logs subscription gets at most
// LogRate lines a second; the rest are reported as skipped, the divider
// right where they were dropped, and the count starts over each second.
// Other streams are not capped.
func TestLogsAreCappedPerSubscriptionAndSecond(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	b, url := newTestBroker(t, Config{ClientBuffer: 64, LogRate: 3, Clock: clk})
	ws := dial(t, b, url)
	subscribe(t, b, ws, "l", StreamLogs, nil)
	subscribe(t, b, ws, "w", StreamLogs, Filter{Severity: []string{"WARN"}}) // its own cap
	subscribe(t, b, ws, "f", StreamFleet, nil)
	line := func(n int, level string) logLine {
		return logLine{Drone: "drn-0001", Level: level, Text: fmt.Sprint(n)}
	}

	for n := 1; n <= 5; n++ {
		b.Publish(StreamLogs, line(n, "INFO"))
	}
	b.Publish(StreamLogs, line(6, "WARN")) // over l's cap, within w's
	for n := range 5 {
		b.Publish(StreamFleet, n) // not capped
	}
	// Where l's divider falls among the other subscriptions' messages
	// depends on when the writer first takes one; within l it is exact.
	// Markers may split one gap (counts add up), and the part owed for
	// line 6 may queue behind f's events, so read until l's skipped counts
	// reach all 3 dropped lines.
	bySub := map[string][]string{}
	skippedL := int64(0)
	for i := 0; len(bySub["f"]) < 5 || len(bySub["w"]) < 1 || len(bySub["l"]) < 3 || skippedL < 3; i++ {
		m := readMessage(t, ws)
		if m.Seq != int64(i+1) {
			t.Fatalf("message %d has seq %d", i, m.Seq)
		}
		d := m.Type
		switch m.Type {
		case TypeEvent:
			var l logLine
			if json.Unmarshal(m.Data, &l) == nil && l.Text != "" {
				d = l.Text
			} else {
				d = string(m.Data)
			}
		case TypeSkipped:
			d = "skipped"
			skippedL += m.Count
		}
		if len(bySub[m.Sub]) == 0 || d != "skipped" || bySub[m.Sub][len(bySub[m.Sub])-1] != "skipped" {
			bySub[m.Sub] = append(bySub[m.Sub], d)
		}
	}
	// 3 lines over l's cap of 3 in the first second: lines 4 and 5, and 6 (WARN).
	if fmt.Sprint(bySub) != "map[f:[0 1 2 3 4] l:[1 2 3 skipped] w:[6]]" || skippedL != 3 {
		t.Fatalf("got %v, %d skipped", bySub, skippedL)
	}

	// A new second: three more, after the divider for the line dropped
	// just before.
	b.Publish(StreamLogs, line(7, "INFO")) // still the first second: dropped
	clk.Advance(time.Second)
	for n := 8; n <= 9; n++ {
		b.Publish(StreamLogs, line(n, "INFO"))
	}
	// seq depends on how many parts the first divider came in: compare
	// without it.
	var got []string
	for range 3 {
		d := describeEvent(readMessage(t, ws))
		got = append(got, d[strings.IndexByte(d, ' ')+1:])
	}
	if want := []string{"skipped l/logs 1", "l/logs 8", "l/logs 9"}; !slices.Equal(got, want) {
		t.Fatalf("second window: got %q\nwant %q", got, want)
	}
	ws.ExpectNoMessage(50 * time.Millisecond)
}

// Lines the cap dropped in a burst that is followed by silence are still
// reported: within a second, with nothing else sent.
func TestCappedLinesAreReportedEvenWhenNothingFollows(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	b, url := newTestBroker(t, Config{ClientBuffer: 64, LogRate: 3, Clock: clk})
	ws := dial(t, b, url)
	subscribe(t, b, ws, "l", StreamLogs, nil)
	for n := 1; n <= 5; n++ {
		b.Publish(StreamLogs, logLine{Drone: "drn-0001", Text: fmt.Sprint(n)})
	}
	// The divider may come out in parts as the writer takes lines 1-3 (the
	// counts add up), always after line 3; whatever is still owed then comes
	// out on the next once-a-second tick, with nothing else sent.
	var events []string
	skipped := int64(0)
	read := func() {
		t.Helper()
		m := readMessage(t, ws)
		switch {
		case m.Type == TypeEvent:
			if skipped > 0 {
				t.Fatalf("line %s after a divider", m.Data)
			}
			events = append(events, describeEvent(m))
		case m.Type == TypeSkipped && m.Sub == "l":
			skipped += m.Count
		default:
			t.Fatalf("got %+v", m)
		}
	}
	for len(events) < 3 {
		read()
	}
	if want := []string{"1 l/logs 1", "2 l/logs 2", "3 l/logs 3"}; !slices.Equal(events, want) {
		t.Fatalf("got %q", events)
	}
	if skipped < 2 {
		clk.WaitForWaiters(t, 1, 2*time.Second)
		clk.Advance(time.Second)
		for skipped < 2 {
			read()
		}
	}
	if skipped != 2 {
		t.Fatalf("%d lines reported skipped, want 2", skipped)
	}
}

// A write that fails on the once-a-second marker tick stops the writer.
func TestWriterStopsWhenAWriteFailsOnTheMarkerTick(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	b := New(Config{ClientBuffer: 1, Clock: clk})
	c := newClient(nil, 1)
	s := &subscription{id: "f", stream: StreamFleet, client: c}
	s.active.Store(true)
	c.resync[s] = true // pending, without a wake-up
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.writeLoop(t.Context(), c, func(Message) error { return errors.New("connection reset") })
	}()
	clk.WaitForWaiters(t, 1, 2*time.Second)
	clk.Advance(time.Second)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("writer kept going after a failed write")
	}
}
