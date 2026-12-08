// Package simulator runs virtual drones. Each drone runs the edge agent and,
// as its kernel, the C mock generator (kernel/mockgen) as a child process
// writing to the agent's Unix socket.
//
// This is version 0: one drone with fixed telemetry. The drone model, the
// fleet, scenarios and chaos come later.
package simulator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"drone-telemetry/agent"
)

// DroneConfig configures one simulated drone.
type DroneConfig struct {
	// Agent configures the drone's agent. Its SocketPath is set from SocketDir.
	Agent agent.Config
	// SocketDir holds the drones' kernel sockets, named <drone_id>.sock.
	SocketDir string
	// GeneratorPath is the mock kernel generator binary; it is started as
	// "<GeneratorPath> <socket>".
	GeneratorPath string
	// RestartDelay is the pause before restarting a generator that exited.
	RestartDelay time.Duration
	// StopTimeout is how long a generator may take to exit after SIGTERM before it is killed.
	StopTimeout time.Duration

	// OnReady, if set, is called once the drone's socket is open, just before
	// the generator first starts.
	OnReady func()
	// OnGeneratorStart, if set, is called with each generator process's ID (for tests).
	OnGeneratorStart func(pid int)
}

// RunDrone runs one drone until ctx is done: it opens the agent's socket,
// then starts the generator on it, restarting the generator whenever it exits.
func RunDrone(ctx context.Context, cfg DroneConfig, logger *slog.Logger) error {
	if cfg.GeneratorPath == "" {
		return errors.New("simulator: GeneratorPath is required")
	}
	if err := os.MkdirAll(cfg.SocketDir, 0o750); err != nil {
		return fmt.Errorf("simulator: socket directory: %w", err)
	}
	cfg.Agent.SocketPath = filepath.Join(cfg.SocketDir, cfg.Agent.DroneID+".sock")
	cfg.Agent.Logger = logger
	a, err := agent.New(cfg.Agent)
	if err != nil {
		return err
	}
	// Listen before the generator starts, so its first connect succeeds.
	if err := a.Listen(ctx); err != nil {
		return err
	}
	if cfg.OnReady != nil {
		cfg.OnReady()
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var serveErr error
	wg.Go(func() {
		serveErr = a.Serve(ctx)
		cancel() // if the agent stops, stop the generator too
	})
	superviseGenerator(ctx, cfg, logger.With("drone_id", cfg.Agent.DroneID))
	wg.Wait()
	return serveErr
}

// superviseGenerator runs the generator and restarts it after RestartDelay
// whenever it exits, until ctx is done.
func superviseGenerator(ctx context.Context, cfg DroneConfig, logger *slog.Logger) {
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, cfg.GeneratorPath, cfg.Agent.SocketPath) //nolint:gosec // G204: the path comes from our own configuration.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		// Its own process group, so a Ctrl-C in the terminal reaches only the
		// simulator, which then stops the generator itself.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = cfg.StopTimeout
		cmd.Stdout = io.Discard
		cmd.Stderr = &logWriter{logger: logger}

		if err := cmd.Start(); err != nil {
			logger.Error("cannot start kernel generator", "path", cfg.GeneratorPath, "err", err)
		} else {
			if cfg.OnGeneratorStart != nil {
				cfg.OnGeneratorStart(cmd.Process.Pid)
			}
			err := cmd.Wait()
			if ctx.Err() != nil {
				return
			}
			logger.Warn("kernel generator exited; restarting", "err", err, "delay", cfg.RestartDelay)
		}
		select {
		case <-ctx.Done():
		case <-time.After(cfg.RestartDelay):
		}
	}
}

// logWriter turns the generator's stderr into log records.
type logWriter struct{ logger *slog.Logger }

func (w *logWriter) Write(p []byte) (int, error) {
	w.logger.Warn("kernel generator", "stderr", string(p))
	return len(p), nil
}
