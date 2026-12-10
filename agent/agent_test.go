package agent

import (
	"bytes"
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
	"strings"
	"sync"
	"sync/atomic"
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

// staticSensors always reads the same.
type staticSensors struct{ Reading }

func (s staticSensors) Read(time.Time) Reading { return s.Reading }

// testHome is the home base of the test sensors.
var testHome = contract.Location{Lat: 52.30, Lon: 4.76}

func (staticSensors) Home() contract.Location { return testHome }

var idleSensors = staticSensors{Reading{
	Location: contract.Location{Lat: 52.37, Lon: 4.89}, BatteryPct: 100, SignalDBm: -60, MotorTempC: 20, Status: contract.StatusIdle,
}}

// homeSensors are idle sensors with another home.
type homeSensors struct{ home contract.Location }

func (homeSensors) Read(time.Time) Reading    { return idleSensors.Reading }
func (h homeSensors) Home() contract.Location { return h.home }

// scriptedSensors returns its readings in turn, then repeats the last one,
// and records when it was read.
type scriptedSensors struct {
	mu       sync.Mutex
	readings []Reading
	times    []time.Time
}

func (s *scriptedSensors) set(readings ...Reading) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readings = readings
}

func (s *scriptedSensors) Read(now time.Time) Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.times = append(s.times, now)
	r := s.readings[0]
	if len(s.readings) > 1 {
		s.readings = s.readings[1:]
	}
	return r
}

func (*scriptedSensors) Home() contract.Location { return testHome }

func (s *scriptedSensors) readTimes() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.times...)
}

// ingestServer records every batch posted to /v1/ingest and answers with status.
type ingestServer struct {
	mu      sync.Mutex
	batches []contract.Batch
	raw     [][]byte // each request's body as sent (gzipped)
	status  int
	replies []reply // answered in turn, before falling back to status
	url     string
	gate    chan struct{} // while set, requests wait for it to close
	held    chan struct{} // receives a signal when a request starts waiting
}

func newIngestServer(t *testing.T) *ingestServer {
	s := &ingestServer{status: http.StatusAccepted, held: make(chan struct{}, 16)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		gate := s.gate
		s.mu.Unlock()
		if gate != nil {
			s.held <- struct{}{}
			<-gate
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ingest" || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Content-Encoding") != "gzip" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		body, err := testutil.ReadBody(r)
		if err != nil {
			http.Error(w, "invalid gzip", http.StatusBadRequest)
			return
		}
		decoded, err := contract.DecodeBatch(body)
		if err != nil || decoded.InvalidItems > 0 {
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.batches, s.raw = append(s.batches, decoded.Batch), append(s.raw, raw)
		rep := reply{status: s.status}
		if len(s.replies) > 0 {
			rep, s.replies = s.replies[0], s.replies[1:]
		}
		s.mu.Unlock()
		if rep.delay > 0 {
			select {
			case <-time.After(rep.delay):
			case <-r.Context().Done():
			}
		}
		if rep.retryAfter != "" {
			w.Header().Set("Retry-After", rep.retryAfter)
		}
		w.WriteHeader(rep.status)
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

// reply is a scripted answer of the ingest server.
type reply struct {
	status     int
	retryAfter string        // Retry-After header, if set
	delay      time.Duration // real time to wait before answering
}

// script makes the server answer the next requests with replies, in turn.
func (s *ingestServer) script(replies ...reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies = append(s.replies, replies...)
}

// bodies returns every request's body as sent.
func (s *ingestServer) bodies() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.raw...)
}

// hold makes requests wait until release.
func (s *ingestServer) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = make(chan struct{})
}

// waitHeld waits until a request is waiting at the gate.
func (s *ingestServer) waitHeld(t *testing.T) {
	t.Helper()
	select {
	case <-s.held:
	case <-time.After(2 * time.Second):
		t.Fatal("no request reached the server")
	}
}

// release lets held and later requests through.
func (s *ingestServer) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.gate)
	s.gate = nil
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

// harness runs an agent against a fake kernel socket and a fake ingest server.
type harness struct {
	agent    *Agent
	server   *ingestServer
	sensors  *scriptedSensors
	clock    *testutil.FakeClock
	socket   string
	kernel   *net.UnixListener
	connects atomic.Int32
	done     chan error
	cancel   context.CancelFunc
	once     sync.Once
}

