package simulator

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/kerneltest"
)

func fleetConfig(t *testing.T, serverURL string, count, offset int, interval time.Duration) FleetConfig {
	t.Helper()
	drone := droneConfig(serverURL, kerneltest.BuildMockgen(t), kerneltest.ShortDir(t))
	drone.Agent.TelemetryInterval = interval
	return FleetConfig{Drone: drone, Count: count, IDOffset: offset}
}

// runFleet starts the fleet and returns a function that stops it and returns its error.
func runFleet(t *testing.T, cfg FleetConfig) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunFleet(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	var once atomic.Bool
	stop = func() error {
		if !once.CompareAndSwap(false, true) {
			return nil
		}
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the fleet did not stop")
			return nil
		}
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

func TestFleetOf100DronesSendsFromDistinctIDs(t *testing.T) {
	collector := newLogCollector(t)
	// Many drones in-process run the Go emitter.
	cfg := fleetConfig(t, collector.url, 100, 0, 200*time.Millisecond)
	cfg.CKernelDrones = new(0)
	var readies atomic.Int32
	cfg.OnReady = func() { readies.Add(1) }
	stop := runFleet(t, cfg)

	testutil.Eventually(t, 15*time.Second, func() bool { return len(collector.firstFrames()) == 100 && readies.Load() == 1 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	ids := slices.Sorted(func(yield func(string) bool) {
		for id := range collector.firstFrames() {
			if !yield(id) {
				return
			}
		}
	})
	if ids[0] != "drn-0001" || ids[99] != "drn-0100" {
		t.Fatalf("drone IDs run %s to %s, want drn-0001 to drn-0100", ids[0], ids[99])
	}
	if n := readies.Load(); n != 1 {
		t.Fatalf("OnReady called %d times, want once", n)
	}
}

func TestFleetNumbersDronesFromTheOffset(t *testing.T) {
	collector := newLogCollector(t)
	stop := runFleet(t, fleetConfig(t, collector.url, 3, 41, 50*time.Millisecond))
	testutil.Eventually(t, 5*time.Second, func() bool { return len(collector.firstFrames()) == 3 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"drn-0042", "drn-0043", "drn-0044"} {
		if _, ok := collector.firstFrames()[id]; !ok {
			t.Errorf("no telemetry from %s (got %v)", id, collector.firstFrames())
		}
	}
}

func TestFleetStaggersDroneStartsOverTheFirstInterval(t *testing.T) {
	const count, interval = 10, time.Second
	collector := newLogCollector(t)
	stop := runFleet(t, fleetConfig(t, collector.url, count, 0, interval))
	testutil.Eventually(t, 5*time.Second, func() bool { return len(collector.firstFrames()) == count })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	first := collector.firstFrames()
	earliest, latest := first["drn-0001"], first["drn-0001"]
	for _, at := range first {
		if at.Before(earliest) {
			earliest = at
		}
		if at.After(latest) {
			latest = at
		}
	}
	// Ideally spread over (count-1)/count of the interval; a loaded machine
	// can delay starts, so allow generous slack above.
	if spread := latest.Sub(earliest); spread < interval/2 || spread >= 2*interval {
		t.Fatalf("first frames spread over %v, want about %v", spread, interval*(count-1)/count)
	}
}

func TestFleetStopsWhenADroneFails(t *testing.T) {
	cfg := fleetConfig(t, "http://127.0.0.1:1", 3, 0, time.Hour)
	cfg.Drone.GeneratorCmd = GeneratorCommand{"mockgen"} // no {socket}: every C drone fails
	done := make(chan error, 1)
	go func() { done <- RunFleet(t.Context(), cfg, slog.New(slog.DiscardHandler)) }()
	select {
	case err := <-done:
		// Only the first drone started; the others were still waiting their turn.
		if err == nil || !strings.Contains(err.Error(), "drn-0001") || strings.Contains(err.Error(), "drn-0002") {
			t.Fatalf("RunFleet = %v, want drn-0001's error only", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fleet kept running after a drone failed")
	}
}

func TestFleetConfigErrors(t *testing.T) {
	for _, cfg := range []FleetConfig{{Count: 0}, {Count: 1, IDOffset: -1}, {Count: 1, CKernelDrones: new(-1)}} {
		if err := RunFleet(t.Context(), cfg, slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("%+v: want an error", cfg)
		}
	}
}

func TestFleetStopsWhileStaggering(t *testing.T) {
	cfg := fleetConfig(t, "http://127.0.0.1:1", 2, 0, time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := RunFleet(ctx, cfg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
}

func TestFleetClientKeepsThreeIdleConnectionsPerDrone(t *testing.T) {
	tr, ok := newFleetClient(100).Transport.(*http.Transport)
	if !ok || tr.MaxIdleConns != 300 || tr.MaxIdleConnsPerHost != 300 {
		t.Fatalf("transport = %+v", tr)
	}
}

func TestReadyCounterFiresOnceAllAreReady(t *testing.T) {
	var fired int
	r := newReadyCounter(3, func() { fired++ })
	for i, want := range []int{0, 0, 1} {
		r.done()
		if fired != want {
			t.Fatalf("after %d ready: fired %d times, want %d", i+1, fired, want)
		}
	}
	newReadyCounter(1, nil).done() // no callback: nothing to call
}

func TestFleetRunsTheFirstCKernelDronesOnTheCGenerator(t *testing.T) {
	collector := newLogCollector(t)
	cfg := fleetConfig(t, collector.url, 4, 0, 50*time.Millisecond)
	cfg.CKernelDrones = new(2)
	var generators atomic.Int32
	cfg.Drone.OnGeneratorStart = func(int) { generators.Add(1) }
	var ready atomic.Bool
	cfg.OnReady = func() { ready.Store(true) }
	stop := runFleet(t, cfg)
	// Ready means every drone's kernel logs flow, C and Go alike.
	testutil.Eventually(t, 10*time.Second, ready.Load)
	// Their logs then reach the server, within a batch interval.
	testutil.Eventually(t, 10*time.Second, func() bool {
		kernelLogs := map[string]bool{}
		for _, id := range collector.logDrones() {
			kernelLogs[id] = true
		}
		return kernelLogs["drn-0001"] && kernelLogs["drn-0002"] && kernelLogs["drn-0003"] && kernelLogs["drn-0004"]
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if n := generators.Load(); n != 2 {
		t.Fatalf("%d C generators started, want 2", n)
	}
}

func TestParseCKernelDrones(t *testing.T) {
	if got, err := ParseCKernelDrones("all"); err != nil || got != nil {
		t.Errorf(`ParseCKernelDrones("all") = %v, %v; want nil`, got, err)
	}
	for in, want := range map[string]int{"0": 0, "5": 5, "1000": 1000} {
		if got, err := ParseCKernelDrones(in); err != nil || got == nil || *got != want {
			t.Errorf("ParseCKernelDrones(%q) = %v, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ALL", "-1", "1.5", "five", " 5"} {
		if _, err := ParseCKernelDrones(in); err == nil {
			t.Errorf("ParseCKernelDrones(%q) succeeded", in)
		}
	}
}

func TestCDrones(t *testing.T) {
	for _, c := range []struct {
		setting     *int
		count, want int
	}{
		{nil, 10, 10}, {new(0), 10, 0}, {new(5), 10, 5}, {new(10), 10, 10}, {new(50), 10, 10},
	} {
		if got := (FleetConfig{Count: c.count, CKernelDrones: c.setting}).CDrones(); got != c.want {
			t.Errorf("CKernelDrones %v of %d drones: %d on C, want %d", c.setting, c.count, got, c.want)
		}
	}
}
