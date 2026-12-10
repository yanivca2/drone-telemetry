// Package agent is the edge agent that runs on each drone: it reads kernel
// log records from the kernel's Unix socket, enriches them and ships them to
// the central server, together with telemetry frames.
//
// Logs and frames wait in bounded priority rings (buffers). The shipper sends
// them in gzipped batches, one request at a time, and resends a batch with
// backoff until the server takes it.
package agent

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

// Config configures one drone's agent.
type Config struct {
	DroneID string
	// SocketPath is the kernel's Unix socket, which the agent connects to.
	// It is required unless KernelSource is set.
	SocketPath string
	// ServerURL is the central server's base URL, for example http://server:8080.
	ServerURL string
	// TelemetryInterval is how often a telemetry frame is sent.
	TelemetryInterval time.Duration
	// RequestTimeout bounds each POST to the server.
	RequestTimeout time.Duration
	// ReconnectMin and ReconnectMax bound the wait before connecting to the
	// kernel socket again, after it closed or could not be reached. The wait
	// starts at the minimum and doubles up to the maximum, and starts over
	// once a connection succeeds. Defaults: 100ms, 5s (KERNEL_RECONNECT_MIN,
	// KERNEL_RECONNECT_MAX in the simulator).
	ReconnectMin time.Duration
	ReconnectMax time.Duration
	// Sensors reports the drone's state for telemetry; in the simulator it is
	// the drone model.
	Sensors Sensors
	// RingHigh, RingLow and RingTelemetry are the sizes of the high-priority
	// log ring (ERROR, CRITICAL, UNKNOWN), the low-priority log ring (DEBUG,
	// INFO, WARN) and the telemetry ring. The low ring refuses DEBUG logs while
	// it is more than RingLowDebugPct percent full. Zero means the default: 50000, 10000,
	// 600 and 80 (RING_HIGH, RING_LOW, RING_TELEMETRY, RING_LOW_DEBUG_PCT).
	RingHigh, RingLow, RingTelemetry, RingLowDebugPct int
	// A batch goes out at BatchMaxItems items, BatchMaxBytes bytes of JSON, or
	// BatchMaxWait after the previous one, whichever comes first. Zero means
	// the default: 500, 256 KB and 1s (BATCH_MAX_ITEMS, BATCH_MAX_BYTES,
	// BATCH_MAX_WAIT).
	BatchMaxItems, BatchMaxBytes int
	BatchMaxWait                 time.Duration
	// RetryBackoffBase and RetryBackoffMax bound the wait before resending a
	// batch: a random time up to the base, doubling per attempt to the
	// maximum (full jitter). Zero means the default: 250ms and 30s
	// (RETRY_BACKOFF_BASE, RETRY_BACKOFF_MAX).
	RetryBackoffBase, RetryBackoffMax time.Duration
	// Commands turns on the command poller: the agent holds a long-poll
	// open for the drone's commands, runs each once and reports on it.
	Commands bool
	// CommandPollWait is how long each long-poll waits for a command;
	// CommandDedupIDs and CommandDedupTTL bound the set of recent command
	// IDs that keeps a command from running twice. Zero means the default:
	// 25s, 1000 and 10m (COMMAND_POLL_WAIT, COMMAND_DEDUP_IDS,
	// COMMAND_DEDUP_TTL).
	CommandPollWait time.Duration
	CommandDedupIDs int
	CommandDedupTTL time.Duration
	// CommandOutboxSize is how many unconfirmed command reports the agent
	// keeps to post and to repeat in batches. Zero means the default, 1000
	// (COMMAND_OUTBOX_SIZE).
	CommandOutboxSize int

	// Optional.
	// Actuator carries out Return to Base; without it that command fails.
	Actuator Actuator
	// KernelSource, if set, opens the stream of kernel records in place of
	// dialing SocketPath; the agent reads it like the socket, and opens it
	// again, with the same backoff, when it ends.
	KernelSource    func(ctx context.Context) (io.ReadCloser, error)
	OnKernelConnect func()       // called each time a kernel connection delivers its first record
	HTTPClient      *http.Client // default: a new client
	// Jitter returns a random number in [0, 1) for retry backoff; the agent
	// never calls it from two goroutines at once. Default: math/rand/v2's
	// Float64.
	Jitter func() float64
	Clock  clock.Clock  // default: clock.Real()
	Logger *slog.Logger // default: slog.Default()
}

