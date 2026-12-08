// Package agent is the edge agent that runs on each drone: it reads kernel
// log records from the mock kernel's Unix socket, enriches them and ships them
// to the central server, together with telemetry frames.
//
// This is version 0: every log goes out as its own one-item batch, telemetry
// values are fixed, and there is no batching, gzip or retrying yet.
package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

// Config configures one drone's agent.
type Config struct {
	DroneID string
	// SocketPath is the Unix socket the agent listens on for the kernel generator.
	SocketPath string
	// ServerURL is the central server's base URL, for example http://server:8080.
	ServerURL string
	// TelemetryInterval is how often a telemetry frame is sent.
	TelemetryInterval time.Duration
	// RequestTimeout bounds each POST to the server.
	RequestTimeout time.Duration
	// AcceptBackoffMin and AcceptBackoffMax bound the wait before accepting
	// again after a failed accept (for example out of file descriptors). The
	// wait starts at the minimum and doubles up to the maximum. Defaults: 100ms, 5s.
	AcceptBackoffMin time.Duration
	AcceptBackoffMax time.Duration

	// Optional.
	HTTPClient *http.Client // default: a new client
	Clock      clock.Clock  // default: clock.Real()
	Logger     *slog.Logger // default: slog.Default()
}

// Fixed values for version 0, until the drone model (E3) provides real ones.
var (
	homeLocation = contract.Location{Lat: 52.37, Lon: 4.89}
	firmwareVer  = "0.1.0"
)

// outboxSize bounds the batches waiting for the sender. When it is full new
// items are dropped, so a slow server never blocks the socket reader.
const outboxSize = 256

// Agent ships one drone's kernel logs and telemetry to the server.
type Agent struct {
	cfg       Config
	ingestURL string
	bootID    string
	ln        net.Listener
	outbox    chan contract.Batch
	log       *slog.Logger

	// unknownLevels counts kernel records with a level the header doesn't
	// define; each connection's decoder adds to it as it decodes.
	unknownLevels atomic.Int64

	mu       sync.Mutex
	logSeq   int64
	frameSeq int64
	dropped  int64
}

// New checks cfg and returns an agent with a fresh boot ID.
func New(cfg Config) (*Agent, error) {
	switch {
	case cfg.DroneID == "":
		return nil, errors.New("agent: DroneID is required")
	case cfg.SocketPath == "":
		return nil, errors.New("agent: SocketPath is required")
	case cfg.ServerURL == "":
		return nil, errors.New("agent: ServerURL is required")
	case cfg.TelemetryInterval <= 0:
		return nil, errors.New("agent: TelemetryInterval must be positive")
	case cfg.RequestTimeout <= 0:
		return nil, errors.New("agent: RequestTimeout must be positive")
	}
	base, err := url.Parse(cfg.ServerURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("agent: ServerURL %q must be an http or https URL", cfg.ServerURL)
	}
	if cfg.AcceptBackoffMin <= 0 {
		cfg.AcceptBackoffMin = 100 * time.Millisecond
	}
	if cfg.AcceptBackoffMax < cfg.AcceptBackoffMin {
		cfg.AcceptBackoffMax = max(5*time.Second, cfg.AcceptBackoffMin)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{}
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Agent{
		cfg:       cfg,
		ingestURL: base.JoinPath("v1", "ingest").String(),
		bootID:    newUUID(),
		outbox:    make(chan contract.Batch, outboxSize),
		log:       cfg.Logger.With("drone_id", cfg.DroneID),
	}, nil
}

// BootID is the UUID this agent picked at start.
func (a *Agent) BootID() string { return a.bootID }

// Dropped is the number of items dropped because the outbox was full.
func (a *Agent) Dropped() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dropped
}

// UnknownLevels is the number of kernel records so far, over every generator
// connection, whose level the header doesn't define.
func (a *Agent) UnknownLevels() int64 { return a.unknownLevels.Load() }

