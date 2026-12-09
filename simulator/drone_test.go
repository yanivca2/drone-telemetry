package simulator

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/kerneltest"
	"drone-telemetry/simulator/model"
)

type logCollector struct {
	mu     sync.Mutex
	logs   []contract.LogEntry
	frames []contract.TelemetryFrame
	// firstFrame is when each drone's first telemetry frame was taken.
	firstFrame map[string]time.Time
	kernelFrom []string // the drone of each kernel log
	batches    []batchID
	url        string
}

// batchID identifies a received batch.
type batchID struct{ drone, boot string }

// batchesFrom returns the boot IDs of the batches received from drone, in order.
func (c *logCollector) batchesFrom(drone string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var boots []string
	for _, b := range c.batches {
		if b.drone == drone {
			boots = append(boots, b.boot)
		}
	}
	return boots
}

// logDrones returns the drone of each kernel log received.
func (c *logCollector) logDrones() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.kernelFrom)
}

func newLogCollector(t *testing.T) *logCollector {
	c := &logCollector{firstFrame: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := testutil.ReadBody(r)
		b, err := contract.DecodeBatch(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		c.logs = append(c.logs, b.Logs...)
		for _, l := range b.Logs {
			if l.Source == contract.SourceKernel {
				c.kernelFrom = append(c.kernelFrom, b.DroneID)
			}
		}
		c.frames = append(c.frames, b.Telemetry...)
		c.batches = append(c.batches, batchID{b.DroneID, b.BootID})
		if _, seen := c.firstFrame[b.DroneID]; !seen && len(b.Telemetry) > 0 {
			c.firstFrame[b.DroneID] = b.Telemetry[0].Timestamp.Time
		}
		c.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

func (c *logCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.logs)
}

func droneConfig(serverURL, generator, socketDir string) DroneConfig {
	return DroneConfig{
		Agent:        agent.Config{DroneID: "drn-0001", ServerURL: serverURL, TelemetryInterval: time.Hour, RequestTimeout: 5 * time.Second},
		SocketDir:    socketDir,
		GeneratorCmd: GeneratorCommand{generator, SocketPlaceholder},
		RestartDelay: 20 * time.Millisecond,
		StopTimeout:  2 * time.Second,
	}
}

// firstFrames returns when each drone's first telemetry frame was taken.
func (c *logCollector) firstFrames() map[string]time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.firstFrame)
}

func (c *logCollector) telemetry() []contract.TelemetryFrame {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]contract.TelemetryFrame(nil), c.frames...)
}

