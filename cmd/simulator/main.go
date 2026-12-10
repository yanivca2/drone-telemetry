// Command simulator runs a fleet of simulated drones, each with a mock kernel and an edge agent.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/config"
	"drone-telemetry/internal/obs"
	"drone-telemetry/internal/seed/gen"
	"drone-telemetry/simulator"
)

// Config holds the simulator's settings.
type Config struct {
	ServerURL     string // SERVER_URL: central server address
	SimSeed       uint64 // SIM_SEED: seed for all randomness
	DroneCount    int    // DRONE_COUNT: virtual drones to run
	DroneIDOffset int    // DRONE_ID_OFFSET: drones are numbered from DRONE_ID_OFFSET+1
	// CKernelDrones is C_KERNEL_DRONES: "all" (nil) or how many drones run
	// the C generator; the rest run the Go emitter.
	CKernelDrones     *int
	KernelLogRate     float64       // KERNEL_LOG_RATE: average kernel events per second per drone
	TelemetryInterval time.Duration // TELEMETRY_INTERVAL: default reporting interval
	IngestTimeout     time.Duration // INGEST_TIMEOUT: timeout of one POST to the server
	SocketDir         string        // KERNEL_SOCKET_DIR: directory for the drones' kernel sockets
	// GeneratorCmd is KERNEL_GEN_CMD: the command that starts each drone's
	// kernel generator, with {socket} for the drone's socket path and,
	// optionally, {rate} for KERNEL_LOG_RATE, run without a shell. Default:
	// "$MOCKGEN_PATH --rate {rate} {socket}" (MOCKGEN_PATH: our C mock
	// generator, default mockgen).
	GeneratorCmd    simulator.GeneratorCommand
	GeneratorSource string        // the setting GeneratorCmd came from, for error messages
	RestartDelay    time.Duration // GENERATOR_RESTART_DELAY: pause before restarting an exited generator
	StopTimeout     time.Duration // GENERATOR_STOP_TIMEOUT: time a generator gets to exit after SIGTERM
	ReconnectMin    time.Duration // KERNEL_RECONNECT_MIN: first wait before reconnecting to a closed kernel socket
	ReconnectMax    time.Duration // KERNEL_RECONNECT_MAX: the wait doubles up to this
	// RingHigh, RingLow and RingTelemetry are RING_HIGH, RING_LOW and
	// RING_TELEMETRY: each drone's ring sizes. RingLowDebugPct is
	// RING_LOW_DEBUG_PCT: the low ring refuses DEBUG logs above this percentage full.
	RingHigh, RingLow, RingTelemetry, RingLowDebugPct int
	// BatchMaxItems, BatchMaxBytes and BatchMaxWait are BATCH_MAX_ITEMS,
	// BATCH_MAX_BYTES and BATCH_MAX_WAIT: a batch goes out at whichever comes first.
	BatchMaxItems, BatchMaxBytes int
	BatchMaxWait                 time.Duration
	// RetryBackoffBase and RetryBackoffMax are RETRY_BACKOFF_BASE and
	// RETRY_BACKOFF_MAX: a failed batch is resent after a random wait up to
	// the base, doubling per attempt up to the maximum.
	RetryBackoffBase, RetryBackoffMax time.Duration
	// CommandPollWait is COMMAND_POLL_WAIT: how long each drone's command
	// long-poll waits; CommandDedupIDs and CommandDedupTTL are
	// COMMAND_DEDUP_IDS and COMMAND_DEDUP_TTL: the recent command IDs each
	// agent remembers so it runs a command only once.
	CommandPollWait time.Duration
	CommandDedupIDs int
	CommandDedupTTL time.Duration
	// CommandOutboxSize is COMMAND_OUTBOX_SIZE: the unconfirmed command
	// reports each agent keeps, to post and to repeat in its batches.
	CommandOutboxSize int
	// FleetMix is FLEET_MIX: the scenarios' shares of the fleet, in percent.
	FleetMix []simulator.Share
	// Scenario is the --scenario flag: every drone's scenario, in place of
	// FLEET_MIX; "" when not given.
	Scenario    string
	ControlAddr string // CONTROL_ADDR: control API address
	LogLevel    string // LOG_LEVEL: debug, info, warn or error
	ReadyFile   string // READY_FILE: if set, created once the simulator is ready (for health checks)
	// WarningAtStart is WARNING_AT_START: drones that start in the middle of
	// a warning episode, as their seeded history ends.
	WarningAtStart []string
}