// listenKernel creates a fake kernel socket at path.
func listenKernel(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.(*net.UnixListener) //nolint:forcetypeassert // a unix listener
}

func startAgent(t *testing.T) *harness {
	t.Helper()
	return startAgentOn(t, newIngestServer(t))
}

// startAgentOn starts an agent that posts to server.
func startAgentOn(t *testing.T, server *ingestServer) *harness {
	t.Helper()
	h := &harness{
		server: server, clock: testutil.NewFakeClock(time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)), socket: socketPath(t),
		sensors: &scriptedSensors{readings: []Reading{idleSensors.Reading}},
	}
	h.kernel = listenKernel(t, h.socket)
	a, err := New(Config{
		DroneID: "drn-0001", SocketPath: h.socket, ServerURL: h.server.url,
		TelemetryInterval: time.Second, RequestTimeout: 5 * time.Second,
		BatchMaxItems:   1, // one item per batch, so tests see each item arrive
		OnKernelConnect: func() { h.connects.Add(1) },
		Clock:           h.clock, Logger: slog.New(slog.DiscardHandler), Sensors: h.sensors,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.agent = a
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan error, 1)
	go func() { h.done <- a.Run(ctx) }()
	t.Cleanup(func() { h.stop(t) })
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

// accept returns the agent's next connection to the fake kernel.
func (h *harness) accept(t *testing.T) net.Conn {
	t.Helper()
	if err := h.kernel.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := h.kernel.Accept()
	if err != nil {
		t.Fatalf("the agent did not connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// letReconnect waits until the agent is waiting to reconnect (its backoff
// timer next to the telemetry ticker), then lets the first wait pass.
func (h *harness) letReconnect(t *testing.T) {
	t.Helper()
	h.clock.WaitForWaiters(t, 2, 2*time.Second)
	h.clock.Advance(100 * time.Millisecond)
}

func logsOf(batches []contract.Batch) []contract.LogEntry {
	var logs []contract.LogEntry
	for _, b := range batches {
		logs = append(logs, b.Logs...)
	}
	return logs
}

// logsFrom keeps the logs of one source.
func logsFrom(source string, logs []contract.LogEntry) []contract.LogEntry {
	var out []contract.LogEntry
	for _, l := range logs {
		if l.Source == source {
			out = append(out, l)
		}
	}
	return out
}

func TestAgentShipsEachKernelLogAsOneItemBatch(t *testing.T) {
	h := startAgent(t)
	conn := h.accept(t)
	ts := time.Date(2026, 12, 8, 11, 59, 59, 500e6, time.UTC)
	for i := range 3 {
		if _, err := conn.Write(encodeRecord(ts, 3, -17, uint32(100+i), "dma timeout")); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 3 })

	for i, b := range h.server.received() {
		if b.V != contract.Version || b.DroneID != "drn-0001" || b.BootID != h.agent.BootID() || b.BatchSeq != int64(i) ||
			b.FirmwareVer != FirmwareVer || b.HomeLocation != testHome ||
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

// A restarted agent picks a new boot_id and numbers both streams from 0
// again; within each boot, seq rises strictly per stream.
func TestARestartedAgentGetsANewBootIDAndNumbersFromZero(t *testing.T) {
	server := newIngestServer(t)
	boots := make([]string, 0, 2)
	for range 2 {
		h := startAgentOn(t, server)
		conn := h.accept(t)
		for i := range 3 {
			if _, err := conn.Write(encodeRecord(time.Unix(int64(i), 0), 3, 5, 1, "boot")); err != nil {
				t.Fatal(err)
			}
		}
		// count returns this boot's logs and frames that reached the server.
		count := func() (logs, frames int) {
			for _, b := range server.received() {
				if b.BootID == h.agent.BootID() {
					logs, frames = logs+len(b.Logs), frames+len(b.Telemetry)
				}
			}
			return logs, frames
		}
		// One tick at a time: the fake ticker drops a tick it cannot deliver.
		for want := 1; want <= 2; want++ {
			h.clock.WaitForWaiters(t, 1, 2*time.Second)
			h.clock.Advance(time.Second)
			testutil.Eventually(t, 2*time.Second, func() bool { _, f := count(); return f == want })
		}
		testutil.Eventually(t, 2*time.Second, func() bool { l, _ := count(); return l == 3 })
		h.stop(t)
		boots = append(boots, h.agent.BootID())
	}
	if boots[0] == boots[1] {
		t.Fatalf("both boots used boot_id %s", boots[0])
	}
	for _, boot := range boots {
		logSeq, frameSeq := int64(-1), int64(-1)
		var logs, frames int
		for _, b := range server.received() {
			if b.BootID != boot {
				continue
			}
			for _, l := range b.Logs {
				if l.Seq != logSeq+1 {
					t.Fatalf("boot %s: log seq %d after %d", boot, l.Seq, logSeq)
				}
				logSeq, logs = l.Seq, logs+1
			}
			for _, f := range b.Telemetry {
				if f.Seq != frameSeq+1 {
					t.Fatalf("boot %s: frame seq %d after %d", boot, f.Seq, frameSeq)
				}
				frameSeq, frames = f.Seq, frames+1
			}
		}
		if logs != 3 || frames != 2 {
			t.Fatalf("boot %s: %d logs, %d frames; want 3 and 2, each from seq 0", boot, logs, frames)
		}
	}
}

func TestAgentReadsRecordsSplitAcrossWrites(t *testing.T) {
	h := startAgent(t)
	conn := h.accept(t)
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

func TestAgentReconnectsWhenTheKernelSocketCloses(t *testing.T) {
	h := startAgent(t)
	first := h.accept(t)
	if _, err := first.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "before")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 1 })
	_ = first.Close()

	// A WARN agent event says so, then the agent connects again after 100 ms.
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 2 })
	h.letReconnect(t)
	second := h.accept(t)
	if _, err := second.Write(encodeRecord(time.Unix(2, 0), 1, 0, 2, "after")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(h.server.received())) == 4 })

	logs := logsOf(h.server.received())
	for i, l := range logs {
		if l.Seq != int64(i) || l.Location == nil || l.FirmwareVer == "" {
			t.Fatalf("log %d = %+v; want seq to continue within the boot, enriched", i, l)
		}
	}
	warn, back, after := logs[1], logs[2], logs[3]
	if warn.Source != contract.SourceAgent || warn.Level != contract.LevelWarn ||
		warn.Message != "kernel source disconnected (end of stream); reconnecting" || !warn.Timestamp.Equal(h.clock.Now().Add(-100*time.Millisecond)) {
		t.Fatalf("disconnect event = %+v", warn)
	}
	if back.Source != contract.SourceAgent || back.Level != contract.LevelInfo || back.Message != "kernel source reconnected after 100ms" {
		t.Fatalf("reconnect event = %+v", back)
	}
	if after.Source != contract.SourceKernel || after.Message != "after" {
		t.Fatalf("log after reconnecting = %+v", after)
	}
	if h.connects.Load() != 2 {
		t.Fatalf("OnKernelConnect called %d times, want 2", h.connects.Load())
	}
}

