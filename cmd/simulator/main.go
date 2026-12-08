// Command simulator runs a fleet of simulated drones, each with a mock kernel and an edge agent.
//
// Version 0 runs a single drone, drn-0001.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/config"
	"drone-telemetry/internal/obs"
	"drone-telemetry/simulator"
)

// droneID is the one drone version 0 runs.
const droneID = "drn-0001"

// Config holds the simulator's settings.
type Config struct {
	ServerURL         string        // SERVER_URL: central server address
	TelemetryInterval time.Duration // TELEMETRY_INTERVAL: default reporting interval
	IngestTimeout     time.Duration // INGEST_TIMEOUT: timeout of one POST to the server
	SocketDir         string        // KERNEL_SOCKET_DIR: directory for the drones' kernel sockets
	GeneratorPath     string        // MOCKGEN_PATH: the C mock kernel generator binary
	RestartDelay      time.Duration // GENERATOR_RESTART_DELAY: pause before restarting an exited generator
	StopTimeout       time.Duration // GENERATOR_STOP_TIMEOUT: time a generator gets to exit after SIGTERM
	ReconnectMin      time.Duration // KERNEL_RECONNECT_MIN: first wait before reconnecting to a closed kernel socket
	ReconnectMax      time.Duration // KERNEL_RECONNECT_MAX: the wait doubles up to this
	LogLevel          string        // LOG_LEVEL: debug, info, warn or error
	ReadyFile         string        // READY_FILE: if set, created once the simulator is ready (for health checks)
}

func loadConfig(env *config.Env) (Config, error) {
	cfg := Config{
		ServerURL:         env.String("SERVER_URL", "http://server:8080"),
		TelemetryInterval: env.Duration("TELEMETRY_INTERVAL", time.Second),
		IngestTimeout:     env.Duration("INGEST_TIMEOUT", 10*time.Second),
		SocketDir:         env.String("KERNEL_SOCKET_DIR", "/tmp/kernel"),
		GeneratorPath:     env.String("MOCKGEN_PATH", "mockgen"),
		RestartDelay:      env.Duration("GENERATOR_RESTART_DELAY", time.Second),
		StopTimeout:       env.Duration("GENERATOR_STOP_TIMEOUT", 5*time.Second),
		ReconnectMin:      env.Duration("KERNEL_RECONNECT_MIN", 100*time.Millisecond),
		ReconnectMax:      env.Duration("KERNEL_RECONNECT_MAX", 5*time.Second),
		LogLevel:          env.String("LOG_LEVEL", "info"),
		ReadyFile:         env.String("READY_FILE", ""),
	}
	err := env.Err()
	if cfg.ReconnectMin > cfg.ReconnectMax {
		err = errors.Join(err, fmt.Errorf("KERNEL_RECONNECT_MIN (%s) is above KERNEL_RECONNECT_MAX (%s)", cfg.ReconnectMin, cfg.ReconnectMax))
	}
	return cfg, err
}

func main() {
	cfg, err := loadConfig(config.New(os.LookupEnv))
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

// run simulates the drone until ctx is canceled.
func run(ctx context.Context, logger *slog.Logger, cfg Config) error {
	// Fail at startup if the generator is missing, rather than retrying forever.
	generator, err := exec.LookPath(cfg.GeneratorPath)
	if err != nil {
		return fmt.Errorf("MOCKGEN_PATH=%q: %w", cfg.GeneratorPath, err)
	}
	drone := simulator.DroneConfig{
		Agent: agent.Config{
			DroneID:           droneID,
			ServerURL:         cfg.ServerURL,
			TelemetryInterval: cfg.TelemetryInterval,
			RequestTimeout:    cfg.IngestTimeout,
			ReconnectMin:      cfg.ReconnectMin,
			ReconnectMax:      cfg.ReconnectMax,
		},
		SocketDir:     cfg.SocketDir,
		GeneratorPath: generator,
		RestartDelay:  cfg.RestartDelay,
		StopTimeout:   cfg.StopTimeout,
		OnReady: func() {
			if cfg.ReadyFile != "" {
				if werr := os.WriteFile(cfg.ReadyFile, nil, 0o600); werr != nil {
					logger.Error("cannot write the ready file", "path", cfg.ReadyFile, "err", werr)
				}
			}
			logger.Info("ready", "drone_id", droneID, "server_url", cfg.ServerURL, "generator", generator)
		},
	}
	if cfg.ReadyFile != "" {
		_ = os.Remove(cfg.ReadyFile) // not ready until this run says so
		defer func() { _ = os.Remove(cfg.ReadyFile) }()
	}
	err = simulator.RunDrone(ctx, drone, logger)
	if ctx.Err() != nil {
		logger.Info("shutting down", "reason", context.Cause(ctx).Error())
	}
	return err
}