// Sensors reports the drone's physical state.
type Sensors interface {
	// Read returns the state at now. Successive calls come from one
	// goroutine, with times that do not go backwards.
	Read(now time.Time) Reading
	// Home is the drone's home base. It does not change while the agent runs.
	Home() contract.Location
}

// Reading is the drone's state at one moment.
type Reading struct {
	Location   contract.Location
	BatteryPct float64
	SignalDBm  float64
	MotorTempC float64
	Status     string // one of contract.Status*
	// Changes are the status changes since the previous reading, oldest
	// first; the agent logs each one.
	Changes []StatusChange
}

// StatusChange is one change of the drone's status.
type StatusChange struct {
	At         time.Time
	From, To   string
	BatteryPct float64 // battery when it happened
}

// FirmwareVer is the agent's firmware version, added to every log and batch.
const FirmwareVer = "0.1.0"

// maxSocketPath is the smallest limit on a Unix socket path among the
// systems we run on (macOS: 104 bytes including the NUL; Linux: 108).
const maxSocketPath = 104

// Agent ships one drone's kernel logs and telemetry to the server.
type Agent struct {
	cfg       Config
	ingestURL string
	// pollURL is the commands long-poll; commandsURL the base of the
	// report posts.
	pollURL, commandsURL string
	recent               *recentCommands
	outbox               *outbox
	// intervals carries Set Reporting Interval to the telemetry loop.
	intervals chan time.Duration
	jitterMu  sync.Mutex // Jitter is called from the shipper, poller and reporter
	bootID    string
	home      contract.Location // sent in every batch, with FirmwareVer
	bufs      *buffers
	log       *slog.Logger

	// unknownLevels counts kernel records with a level the header doesn't
	// define; each connection's decoder adds to it as it decodes.
	unknownLevels atomic.Int64
	// logsSent and framesSent count items the server accepted.
	logsSent, framesSent atomic.Int64

	// enrich numbers every log and frame and adds location and firmware to logs.
	enrich enricher
	// onShipperIdle, if set (in tests), is called with the number of items
	// waiting each time the shipper has decided not to flush yet.
	onShipperIdle func(pending int)
}

