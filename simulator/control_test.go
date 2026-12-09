package simulator

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/testutil"
)

// controlHarness runs a fleet of Go-kernel drones with the control API in front.
type controlHarness struct {
	fleet     *Fleet
	collector *logCollector
	api       *httptest.Server
	cancel    context.CancelFunc
	done      chan error
}

func startControl(t *testing.T, count int, interval time.Duration) *controlHarness {
	t.Helper()
	h := &controlHarness{collector: newLogCollector(t), done: make(chan error, 1)}
	cfg := fleetConfig(t, h.collector.url, count, 0, interval)
	cfg.CKernelDrones = new(0)
	f, err := NewFleet(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	h.fleet = f
	h.api = httptest.NewServer(ControlHandler(f))
	t.Cleanup(h.api.Close)
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- f.Run(ctx) }()
	t.Cleanup(func() { h.stop(t) })
	testutil.Eventually(t, 2*time.Second, func() bool { // Run has started the drones
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.running()
	})
	return h
}

func (h *controlHarness) stop(t *testing.T) {
	if h.cancel != nil {
		h.cancel()
		if err := <-h.done; err != nil {
			t.Errorf("fleet: %v", err)
		}
		h.cancel = nil
	}
}

// call sends method to path and decodes the JSON answer into out.
func (h *controlHarness) call(t *testing.T, method, path string, out any) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, h.api.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s %s: content type %q", method, path, ct)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode
}

func (h *controlHarness) list(t *testing.T) map[string]DroneInfo {
	t.Helper()
	var body struct{ Drones []DroneInfo }
	if code := h.call(t, http.MethodGet, "/control/drones", &body); code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	out := map[string]DroneInfo{}
	for _, d := range body.Drones {
		out[d.DroneID] = d
	}
	return out
}

func TestControlListsKillsAndRevivesDrones(t *testing.T) {
	h := startControl(t, 3, 50*time.Millisecond)
	testutil.Eventually(t, 5*time.Second, func() bool {
		for _, d := range h.list(t) {
			if d.BootID == "" || d.Counters.FramesSent == 0 || d.Counters.LogsSent == 0 {
				return false
			}
		}
		return true
	})
	before := h.list(t)["drn-0002"]
	if len(h.list(t)) != 3 || before.State != StateRunning || before.Kernel != "go" || before.Scenario != "nominal" {
		t.Fatalf("drn-0002 = %+v", before)
	}

	// Kill: the drone's traffic stops.
	var info DroneInfo
	if code := h.call(t, http.MethodPost, "/control/drones/drn-0002/kill", &info); code != http.StatusOK || info.State != StateKilled {
		t.Fatalf("kill: %d %+v", code, info)
	}
	// A request in flight when the drone died may still reach the server;
	// let those land before counting.
	time.Sleep(200 * time.Millisecond)
	sent := len(h.collector.batchesFrom("drn-0002"))
	time.Sleep(300 * time.Millisecond) // six telemetry intervals
	if n := len(h.collector.batchesFrom("drn-0002")); n != sent {
		t.Fatalf("%d batches from drn-0002 after it was killed", n-sent)
	}
	if others := h.list(t); others["drn-0001"].State != StateRunning || others["drn-0003"].State != StateRunning {
		t.Fatalf("killing drn-0002 affected the others: %+v", others)
	}

	// Revive: traffic resumes with a new boot ID.
	if code := h.call(t, http.MethodPost, "/control/drones/drn-0002/revive", &info); code != http.StatusOK ||
		info.State != StateRunning || info.Counters.Revives != 1 {
		t.Fatalf("revive: %d %+v", code, info)
	}
	testutil.Eventually(t, 5*time.Second, func() bool {
		boots := h.collector.batchesFrom("drn-0002")
		return len(boots) > sent && boots[len(boots)-1] != before.BootID
	})
	for _, boot := range h.collector.batchesFrom("drn-0002")[sent:] {
		if boot == before.BootID {
			t.Fatal("a batch after the revive carries the old boot ID")
		}
	}
	if after := h.list(t)["drn-0002"]; after.BootID == before.BootID || after.BootID == "" {
		t.Fatalf("boot ID after revive = %q, before %q", after.BootID, before.BootID)
	}
}