func loadConfig(env *config.Env) (Config, error) {
	cfg := Config{
		ServerURL:         env.String("SERVER_URL", "http://server:8080"),
		SimSeed:           uint64(env.Int("SIM_SEED", 42, 0)), //nolint:gosec // G115: Int checks the minimum of 0.
		DroneCount:        env.Int("DRONE_COUNT", 1000, 1),
		DroneIDOffset:     env.Int("DRONE_ID_OFFSET", 0, 0),
		TelemetryInterval: env.Duration("TELEMETRY_INTERVAL", time.Second),
		IngestTimeout:     env.Duration("INGEST_TIMEOUT", 10*time.Second),
		SocketDir:         env.String("KERNEL_SOCKET_DIR", "/tmp/kernel"),
		RestartDelay:      env.Duration("GENERATOR_RESTART_DELAY", time.Second),
		StopTimeout:       env.Duration("GENERATOR_STOP_TIMEOUT", 5*time.Second),
		ReconnectMin:      env.Duration("KERNEL_RECONNECT_MIN", 100*time.Millisecond),
		ReconnectMax:      env.Duration("KERNEL_RECONNECT_MAX", 5*time.Second),
		RingHigh:          env.Int("RING_HIGH", agent.DefaultRingHigh, 1),
		RingLow:           env.Int("RING_LOW", agent.DefaultRingLow, 1),
		RingTelemetry:     env.Int("RING_TELEMETRY", agent.DefaultRingTelemetry, 1),
		RingLowDebugPct:   env.Int("RING_LOW_DEBUG_PCT", agent.DefaultRingLowDebugPct, 1),
		BatchMaxItems:     env.Int("BATCH_MAX_ITEMS", agent.DefaultBatchMaxItems, 1),
		BatchMaxBytes:     env.Bytes("BATCH_MAX_BYTES", agent.DefaultBatchMaxBytes),
		BatchMaxWait:      env.Duration("BATCH_MAX_WAIT", agent.DefaultBatchMaxWait),
		RetryBackoffBase:  env.Duration("RETRY_BACKOFF_BASE", agent.DefaultRetryBackoffBase),
		RetryBackoffMax:   env.Duration("RETRY_BACKOFF_MAX", agent.DefaultRetryBackoffMax),
		CommandPollWait:   env.Duration("COMMAND_POLL_WAIT", agent.DefaultCommandPollWait),
		CommandDedupIDs:   env.Int("COMMAND_DEDUP_IDS", agent.DefaultCommandDedupIDs, 1),
		CommandDedupTTL:   env.Duration("COMMAND_DEDUP_TTL", agent.DefaultCommandDedupTTL),
		CommandOutboxSize: env.Int("COMMAND_OUTBOX_SIZE", agent.DefaultCommandOutboxSize, 1),
		WarningAtStart:    env.List("WARNING_AT_START", gen.DefaultWarning),
		ControlAddr:       env.String("CONTROL_ADDR", ":9090"),
		LogLevel:          env.String("LOG_LEVEL", "info"),
		ReadyFile:         env.String("READY_FILE", ""),
	}
	// Built from MOCKGEN_PATH as a list, so a path with spaces still works.
	cfg.GeneratorCmd = simulator.GeneratorCommand{
		env.String("MOCKGEN_PATH", "mockgen"), "--rate", simulator.RatePlaceholder, simulator.SocketPlaceholder,
	}
	cfg.GeneratorSource = "MOCKGEN_PATH"
	var cmdErr error
	if template := env.String("KERNEL_GEN_CMD", ""); template != "" { // unset or empty: the default
		cfg.GeneratorSource = "KERNEL_GEN_CMD" // MOCKGEN_PATH no longer matters
		if cfg.GeneratorCmd, cmdErr = simulator.ParseGeneratorCommand(template); cmdErr != nil {
			cmdErr = fmt.Errorf("KERNEL_GEN_CMD: %w", cmdErr)
		}
	}
	var cErr error
	if cfg.CKernelDrones, cErr = simulator.ParseCKernelDrones(env.String("C_KERNEL_DRONES", "all")); cErr != nil {
		cErr = fmt.Errorf("C_KERNEL_DRONES: %w", cErr)
	}
	var mixErr error
	if cfg.FleetMix, mixErr = simulator.ParseFleetMix(env.String("FLEET_MIX", "nominal=85,anomalous=10,flaky=5")); mixErr != nil {
		mixErr = fmt.Errorf("FLEET_MIX: %w", mixErr)
	}
	var rateErr error
	if cfg.KernelLogRate, rateErr = simulator.ParseKernelLogRate(env.String("KERNEL_LOG_RATE", "1/s")); rateErr != nil {
		rateErr = fmt.Errorf("KERNEL_LOG_RATE: %w", rateErr)
	}
	err := errors.Join(env.Err(), cmdErr, cErr, mixErr, rateErr)
	if cfg.RingLowDebugPct > 100 {
		err = errors.Join(err, fmt.Errorf("RING_LOW_DEBUG_PCT (%d) is above 100", cfg.RingLowDebugPct))
	}
	if cfg.RetryBackoffBase > cfg.RetryBackoffMax {
		err = errors.Join(err, fmt.Errorf("RETRY_BACKOFF_BASE (%s) is above RETRY_BACKOFF_MAX (%s)", cfg.RetryBackoffBase, cfg.RetryBackoffMax))
	}
	if cfg.ReconnectMin > cfg.ReconnectMax {
		err = errors.Join(err, fmt.Errorf("KERNEL_RECONNECT_MIN (%s) is above KERNEL_RECONNECT_MAX (%s)", cfg.ReconnectMin, cfg.ReconnectMax))
	}
	return cfg, err
}

