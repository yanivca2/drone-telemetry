// Package simulator runs virtual drones. Each drone runs the edge agent, with
// the drone model (package model) as its sensors. Its kernel is either the C
// mock generator (kernel/mockgen), a child process that serves a Unix socket
// the agent connects to, or the Go emitter (package kernelgen), which writes
// byte-identical records into an in-memory pipe the agent reads.
//
// Each drone runs a scenario: nominal; anomalous, with breach episodes; or
// flaky, behind a chaos layer that makes its network unreliable (see
// Fleet.SetScenario).
package simulator

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/clock"
	"drone-telemetry/simulator/kernelgen"
	"drone-telemetry/simulator/model"
)

// DroneConfig configures one simulated drone.
type DroneConfig struct {
	// Agent configures the drone's agent. Its SocketPath is set from
	// SocketDir, and its Sensors, unless set, are a new drone model.
	Agent agent.Config
	// Seed is SIM_SEED, which with the drone ID seeds the drone's model and,
	// for a Go kernel, its records.
	Seed uint64
	// GoKernel runs the Go emitter as the drone's kernel instead of the C
	// generator; SocketDir, GeneratorCmd, RestartDelay and StopTimeout then
	// do not apply.
	GoKernel bool
	// KernelRate is KERNEL_LOG_RATE, the drone's average kernel events per
	// second: the Go emitter's rate, and {rate} in GeneratorCmd. Zero means
	// the generators' default, 5.
	KernelRate float64
	// SocketDir holds the drones' kernel sockets, named <drone_id>.sock.
	SocketDir string
	// GeneratorCmd starts the drone's kernel generator, with {socket}
	// replaced by the drone's socket path.
	GeneratorCmd GeneratorCommand
	// RestartDelay is the pause before restarting a generator that exited.
	RestartDelay time.Duration
	// StopTimeout is how long a generator may take to exit after SIGTERM before it is killed.
	StopTimeout time.Duration

	// OnReady, if set, is called once, when the drone's first kernel record
	// arrives: from then on its kernel logs flow.
	OnReady func()
	// OnAgent, if set, is called with the drone's agent once it is created,
	// before it runs.
	OnAgent func(*agent.Agent)
	// OnKernel, if set, is called once with the controls of the drone's
	// kernel.
	OnKernel func(k KernelControl)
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
	if cfg.KernelRate == 0 {
		cfg.KernelRate = kernelgen.DefaultRate
	}
	control := &generatorControl{}
	kernel := KernelControl{Storm: control.send('s'), ErrorEpisode: control.send('e')}
	if cfg.GoKernel {
		src := kernelgen.NewSource(kernelSeed(cfg.Seed, cfg.Agent.DroneID), cfg.KernelRate, clock.Real())
		cfg.Agent.SocketPath, cfg.Agent.KernelSource = "", src.Open
		kernel = KernelControl{
			Storm:        func() error { src.SetMode(kernelgen.ModeStorm); return nil },
			ErrorEpisode: func() error { src.SetMode(kernelgen.ModeError); return nil },
		}
	} else {
		if err := cfg.GeneratorCmd.Check(); err != nil {
			return fmt.Errorf("simulator: %w", err)
		}
		if err := os.MkdirAll(cfg.SocketDir, 0o750); err != nil {
			return fmt.Errorf("simulator: socket directory: %w", err)
		}
		cfg.Agent.SocketPath = filepath.Join(cfg.SocketDir, cfg.Agent.DroneID+".sock")
	}
	cfg.Agent.Logger = logger
	if cfg.Agent.Jitter == nil {
		cfg.Agent.Jitter = retryJitter(cfg.Seed, cfg.Agent.DroneID)
	}
	if cfg.Agent.Sensors == nil {
		cfg.Agent.Sensors = newModelSensors(model.New(cfg.Agent.DroneID, cfg.Seed))
	}
	if act, ok := cfg.Agent.Sensors.(agent.Actuator); ok && cfg.Agent.Actuator == nil {
		// The drone model obeys commands as well as reporting its state.
		cfg.Agent.Actuator = act
	}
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
	if cfg.OnAgent != nil {
		cfg.OnAgent(a)
	}
	if cfg.OnKernel != nil {
		cfg.OnKernel(kernel)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var runErr error
	wg.Go(func() {
		runErr = a.Run(ctx)
		cancel() // if the agent stops, stop the generator too
	})
	if !cfg.GoKernel {
		superviseGenerator(ctx, cfg, control, logger.With("drone_id", cfg.Agent.DroneID))
	}
	wg.Wait()
	return runErr
}

// kernelSeed seeds a drone's Go kernel from SIM_SEED and the drone ID.
func kernelSeed(seed uint64, droneID string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(droneID)) // hash writes never fail
	return seed ^ h.Sum64()
}