func TestAgentSendsTelemetryFromTheSensors(t *testing.T) {
	h := startAgent(t)
	start := h.clock.Now()
	flying := Reading{Location: contract.Location{Lat: 52.4, Lon: 4.9}, BatteryPct: 87.5, SignalDBm: -71.2, MotorTempC: 44.1, Status: contract.StatusFlying}
	farther := flying
	farther.Location.Lat, farther.BatteryPct = 52.41, 87.4
	flying.Changes = []StatusChange{{At: start.Add(400 * time.Millisecond), From: contract.StatusIdle, To: contract.StatusFlying, BatteryPct: 87.6}}
	h.clock.WaitForWaiters(t, 1, 2*time.Second) // the ticker exists, so the start-up read is done
	h.sensors.set(flying, farther)

	// Tick 1 changes the status: an agent log and the frame, which goes first
	// if both are waiting (telemetry before low-priority logs).
	h.clock.Advance(time.Second)
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 2 })
	// A kernel log now carries the latest location.
	conn := h.accept(t)
	if _, err := conn.Write(encodeRecord(time.Unix(5, 0), 1, 0, 1, "airborne")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 3 })
	// Tick 2 keeps the status: only the frame.
	h.clock.Advance(time.Second)
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 4 })

	got := h.server.received()
	if len(got[0].Logs) == 0 { // the frame went first
		got[0], got[1] = got[1], got[0]
	}
	change := got[0].Logs[0]
	if change.Source != contract.SourceAgent || change.Level != contract.LevelInfo ||
		change.Message != "status changed from IDLE to FLYING (battery 88%)" ||
		!change.Timestamp.Equal(start.Add(400*time.Millisecond)) || *change.Location != flying.Location {
		t.Fatalf("status change log = %+v", change)
	}
	if k := got[2].Logs[0]; k.Message != "airborne" || *k.Location != flying.Location {
		t.Fatalf("kernel log = %+v, want location %+v", k, flying.Location)
	}
	for i, b := range []contract.Batch{got[1], got[3]} {
		want := []Reading{flying, farther}[i]
		if len(b.Telemetry) != 1 || len(b.Logs) != 0 {
			t.Fatalf("frame batch %d = %+v", i, b)
		}
		f := b.Telemetry[0]
		if f.Seq != int64(i) || !f.Timestamp.Equal(start.Add(time.Duration(i+1)*time.Second)) || f.Location != want.Location ||
			f.BatteryPct != want.BatteryPct || f.SignalDBm != want.SignalDBm || f.MotorTempC != want.MotorTempC || f.Status != want.Status {
			t.Fatalf("frame %d = %+v, want %+v", i, f, want)
		}
	}
	reads := h.sensors.readTimes()
	if len(reads) != 3 || !reads[0].Equal(start) || !reads[2].Equal(start.Add(2*time.Second)) {
		t.Fatalf("sensors read at %v", reads)
	}
}