// parseFlags reads the command-line flags into cfg: --scenario=NAME runs
// every drone in one scenario (nominal, anomalous or flaky), in place of
// FLEET_MIX.
func parseFlags(cfg *Config, args []string) error {
	fs := flag.NewFlagSet("simulator", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.Scenario, "scenario", "", "every drone's scenario, in place of FLEET_MIX: "+strings.Join(simulator.Scenarios, ", "))
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("flags: unexpected arguments %q", fs.Args())
	}
	if cfg.Scenario != "" {
		if err := simulator.CheckScenario(cfg.Scenario); err != nil {
			return fmt.Errorf("--scenario: %w", err)
		}
	}
	return nil
}

func main() {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	err = errors.Join(err, parseFlags(&cfg, os.Args[1:]))
	logger, logErr := obs.NewLogger(os.Stdout, "simulator", cfg.LogLevel)
	if logErr != nil {
		logger, _ = obs.NewLogger(os.Stdout, "simulator", "")
		err = errors.Join(err, logErr)
	}
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	if err := runUntilSignal(logger, cfg); err != nil {
		logger.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// runUntilSignal runs until SIGTERM or Ctrl-C. It is separate from main so its
// deferred cleanup runs before main calls os.Exit.
func runUntilSignal(logger *slog.Logger, cfg Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return run(ctx, logger, cfg)
}

// run simulates the fleet until ctx is canceled.
func run(ctx context.Context, logger *slog.Logger, cfg Config) error {
	fleet := simulator.FleetConfig{
		Count: cfg.DroneCount, IDOffset: cfg.DroneIDOffset, CKernelDrones: cfg.CKernelDrones,
		Scenario: cfg.Scenario, Mix: cfg.FleetMix, Warning: cfg.WarningAtStart,
	}
	// Each drone's live data continues the server's seeded history, if any.
	historyCtx, cancelHistory := context.WithTimeout(ctx, cfg.IngestTimeout)
	history, historyErr := simulator.FetchHistory(historyCtx, http.DefaultClient, cfg.ServerURL)
	cancelHistory()
	switch {
	case historyErr == nil:
		fleet.History = history
		logger.Info("continuing the seeded history", "epoch", history.Epoch, "warning_at", history.WarningAt)
	case errors.Is(historyErr, simulator.ErrNotSeeded):
		logger.Info("no seeded history: the drones start fresh")
	default:
		logger.Warn("seeded history unknown: the drones start fresh", "err", historyErr)
	}
	cDrones := fleet.CDrones()
	command, generator := cfg.GeneratorCmd, "none (every drone runs the Go emitter)"
	if cDrones > 0 {
		// Fail at startup if the generator is missing, rather than retrying forever.
		path, err := exec.LookPath(cfg.GeneratorCmd[0])
		if err != nil {
			return fmt.Errorf("%s: generator %q: %w", cfg.GeneratorSource, cfg.GeneratorCmd[0], err)
		}
		command, generator = append(simulator.GeneratorCommand{path}, cfg.GeneratorCmd[1:]...), path
	}
	fleet.Drone = simulator.DroneConfig{
		Agent: agent.Config{
			ServerURL:         cfg.ServerURL,
			TelemetryInterval: cfg.TelemetryInterval,
			RequestTimeout:    cfg.IngestTimeout,
			ReconnectMin:      cfg.ReconnectMin,
			ReconnectMax:      cfg.ReconnectMax,
			RingHigh:          cfg.RingHigh,
			RingLow:           cfg.RingLow,
			RingTelemetry:     cfg.RingTelemetry,
			RingLowDebugPct:   cfg.RingLowDebugPct,
			BatchMaxItems:     cfg.BatchMaxItems,
			BatchMaxBytes:     cfg.BatchMaxBytes,
			BatchMaxWait:      cfg.BatchMaxWait,
			RetryBackoffBase:  cfg.RetryBackoffBase,
			RetryBackoffMax:   cfg.RetryBackoffMax,
			Commands:          true,
			CommandPollWait:   cfg.CommandPollWait,
			CommandDedupIDs:   cfg.CommandDedupIDs,
			CommandDedupTTL:   cfg.CommandDedupTTL,
			CommandOutboxSize: cfg.CommandOutboxSize,
		},
		Seed:         cfg.SimSeed,
		KernelRate:   cfg.KernelLogRate,
		SocketDir:    cfg.SocketDir,
		GeneratorCmd: command,
		RestartDelay: cfg.RestartDelay,
		StopTimeout:  cfg.StopTimeout,
	}
	fleet.OnReady = func() {
		if cfg.ReadyFile != "" {
			if werr := os.WriteFile(cfg.ReadyFile, nil, 0o600); werr != nil {
				logger.Error("cannot write the ready file", "path", cfg.ReadyFile, "err", werr)
			}
		}
		logger.Info("ready", "drones", cfg.DroneCount, "c_kernel_drones", cDrones,
			"first", simulator.DroneID(cfg.DroneIDOffset+1), "last", simulator.DroneID(cfg.DroneIDOffset+cfg.DroneCount),
			"server_url", cfg.ServerURL, "generator", generator, "scenario", cfg.Scenario, "fleet_mix", cfg.FleetMix)
	}
	f, err := simulator.NewFleet(fleet, logger)
	if err != nil {
		return err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.ControlAddr)
	if err != nil {
		return fmt.Errorf("CONTROL_ADDR: %w", err)
	}
	control := &http.Server{Handler: simulator.ControlHandler(f), ReadHeaderTimeout: obs.ReadHeaderTimeout}
	served := make(chan error, 1)
	go func() { served <- control.Serve(ln) }()
	logger.Info("control API listening", "addr", ln.Addr().String())

	if cfg.ReadyFile != "" {
		_ = os.Remove(cfg.ReadyFile) // not ready until this run says so
		defer func() { _ = os.Remove(cfg.ReadyFile) }()
	}
	err = f.Run(ctx)
	if ctx.Err() != nil {
		logger.Info("shutting down", "reason", context.Cause(ctx).Error())
	}
	// The fleet has stopped, so kill and revive only answer 503 from here on.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), controlShutdownTimeout)
	defer cancel()
	_ = control.Shutdown(shutdownCtx)
	if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, fmt.Errorf("control API: %w", serveErr))
	}
	return err
}

// controlShutdownTimeout bounds the wait for control API requests in
// flight at shutdown; they answer at once, as the fleet has stopped.
const controlShutdownTimeout = 5 * time.Second
