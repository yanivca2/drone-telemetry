package simulator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/clock"
	"drone-telemetry/simulator/model"
)

// FleetConfig configures a fleet of simulated drones.
type FleetConfig struct {
	// Drone is the template for every drone. Its Agent.DroneID, OnReady,
	// GoKernel and Agent.HTTPClient are set per drone by RunFleet.
	Drone DroneConfig
	// Count is DRONE_COUNT, the number of drones.
	Count int
	// IDOffset is DRONE_ID_OFFSET: the drones are numbered IDOffset+1 to
	// IDOffset+Count, so several simulators can run side by side.
	IDOffset int
	// CKernelDrones is C_KERNEL_DRONES: how many drones, the first ones, run
	// the C generator; the rest run the Go emitter. Nil (the default, "all"),
	// or any number above Count, means every drone.
	CKernelDrones *int
	// Scenario, if set (the --scenario flag), is every drone's scenario;
	// otherwise Mix (FLEET_MIX) shares them out, and with neither every
	// drone is nominal.
	Scenario string
	Mix      []Share
	// History is the seeded history each drone's live data continues: the
	// drone models are fast-forwarded from its epoch. Zero for none.
	History History
	// Warning is WARNING_AT_START: drones that start in the middle of a
	// warning episode, the one their seeded history ends in.
	Warning []string

	// OnReady, if set, is called once, when every drone's kernel logs flow.
	OnReady func()
}

// ParseCKernelDrones parses C_KERNEL_DRONES: "all" (nil) or a number of
// drones, 0 or more.
func ParseCKernelDrones(s string) (*int, error) {
	if s == "all" {
		return nil, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return nil, fmt.Errorf(`%q is neither "all" nor a number of drones`, s)
	}
	return &n, nil
}

// CDrones returns how many of the fleet's drones run the C generator.
func (cfg FleetConfig) CDrones() int {
	if cfg.CKernelDrones == nil || *cfg.CKernelDrones > cfg.Count {
		return cfg.Count
	}
	return *cfg.CKernelDrones
}

// DroneID returns the ID of drone number n, such as drn-0042.
func DroneID(n int) string { return fmt.Sprintf("drn-%04d", n) }

// RunFleet runs a fleet until ctx is done; see Fleet.Run.
func RunFleet(ctx context.Context, cfg FleetConfig, logger *slog.Logger) error {
	f, err := NewFleet(cfg, logger)
	if err != nil {
		return err
	}
	return f.Run(ctx)
}

// Drone states in a fleet.
const (
	StateRunning  = "running"
	StateStopping = "stopping" // being killed
	StateKilled   = "killed"
)

// Errors from Fleet.Kill and Fleet.Revive.
var (
	ErrUnknownDrone = errors.New("no such drone")
	ErrDroneState   = errors.New("drone is not in a state that allows this")
	ErrFleetStopped = errors.New("the fleet is not running (not started yet, or stopped)")
	// ErrBadMix reports a fleet mix SetMix cannot use.
	ErrBadMix = errors.New("bad fleet mix")
)

// Fleet runs Count drones, each in its own goroutines, and can kill and
// revive them one by one.
type Fleet struct {
	cfg    FleetConfig
	logger *slog.Logger
	drones []*fleetDrone
	byID   map[string]*fleetDrone

	mixMu sync.Mutex // held for a whole SetMix, so two mixes never interleave

	mu   sync.Mutex
	ctx  context.Context // the fleet's, while Run runs; nil before and after
	fail func(error)     // stops the fleet with a drone's error
	wg   sync.WaitGroup
}

// fleetDrone is one drone of a fleet. Its sensors (the drone model) live as
// long as the fleet, so a revived drone carries on where the model is now:
// it kept flying while it was down.
type fleetDrone struct {
	cfg DroneConfig

	// ready counts the drone toward the fleet's readiness, once over the
	// fleet's life: on its first kernel record, or when it is killed first.
	ready func()

	mu       sync.Mutex // held for a whole kill or revive
	state    string
	cancel   context.CancelFunc
	done     chan struct{}
	agent    *agent.Agent
	kernel   KernelControl // the drone's kernel controls; zero until it runs
	revives  int
	scenario string
	sensors  *modelSensors // the drone model, which lives as long as the fleet
	// chaos is the drone's network: its agent's HTTP transport, which the
	// flaky scenario turns on. It lives as long as the fleet.
	chaos *chaosTransport
}

// DroneInfo is a drone's state as the control API lists it.
type DroneInfo struct {
	DroneID  string `json:"drone_id"`
	State    string `json:"state"` // StateRunning, StateStopping or StateKilled
	BootID   string `json:"boot_id,omitempty"`
	Scenario string `json:"scenario"`
	Kernel   string `json:"kernel"` // "c" or "go"
	// FlightStatus (IDLE, FLYING, RETURNING or CHARGING), BatteryPct and
	// HomeM (meters from its home base) are the model's at the agent's last
	// reading, so drills can pick a drone in a given state.
	FlightStatus string        `json:"flight_status"`
	BatteryPct   float64       `json:"battery_pct"`
	HomeM        float64       `json:"home_m"`
	Counters     DroneCounters `json:"counters"`
}