// New checks cfg and returns an agent with a fresh boot ID.
func New(cfg Config) (*Agent, error) {
	switch {
	case cfg.DroneID == "":
		return nil, errors.New("agent: DroneID is required")
	case !contract.ValidDroneID(cfg.DroneID):
		// The server would reject every batch.
		return nil, fmt.Errorf("agent: DroneID %q is not well formed: 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit", cfg.DroneID)
	case cfg.SocketPath == "" && cfg.KernelSource == nil:
		return nil, errors.New("agent: SocketPath or KernelSource is required")
	case len(cfg.SocketPath) >= maxSocketPath:
		return nil, fmt.Errorf("agent: SocketPath is %d bytes; Unix sockets allow fewer than %d", len(cfg.SocketPath), maxSocketPath)
	case cfg.ServerURL == "":
		return nil, errors.New("agent: ServerURL is required")
	case cfg.TelemetryInterval <= 0:
		return nil, errors.New("agent: TelemetryInterval must be positive")
	case cfg.RequestTimeout <= 0:
		return nil, errors.New("agent: RequestTimeout must be positive")
	case cfg.Sensors == nil:
		return nil, errors.New("agent: Sensors is required")
	case !validLocation(cfg.Sensors.Home()):
		return nil, fmt.Errorf("agent: home %+v is outside lat -90-90, lon -180-180", cfg.Sensors.Home())
	case cfg.RingHigh < 0 || cfg.RingLow < 0 || cfg.RingTelemetry < 0:
		return nil, errors.New("agent: ring sizes must not be negative")
	case cfg.BatchMaxItems < 0 || cfg.BatchMaxBytes < 0 || cfg.BatchMaxWait < 0:
		return nil, errors.New("agent: batch limits must not be negative")
	case cfg.RetryBackoffBase < 0 || cfg.RetryBackoffMax < 0:
		return nil, errors.New("agent: retry backoff must not be negative")
	case cfg.CommandPollWait < 0 || cfg.CommandDedupIDs < 0 || cfg.CommandDedupTTL < 0 || cfg.CommandOutboxSize < 0:
		return nil, errors.New("agent: command settings must not be negative")
	case cfg.RingLowDebugPct < 0 || cfg.RingLowDebugPct > 100:
		return nil, fmt.Errorf("agent: RingLowDebugPct %d is outside 0–100", cfg.RingLowDebugPct)
	}
	base, err := url.Parse(cfg.ServerURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("agent: ServerURL %q must be an http or https URL", cfg.ServerURL)
	}
	if cfg.ReconnectMin <= 0 {
		cfg.ReconnectMin = 100 * time.Millisecond
	}
	if cfg.ReconnectMax < cfg.ReconnectMin {
		cfg.ReconnectMax = max(5*time.Second, cfg.ReconnectMin)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{}
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.KernelSource == nil {
		cfg.KernelSource = dialUnix(cfg.SocketPath)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	cfg.RingHigh = cmp.Or(cfg.RingHigh, DefaultRingHigh)
	cfg.RingLow = cmp.Or(cfg.RingLow, DefaultRingLow)
	cfg.RingTelemetry = cmp.Or(cfg.RingTelemetry, DefaultRingTelemetry)
	cfg.RingLowDebugPct = cmp.Or(cfg.RingLowDebugPct, DefaultRingLowDebugPct)
	cfg.BatchMaxItems = cmp.Or(cfg.BatchMaxItems, DefaultBatchMaxItems)
	cfg.BatchMaxBytes = cmp.Or(cfg.BatchMaxBytes, DefaultBatchMaxBytes)
	cfg.BatchMaxWait = cmp.Or(cfg.BatchMaxWait, DefaultBatchMaxWait)
	cfg.RetryBackoffBase = cmp.Or(cfg.RetryBackoffBase, DefaultRetryBackoffBase)
	cfg.RetryBackoffMax = max(cmp.Or(cfg.RetryBackoffMax, DefaultRetryBackoffMax), cfg.RetryBackoffBase)
	if cfg.Jitter == nil {
		cfg.Jitter = mrand.Float64
	}
	cfg.CommandPollWait = cmp.Or(cfg.CommandPollWait, DefaultCommandPollWait)
	cfg.CommandDedupIDs = cmp.Or(cfg.CommandDedupIDs, DefaultCommandDedupIDs)
	cfg.CommandDedupTTL = cmp.Or(cfg.CommandDedupTTL, DefaultCommandDedupTTL)
	cfg.CommandOutboxSize = cmp.Or(cfg.CommandOutboxSize, DefaultCommandOutboxSize)
	commandsURL := base.JoinPath("v1", "agents", cfg.DroneID, "commands")
	poll := *commandsURL
	poll.RawQuery = url.Values{"wait": {cfg.CommandPollWait.String()}}.Encode()
	a := &Agent{
		cfg:         cfg,
		ingestURL:   base.JoinPath("v1", "ingest").String(),
		pollURL:     poll.String(),
		commandsURL: commandsURL.String(),
		recent:      newRecentCommands(cfg.CommandDedupIDs, cfg.CommandDedupTTL),
		outbox:      newOutbox(cfg.CommandOutboxSize),
		intervals:   make(chan time.Duration),
		bootID:      newUUID(),
		home:        cfg.Sensors.Home(),
		bufs:        newBuffers(cfg.RingHigh, cfg.RingLow, cfg.RingTelemetry, cfg.RingLowDebugPct),
		log:         cfg.Logger.With("drone_id", cfg.DroneID),
	}
	a.outbox.onPush = a.bufs.wake // a report waiting is worth a batch
	return a, nil
}

// validLocation reports whether l is a position the server accepts.
func validLocation(l contract.Location) bool {
	return l.Lat >= -90 && l.Lat <= 90 && l.Lon >= -180 && l.Lon <= 180
}

// BootID is the UUID this agent picked at start.
func (a *Agent) BootID() string { return a.bootID }

// Dropped is the number of logs and frames the rings have dropped.
func (a *Agent) Dropped() int64 { return a.bufs.droppedTotal() }

// DroppedLogs is the number of logs the rings have dropped, per level.
func (a *Agent) DroppedLogs() map[string]int64 { return a.bufs.droppedLogs() }

// Backlog says what the agent holds and, per level, how many logs were
// logged, sent and dropped, all at one moment.
func (a *Agent) Backlog() Backlog { return a.bufs.backlog() }

// LogsSent is the number of logs the server has accepted.
func (a *Agent) LogsSent() int64 { return a.logsSent.Load() }

// FramesSent is the number of telemetry frames the server has accepted.
func (a *Agent) FramesSent() int64 { return a.framesSent.Load() }

// ReportsDropped is the number of command reports the outbox let go
// unconfirmed because it was full.
func (a *Agent) ReportsDropped() int64 { return a.outbox.droppedCount() }

// UnknownLevels is the number of kernel records so far, over every generator
// connection, whose level the header doesn't define.
func (a *Agent) UnknownLevels() int64 { return a.unknownLevels.Load() }

// Run reads the kernel socket and ships logs and telemetry until ctx is
// done; then it returns nil. Telemetry and shipping carry on while the kernel
// socket is unreachable.
func (a *Agent) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	first := a.cfg.Sensors.Read(a.cfg.Clock.Now())
	a.enrich.setLocation(first.Location)
	var wg sync.WaitGroup
	wg.Go(func() { a.sendLoop(ctx) })
	a.logChanges(first.Changes)
	wg.Go(func() { a.telemetryLoop(ctx) })
	if a.cfg.Commands {
		wg.Go(func() { a.commandLoop(ctx) })
		wg.Go(func() { a.reportLoop(ctx) })
	}
	a.log.Info("agent started", "boot_id", a.bootID, "socket", a.cfg.SocketPath)
	a.kernelLoop(ctx)
	cancel()
	wg.Wait()
	return nil
}

// kernelLoop connects to the kernel socket and reads it, until ctx is done.
//
// When a connection that delivered records ends, it logs a WARN agent event
// and connects again; failed attempts, and connections that end before any
// record, are retried with backoff from ReconnectMin doubling to
// ReconnectMax. The backoff starts over only once records flow, so a source
// that accepts and drops connections cannot make it spin or flood the logs.
// Once records flow after a reported outage, an INFO event says how long the
// kernel was gone.
func (a *Agent) kernelLoop(ctx context.Context) {
	backoff := a.cfg.ReconnectMin
	since := a.cfg.Clock.Now() // start of the current time without kernel records
	lost := false              // a connection that delivered records has ended
	warned := false            // the current outage has been reported
	for ctx.Err() == nil {
		conn, err := a.cfg.KernelSource(ctx)
		if err != nil {
			a.log.Debug("kernel socket not reachable; retrying", "err", err, "backoff", backoff)
		} else {
			delivered := false
			reason := a.readRecords(ctx, conn, func() {
				delivered = true
				if warned {
					verb := "connected"
					if lost {
						verb = "reconnected"
					}
					a.agentLog(contract.LevelInfo, fmt.Sprintf("kernel source %s after %s", verb,
						a.cfg.Clock.Since(since).Round(time.Millisecond)))
				}
				if a.cfg.OnKernelConnect != nil {
					a.cfg.OnKernelConnect()
				}
			})
			_ = conn.Close()
			if ctx.Err() != nil {
				return
			}
			if delivered {
				since, lost, warned, backoff = a.cfg.Clock.Now(), true, true, a.cfg.ReconnectMin
				a.log.Warn("kernel source disconnected; reconnecting", "reason", reason)
				a.agentLog(contract.LevelWarn, "kernel source disconnected ("+reason+"); reconnecting")
			} else {
				a.log.Debug("kernel source closed before sending a record; retrying", "reason", reason, "backoff", backoff)
			}
		}
		if backoff == a.cfg.ReconnectMax && !warned {
			// Still no records after the whole backoff ramp: say so once.
			warned = true
			a.agentLog(contract.LevelWarn, "kernel source not reachable; still trying")
		}
		if !a.sleep(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, a.cfg.ReconnectMax) // 100ms, 200ms, 400ms, … 5s
	}
}

// sleep waits d on the agent's clock, or until ctx ends, and reports whether
// the wait ran its course. The timer is stopped either way, so a drone that
// stops in the middle of a backoff leaves no timer behind.
func (a *Agent) sleep(ctx context.Context, d time.Duration) bool {
	timer := a.cfg.Clock.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C():
		return true
	}
}