func TestDroneSendsTelemetryFromItsSeededModel(t *testing.T) {
	collector := newLogCollector(t)
	cfg := droneConfig(collector.url, kerneltest.BuildMockgen(t), kerneltest.ShortDir(t))
	cfg.Agent.DroneID, cfg.Seed = "drn-0042", 7
	cfg.Agent.TelemetryInterval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	testutil.Eventually(t, 5*time.Second, func() bool { return len(collector.telemetry()) >= 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// The drone starts at its home base; a 20 ms step cannot carry it far.
	lat, lon := model.New("drn-0042", 7).Home()
	f := collector.telemetry()[0]
	if math.Abs(f.Location.Lat-lat) > 1e-3 || math.Abs(f.Location.Lon-lon) > 1e-3 {
		t.Fatalf("first frame at %+v, want near the model's home %.5f,%.5f", f.Location, lat, lon)
	}
	if other, _ := model.New("drn-0042", 8).Home(); math.Abs(f.Location.Lat-other) < 1e-6 {
		t.Fatal("frame matches the model for another seed")
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestDroneShipsGeneratorLogsAndRestartsTheGenerator(t *testing.T) {
	collector := newLogCollector(t)
	cfg := droneConfig(collector.url, kerneltest.BuildMockgen(t), kerneltest.ShortDir(t))
	pids := make(chan int, 10)
	cfg.OnGeneratorStart = func(pid int) {
		select {
		case pids <- pid:
		default: // never block the supervisor, even if the generator keeps failing
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)) }()

	var first int
	select {
	case first = <-pids:
	case <-time.After(5 * time.Second):
		t.Fatal("generator did not start")
	}
	testutil.Eventually(t, 5*time.Second, func() bool { return collector.count() >= 2 })

	// Kill the generator: the simulator starts a new one and logs keep coming.
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	var second int
	select {
	case second = <-pids:
	case <-time.After(5 * time.Second):
		t.Fatal("generator was not restarted")
	}
	if second == first {
		t.Fatal("restart reused the old process")
	}
	before := collector.count()
	testutil.Eventually(t, 5*time.Second, func() bool { return collector.count() >= before+2 })

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunDrone = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunDrone did not return after cancel")
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return !alive(second) })
	if _, err := os.Stat(filepath.Join(cfg.SocketDir, "drn-0001.sock")); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestDroneKeepsRetryingAMissingGenerator(t *testing.T) {
	cfg := droneConfig("http://127.0.0.1:1", filepath.Join(t.TempDir(), "no-such-mockgen"), kerneltest.ShortDir(t))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("RunDrone = %v; a missing generator must not stop the drone", err)
	}
}

func TestDroneConfigErrors(t *testing.T) {
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)

	cfg := droneConfig("http://x", "", kerneltest.ShortDir(t))
	if err := RunDrone(ctx, cfg, logger); err == nil {
		t.Error("empty generator command accepted")
	}
	cfg = droneConfig("http://x", "/bin/true", kerneltest.ShortDir(t))
	cfg.GeneratorCmd = GeneratorCommand{"/bin/true"}
	if err := RunDrone(ctx, cfg, logger); err == nil || !strings.Contains(err.Error(), "{socket}") {
		t.Errorf("command without {socket}: %v", err)
	}

	cfg = droneConfig("not a url", "/bin/true", kerneltest.ShortDir(t))
	if err := RunDrone(ctx, cfg, logger); err == nil {
		t.Error("bad agent config accepted")
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = droneConfig("http://x", "/bin/true", filepath.Join(file, "sub"))
	if err := RunDrone(ctx, cfg, logger); err == nil {
		t.Error("socket directory under a file accepted")
	}

	cfg = droneConfig("http://x", "/bin/true", kerneltest.ShortDir(t))
	cfg.Agent.DroneID = "drn-" + strings.Repeat("x", 200) // the socket path exceeds the OS limit
	if err := RunDrone(ctx, cfg, logger); err == nil {
		t.Error("unusable socket path accepted")
	}
}

func TestOnReadyIsCalledOnceTheAgentReachesTheGenerator(t *testing.T) {
	cfg := droneConfig("http://127.0.0.1:1", kerneltest.BuildMockgen(t), kerneltest.ShortDir(t))
	calls := make(chan bool, 10)
	cfg.OnReady = func() {
		_, err := os.Stat(filepath.Join(cfg.SocketDir, "drn-0001.sock"))
		calls <- err == nil
	}
	cfg.Agent.OnKernelConnect = func() { calls <- true }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	for range 2 { // OnReady, then the agent's own hook, which is kept
		select {
		case ok := <-calls:
			if !ok {
				t.Fatal("OnReady ran before the generator's socket existed")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("OnReady was not called")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestGeneratorStderrIsLogged(t *testing.T) {
	var buf testutil.SyncBuffer
	w := &logWriter{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	if n, err := w.Write([]byte("mockgen: connect failed\n")); err != nil || n != 24 {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if out := buf.String(); out == "" {
		t.Fatal("nothing logged")
	}
}

func TestDroneStopsDuringTheRestartDelay(t *testing.T) {
	cfg := droneConfig("http://127.0.0.1:1", filepath.Join(t.TempDir(), "no-such-mockgen"), kerneltest.ShortDir(t))
	cfg.RestartDelay = time.Hour // the start fails, then the supervisor waits
	waiting := make(chan error, 1)
	cfg.OnGeneratorStop = func(err error) { waiting <- err }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	if err := <-waiting; err == nil {
		t.Fatal("a missing generator started")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunDrone waited out the restart delay after cancel")
	}
}

func TestClearStaleSocket(t *testing.T) {
	dir := kerneltest.ShortDir(t)
	ctx := t.Context()

	if err := clearStaleSocket(ctx, filepath.Join(dir, "none.sock")); err != nil {
		t.Fatalf("missing path: %v", err)
	}

	stale := filepath.Join(dir, "stale.sock")
	staleSocket(t, stale) // the file stays, as after a SIGKILL
	if err := clearStaleSocket(ctx, stale); err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale socket still there: %v", err)
	}

	live := filepath.Join(dir, "live.sock")
	var lc net.ListenConfig
	l2, err := lc.Listen(ctx, "unix", live)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l2.Close() }()
	if err := clearStaleSocket(ctx, live); err == nil || !strings.Contains(err.Error(), "serving") {
		t.Fatalf("live socket: %v", err)
	}

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearStaleSocket(ctx, file); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("regular file: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("regular file removed: %v", err)
	}

	// Errors: a path through a file, a socket we may not use, and a stale
	// socket in a directory we may not change.
	if err := clearStaleSocket(ctx, filepath.Join(file, "x.sock")); err == nil {
		t.Error("path through a file accepted")
	}
	locked := filepath.Join(dir, "locked.sock")
	staleSocket(t, locked)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	if err := clearStaleSocket(ctx, locked); err == nil || !strings.Contains(err.Error(), "probe") {
		t.Errorf("socket without permission: %v", err)
	}
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o700); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, filepath.Join(ro, "k.sock"))
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	if err := clearStaleSocket(ctx, filepath.Join(ro, "k.sock")); err == nil {
		t.Error("removed a socket from a read-only directory")
	}
}

// staleSocket leaves a socket file at path that nobody listens on.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false) //nolint:forcetypeassert // a unix listener
	_ = ln.Close()
}

func TestGeneratorGetsEveryArgumentWithItsSocket(t *testing.T) {
	dir := kerneltest.ShortDir(t)
	argv := filepath.Join(dir, "argv")
	script := filepath.Join(dir, "gen.sh")
	// Records its arguments, then stays up until stopped.
	body := "#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\" > '" + argv + "'\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil { //nolint:gosec // G306: the script must be executable.
		t.Fatal(err)
	}
	cfg := droneConfig("http://127.0.0.1:1", script, dir)
	cfg.GeneratorCmd = GeneratorCommand{script, "--rate", "5", "--out={socket}", "last"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)) }()

	var got []byte
	testutil.Eventually(t, 5*time.Second, func() bool {
		data, err := os.ReadFile(argv) //nolint:gosec // G304: the test's own file.
		got = data
		return err == nil && strings.Count(string(data), "\n") == 5
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want := script + "\n--rate\n5\n--out=" + filepath.Join(dir, "drn-0001.sock") + "\nlast\n"
	if string(got) != want {
		t.Fatalf("generator argv:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoKernelDroneShipsRecordsWithoutAGenerator(t *testing.T) {
	collector := newLogCollector(t)
	cfg := droneConfig(collector.url, "no-such-generator", "/nonexistent/dir")
	cfg.GoKernel = true
	var ready atomic.Bool
	cfg.OnReady = func() { ready.Store(true) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	testutil.Eventually(t, 5*time.Second, func() bool { return ready.Load() && len(collector.logDrones()) >= 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestKernelSeedsDifferPerDroneAndSeed(t *testing.T) {
	seeds := map[uint64]bool{}
	for _, s := range []uint64{42, 43} {
		for _, id := range []string{"drn-0001", "drn-0002"} {
			seeds[kernelSeed(s, id)] = true
		}
	}
	if len(seeds) != 4 {
		t.Fatalf("got %d distinct kernel seeds for 2 drones x 2 seeds", len(seeds))
	}
}

// Retry jitter replays for the same SIM_SEED and drone, and differs between drones.
func TestRetryJitterIsSeededPerDrone(t *testing.T) {
	sequence := func(seed uint64, id string) []float64 {
		j := retryJitter(seed, id)
		return []float64{j(), j(), j()}
	}
	a, again, other := sequence(42, "drn-0001"), sequence(42, "drn-0001"), sequence(42, "drn-0002")
	if !slices.Equal(a, again) || slices.Equal(a, other) {
		t.Fatalf("drn-0001: %v then %v; drn-0002: %v", a, again, other)
	}
	for _, v := range a {
		if v < 0 || v >= 1 {
			t.Fatalf("jitter %v outside [0, 1)", v)
		}
	}
}