// DroneCounters are a drone's counters since its agent last started; Revives
// counts over the fleet's life.
type DroneCounters struct {
	LogsSent      int64 `json:"logs_sent"`
	FramesSent    int64 `json:"frames_sent"`
	Dropped       int64 `json:"dropped"`
	UnknownLevels int64 `json:"unknown_levels"`
	// ReportsDropped counts command reports the agent let go unconfirmed
	// because its outbox (COMMAND_OUTBOX_SIZE) was full.
	ReportsDropped int64 `json:"reports_dropped"`
	Revives        int   `json:"revives"`
	// Chaos counts the faults the flaky scenario's network has caused, over
	// the fleet's life.
	Chaos ChaosCounters `json:"chaos"`
	// Buffered is how many logs and frames wait to be sent; BufferedHigh,
	// how many of them are high-priority logs (ERROR, CRITICAL, UNKNOWN).
	// InFlight is how many of them are in the batch being posted. All three,
	// and Levels, are taken at one moment.
	Buffered     int `json:"buffered"`
	BufferedHigh int `json:"buffered_high"`
	InFlight     int `json:"in_flight"`
	// Levels says, per log level, how many logs were logged, sent (the
	// server answered 2xx) and dropped.
	Levels map[string]agent.LevelCount `json:"levels,omitempty"`
}

// NewFleet checks cfg and prepares its drones.
func NewFleet(cfg FleetConfig, logger *slog.Logger) (*Fleet, error) {
	if cfg.Count < 1 {
		return nil, fmt.Errorf("simulator: drone count %d must be at least 1", cfg.Count)
	}
	if cfg.IDOffset < 0 {
		return nil, fmt.Errorf("simulator: drone ID offset %d must not be negative", cfg.IDOffset)
	}
	if cfg.CKernelDrones != nil && *cfg.CKernelDrones < 0 {
		return nil, fmt.Errorf("simulator: C kernel drones %d must not be negative", *cfg.CKernelDrones)
	}
	if cfg.Scenario != "" {
		if err := CheckScenario(cfg.Scenario); err != nil {
			return nil, fmt.Errorf("simulator: %w", err)
		}
	}
	f := &Fleet{cfg: cfg, logger: logger, byID: make(map[string]*fleetDrone, cfg.Count)}
	client := newFleetClient(cfg.Count)
	clk := cfg.Drone.Agent.Clock
	if clk == nil {
		clk = clock.Real()
	}
	cDrones := cfg.CDrones()
	ready := newReadyCounter(cfg.Count, cfg.OnReady)
	ids := make([]string, cfg.Count)
	for i := range ids {
		ids[i] = DroneID(cfg.IDOffset + i + 1)
	}
	mix := cfg.Mix
	switch {
	case cfg.Scenario != "":
		mix = []Share{{cfg.Scenario, 100}}
	case mix == nil:
		mix = []Share{{ScenarioNominal, 100}}
	}
	scenarios := assignScenarios(ids, mix, cfg.Drone.Seed)
	for i, id := range ids {
		d := &fleetDrone{cfg: cfg.Drone, state: StateRunning}
		d.cfg.Agent.DroneID = id
		d.chaos = newChaosTransport(client.Transport, clk, d.cfg.Seed, id)
		d.cfg.Agent.HTTPClient = &http.Client{Transport: d.chaos}
		d.sensors = newModelSensors(model.New(id, d.cfg.Seed))
		d.sensors.history, d.sensors.warning = cfg.History, slices.Contains(cfg.Warning, id)
		// Each breach episode brings a burst of kernel ERROR logs.
		d.sensors.onEpisode = func(model.Episode) {
			d.mu.Lock()
			errorEpisode := d.kernel.ErrorEpisode
			d.mu.Unlock()
			if errorEpisode != nil {
				if err := errorEpisode(); err != nil {
					logger.Debug("no kernel error episode", "drone_id", id, "err", err)
				}
			}
		}
		d.cfg.Agent.Sensors = d.sensors
		d.ready = sync.OnceFunc(ready.done)
		d.cfg.OnReady = d.ready
		d.cfg.GoKernel = i >= cDrones
		d.setScenario(scenarios[id])
		f.drones = append(f.drones, d)
		f.byID[id] = d
	}
	return f, nil
}

// setScenario switches d to scenario, under d.mu.
func (d *fleetDrone) setScenario(scenario string) {
	d.scenario = scenario
	d.sensors.setAnomalous(scenario == ScenarioAnomalous)
	d.chaos.setOn(scenario == ScenarioFlaky)
}