// dialUnix returns a KernelSource that connects to the Unix socket at path.
func dialUnix(path string) func(ctx context.Context) (io.ReadCloser, error) {
	var dialer net.Dialer
	return func(ctx context.Context) (io.ReadCloser, error) {
		return dialer.DialContext(ctx, "unix", path)
	}
}

// readRecords ships every record from conn until it ends, and says why it
// ended. first is called before the first record is shipped.
func (a *Agent) readRecords(ctx context.Context, conn io.ReadCloser, first func()) string {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	d := NewDecoder(conn, &a.unknownLevels)
	for n := 0; ; n++ {
		e, err := d.Next()
		switch {
		case err == nil:
		case errors.Is(err, io.EOF):
			return "end of stream"
		case errors.Is(err, ErrPartialRecord):
			return "stream ended inside a record"
		default:
			return err.Error()
		}
		if n == 0 {
			first()
		}
		a.enqueueLog(e)
		e.Release()
	}
}

// agentLog ships a log the agent writes itself (source agent).
func (a *Agent) agentLog(level, msg string) { a.agentLogAt(a.cfg.Clock.Now(), level, msg) }

// agentLogAt ships an agent log with the given timestamp.
func (a *Agent) agentLogAt(t time.Time, level, msg string) {
	a.enqueueEntry(contract.LogEntry{
		Source: contract.SourceAgent, Level: level, Timestamp: contract.NewTimestamp(t), Message: msg,
	})
}

