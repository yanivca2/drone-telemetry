package simulator

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// buildMockgen compiles the real C generator for the test.
func buildMockgen(t *testing.T) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no C compiler in CI")
		}
		t.Skip("no C compiler")
	}
	bin := filepath.Join(t.TempDir(), "mockgen")
	out, err := exec.CommandContext(t.Context(), cc, "-std=c11", "-Wall", "-Werror", "-O2", "-o", bin, "../kernel/mockgen.c").CombinedOutput() //nolint:gosec // G204: fixed arguments.
	if err != nil {
		t.Fatalf("compile mockgen: %v\n%s", err, out)
	}
	return bin
}

type logCollector struct {
	mu   sync.Mutex
	logs []contract.LogEntry
	url  string
}

func newLogCollector(t *testing.T) *logCollector {
	c := &logCollector{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b, err := contract.DecodeBatch(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		c.logs = append(c.logs, b.Logs...)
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

// shortDir returns a directory short enough for Unix socket paths on macOS.
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "sim")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func droneConfig(serverURL, generator, socketDir string) DroneConfig {
	return DroneConfig{
		Agent:         agent.Config{DroneID: "drn-0001", ServerURL: serverURL, TelemetryInterval: time.Hour, RequestTimeout: 5 * time.Second},
		SocketDir:     socketDir,
		GeneratorPath: generator,
		RestartDelay:  20 * time.Millisecond,
		StopTimeout:   2 * time.Second,
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestDroneShipsGeneratorLogsAndRestartsTheGenerator(t *testing.T) {
	collector := newLogCollector(t)
	cfg := droneConfig(collector.url, buildMockgen(t), shortDir(t))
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
	cfg := droneConfig("http://127.0.0.1:1", filepath.Join(t.TempDir(), "no-such-mockgen"), shortDir(t))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("RunDrone = %v; a missing generator must not stop the drone", err)
	}
}

func TestDroneConfigErrors(t *testing.T) {
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)

	cfg := droneConfig("http://x", "", shortDir(t))
	if err := RunDrone(ctx, cfg, logger); err == nil {
		t.Error("empty GeneratorPath accepted")
	}

	cfg = droneConfig("not a url", "/bin/true", shortDir(t))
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

	cfg = droneConfig("http://x", "/bin/true", shortDir(t))
	cfg.Agent.DroneID = "drn-" + strings.Repeat("x", 200) // the socket path exceeds the OS limit
	if err := RunDrone(ctx, cfg, logger); err == nil {
		t.Error("unusable socket path accepted")
	}
}

func TestOnReadyIsCalledOnceTheSocketIsOpen(t *testing.T) {
	cfg := droneConfig("http://127.0.0.1:1", "/bin/true", shortDir(t))
	ready := make(chan bool, 1)
	cfg.OnReady = func() {
		_, err := os.Stat(filepath.Join(cfg.SocketDir, "drn-0001.sock"))
		ready <- err == nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := RunDrone(ctx, cfg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("OnReady ran before the socket existed")
		}
	default:
		t.Fatal("OnReady was not called")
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