func TestAgentLogsEveryStatusChangeInAReading(t *testing.T) {
	h := startAgent(t)
	start := h.clock.Now()
	h.clock.WaitForWaiters(t, 1, 2*time.Second)
	charging := idleSensors.Reading
	charging.Status = contract.StatusCharging
	charging.Changes = []StatusChange{
		{At: start.Add(200 * time.Millisecond), From: contract.StatusFlying, To: contract.StatusReturning, BatteryPct: 29.96},
		{At: start.Add(700 * time.Millisecond), From: contract.StatusReturning, To: contract.StatusCharging, BatteryPct: 29.5},
	}
	h.sensors.set(charging)
	h.clock.Advance(time.Second)
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 3 })
	// The changes go out in order; the frame may overtake them, as telemetry
	// is sent before low-priority logs.
	got := h.server.received()
	logs := logsOf(got)
	for i, want := range []struct {
		msg string
		at  time.Duration
	}{
		{"status changed from FLYING to RETURNING (battery 30%)", 200 * time.Millisecond},
		{"status changed from RETURNING to CHARGING (battery 30%)", 700 * time.Millisecond},
	} {
		if len(logs) != 2 || logs[i].Message != want.msg || !logs[i].Timestamp.Equal(start.Add(want.at)) {
			t.Fatalf("logs = %+v, want %q at +%v as log %d", logs, want.msg, want.at, i)
		}
	}
	var frames []contract.TelemetryFrame
	for _, b := range got {
		frames = append(frames, b.Telemetry...)
	}
	if len(frames) != 1 || frames[0].Status != contract.StatusCharging {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestAgentLogsChangesInTheStartUpReading(t *testing.T) {
	server := newIngestServer(t)
	clk := testutil.NewFakeClock(time.Unix(100, 0))
	r := idleSensors.Reading
	r.Changes = []StatusChange{{At: time.Unix(99, 0), From: contract.StatusCharging, To: contract.StatusIdle, BatteryPct: 100}}
	a, err := New(Config{DroneID: "d", SocketPath: socketPath(t), ServerURL: server.url, TelemetryInterval: time.Hour,
		RequestTimeout: time.Second, Clock: clk, Logger: slog.New(slog.DiscardHandler), Sensors: staticSensors{r}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	testutil.Eventually(t, 2*time.Second, func() bool { return len(server.received()) == 1 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if l := server.received()[0].Logs[0]; l.Message != "status changed from CHARGING to IDLE (battery 100%)" || !l.Timestamp.Equal(time.Unix(99, 0)) {
		t.Fatalf("log = %+v", l)
	}
}

func TestKernelLogsBeforeTheFirstFrameCarryTheStartLocation(t *testing.T) {
	h := startAgent(t)
	conn := h.accept(t)
	if _, err := conn.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "boot")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 1 })
	if l := h.server.received()[0].Logs[0]; *l.Location != idleSensors.Location || l.FirmwareVer != FirmwareVer {
		t.Fatalf("log = %+v", l)
	}
}

func TestAgentResendsABatchTheServerFailed(t *testing.T) {
	h := startAgent(t)
	h.server.setStatus(http.StatusInternalServerError)
	conn := h.accept(t)
	if _, err := conn.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "retried")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 1 })

	h.server.setStatus(http.StatusAccepted)
	h.clock.WaitForWaiters(t, 2, 2*time.Second) // the telemetry ticker and the retry timer
	h.clock.Advance(DefaultRetryBackoffBase)    // the first wait is at most the base
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 2 })
	if _, err := conn.Write(encodeRecord(time.Unix(2, 0), 1, 0, 2, "next")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.server.received()) == 3 })
	got := h.server.received()
	if got[1].BatchSeq != 0 || got[1].Logs[0].Message != "retried" || got[2].BatchSeq != 1 || got[2].Logs[0].Message != "next" {
		t.Fatalf("batches = %+v", got)
	}
	if h.agent.LogsSent() != 2 {
		t.Fatalf("logs sent = %d", h.agent.LogsSent())
	}
}

