package simulator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// FleetConfig configures a fleet of simulated drones.
type FleetConfig struct {
	// Drone is the template for every drone. Its Agent.DroneID, OnReady and
	// Agent.HTTPClient are set per drone by RunFleet.
	Drone DroneConfig
	// Count is DRONE_COUNT, the number of drones.
	Count int
	// IDOffset is DRONE_ID_OFFSET: the drones are numbered IDOffset+1 to
	// IDOffset+Count, so several simulators can run side by side.
	IDOffset int

	// OnReady, if set, is called once, when every drone's kernel logs flow.
	OnReady func()
}

// DroneID returns the ID of drone number n, such as drn-0042.
func DroneID(n int) string { return fmt.Sprintf("drn-%04d", n) }

// RunFleet runs Count drones until ctx is done, each in its own goroutines.
// Their starts are spread evenly over the first telemetry interval, so the
// fleet does not send in lockstep. All drones share one HTTP client whose
// pool keeps two idle connections per drone. If a drone stops with an
// error, the whole fleet stops and RunFleet returns the errors.
func RunFleet(ctx context.Context, cfg FleetConfig, logger *slog.Logger) error {
	if cfg.Count < 1 {
		return fmt.Errorf("simulator: drone count %d must be at least 1", cfg.Count)
	}
	if cfg.IDOffset < 0 {
		return fmt.Errorf("simulator: drone ID offset %d must not be negative", cfg.IDOffset)
	}
	client := newFleetClient(cfg.Count)
	ready := newReadyCounter(cfg.Count, cfg.OnReady)
	stagger := cfg.Drone.Agent.TelemetryInterval / time.Duration(cfg.Count)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errs := make([]error, cfg.Count)
	for i := range cfg.Count {
		drone := cfg.Drone
		drone.Agent.DroneID = DroneID(cfg.IDOffset + i + 1)
		drone.Agent.HTTPClient = client
		drone.OnReady = ready.done
		wg.Go(func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(i) * stagger):
			}
			if err := RunDrone(ctx, drone, logger); err != nil {
				errs[i] = fmt.Errorf("%s: %w", drone.Agent.DroneID, err)
				cancel()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// newFleetClient returns the HTTP client the fleet shares. Each drone keeps
// up to two connections to the server (data and, later, the command
// long-poll), so the pool keeps that many idle per drone and no drone waits
// for a connection.
func newFleetClient(drones int) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's default
	t.MaxIdleConns = 2 * drones
	t.MaxIdleConnsPerHost = 2 * drones
	return &http.Client{Transport: t}
}

// readyCounter calls onReady once n drones have called done.
type readyCounter struct {
	mu      sync.Mutex
	left    int
	onReady func()
}

func newReadyCounter(n int, onReady func()) *readyCounter {
	return &readyCounter{left: n, onReady: onReady}
}

// done records that one drone is ready. Each drone calls it at most once
// (RunDrone's OnReady fires once).
func (r *readyCounter) done() {
	r.mu.Lock()
	r.left--
	fire := r.left == 0 && r.onReady != nil
	r.mu.Unlock()
	if fire {
		r.onReady()
	}
}
