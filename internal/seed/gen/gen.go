// Package gen builds the demo seed (data layer design, "Seed data") in
// memory, with no database: drone rows, 24 h of per-minute rollups, the last
// minutes of raw telemetry and logs, alerts and commands.
//
// The history is not random numbers. Every drone's frames come from the
// deterministic drone model the simulator runs (simulator/model), fast-
// forwarded over the past 24 h with the same seed (SIM_SEED) and timestamps
// counted back from start-up. Some drones fly the anomalous scenario for a
// while, and the server's alert state machine runs over the generated
// frames, so every alert matches a breach in the history. The same
// configuration always gives the same set.
package gen

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"runtime"
	"slices"
	"sync"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
)

// The seed's shape (data layer design, "Seed data"). These describe the
// demo, not settings; tests shrink them through Config.
const (
	DefaultHistory    = 24 * time.Hour   // telemetry_1m reaches this far back
	DefaultRecent     = 15 * time.Minute // raw telemetry and logs before each drone's last frame
	DefaultOfflineFor = 90 * time.Minute // Offline drones fell silent about this long ago
	DefaultEpisodes   = 200              // breach episodes, hence Resolved alerts, over the history
)

// Offline drones are seed-only: no simulator runs them.
const (
	offlineFirst = 9001
	offlineCount = 10
)

// DefaultWarning is WARNING_AT_START's default: the drones whose history
// ends in the middle of a warning episode.
var DefaultWarning = []string{"drn-0007", "drn-0013", "drn-0021"}

// OfflineIDs returns the Offline drones' IDs, drn-9001 … drn-9010.
func OfflineIDs() []string {
	ids := make([]string, offlineCount)
	for i := range ids {
		ids[i] = droneID(offlineFirst + i)
	}
	return ids
}

func droneID(n int) string { return fmt.Sprintf("drn-%04d", n) }

// Config says what to generate.
type Config struct {
	// Seed is SIM_SEED, which the simulator's drone models share.
	Seed uint64
	// DroneCount is DRONE_COUNT and IDOffset DRONE_ID_OFFSET: the Nominal
	// fleet is numbered from IDOffset+1, as the simulator numbers its drones.
	DroneCount int
	IDOffset   int
	// End is start-up: the history ends just before it.
	End time.Time
	// Rules are the alert rules the server runs (ALERT_RULES_FILE).
	Rules []alerts.Rule
	// CommandTimeout is COMMAND_TIMEOUT: a command's deadline after its creation.
	CommandTimeout time.Duration
	// KernelRate is KERNEL_LOG_RATE, each drone's kernel events per second.
	KernelRate float64
	// Warning is WARNING_AT_START. Drones it names outside the fleet are
	// left out.
	Warning []string

	// The seed's shape; zero means the default.
	History    time.Duration
	Recent     time.Duration
	OfflineFor time.Duration
	Episodes   int
}

// withDefaults fills the zero shape fields.
func (c Config) withDefaults() Config {
	if c.History == 0 {
		c.History = DefaultHistory
	}
	if c.Recent == 0 {
		c.Recent = DefaultRecent
	}
	if c.OfflineFor == 0 {
		c.OfflineFor = DefaultOfflineFor
	}
	if c.Episodes == 0 {
		c.Episodes = DefaultEpisodes
	}
	// Frames fall on whole seconds.
	c.End = c.End.Truncate(time.Second)
	return c
}

// check reports a configuration the generator cannot use.
func (c Config) check() error {
	var errs []error
	if c.DroneCount < 0 || c.IDOffset < 0 || c.IDOffset+c.DroneCount >= offlineFirst {
		errs = append(errs, fmt.Errorf("drone count %d from offset %d: want drones numbered 1 to %d, below the Offline drones' IDs", c.DroneCount, c.IDOffset, offlineFirst-1))
	}
	if c.End.IsZero() {
		errs = append(errs, errors.New("no end time"))
	}
	if c.KernelRate <= 0 {
		errs = append(errs, fmt.Errorf("kernel log rate %v: want more than 0", c.KernelRate))
	}
	if c.CommandTimeout <= 0 {
		errs = append(errs, fmt.Errorf("command timeout %v: want more than 0", c.CommandTimeout))
	}
	if c.History < c.OfflineFor+offlineJitter+c.Recent {
		errs = append(errs, fmt.Errorf("history %v: want at least %v, to fit the Offline drones' last minutes", c.History, c.OfflineFor+offlineJitter+c.Recent))
	}
	return errors.Join(errs...)
}

// Set is the whole seed.
type Set struct {
	// Epoch is when the history starts: model time 0 of every drone, End
	// minus the history. The simulator fast-forwards its models from here.
	Epoch time.Time
	// WarningAt is when the Warning drones' warning episode began, on the
	// model's grid: the simulator starts it at the same moment.
	WarningAt time.Time
	Drones    []Drone
	// Rollups are telemetry_1m rows, by drone, then bucket.
	Rollups []Rollup
	// Telemetry is raw frames of each drone's last minutes, by drone, then time.
	Telemetry []Frame
	// Logs are INFO-and-up logs of each drone's last minutes, by drone, then seq.
	Logs []Log
	// Alerts are ordered by drone, then opening.
	Alerts []alerts.Alert
	// Commands are ordered by creation.
	Commands []commands.Command
}