// SetScenario switches a drone to another scenario, whatever its state; a
// killed drone runs it once revived. Turned anomalous, its first breach
// episode starts about 10 s later; turned away from anomalous, an episode
// under way runs to its end.
func (f *Fleet) SetScenario(id, scenario string) (DroneInfo, error) {
	d, ok := f.byID[id]
	if !ok {
		return DroneInfo{}, fmt.Errorf("%w: %s", ErrUnknownDrone, id)
	}
	if err := CheckScenario(scenario); err != nil {
		return d.lockedInfo(), err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scenario != scenario {
		d.setScenario(scenario)
		f.logger.Info("scenario switched", "drone_id", id, "scenario", scenario)
	}
	return d.info(), nil
}

// SetMix reassigns the whole fleet to mix, the same seeded way FLEET_MIX
// shares it out at start-up, and returns how many drones now run each
// scenario. Drones whose scenario stays the same are left alone, so the mix
// the fleet started with changes nothing.
func (f *Fleet) SetMix(mix []Share) (map[string]int, error) {
	if err := CheckMix(mix); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadMix, err)
	}
	f.mixMu.Lock()
	defer f.mixMu.Unlock()
	ids := make([]string, len(f.drones))
	for i, d := range f.drones {
		ids[i] = d.cfg.Agent.DroneID
	}
	assigned := assignScenarios(ids, mix, f.cfg.Drone.Seed)
	counts := make(map[string]int, len(Scenarios))
	for _, s := range Scenarios {
		counts[s] = 0
	}
	for _, id := range ids {
		counts[assigned[id]]++
		_, _ = f.SetScenario(id, assigned[id]) // a known drone and scenario: cannot fail
	}
	f.logger.Info("fleet mix set", "mix", mix, "drones", counts)
	return counts, nil
}

// Run runs every drone until ctx is done. Starts are spread evenly over the
// first telemetry interval, so the fleet does not send in lockstep. All
// drones share one HTTP transport whose pool keeps three idle connections per
// drone, each behind its own chaos layer. If a drone stops with an error, the whole fleet stops and Run
// returns the error. Run a fleet once.
func (f *Fleet) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var errMu sync.Mutex
	var errs []error
	f.mu.Lock()
	f.ctx = ctx
	f.fail = func(err error) {
		errMu.Lock()
		errs = append(errs, err)
		errMu.Unlock()
		cancel(err)
	}
	stagger := f.cfg.Drone.Agent.TelemetryInterval / time.Duration(f.cfg.Count)
	for i, d := range f.drones {
		d.mu.Lock()
		f.start(ctx, d, time.Duration(i)*stagger)
		d.mu.Unlock()
	}
	f.mu.Unlock()

	<-ctx.Done()
	f.mu.Lock()
	f.ctx = nil // no revives from now on
	f.mu.Unlock()
	f.wg.Wait()
	return errors.Join(errs...)
}

// start runs d under the fleet's context after delay, under f.mu and d.mu.
func (f *Fleet) start(fleetCtx context.Context, d *fleetDrone, delay time.Duration) {
	ctx, cancel := context.WithCancel(fleetCtx)
	done := make(chan struct{})
	d.state, d.cancel, d.done, d.agent, d.kernel = StateRunning, cancel, done, nil, KernelControl{}
	fail := f.fail
	cfg := d.cfg
	f.wg.Go(func() {
		defer close(done)
		defer cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		cfg.OnAgent = func(a *agent.Agent) {
			d.mu.Lock()
			d.agent = a
			d.mu.Unlock()
		}
		cfg.OnKernel = func(k KernelControl) {
			d.mu.Lock()
			d.kernel = k
			d.mu.Unlock()
		}
		if err := RunDrone(ctx, cfg, f.logger); err != nil && ctx.Err() == nil {
			fail(fmt.Errorf("%s: %w", cfg.Agent.DroneID, err))
		}
	})
}

// Kill stops a running drone and waits until it has stopped: no more
// telemetry, logs or kernel generator. A killed drone no longer holds back
// the fleet's readiness.
func (f *Fleet) Kill(id string) (DroneInfo, error) {
	d, ok := f.byID[id]
	if !ok {
		return DroneInfo{}, fmt.Errorf("%w: %s", ErrUnknownDrone, id)
	}
	f.mu.Lock()
	running := f.running()
	d.mu.Lock()
	f.mu.Unlock()
	defer d.mu.Unlock()
	if !running {
		return d.info(), ErrFleetStopped
	}
	if d.state != StateRunning {
		return d.info(), fmt.Errorf("%w: %s is %s", ErrDroneState, id, d.state)
	}
	d.state = StateStopping
	d.cancel()
	d.mu.Unlock()
	<-d.done // RunDrone may need d.mu to record its agent
	d.mu.Lock()
	d.state = StateKilled
	d.ready()
	f.logger.Info("drone killed", "drone_id", id)
	return d.info(), nil
}