func TestControlRefusesWhatItCannotDo(t *testing.T) {
	h := startControl(t, 2, time.Hour) // drn-0002 waits half an hour to start
	var e errorBody
	for _, c := range []struct {
		path string
		want int
	}{
		{"/control/drones/drn-0009/kill", http.StatusNotFound},
		{"/control/drones/drn-0009/revive", http.StatusNotFound},
		{"/control/drones/drn-0001/revive", http.StatusConflict}, // running
		{"/control/drones/drn-0002/kill", http.StatusOK},         // still waiting to start
		{"/control/drones/drn-0002/kill", http.StatusConflict},   // already killed
	} {
		e = errorBody{}
		if code := h.call(t, http.MethodPost, c.path, &e); code != c.want || (c.want != http.StatusOK && e.Error == "") {
			t.Errorf("POST %s: %d %+v, want %d", c.path, code, e, c.want)
		}
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, h.api.URL+"/control/drones/drn-0001/kill", nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET kill: %v %v", resp, err)
	} else {
		_ = resp.Body.Close()
	}

	// Once the fleet has stopped, nothing can be killed or revived.
	h.stop(t)
	for _, path := range []string{"/control/drones/drn-0002/revive", "/control/drones/drn-0001/kill"} {
		if code := h.call(t, http.MethodPost, path, &e); code != http.StatusServiceUnavailable {
			t.Errorf("POST %s after stop: %d %+v", path, code, e)
		}
	}
}

func (h *controlHarness) callNoBody(t *testing.T, method, path string) int {
	t.Helper()
	var ignored map[string]any
	return h.call(t, method, path, &ignored)
}

func TestConcurrentKillsOfOneDroneSucceedOnce(t *testing.T) {
	h := startControl(t, 1, 50*time.Millisecond)
	testutil.Eventually(t, 5*time.Second, func() bool { return h.list(t)["drn-0001"].BootID != "" })
	codes := make(chan int, 4)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { codes <- h.callNoBody(t, http.MethodPost, "/control/drones/drn-0001/kill") })
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Errorf("kill answered %d", c)
		}
	}
	if ok != 1 {
		t.Fatalf("%d kills succeeded, want 1", ok)
	}
}

func TestControlRefusesBeforeTheFleetRuns(t *testing.T) {
	f, err := NewFleet(fleetConfig(t, "http://127.0.0.1:1", 1, 0, time.Second), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(ControlHandler(f))
	defer api.Close()
	h := &controlHarness{fleet: f, api: api}
	var e errorBody
	if code := h.call(t, http.MethodPost, "/control/drones/drn-0001/kill", &e); code != http.StatusServiceUnavailable {
		t.Fatalf("kill before Run: %d %+v", code, e)
	}
}

func TestReadinessCountsEachDroneOnce(t *testing.T) {
	collector := newLogCollector(t)
	cfg := fleetConfig(t, collector.url, 2, 0, time.Hour) // drn-0002 waits half an hour to start
	cfg.CKernelDrones = new(0)
	var readies atomic.Int32
	cfg.OnReady = func() { readies.Add(1) }
	f, err := NewFleet(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	testutil.Eventually(t, 5*time.Second, func() bool { return len(collector.batchesFrom("drn-0001")) > 0 })
	time.Sleep(100 * time.Millisecond)
	if readies.Load() != 0 {
		t.Fatal("ready before drn-0002 was")
	}
	// A drone killed before it was ready no longer holds the fleet back.
	if _, err := f.Kill("drn-0002"); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return readies.Load() == 1 })
	// Reviving and killing drones that were ready never counts them again.
	for _, id := range []string{"drn-0002", "drn-0001"} {
		if id == "drn-0001" {
			if _, err := f.Kill(id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.Revive(id); err != nil {
			t.Fatal(err)
		}
		testutil.Eventually(t, 5*time.Second, func() bool { // the revived agent's kernel logs flow
			for _, d := range f.Drones() {
				if d.DroneID == id {
					return d.Counters.LogsSent > 0
				}
			}
			return false
		})
	}
	time.Sleep(300 * time.Millisecond)
	if n := readies.Load(); n != 1 {
		t.Fatalf("OnReady called %d times, want once", n)
	}
}