// Listen creates the agent's Unix socket, replacing a stale file at its path.
// Once it returns, the kernel generator can connect; call Serve next.
func (a *Agent) Listen(ctx context.Context) error {
	if err := os.Remove(a.cfg.SocketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("agent: remove stale socket: %w", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", a.cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("agent: listen: %w", err)
	}
	a.ln = ln
	return nil
}

// Serve ships logs from the socket created by Listen, and telemetry, until
// ctx is done. Closing the listener removes the socket file. It returns nil
// after ctx is done, or the error that stopped it.
//
// Only one agent may use a socket path at a time: a replacement must wait for
// the previous Serve to return, or its socket may be removed underneath it.
func (a *Agent) Serve(ctx context.Context) error {
	if a.ln == nil {
		return errors.New("agent: Serve called before Listen")
	}
	ln := a.ln
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { a.sendLoop(ctx) })
	wg.Go(func() { a.telemetryLoop(ctx) })
	wg.Go(func() {
		<-ctx.Done()
		_ = ln.Close() // unblocks Accept and unlinks the socket
	})

	a.log.Info("agent started", "boot_id", a.bootID, "socket", a.cfg.SocketPath)
	err := a.acceptLoop(ctx, ln)
	cancel()
	wg.Wait()
	return err
}

// Run is Listen followed by Serve.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.Listen(ctx); err != nil {
		return err
	}
	return a.Serve(ctx)
}

// acceptLoop serves one generator connection at a time; when the generator
// exits, it waits for the next one (the simulator restarts it). A failed
// accept, such as running out of file descriptors, is retried with backoff.
func (a *Agent) acceptLoop(ctx context.Context, ln net.Listener) error {
	backoff := a.cfg.AcceptBackoffMin
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // shutting down: the listener was closed on purpose
			}
			if errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("agent: accept: %w", err)
			}
			a.log.Warn("accept failed; retrying", "err", err, "backoff", backoff)
			select {
			case <-ctx.Done():
				return nil
			case <-a.cfg.Clock.After(backoff):
			}
			backoff = min(2*backoff, a.cfg.AcceptBackoffMax)
			continue
		}
		backoff = a.cfg.AcceptBackoffMin
		a.readRecords(ctx, conn)
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil //nolint:nilerr // shutting down
		}
		a.log.Warn("kernel generator disconnected; waiting for it to reconnect")
	}
}

func (a *Agent) readRecords(ctx context.Context, conn net.Conn) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	d := NewDecoder(conn, &a.unknownLevels)
	for {
		e, err := d.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				a.log.Warn("kernel socket read failed", "err", err)
			}
			return
		}
		a.enqueueLog(e)
		e.Release()
	}
}

func (a *Agent) enqueueLog(e *Event) {
	a.mu.Lock()
	seq := a.logSeq
	a.logSeq++
	a.mu.Unlock()
	loc := homeLocation
	a.enqueue(contract.Batch{Logs: []contract.LogEntry{{
		Seq: seq, Source: contract.SourceKernel, Level: e.Level, Timestamp: contract.NewTimestamp(e.Timestamp),
		ErrorCode: e.ErrorCode, FlowID: e.FlowID, Message: string(e.Message()), Location: &loc, FirmwareVer: firmwareVer,
	}}})
}

func (a *Agent) telemetryLoop(ctx context.Context) {
	ticker := a.cfg.Clock.NewTicker(a.cfg.TelemetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C():
			a.mu.Lock()
			seq := a.frameSeq
			a.frameSeq++
			a.mu.Unlock()
			a.enqueue(contract.Batch{Telemetry: []contract.TelemetryFrame{{
				Seq: seq, Timestamp: contract.NewTimestamp(now), Location: homeLocation,
				BatteryPct: 100, SignalDBm: -60, MotorTempC: 20, Status: contract.StatusIdle,
			}}})
		}
	}
}

// enqueue hands items to the sender without waiting; if the outbox is full they are dropped.
func (a *Agent) enqueue(b contract.Batch) {
	select {
	case a.outbox <- b:
	default:
		a.mu.Lock()
		a.dropped += int64(len(b.Logs) + len(b.Telemetry))
		a.mu.Unlock()
	}
}

// sendLoop posts batches one at a time, numbering them in order.
func (a *Agent) sendLoop(ctx context.Context) {
	var batchSeq int64
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-a.outbox:
			b.V, b.DroneID, b.BootID, b.BatchSeq = contract.Version, a.cfg.DroneID, a.bootID, batchSeq
			batchSeq++
			if err := a.post(ctx, b); err != nil && ctx.Err() == nil {
				a.log.Warn("ingest failed; batch dropped", "batch_seq", b.BatchSeq, "err", err)
			}
		}
	}
}

func (a *Agent) post(ctx context.Context, b contract.Batch) error {
	body, err := json.Marshal(b)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, a.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ingestURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("server answered %s", resp.Status)
	}
	return nil
}

// newUUID returns a random version 4 UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