// A refused DEBUG log is counted per level and does not use up a seq.
func TestAgentCountsRefusedDebugWithoutUsingASeq(t *testing.T) {
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second,
		RequestTimeout: time.Second, Sensors: idleSensors, RingLow: 4, RingLowDebugPct: 50})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		a.enqueueLog(&Event{Level: contract.LevelInfo})
	}
	a.enqueueLog(&Event{Level: contract.LevelDebug}) // the ring is 75% full: refused
	a.enqueueLog(&Event{Level: contract.LevelWarn})
	if got := a.Backlog().Levels; a.Dropped() != 1 || got[contract.LevelDebug].Dropped != 1 {
		t.Fatalf("dropped %d, per level %v; want one DEBUG", a.Dropped(), got)
	}
	logs := decodeItems(t, a.bufs.low.items())
	if len(logs) != 4 || logs[3].Seq != 3 || logs[3].Level != contract.LevelWarn {
		t.Fatalf("low ring = %+v; want the WARN with seq 3", logs)
	}
}

// Overwritten high-priority logs are summed into one CRITICAL agent event,
// made only in a tick when something was overwritten. It waits in a slot of
// its own, so a full high ring cannot overwrite it, goes first in the next
// batch, and while it waits further overwrites are counted for the next one.
func TestAgentReportsHighPriorityOverwrites(t *testing.T) {
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second,
		RequestTimeout: time.Second, Sensors: idleSensors, RingHigh: 2})
	if err != nil {
		t.Fatal(err)
	}
	report := func() string {
		a.bufs.mu.Lock()
		defer a.bufs.mu.Unlock()
		if a.bufs.report == nil {
			return ""
		}
		return decodeItems(t, []logItem{*a.bufs.report})[0].Message
	}
	a.reportHighOverwrites() // nothing overwritten: no report
	if got := report(); got != "" {
		t.Fatalf("report %q with nothing overwritten", got)
	}
	for range 5 {
		a.enqueueLog(&Event{Level: contract.LevelError})
	}
	a.reportHighOverwrites()
	if got := report(); got != "high-priority buffer full: 3 oldest entries overwritten" {
		t.Fatalf("report = %q", got)
	}
	// The ring is full; more ERRORs overwrite ERRORs, never the report.
	for range 4 {
		a.enqueueLog(&Event{Level: contract.LevelError})
		a.reportHighOverwrites() // a report waits: these are counted for the next one
	}
	if got := report(); got != "high-priority buffer full: 3 oldest entries overwritten" {
		t.Fatalf("waiting report changed to %q", got)
	}
	if n, levels := a.bufs.high.count(), a.Backlog().Levels; n != 2 || levels[contract.LevelError].Dropped != 7 || levels[contract.LevelCritical].Dropped != 0 {
		t.Fatalf("high ring holds %d; dropped %v", n, levels)
	}

	// The next batch starts with the report; once it is sent, the overwrites
	// since then make the next report.
	tk := a.bufs.take(1, 1<<20)
	if !tk.report || len(tk.logs) != 1 {
		t.Fatalf("first item of the batch is not the report: %+v", tk)
	}
	a.bufs.settle(tk, true)
	a.reportHighOverwrites()
	if got := report(); got != "high-priority buffer full: 4 oldest entries overwritten" {
		t.Fatalf("next report = %q", got)
	}
	bl := a.Backlog()
	if c := bl.Levels[contract.LevelCritical]; c.Logged != 2 || c.Sent != 1 || bl.BufferedHigh != 3 {
		t.Fatalf("CRITICAL %+v, buffered high %d; want 2 reports, 1 sent, the other with 2 ERRORs buffered", c, bl.BufferedHigh)
	}
	// A rejected batch drops the report like any other item.
	tk = a.bufs.take(1, 1<<20)
	a.bufs.settle(tk, false)
	if report() != "" || a.Backlog().Levels[contract.LevelCritical].Dropped != 1 {
		t.Fatalf("rejected report: slot %q, dropped %v", report(), a.Backlog().Levels)
	}
}