// enqueueLog ships a decoded kernel record.
func (a *Agent) enqueueLog(e *Event) {
	a.enqueueEntry(contract.LogEntry{
		Source: contract.SourceKernel, Level: e.Level, Timestamp: contract.NewTimestamp(e.Timestamp),
		ErrorCode: e.ErrorCode, FlowID: e.FlowID, Message: string(e.Message()),
	})
}

// enqueueEntry numbers a log entry, adds where and on what firmware it was
// logged, and ships it.
func (a *Agent) enqueueEntry(l contract.LogEntry) {
	a.enrich.log(l, a.bufs.pushLog)
}

// telemetryLoop reads the sensors every TelemetryInterval, or the interval
// a Set Reporting Interval command set since, and ships a telemetry frame,
// after logging the reading's status changes.
func (a *Agent) telemetryLoop(ctx context.Context) {
	ticker := a.cfg.Clock.NewTicker(a.cfg.TelemetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-a.intervals:
			ticker.Reset(d)
			a.agentLog(contract.LevelInfo, "reporting interval set to "+d.String())
		case now := <-ticker.C():
			r := a.cfg.Sensors.Read(now)
			a.enrich.setLocation(r.Location)
			a.logChanges(r.Changes)
			a.enrich.frame(contract.TelemetryFrame{
				Timestamp: contract.NewTimestamp(now), Location: r.Location,
				BatteryPct: r.BatteryPct, SignalDBm: r.SignalDBm, MotorTempC: r.MotorTempC, Status: r.Status,
				LogsDropped: a.bufs.takeDroppedSinceFrame(),
			}, a.bufs.pushFrame)
			a.reportHighOverwrites()
		}
	}
}

// logChanges logs each status change as an INFO agent event, at the time it happened.
func (a *Agent) logChanges(changes []StatusChange) {
	for _, c := range changes {
		a.agentLogAt(c.At, contract.LevelInfo, fmt.Sprintf("status changed from %s to %s (battery %.0f%%)", c.From, c.To, c.BatteryPct))
	}
}

// reportHighOverwrites logs a CRITICAL agent event when high-priority logs
// were overwritten, which only happens after a long outage. It runs once per
// telemetry tick, and only reports in a tick when something was overwritten.
// The report has a reserved slot outside the high ring, so it cannot be
// overwritten itself, and goes first in the next batch. While one report
// waits or is in flight, overwrites keep counting for the next one.
func (a *Agent) reportHighOverwrites() {
	if n := a.bufs.takeOverwritesToReport(); n > 0 {
		a.enrich.log(contract.LogEntry{
			Source: contract.SourceAgent, Level: contract.LevelCritical, Timestamp: contract.NewTimestamp(a.cfg.Clock.Now()),
			Message: fmt.Sprintf("high-priority buffer full: %d oldest entries overwritten", n),
		}, a.bufs.putReport)
	}
}

// newUUID returns a random version 4 UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
