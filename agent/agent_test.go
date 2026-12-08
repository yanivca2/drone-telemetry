package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"drone-telemetry/agent/kernelabi"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// encodeRecord builds a struct kernel_log the way the C generator lays it out.
func encodeRecord(ts time.Time, level uint8, errorCode int32, flowID uint32, msg string) []byte {
	b := make([]byte, RecordSize)
	putUint(b[kernelabi.TimestampOffset:], kernelabi.TimestampSize, uint64(ts.UnixNano())) //nolint:gosec // test timestamps are after 1970.
	putUint(b[kernelabi.LogLevelOffset:], kernelabi.LogLevelSize, uint64(level))
	putUint(b[kernelabi.ErrorCodeOffset:], kernelabi.ErrorCodeSize, uint64(int64(errorCode))) //nolint:gosec // same bits as the C integer.
	putUint(b[kernelabi.FlowIDOffset:], kernelabi.FlowIDSize, uint64(flowID))
	copy(b[kernelabi.MessageOffset:kernelabi.MessageOffset+kernelabi.MessageSize], msg)
	return b
}

// putUint writes the low size bytes of v little-endian.
func putUint(b []byte, size int, v uint64) {
	for i := range size {
		b[i] = byte(v >> (8 * i))
	}
}

// ingestServer records every batch posted to /v1/ingest and answers with status.
type ingestServer struct {
	mu      sync.Mutex
	batches []contract.Batch
	status  int
	url     string
}

func newIngestServer(t *testing.T) *ingestServer {
	s := &ingestServer{status: http.StatusAccepted}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ingest" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		decoded, err := contract.DecodeBatch(body)
		if err != nil || decoded.InvalidItems > 0 {
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.batches = append(s.batches, decoded.Batch)
		status := s.status
		s.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func (s *ingestServer) received() []contract.Batch {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.Batch(nil), s.batches...)
}

func (s *ingestServer) setStatus(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = code
}

// socketPath returns a short socket path: macOS limits them to 104 bytes,
// which t.TempDir paths can exceed.
func socketPath(t *testing.T) string {
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "k.sock")
}

type harness struct {
	agent  *Agent
	server *ingestServer
	clock  *testutil.FakeClock
	socket string
	done   chan error
	cancel context.CancelFunc
	once   sync.Once
}

func startAgent(t *testing.T) *harness {
	t.Helper()
	h := &harness{server: newIngestServer(t), clock: testutil.NewFakeClock(time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)), socket: socketPath(t)}
	a, err := New(Config{
		DroneID: "drn-0001", SocketPath: h.socket, ServerURL: h.server.url,
		TelemetryInterval: time.Second, RequestTimeout: 5 * time.Second,
		Clock: h.clock, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.agent = a
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan error, 1)
	go func() { h.done <- a.Run(ctx) }()
	t.Cleanup(func() { h.stop(t) })
	testutil.Eventually(t, 2*time.Second, func() bool { _, err := os.Stat(h.socket); return err == nil })
	return h
}

// stop cancels the agent and waits for Run to return; calling it again does nothing.
func (h *harness) stop(t *testing.T) {
	h.once.Do(func() {
		h.cancel()
		if err := <-h.done; err != nil {
			t.Errorf("Run returned %v", err)
		}
	})
}

func (h *harness) connect(t *testing.T) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func logsOf(batches []contract.Batch) []contract.LogEntry {
	var logs []contract.LogEntry
	for _, b := range batches {
		logs = append(logs, b.Logs...)
	}
	return logs
}

func TestAgentShipsEachKernelLogAsOneItemBatch(t *testing.T) {
	h := startAgent(t)
	conn := h.connect(t)
	ts := time.Date(2026, 12, 8, 11, 59, 59, 500e6, time.UTC)
	for i := range 3 {
		if _, err := conn.Write(encodeRecord(ts, 3, -17, uint32(100+i), "dma timeout")); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 3 })

	for i, b := range h.server.received() {
		if b.V != contract.Version || b.DroneID != "drn-0001" || b.BootID != h.agent.BootID() || b.BatchSeq != int64(i) ||
			len(b.Logs) != 1 || len(b.Telemetry) != 0 {
			t.Fatalf("batch %d = %+v", i, b)
		}
		l := b.Logs[0]
		if l.Seq != int64(i) || l.Source != contract.SourceKernel || l.Level != contract.LevelError ||
			l.ErrorCode != -17 || l.FlowID != uint32(100+i) || l.Message != "dma timeout" ||
			!l.Timestamp.Equal(ts) || l.Location == nil || l.FirmwareVer == "" {
			t.Fatalf("log %d = %+v", i, l)
		}
	}
}