// Revive restarts a killed drone, with a new agent and so a new boot ID.
func (f *Fleet) Revive(id string) (DroneInfo, error) {
	d, ok := f.byID[id]
	if !ok {
		return DroneInfo{}, fmt.Errorf("%w: %s", ErrUnknownDrone, id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !f.running() {
		return d.info(), ErrFleetStopped
	}
	if d.state != StateKilled {
		return d.info(), fmt.Errorf("%w: %s is %s", ErrDroneState, id, d.state)
	}
	d.revives++
	f.start(f.ctx, d, 0)
	f.logger.Info("drone revived", "drone_id", id)
	return d.info(), nil
}

// Burst starts a 10 s log storm on a running drone's kernel: its kernel log
// rate goes up 250 times. A drone that is not running, or whose kernel is not
// up yet, is ErrDroneState.
func (f *Fleet) Burst(id string) (DroneInfo, error) {
	d, ok := f.byID[id]
	if !ok {
		return DroneInfo{}, fmt.Errorf("%w: %s", ErrUnknownDrone, id)
	}
	f.mu.Lock()
	running := f.running()
	d.mu.Lock()
	f.mu.Unlock()
	storm, state := d.kernel.Storm, d.state
	d.mu.Unlock()
	switch {
	case !running:
		return d.lockedInfo(), ErrFleetStopped
	case state != StateRunning || storm == nil:
		return d.lockedInfo(), fmt.Errorf("%w: %s is %s, or its kernel is not up yet", ErrDroneState, id, state)
	}
	// Outside d.mu: the write to a C generator's stdin could block, and must
	// not hold up listing or killing the drone.
	if err := storm(); err != nil {
		return d.lockedInfo(), fmt.Errorf("%w: %s: %w", ErrDroneState, id, err)
	}
	f.logger.Info("log storm started", "drone_id", id)
	return d.lockedInfo(), nil
}

// running reports, under f.mu, whether Run has started the drones and the
// fleet has not stopped.
func (f *Fleet) running() bool { return f.ctx != nil && f.ctx.Err() == nil }

// Drones lists every drone, in ID order.
func (f *Fleet) Drones() []DroneInfo {
	out := make([]DroneInfo, len(f.drones))
	for i, d := range f.drones {
		d.mu.Lock()
		out[i] = d.info()
		d.mu.Unlock()
	}
	return out
}

// lockedInfo describes d, taking d.mu.
func (d *fleetDrone) lockedInfo() DroneInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.info()
}

// info describes d, under d.mu.
func (d *fleetDrone) info() DroneInfo {
	i := DroneInfo{
		DroneID: d.cfg.Agent.DroneID, State: d.state, Scenario: d.scenario, Kernel: "c",
		Counters: DroneCounters{Revives: d.revives, Chaos: d.chaos.Counters()},
	}
	i.FlightStatus, i.BatteryPct, i.HomeM = d.sensors.flight()
	if d.cfg.GoKernel {
		i.Kernel = "go"
	}
	if a := d.agent; a != nil {
		i.BootID = a.BootID()
		i.Counters.LogsSent, i.Counters.FramesSent = a.LogsSent(), a.FramesSent()
		i.Counters.Dropped, i.Counters.UnknownLevels, i.Counters.ReportsDropped = a.Dropped(), a.UnknownLevels(), a.ReportsDropped()
		bl := a.Backlog()
		i.Counters.Buffered, i.Counters.BufferedHigh, i.Counters.InFlight, i.Counters.Levels = bl.Buffered, bl.BufferedHigh, bl.InFlight, bl.Levels
	}
	return i
}

// newFleetClient returns the HTTP client the fleet shares. Each drone keeps
// up to three connections to the server (data, the command long-poll and
// command reports), so the pool keeps that many idle per drone and no drone
// waits for a connection.
func newFleetClient(drones int) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's default
	t.MaxIdleConns = 3 * drones
	t.MaxIdleConnsPerHost = 3 * drones
	return &http.Client{Transport: t}
}

// readyCounter calls onReady once done has been called n times.
type readyCounter struct {
	mu      sync.Mutex
	left    int
	onReady func()
}

func newReadyCounter(n int, onReady func()) *readyCounter {
	return &readyCounter{left: n, onReady: onReady}
}

// done records that one drone is ready. Each fleet drone calls it at most
// once (through its sync.OnceFunc), however often it is revived.
func (r *readyCounter) done() {
	r.mu.Lock()
	r.left--
	fire := r.left == 0 && r.onReady != nil
	r.mu.Unlock()
	if fire {
		r.onReady()
	}
}