// retryJitter returns a drone's source of retry jitter, seeded from SIM_SEED
// and the drone ID like its kernel, but on its own stream, so a run replays
// the same retry timing.
func retryJitter(seed uint64, droneID string) func() float64 {
	return rand.New(rand.NewPCG(kernelSeed(seed, droneID), retryJitterStream)).Float64 //nolint:gosec // simulation, not security
}

// retryJitterStream keeps retry jitter apart from other seeded randomness.
const retryJitterStream = 0x7265747279 // "retry"

// ErrNoGenerator reports a storm or an error episode asked of a C generator
// that is not running (it is starting or restarting).
var ErrNoGenerator = errors.New("kernel generator is not running")

// KernelControl drives a drone's kernel: the C generator gets a control
// character on its stdin ("s", "e"), the Go emitter switches mode. Each
// fails with ErrNoGenerator while a C generator is not running.
type KernelControl struct {
	// Storm starts a 10 s log storm: the log rate goes up 250 times.
	Storm func() error
	// ErrorEpisode starts a 5 s burst of ERROR and CRITICAL logs in one
	// flow, as a breach episode brings.
	ErrorEpisode func() error
}

// generatorControl writes to the running C generator's control channel.
type generatorControl struct {
	mu    sync.Mutex
	stdin io.WriteCloser // nil while no generator runs
}

func (c *generatorControl) set(w io.WriteCloser) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stdin = w
}

// send returns a function that writes cmd to the running generator's
// control channel.
func (c *generatorControl) send(cmd byte) func() error {
	return func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.stdin == nil {
			return ErrNoGenerator
		}
		if _, err := c.stdin.Write([]byte{cmd}); err != nil {
			return fmt.Errorf("%w: %w", ErrNoGenerator, err)
		}
		return nil
	}
}

// superviseGenerator runs the generator and restarts it after RestartDelay
// whenever it exits, until ctx is done. While a generator runs, control
// writes to its stdin, its control channel.
func superviseGenerator(ctx context.Context, cfg DroneConfig, control *generatorControl, logger *slog.Logger) {
	for ctx.Err() == nil {
		args := cfg.GeneratorCmd.For(cfg.Agent.SocketPath, cfg.KernelRate)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // G204: the command comes from our own configuration.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		// Its own process group, so a Ctrl-C in the terminal reaches only the
		// simulator, which then stops the generator itself.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = cfg.StopTimeout
		cmd.Stdout = io.Discard
		cmd.Stderr = &logWriter{logger: logger}

		var stdin io.WriteCloser
		err := clearStaleSocket(ctx, cfg.Agent.SocketPath)
		if err == nil { // Start or Wait closes the pipe, so make it only just before Start
			stdin, err = cmd.StdinPipe()
		}
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			logger.Error("cannot start kernel generator", "command", args, "err", err)
		} else {
			control.set(stdin)
			if cfg.OnGeneratorStart != nil {
				cfg.OnGeneratorStart(cmd.Process.Pid)
			}
			err = cmd.Wait()
			control.set(nil)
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