func TestAgentReadsRecordsSplitAcrossWrites(t *testing.T) {
	h := startAgent(t)
	conn := h.connect(t)
	rec := encodeRecord(time.Unix(1, 0), 1, 0, 7, "split")
	for _, part := range [][]byte{rec[:5], rec[5 : RecordSize-20], rec[RecordSize-20:]} {
		if _, err := conn.Write(part); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 1 })
	if l := logsOf(h.server.received())[0]; l.FlowID != 7 || l.Message != "split" {
		t.Fatalf("log = %+v", l)
	}
}

func TestAgentAcceptsARestartedGenerator(t *testing.T) {
	h := startAgent(t)
	first := h.connect(t)
	if _, err := first.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "before")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 1 })
	_ = first.Close()

	second := h.connect(t)
	if _, err := second.Write(encodeRecord(time.Unix(2, 0), 1, 0, 2, "after")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 2 })
	if logs := logsOf(h.server.received()); logs[1].Message != "after" || logs[1].Seq != 1 {
		t.Fatalf("log after restart = %+v; want seq to continue within the boot", logs[1])
	}
}

func TestAgentSendsTelemetryEveryInterval(t *testing.T) {
	h := startAgent(t)
	h.clock.WaitForWaiters(t, 1, 2*time.Second)

	for i := range 2 {
		h.clock.Advance(time.Second)
		testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == i+1 })
	}
	for i, b := range h.server.received() {
		if len(b.Telemetry) != 1 || len(b.Logs) != 0 {
			t.Fatalf("batch %d = %+v", i, b)
		}
		f := b.Telemetry[0]
		want := h.clock.Now().Add(time.Duration(i-1) * time.Second)
		if f.Seq != int64(i) || !f.Timestamp.Equal(want) || f.Status != contract.StatusIdle || f.BatteryPct != 100 {
			t.Fatalf("frame %d = %+v, want timestamp %v", i, f, want)
		}
	}
}

func TestAgentKeepsGoingWhenTheServerFails(t *testing.T) {
	h := startAgent(t)
	h.server.setStatus(http.StatusInternalServerError)
	conn := h.connect(t)
	if _, err := conn.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "lost")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 1 })

	h.server.setStatus(http.StatusAccepted)
	if _, err := conn.Write(encodeRecord(time.Unix(2, 0), 1, 0, 2, "delivered")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 2 })
	if b := h.server.received()[1]; b.BatchSeq != 1 || b.Logs[0].Message != "delivered" {
		t.Fatalf("second batch = %+v", b)
	}
}

func TestAgentDropsItemsWhenTheOutboxIsFull(t *testing.T) {
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second, RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for range outboxSize + 3 {
		a.enqueueLog(&Event{Level: contract.LevelInfo})
	}
	if got := a.Dropped(); got != 3 {
		t.Fatalf("dropped = %d, want 3", got)
	}
}

func TestRunStopsAndRemovesTheSocket(t *testing.T) {
	h := startAgent(t)
	h.stop(t)
	if _, err := os.Stat(h.socket); !os.IsNotExist(err) {
		t.Fatalf("socket still exists after Run returned: %v", err)
	}
}