// Drone is a drone row.
type Drone struct {
	ID          string
	FirmwareVer string
	Home        contract.Location
	// BootID is the boot every seeded item of the drone carries.
	BootID string
	// Latest is the drone's last frame, at LastSeenAt.
	Latest     contract.TelemetryFrame
	LastSeenAt time.Time
	// Offline drones have no simulator: they stay silent.
	Offline bool
}

// Rollup is a telemetry_1m row: one drone's minute.
type Rollup struct {
	DroneID                            string
	Bucket                             time.Time
	BatteryAvg, BatteryMin, BatteryMax float64
	TempAvg, TempMin, TempMax          float64
	SignalAvg, SignalMin, SignalMax    float64
	Samples                            int
}

// Frame is a raw telemetry row.
type Frame struct {
	DroneID string
	BootID  string
	contract.TelemetryFrame
}

// Log is a log row.
type Log struct {
	DroneID string
	BootID  string
	contract.LogEntry
}

// role is what a drone does in the seed.
type role int

const (
	roleNominal role = iota
	roleWarning
	roleOffline
)

// plan is one drone's part in the seed, decided before its history runs.
type plan struct {
	id   string
	role role
	// anomalousAt is the frame at which the drone turns anomalous, for
	// episodesPerDrone episodes; -1 for never.
	anomalousAt int
	// frames is how many one-second frames the drone has, from the epoch.
	frames  int
	command commandKind
}

// Generate builds the seed for cfg.
func Generate(cfg Config) (*Set, error) {
	cfg = cfg.withDefaults()
	if err := cfg.check(); err != nil {
		return nil, fmt.Errorf("seed: %w", err)
	}
	plans := makePlans(cfg)
	outs := make([]*droneOut, len(plans))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range jobs {
				outs[i] = runDrone(cfg, plans[i])
			}
		})
	}
	for i := range plans {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	set := &Set{Epoch: cfg.End.Add(-cfg.History), WarningAt: cfg.End.Add(-warningLead)}
	for _, o := range outs {
		set.Drones = append(set.Drones, o.drone)
		set.Rollups = append(set.Rollups, o.rollups...)
		set.Telemetry = append(set.Telemetry, o.telemetry...)
		set.Logs = append(set.Logs, o.logs...)
		set.Alerts = append(set.Alerts, o.alerts...)
		set.Commands = append(set.Commands, o.commands...)
	}
	slices.SortStableFunc(set.Commands, func(a, b commands.Command) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return set, nil
}

// Streams keep each use of the seed's randomness apart, and apart from the
// simulator's, so one never shifts another.
const (
	planStream   = 0x706c616e // "plan"
	droneStream  = 0x64726e65 // "drne": a drone's IDs and choices
	kernelStream = 0x6b726e6c // "krnl": a drone's seeded kernel logs
)

// hashID hashes a drone ID, as the simulator does to seed its model.
func hashID(id string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id)) // hash writes never fail
	return h.Sum64()
}

// episodesPerDrone is how many episodes each anomalous drone has, in one
// stretch; windowSpan bounds how long that stretch takes (the first after
// 10 s, then at most 4 min apart, the last at most 2 min long).
const (
	episodesPerDrone = 5
	windowSpan       = 25 * time.Minute
)

// offlineJitter spreads the Offline drones' last-seen times either side of
// OfflineFor ago.
const offlineJitter = 5 * time.Minute

// makePlans decides every drone's role, anomalous stretch and command.
func makePlans(cfg Config) []plan {
	rng := rand.New(rand.NewPCG(cfg.Seed, planStream)) //nolint:gosec // G404: a seeded, replayable demo, not security.
	full := int(cfg.History / time.Second)
	var plans []plan
	for n := cfg.IDOffset + 1; n <= cfg.IDOffset+cfg.DroneCount; n++ {
		id := droneID(n)
		p := plan{id: id, anomalousAt: -1, frames: full}
		if slices.Contains(cfg.Warning, id) {
			p.role = roleWarning
		}
		plans = append(plans, p)
	}
	for _, id := range OfflineIDs() {
		ago := cfg.OfflineFor + time.Duration(uniform(rng, -float64(offlineJitter), float64(offlineJitter)))
		plans = append(plans, plan{id: id, role: roleOffline, anomalousAt: -1, frames: full - int(ago/time.Second)})
	}

	// Anomalous stretches go to Nominal drones, in a seeded order, each
	// starting where it ends well before start-up.
	var nominal []int
	for i, p := range plans {
		if p.role == roleNominal {
			nominal = append(nominal, i)
		}
	}
	rng.Shuffle(len(nominal), func(i, j int) { nominal[i], nominal[j] = nominal[j], nominal[i] })
	want := (cfg.Episodes + episodesPerDrone - 1) / episodesPerDrone
	for _, i := range nominal[:min(want, len(nominal))] {
		plans[i].anomalousAt = rng.IntN(full - int(windowSpan/time.Second)) // check makes the history longer
	}

	// A dozen commands: on Nominal drones, again in a seeded order (the
	// shuffle above, reversed, so they mostly fall on other drones), and
	// the timed-out ones on Offline drones.
	slices.Reverse(nominal)
	k := 0
	for _, c := range onlineCommands {
		for range c.count {
			if k < len(nominal) {
				plans[nominal[k]].command = c.kind
				k++
			}
		}
	}
	for i := range timedOutCount {
		plans[cfg.DroneCount+i].command = cmdTimedOut
	}
	return plans
}

func uniform(rng *rand.Rand, lo, hi float64) float64 { return lo + rng.Float64()*(hi-lo) }
