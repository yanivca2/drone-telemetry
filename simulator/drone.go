// Package simulator runs virtual drones. Each drone runs the edge agent, with
// the drone model (package model) as its sensors and, as its kernel, the C
// mock generator (kernel/mockgen) as a child process that serves a Unix
// socket the agent connects to.
//
// This is version 0: one drone. The fleet, scenarios and chaos come later.
package simulator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/simulator/model"
)

// DroneConfig configures one simulated drone.
type DroneConfig struct {
	// Agent configures the drone's agent. Its SocketPath is set from
	// SocketDir, and its Sensors are the drone's model.
	Agent agent.Config
	// Seed is SIM_SEED, which with the drone ID seeds the drone's model.
	Seed uint64
	// SocketDir holds the drones' kernel sockets, named <drone_id>.sock.
	SocketDir string
	// GeneratorCmd starts the drone's kernel generator, with {socket}
	// replaced by the drone's socket path.
	GeneratorCmd GeneratorCommand
	// RestartDelay is the pause before restarting a generator that exited.
	RestartDelay time.Duration
	// StopTimeout is how long a generator may take to exit after SIGTERM before it is killed.
	StopTimeout time.Duration

	// OnReady, if set, is called once, when the agent first connects to the
	// generator's socket: from then on the drone's kernel logs flow.
	OnReady func()
	// OnGeneratorStart, if set, is called with each generator process's ID (for tests).
	OnGeneratorStart func(pid int)
	// OnGeneratorStop, if set, is called when a generator could not start or
	// exited, just before the restart delay (for tests).
	OnGeneratorStop func(err error)
}

// RunDrone runs one drone until ctx is done: it starts the generator, which
// creates the kernel socket, and the agent, which connects to it. The
// generator is restarted whenever it exits; the agent reconnects by itself.
func RunDrone(ctx context.Context, cfg DroneConfig, logger *slog.Logger) error {
	if err := cfg.GeneratorCmd.Check(); err != nil {
		return fmt.Errorf("simulator: %w", err)
	}
	if err := os.MkdirAll(cfg.SocketDir, 0o750); err != nil {
		return fmt.Errorf("simulator: socket directory: %w", err)
	}
	cfg.Agent.SocketPath = filepath.Join(cfg.SocketDir, cfg.Agent.DroneID+".sock")
	cfg.Agent.Logger = logger
	cfg.Agent.Sensors = newModelSensors(model.New(cfg.Agent.DroneID, cfg.Seed))
	if cfg.OnReady != nil {
		var once sync.Once
		next := cfg.Agent.OnKernelConnect
		cfg.Agent.OnKernelConnect = func() {
			once.Do(cfg.OnReady)
			if next != nil {
				next()
			}
		}
	}
	a, err := agent.New(cfg.Agent)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var runErr error
	wg.Go(func() {
		runErr = a.Run(ctx)
		cancel() // if the agent stops, stop the generator too
	})
	superviseGenerator(ctx, cfg, logger.With("drone_id", cfg.Agent.DroneID))
	wg.Wait()
	return runErr
}

// superviseGenerator runs the generator and restarts it after RestartDelay
// whenever it exits, until ctx is done.
func superviseGenerator(ctx context.Context, cfg DroneConfig, logger *slog.Logger) {
	for ctx.Err() == nil {
		args := cfg.GeneratorCmd.For(cfg.Agent.SocketPath)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // G204: the command comes from our own configuration.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		// Its own process group, so a Ctrl-C in the terminal reaches only the
		// simulator, which then stops the generator itself.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = cfg.StopTimeout
		cmd.Stdout = io.Discard
		cmd.Stderr = &logWriter{logger: logger}

		err := clearStaleSocket(ctx, cfg.Agent.SocketPath)
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			logger.Error("cannot start kernel generator", "command", args, "err", err)
		} else {
			if cfg.OnGeneratorStart != nil {
				cfg.OnGeneratorStart(cmd.Process.Pid)
			}
			err = cmd.Wait()
			if ctx.Err() != nil {
				return
			}
			logger.Warn("kernel generator exited; restarting", "err", err, "delay", cfg.RestartDelay)
		}
		if cfg.OnGeneratorStop != nil {
			cfg.OnGeneratorStop(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(cfg.RestartDelay):
		}
	}
}

// clearStaleSocket removes a socket file at path that nobody serves, as a
// generator that was killed leaves behind, so the next generator can create
// its socket there; ours checks this itself, but a swapped-in one may not. A
// live socket or another kind of file is an error, and is left alone.
func clearStaleSocket(ctx context.Context, path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("another process is serving %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("probe %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// logWriter turns the generator's stderr into log records.
type logWriter struct{ logger *slog.Logger }

func (w *logWriter) Write(p []byte) (int, error) {
	w.logger.Warn("kernel generator", "stderr", string(p))
	return len(p), nil
}