// The shipper takes high-priority logs first, then telemetry, then
// low-priority logs.
func TestShipperTakesHighThenTelemetryThenLow(t *testing.T) {
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second,
		RequestTimeout: time.Second, Sensors: idleSensors})
	if err != nil {
		t.Fatal(err)
	}
	a.enqueueLog(&Event{Level: contract.LevelInfo})
	a.bufs.pushFrame(contract.TelemetryFrame{})
	a.enqueueLog(&Event{Level: contract.LevelCritical})
	var order []string
	for {
		tk := a.bufs.take(1, 1<<20)
		logs, frames, commit := tk.logs, tk.frames, tk.commit
		switch {
		case len(frames) == 1:
			order = append(order, "telemetry")
		case len(logs) == 1:
			var l contract.LogEntry
			if err := json.Unmarshal(logs[0], &l); err != nil {
				t.Fatal(err)
			}
			order = append(order, l.Level)
		}
		commit()
		if len(logs)+len(frames) == 0 {
			break
		}
	}
	if strings.Join(order, ",") != "CRITICAL,telemetry,INFO" {
		t.Fatalf("order = %v", order)
	}
}

func TestNewChecksTheConfig(t *testing.T) {
	ok := Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second, RequestTimeout: time.Second, Sensors: idleSensors}
	for name, mutate := range map[string]func(*Config){
		"drone":    func(c *Config) { c.DroneID = "" },
		"name":     func(c *Config) { c.DroneID = "drone 7" },
		"ring":     func(c *Config) { c.RingLow = -1 },
		"batch":    func(c *Config) { c.BatchMaxWait = -time.Second },
		"retry":    func(c *Config) { c.RetryBackoffBase = -time.Second },
		"pct low":  func(c *Config) { c.RingLowDebugPct = -1 },
		"pct high": func(c *Config) { c.RingLowDebugPct = 101 },
		"socket":   func(c *Config) { c.SocketPath = "" },
		"long":     func(c *Config) { c.SocketPath = "/tmp/" + strings.Repeat("x", 99) },
		"server":   func(c *Config) { c.ServerURL = "" },
		"interval": func(c *Config) { c.TelemetryInterval = 0 },
		"timeout":  func(c *Config) { c.RequestTimeout = 0 },
		"sensors":  func(c *Config) { c.Sensors = nil },
		"home lat": func(c *Config) { c.Sensors = homeSensors{contract.Location{Lat: 90.5}} },
		"home lon": func(c *Config) { c.Sensors = homeSensors{contract.Location{Lon: -181}} },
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

func TestServerURLIsJoinedAndChecked(t *testing.T) {
	cfg := Config{DroneID: "d", SocketPath: "s", TelemetryInterval: time.Second, RequestTimeout: time.Second, Sensors: idleSensors}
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

func TestAgentDropsAPartialRecordAndReconnects(t *testing.T) {
	h := startAgent(t)
	first := h.accept(t)
	stream := append(encodeRecord(time.Unix(1, 0), 1, 0, 1, "whole"), encodeRecord(time.Unix(1, 0), 1, 0, 1, "half")[:RecordSize/2]...)
	if _, err := first.Write(stream); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	h.letReconnect(t)
	second := h.accept(t)
	if _, err := second.Write(encodeRecord(time.Unix(2, 0), 1, 0, 2, "next")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsFrom(contract.SourceKernel, logsOf(h.server.received()))) == 2 })
	if l := logsFrom(contract.SourceKernel, logsOf(h.server.received())); l[0].Message != "whole" || l[1].Message != "next" {
		t.Fatalf("shipped %+v, want the whole records only", l)
	}
	if w := logsFrom(contract.SourceAgent, logsOf(h.server.received()))[0]; w.Message != "kernel source disconnected (stream ended inside a record); reconnecting" {
		t.Fatalf("disconnect event = %+v", w)
	}
}