func TestRunReplacesAStaleSocketFile(t *testing.T) {
	path := socketPath(t)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{DroneID: "d", SocketPath: path, ServerURL: "http://127.0.0.1:1", TelemetryInterval: time.Hour, RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	testutil.Eventually(t, 2*time.Second, func() bool {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunFailsWhenItCannotListen(t *testing.T) {
	a, err := New(Config{DroneID: "d", SocketPath: filepath.Join(t.TempDir(), "missing", "k.sock"), ServerURL: "http://x",
		TelemetryInterval: time.Second, RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context()); err == nil {
		t.Fatal("Run succeeded on a socket in a missing directory")
	}
}

func TestNewChecksTheConfig(t *testing.T) {
	ok := Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second, RequestTimeout: time.Second}
	for name, mutate := range map[string]func(*Config){
		"drone":    func(c *Config) { c.DroneID = "" },
		"socket":   func(c *Config) { c.SocketPath = "" },
		"server":   func(c *Config) { c.ServerURL = "" },
		"interval": func(c *Config) { c.TelemetryInterval = 0 },
		"timeout":  func(c *Config) { c.RequestTimeout = 0 },
	} {
		cfg := ok
		mutate(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	a, err := New(ok)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.BootID()) != 36 || a.BootID()[14] != '4' {
		t.Fatalf("boot ID %q is not a version 4 UUID", a.BootID())
	}
	var check struct{ ID string }
	if json.Unmarshal([]byte(`{"ID":"`+a.BootID()+`"}`), &check) != nil {
		t.Fatal("boot ID does not survive JSON")
	}
}

// failingListener fails Accept a set number of times, then reports closed.
type failingListener struct {
	net.Listener
	mu       sync.Mutex
	failures int
	calls    int
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.calls <= l.failures {
		return nil, errors.New("too many open files")
	}
	return nil, net.ErrClosed
}

func (l *failingListener) Calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func TestAcceptRetriesWithBackoffThenStopsWhenClosed(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second,
		RequestTimeout: time.Second, Clock: clk, Logger: slog.New(slog.DiscardHandler),
		AcceptBackoffMin: 100 * time.Millisecond, AcceptBackoffMax: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ln := &failingListener{failures: 3}
	done := make(chan error, 1)
	go func() { done <- a.acceptLoop(t.Context(), ln) }()

	// 100ms, then 150ms (capped), then 150ms.
	for _, wait := range []time.Duration{100, 150, 150} {
		clk.WaitForWaiters(t, 1, 2*time.Second)
		clk.Advance(wait*time.Millisecond - time.Millisecond)
		if clk.Waiters() != 1 {
			t.Fatalf("retried before the %dms backoff ended", wait)
		}
		clk.Advance(time.Millisecond)
	}
	if err := <-done; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("acceptLoop = %v, want net.ErrClosed", err)
	}
	if ln.Calls() != 4 {
		t.Fatalf("Accept called %d times, want 4", ln.Calls())
	}
}

func TestServeBeforeListenFails(t *testing.T) {
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second, RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Serve(t.Context()); err == nil {
		t.Fatal("Serve without Listen succeeded")
	}
}

func TestServerURLIsJoinedAndChecked(t *testing.T) {
	cfg := Config{DroneID: "d", SocketPath: "s", TelemetryInterval: time.Second, RequestTimeout: time.Second}
	for in, want := range map[string]string{
		"http://server:8080":       "http://server:8080/v1/ingest",
		"http://server:8080/":      "http://server:8080/v1/ingest",
		"https://example.com/base": "https://example.com/base/v1/ingest",
	} {
		cfg.ServerURL = in
		a, err := New(cfg)
		if err != nil || a.ingestURL != want {
			t.Errorf("%s: ingest URL %q, %v; want %q", in, a.ingestURL, err, want)
		}
	}
	for _, bad := range []string{"server:8080", "ftp://server", "http://", "://x"} {
		cfg.ServerURL = bad
		if _, err := New(cfg); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAcceptLoopStopsWhenCanceledDuringBackoff(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second,
		RequestTimeout: time.Second, Clock: clk, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.acceptLoop(ctx, &failingListener{failures: 100}) }()
	clk.WaitForWaiters(t, 1, 2*time.Second)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("acceptLoop = %v, want nil after cancel", err)
	}
}

func TestListenFailsWhenTheStaleSocketCannotBeRemoved(t *testing.T) {
	dir := socketPath(t) // a non-empty directory where the socket should go
	if err := os.MkdirAll(filepath.Join(dir, "inside"), 0o750); err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{DroneID: "d", SocketPath: dir, ServerURL: "http://x", TelemetryInterval: time.Second, RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(t.Context()); err == nil {
		t.Fatal("Listen replaced a directory")
	}
}

func TestAgentDropsAPartialRecordAndAcceptsTheNextGenerator(t *testing.T) {
	h := startAgent(t)
	first := h.connect(t)
	if _, err := first.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "half")[:RecordSize/2]); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	second := h.connect(t)
	if _, err := second.Write(encodeRecord(time.Unix(2, 0), 1, 0, 2, "whole")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 1 })
	if l := logsOf(h.server.received())[0]; l.Message != "whole" {
		t.Fatalf("shipped %+v, want only the whole record", l)
	}
}

func TestPostReportsEachKindOfFailure(t *testing.T) {
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: stopped.URL, TelemetryInterval: time.Second, RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ok := contract.Batch{V: 1, DroneID: "d", BootID: "b"}

	if err := a.post(t.Context(), ok); err == nil {
		t.Error("post to a stopped server succeeded")
	}

	tooFar := contract.Batch{Telemetry: []contract.TelemetryFrame{{Timestamp: contract.NewTimestamp(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))}}}
	if err := a.post(t.Context(), tooFar); err == nil {
		t.Error("post of an unencodable batch succeeded")
	}

	a.ingestURL = "http://bad host/"
	if err := a.post(t.Context(), ok); err == nil {
		t.Error("post to an invalid URL succeeded")
	}
}

func TestAgentShipsUnknownLevelsAndCountsThemAcrossConnections(t *testing.T) {
	h := startAgent(t)
	for i, level := range []uint8{9, 200} {
		conn := h.connect(t)
		if _, err := conn.Write(encodeRecord(time.Unix(1, 0), level, 0, 1, "odd")); err != nil {
			t.Fatal(err)
		}
		testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == i+1 })
		// Counted while the connection is still open, not only when it ends.
		if got := h.agent.UnknownLevels(); got != int64(i+1) {
			t.Fatalf("unknown levels = %d with the connection open, want %d", got, i+1)
		}
		_ = conn.Close()
	}
	for _, l := range logsOf(h.server.received()) {
		if l.Level != contract.LevelUnknown || l.Message != "odd" {
			t.Fatalf("shipped %+v, want an UNKNOWN log", l)
		}
	}
}
