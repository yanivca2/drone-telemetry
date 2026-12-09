package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"drone-telemetry/internal/testutil"
)

// droneChange is a fleet delta as a test publishes it.
type droneChange struct {
	Drone string `json:"drone_id"`
	N     int    `json:"n"`
}

func (d droneChange) FilterFields() (droneID, level, source string) { return d.Drone, "", "" }

type summaryCounts struct {
	Kind  string `json:"kind"`
	Total int    `json:"total"`
}

// startFeed runs a feed on a fake clock until the test ends, with a
// subscriber to the whole fleet stream.
func startFeed(t *testing.T, buffer int, summary func() any) (*FleetFeed, *testutil.FakeClock, *writerHarness) {
	t.Helper()
	h := startWriter(t, buffer)
	h.sub(t, "f", StreamFleet)
	clk := testutil.NewFakeClock(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	f := NewFleetFeed(h.b, FleetConfig{Clock: clk, Summary: summary})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	clk.WaitForWaiters(t, 2, 5*time.Second)
	return f, clk, h
}

// The "Done when" check: 1,000 changes within one interval reach a
// subscriber as at most one delta per drone, each the drone's newest, all
// in one batch event; a subscription for one drone gets that drone's newest
// delta alone.
func TestFleetDeltasAreCoalescedPerDrone(t *testing.T) {
	f, clk, h := startFeed(t, 16, nil)
	if err := h.b.handle(h.c, []byte(`{"type":"subscribe","sub":"one","stream":"fleet","filter":{"drone_id":"drn-0042"}}`)); err != nil {
		t.Fatal(err)
	}
	const drones, perDrone = 100, 10
	for n := range perDrone {
		for d := range drones {
			f.Publish(StreamFleet, droneChange{Drone: fmt.Sprintf("drn-%04d", d), N: n})
		}
	}
	h.expectNothing(t) // nothing before the interval ends
	clk.Advance(DefaultDeltaInterval)

	if got := describe(h.next(t)); got != `1 one event {"drone_id":"drn-0042","n":9}` {
		t.Fatalf("one-drone subscription got %s", got)
	}
	m := h.next(t)
	var batch struct {
		Kind   string
		Drones []droneChange
	}
	if err := json.Unmarshal(m.Data, &batch); err != nil || m.Sub != "f" || batch.Kind != KindDrones || len(batch.Drones) != drones {
		t.Fatalf("batch = %s (%v)", m.Data, err)
	}
	seen := map[string]bool{}
	for i, c := range batch.Drones {
		if seen[c.Drone] {
			t.Fatalf("a second delta for %s in one interval", c.Drone)
		}
		seen[c.Drone] = true
		if want := fmt.Sprintf("drn-%04d", i); c.Drone != want || c.N != perDrone-1 {
			t.Fatalf("delta %d = %+v, want %s's newest (%d), in drone order", i, c, want, perDrone-1)
		}
	}
	h.expectNothing(t)

	// The next interval carries only the drones that changed in it, and an
	// interval with no change sends nothing.
	f.Publish(StreamFleet, droneChange{Drone: "drn-0007", N: 99})
	clk.Advance(DefaultDeltaInterval)
	if got := describe(h.next(t)); got != `3 f event {"kind":"drones","drones":[{"drone_id":"drn-0007","n":99}]}` {
		t.Fatalf("got %s", got)
	}
	clk.Advance(DefaultDeltaInterval)
	h.expectNothing(t)
}

// The summary goes out every interval; other data passes straight through.
func TestFleetSummaryAndPassThrough(t *testing.T) {
	calls := 0
	f, clk, h := startFeed(t, 16, func() any { calls++; return summaryCounts{Kind: "summary", Total: calls} })
	h.sub(t, "l", StreamLogs)

	f.Publish(StreamLogs, 1)                              // another stream: at once
	f.Publish(StreamFleet, map[string]int{"no drone": 1}) // fleet data with no drone: at once
	f.Publish(StreamFleet, droneChange{Drone: "", N: 1})  // an empty drone: at once
	got := h.read(t, 3)
	want := []string{"1 l event 1", `2 f event {"no drone":1}`, `3 f event {"drone_id":"","n":1}`}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q\nwant %q", got, want)
		}
	}

	clk.Advance(DefaultSummaryInterval)
	if got := describe(h.next(t)); got != `4 f event {"kind":"summary","total":1}` {
		t.Fatalf("got %s", got)
	}
	clk.Advance(DefaultSummaryInterval)
	if got := describe(h.next(t)); got != `5 f event {"kind":"summary","total":2}` {
		t.Fatalf("got %s", got)
	}
}

// Deltas still pending when the feed stops are published, not lost.
func TestFleetFeedFlushesWhenItStops(t *testing.T) {
	h := startWriter(t, 16)
	h.sub(t, "f", StreamFleet)
	f := NewFleetFeed(h.b, FleetConfig{DeltaInterval: time.Hour, SummaryInterval: time.Hour})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	f.Publish(StreamFleet, droneChange{Drone: "drn-0001", N: 3})
	cancel()
	<-done
	if got := describe(h.next(t)); got != `1 f event {"kind":"drones","drones":[{"drone_id":"drn-0001","n":3}]}` {
		t.Fatalf("got %s", got)
	}
}

func TestNewFleetFeedAppliesDefaults(t *testing.T) {
	f := NewFleetFeed(New(Config{}), FleetConfig{})
	if f.cfg.DeltaInterval != DefaultDeltaInterval || f.cfg.SummaryInterval != DefaultSummaryInterval || f.cfg.Clock == nil {
		t.Fatalf("defaults not applied: %+v", f.cfg)
	}
}