func TestReconnectBacksOffUntilTheKernelSocketAppears(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	server := newIngestServer(t)
	path := socketPath(t)
	connected := make(chan struct{}, 1)
	a, err := New(Config{DroneID: "d", SocketPath: path, ServerURL: server.url, TelemetryInterval: time.Hour,
		RequestTimeout: time.Second, Clock: clk, Logger: slog.New(slog.DiscardHandler), Sensors: idleSensors,
		ReconnectMin: 100 * time.Millisecond, ReconnectMax: 400 * time.Millisecond, BatchMaxItems: 1,
		OnKernelConnect: func() { connected <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	// No socket yet: 100ms, 200ms, then 400ms (capped) twice.
	for _, wait := range []time.Duration{100, 200, 400, 400} {
		clk.WaitForWaiters(t, 2, 2*time.Second) // the backoff timer and the telemetry ticker
		clk.Advance(wait*time.Millisecond - time.Millisecond)
		if clk.Waiters() != 2 {
			t.Fatalf("retried before the %dms backoff ended", wait)
		}
		clk.Advance(time.Millisecond)
	}
	// Reaching the cap reports the outage once, as a WARN agent event.
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(server.received())) == 1 })
	if l := logsOf(server.received())[0]; l.Source != contract.SourceAgent || l.Level != contract.LevelWarn ||
		l.Message != "kernel source not reachable; still trying" {
		t.Fatalf("outage event = %+v", l)
	}

	// Wait for the 5th attempt to fail before the socket appears.
	clk.WaitForWaiters(t, 2, 2*time.Second)
	ln := listenKernel(t, path)
	clk.Advance(400 * time.Millisecond)
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("OnKernelConnect was not called once records flowed")
	}
	// The reported outage ends with an INFO event: 100+200+400+400+400 ms after start.
	testutil.Eventually(t, 2*time.Second, func() bool { return len(logsOf(server.received())) == 3 })
	if l := logsOf(server.received())[1]; l.Source != contract.SourceAgent || l.Level != contract.LevelInfo ||
		l.Message != "kernel source connected after 1.5s" {
		t.Fatalf("recovery event = %+v", l)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
}

func TestRunStopsWhileWaitingToReconnect(t *testing.T) {
	clk := testutil.NewFakeClock(time.Unix(0, 0))
	a, err := New(Config{DroneID: "d", SocketPath: socketPath(t), ServerURL: "http://127.0.0.1:1", TelemetryInterval: time.Hour,
		RequestTimeout: time.Second, Clock: clk, Logger: slog.New(slog.DiscardHandler), Sensors: idleSensors})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	clk.WaitForWaiters(t, 2, 2*time.Second)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return")
	}
	// The reconnect backoff is stopped with the agent, not left to fire.
	if n := clk.Waiters(); n != 0 {
		t.Fatalf("%d timers still waiting after Run returned", n)
	}
}

func TestRunStopsWhileReading(t *testing.T) {
	h := startAgent(t)
	conn := h.accept(t)
	if _, err := conn.Write(encodeRecord(time.Unix(1, 0), 1, 0, 1, "x")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return h.connects.Load() == 1 })
	h.stop(t) // fails the test if Run does not return nil
	// Count what was numbered, not what reached the server: an event still in
	// the outbox at shutdown would never be posted.
	numbered, _ := h.agent.enrich.nextSeqs()
	if numbered != 1 {
		t.Fatalf("%d logs numbered, want only the kernel record; stopping is not a disconnect", numbered)
	}
}

func TestAConnectionWithoutRecordsKeepsBackingOffQuietly(t *testing.T) {
	h := startAgent(t)
	for _, wait := range []time.Duration{100, 200, 400} {
		_ = h.accept(t).Close() // accept and drop at once, with no record
		h.clock.WaitForWaiters(t, 2, 2*time.Second)
		h.clock.Advance(wait*time.Millisecond - time.Millisecond)
		if h.clock.Waiters() != 2 {
			t.Fatalf("redialed before the %dms backoff ended", wait)
		}
		h.clock.Advance(time.Millisecond)
	}
	h.accept(t)
	numbered, _ := h.agent.enrich.nextSeqs()
	if numbered != 0 || h.connects.Load() != 0 {
		t.Fatalf("%d logs, %d connects; empty connections are neither", numbered, h.connects.Load())
	}
}

func TestPostReportsEachKindOfFailure(t *testing.T) {
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: stopped.URL, TelemetryInterval: time.Second, RequestTimeout: time.Second, Sensors: idleSensors})
	if err != nil {
		t.Fatal(err)
	}
	ok := []byte(`{"v":1,"drone_id":"d","boot_id":"b","batch_seq":0}`)

	if res := a.post(t.Context(), ok); res.err == nil {
		t.Error("post to a stopped server succeeded")
	}

	a.ingestURL = "http://bad host/"
	if res := a.post(t.Context(), ok); res.err == nil {
		t.Error("post to an invalid URL succeeded")
	}
}

func TestAgentShipsUnknownLevelsAndCountsThemAcrossConnections(t *testing.T) {
	h := startAgent(t)
	for i, level := range []uint8{9, 200} {
		if i > 0 {
			h.letReconnect(t)
		}
		conn := h.accept(t)
		if _, err := conn.Write(encodeRecord(time.Unix(1, 0), level, 0, 1, "odd")); err != nil {
			t.Fatal(err)
		}
		testutil.Eventually(t, 2*time.Second, func() bool { return len(logsFrom(contract.SourceKernel, logsOf(h.server.received()))) == i+1 })
		// Counted while the connection is still open, not only when it ends.
		if got := h.agent.UnknownLevels(); got != int64(i+1) {
			t.Fatalf("unknown levels = %d with the connection open, want %d", got, i+1)
		}
		_ = conn.Close()
	}
	for _, l := range logsFrom(contract.SourceKernel, logsOf(h.server.received())) {
		if l.Level != contract.LevelUnknown || l.Message != "odd" {
			t.Fatalf("shipped %+v, want an UNKNOWN log", l)
		}
	}
}

func TestAgentReadsAKernelSourceInPlaceOfTheSocket(t *testing.T) {
	server := newIngestServer(t)
	var opens atomic.Int32
	source := func(context.Context) (io.ReadCloser, error) {
		if opens.Add(1) == 1 {
			return nil, errors.New("not yet") // retried with backoff, like an unreachable socket
		}
		recs := append(encodeRecord(time.Unix(1, 0), 1, 0, 7, "first"), encodeRecord(time.Unix(2, 0), 3, 5, 7, "second")...)
		return io.NopCloser(bytes.NewReader(recs)), nil
	}
	a, err := New(Config{DroneID: "d", KernelSource: source, ServerURL: server.url, TelemetryInterval: time.Hour,
		RequestTimeout: time.Second, Logger: slog.New(slog.DiscardHandler), Sensors: idleSensors,
		ReconnectMin: time.Millisecond, ReconnectMax: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	testutil.Eventually(t, 2*time.Second, func() bool {
		for _, l := range logsOf(server.received()) {
			if l.Message == "second" {
				return true
			}
		}
		return false
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if opens.Load() < 2 {
		t.Fatalf("source opened %d times", opens.Load())
	}
}
