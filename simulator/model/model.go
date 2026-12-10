// Package model is the deterministic flight model of one virtual drone: its
// state machine, route, battery, motor temperature and signal.
//
// A Drone is pure: it has no clock and no goroutines, and all its randomness
// comes from a generator seeded with the drone ID and the simulator seed
// (SIM_SEED). The model advances on a fixed one-second grid, and between grid
// points a snapshot interpolates without drawing random numbers. The same ID,
// seed and elapsed time therefore always give the same state, however the
// time was split into Step calls: the seed generator can fast-forward the
// model over past hours in big steps and the simulator continue it live at
// any reporting interval.
package model

import (
	"errors"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"time"

	"drone-telemetry/internal/contract"
)

// Model constants. They shape a plausible nominal flight and are not settings.
const (
	// gridStep is the model's fixed integration step.
	gridStep = time.Second

	minWaypoints  = 3
	maxWaypoints  = 6
	minRouteRange = 1500.0 // m from home
	maxRouteRange = 5000.0 // m from home: the route stays within ~5 km
	arrivalRadius = 1.0    // m: closer than this counts as arrived

	minSpeed = 14.0 // m/s cruise speed, chosen per drone
	maxSpeed = 16.0

	minCruiseThrottle = 0.55 // per drone
	maxCruiseThrottle = 0.65
	minThrottle       = 0.3 // bounds of throttle with turbulence while airborne
	maxThrottle       = 0.9
	turbulenceSigma   = 0.08 // stationary std. dev. of throttle turbulence
	turbulenceTau     = 20.0 // s, correlation time of turbulence

	// Battery drains drainBase + drainLoad*throttle percent per minute while
	// airborne (about 1%/min at cruise) and charges chargeRate at base.
	drainBase   = 0.7
	drainLoad   = 0.5
	chargeRate  = 6.0 // %/min
	returnBelow = 30.0
	minStartPct = 60.0 // initial battery range
	maxStartPct = 100.0

	minIdle = 60 * time.Second // dwell at base between flights
	maxIdle = 300 * time.Second

	ambientC    = 20.0
	ambientJit  = 2.0  // ± per-drone ambient offset, °C
	heatPerLoad = 55.0 // °C above ambient at full throttle
	thermalTau  = 90.0 // s, lag of motor temperature behind throttle

	signalAtRef  = -45.0 // dBm at refDistance or closer
	refDistance  = 100.0 // m
	pathLossExp  = 2.0   // free-space: 20 dB per decade
	signalSigma  = 2.0   // dB, stationary std. dev. of signal noise
	signalTau    = 5.0   // s, correlation time of signal noise
	metersPerDeg = 111_320.0
	baseJitter   = 0.08 // ± degrees around a base city
)

// Anomaly constants (edge layer design, "Scenarios"): an anomalous drone has
// one breach episode every 2–4 min, the first soon after it turns
// anomalous. They shape the episodes and are not settings.
const (
	minEpisodeGap     = 2 * time.Minute // from one episode's start to the next
	maxEpisodeGap     = 4 * time.Minute
	firstEpisodeDelay = 10 * time.Second // after the drone turns anomalous

	overheatTargetC = 95.0 // motor temperature at the episode's height
	overheatRise    = 30 * time.Second
	overheatHold    = 60 * time.Second
	overheatFall    = 30 * time.Second

	sagTargetPct = 12.0 // the battery reading during a sag
	sagMinPct    = 40.0 // a sag needs this much real charge, so it can clear
	sagRise      = 10 * time.Second
	sagHold      = 60 * time.Second
	sagFall      = 20 * time.Second

	weakTargetDBm = -110.0 // the signal at the episode's height
	weakRise      = 10 * time.Second
	weakHold      = 60 * time.Second
	weakFall      = 20 * time.Second

	// episodeStream keeps the episodes' randomness apart from the flight's,
	// so a drone flies the same whatever its scenario.
	episodeStream = 0x65706973 // "epis"

	// WarningHold is how long a warning episode (StartWarning) holds its
	// breach: long enough that a seeded Warning drone still breaches well
	// into a demo.
	WarningHold = 15 * time.Minute
)

// Episode kinds.
const (
	EpisodeOverheat   = "overheat"    // motor temperature
	EpisodeBatterySag = "battery_sag" // the battery reading
	EpisodeWeakSignal = "weak_signal" // signal strength
)

// Episode is a breach episode: a reading pulled toward a target, rising,
// holding and falling back.
type Episode struct {
	Kind  string
	Start time.Duration // model time since New
	// Hold, if set, replaces the kind's usual hold (a warning episode's).
	Hold time.Duration
}

// shape returns the episode's rise, hold and fall.
func (e Episode) shape() (rise, hold, fall time.Duration) {
	switch e.Kind {
	case EpisodeOverheat:
		rise, hold, fall = overheatRise, overheatHold, overheatFall
	case EpisodeBatterySag:
		rise, hold, fall = sagRise, sagHold, sagFall
	default:
		rise, hold, fall = weakRise, weakHold, weakFall
	}
	if e.Hold > 0 {
		hold = e.Hold
	}
	return rise, hold, fall
}

// End returns when the episode is over.
func (e Episode) End() time.Duration {
	rise, hold, fall := e.shape()
	return e.Start + rise + hold + fall
}

// weight is how far the reading is pulled toward the target at model time
// t: 0 outside the episode, rising to 1, holding, falling back to 0.
func (e Episode) weight(t time.Duration) float64 {
	rise, hold, fall := e.shape()
	switch since := t - e.Start; {
	case since < 0 || since >= rise+hold+fall:
		return 0
	case since < rise:
		return float64(since) / float64(rise)
	case since < rise+hold:
		return 1
	default:
		return 1 - float64(since-rise-hold)/float64(fall)
	}
}

// baseCities spread the home bases around the Netherlands.
var baseCities = [...]struct{ lat, lon float64 }{
	{52.370, 4.895}, // Amsterdam
	{51.924, 4.478}, // Rotterdam
	{52.091, 5.122}, // Utrecht
	{51.441, 5.470}, // Eindhoven
	{53.219, 6.567}, // Groningen
	{52.517, 6.083}, // Zwolle
	{51.985, 5.899}, // Arnhem
	{53.201, 5.800}, // Leeuwarden
	{50.851, 5.691}, // Maastricht
	{51.589, 4.776}, // Breda
	{52.221, 6.893}, // Enschede
	{52.160, 4.497}, // Leiden
}

// point is a position in meters east (x) and north (y) of the drone's home base.
type point struct{ x, y float64 }

func (p point) dist(q point) float64 { return math.Hypot(q.x-p.x, q.y-p.y) }

// Snapshot is the drone's observable state at one moment.
type Snapshot struct {
	Status     string // one of contract.Status*
	Lat, Lon   float64
	BatteryPct float64
	SignalDBm  float64
	MotorTempC float64
}

// Transition is a change of status.
type Transition struct {
	At         time.Duration // model time since New
	From, To   string        // contract.Status* values
	BatteryPct float64       // battery when it happened
}

// Drone is one drone's model. It is not safe for concurrent use.
type Drone struct {
	rng *rand.Rand

	// Fixed per drone.
	homeLat, homeLon float64
	route            []point
	speed            float64 // m/s
	cruise           float64 // cruise throttle
	ambient          float64 // °C

	// prev is the state at the last grid point, next the state one grid step
	// later, and sincePrev the time elapsed since prev (less than gridStep).
	prev, next state
	sincePrev  time.Duration
	elapsed    time.Duration // model time at prev
	// transitions are those not yet taken by TakeTransitions.
	transitions []Transition

	// Anomalies: episodes come from their own generator.
	episodeRng  *rand.Rand
	anomalous   bool
	nextEpisode time.Duration // model time the next episode starts, while anomalous
	episode     *Episode      // the latest episode; it may be over
	// warning is the drone's warning episodes (StartWarning); they may be over.
	warning []Episode
	// episodes are those started and not yet taken by TakeEpisodes.
	episodes []Episode
}

// state is the drone's changing state at one grid point.
type state struct {
	status     string
	pos        point
	target     int           // index into route while FLYING
	idleLeft   time.Duration // dwell left while IDLE
	battery    float64       // %
	throttle   float64
	turbulence float64 // throttle offset (Ornstein–Uhlenbeck)
	motorTemp  float64 // °C
	sigNoise   float64 // dB (Ornstein–Uhlenbeck)
}

// New returns the model of droneID, seeded from droneID and seed (SIM_SEED).
// The drone starts IDLE at its home base with a partly charged battery and a
// random dwell, so a fleet does not take off in lockstep.
func New(droneID string, seed uint64) *Drone {
	h := fnv.New64a()
	_, _ = h.Write([]byte(droneID))               // hash writes never fail
	rng := rand.New(rand.NewPCG(seed, h.Sum64())) //nolint:gosec // G404: a seeded, replayable simulation, not security.

	base := baseCities[rng.IntN(len(baseCities))]
	d := &Drone{
		rng:     rng,
		homeLat: base.lat + uniform(rng, -baseJitter, baseJitter),
		homeLon: base.lon + uniform(rng, -baseJitter, baseJitter),
		speed:   uniform(rng, minSpeed, maxSpeed),
		cruise:  uniform(rng, minCruiseThrottle, maxCruiseThrottle),
		ambient: ambientC + uniform(rng, -ambientJit, ambientJit),
	}
	d.route = newRoute(rng)
	d.episodeRng = rand.New(rand.NewPCG(seed, h.Sum64()^episodeStream)) //nolint:gosec // G404: as above.
	d.prev = state{
		status:    contract.StatusIdle,
		idleLeft:  time.Duration(uniform(rng, 0, float64(maxIdle))),
		battery:   uniform(rng, minStartPct, maxStartPct),
		motorTemp: d.ambient,
	}
	d.next = d.advance(d.prev)
	return d
}

// newRoute picks waypoints around home, sorted by bearing so the loop does
// not cross itself.
func newRoute(rng *rand.Rand) []point {
	n := minWaypoints + rng.IntN(maxWaypoints-minWaypoints+1)
	step := 2 * math.Pi / float64(n)
	start := uniform(rng, 0, 2*math.Pi)
	route := make([]point, n)
	for i := range route {
		bearing := start + float64(i)*step + uniform(rng, 0, step*0.8)
		r := uniform(rng, minRouteRange, maxRouteRange)
		route[i] = point{r * math.Sin(bearing), r * math.Cos(bearing)}
	}
	return route
}

func uniform(rng *rand.Rand, lo, hi float64) float64 { return lo + rng.Float64()*(hi-lo) }

// Home returns the drone's home base.
func (d *Drone) Home() (lat, lon float64) { return d.homeLat, d.homeLon }

// SetAnomalous turns the anomalous scenario on or off from now. Turned on,
// the first episode starts firstEpisodeDelay later, on the model's grid,
// but never before an episode under way has ended; then one every 2–4 min. Turned off, no new episode starts; one under way
// runs to its end.
func (d *Drone) SetAnomalous(on bool) {
	if on && !d.anomalous {
		d.nextEpisode = (d.elapsed + d.sincePrev + firstEpisodeDelay).Truncate(gridStep)
		if d.episode != nil {
			// An episode under way runs to its end first.
			d.nextEpisode = max(d.nextEpisode, d.episode.End())
		}
	}
	d.anomalous = on
}

// StartWarning starts a warning episode at the current grid point: an
// overheat and a battery sag at once, each held for WarningHold, whatever
// the drone is doing and whatever its scenario. The seed's Warning drones
// end their history in the middle of one, and the simulator starts them in
// the same one (WARNING_AT_START), so the live data agrees with the seeded
// alerts. Both episodes are reported by TakeEpisodes.
func (d *Drone) StartWarning() {
	for _, kind := range []string{EpisodeOverheat, EpisodeBatterySag} {
		e := Episode{Kind: kind, Start: d.elapsed, Hold: WarningHold}
		d.warning = append(d.warning, e)
		d.episodes = append(d.episodes, e)
	}
}

// minReturnPct is the battery reading below which a drone refuses to
// return to base (edge layer design, "Command handling"): the anomalous
// scenario's battery sag can bring it there.
const minReturnPct = 5.0

// ErrCharging and ErrBatteryLow are why a drone refuses to return to base.
var (
	ErrCharging   = errors.New("already charging at base")
	ErrBatteryLow = errors.New("battery below 5%")
)

// ReturnToBase switches the drone to RETURNING from now: it flies home,
// then charges and goes on as after any return. It refuses while CHARGING,
// or with a battery reading below 5%; a drone already returning stays so.
// The switch is a status change like any other. It is the one input that
// is not seeded, so a drone that obeyed it no longer replays the seed.
func (d *Drone) ReturnToBase() error {
	switch s := d.Snapshot(); {
	case s.Status == contract.StatusCharging:
		return ErrCharging
	case s.BatteryPct < minReturnPct:
		return ErrBatteryLow
	case s.Status == contract.StatusReturning:
		return nil
	}
	d.transitions = append(d.transitions, Transition{
		At: d.elapsed + d.sincePrev, From: d.prev.status, To: contract.StatusReturning, BatteryPct: d.Snapshot().BatteryPct,
	})
	d.prev.status, d.next.status = contract.StatusReturning, contract.StatusReturning
	return nil
}

// Anomalous reports whether the drone runs the anomalous scenario.
func (d *Drone) Anomalous() bool { return d.anomalous }

// Step advances the model by dt. A non-positive dt does nothing.
func (d *Drone) Step(dt time.Duration) {
	if dt <= 0 {
		return
	}
	d.sincePrev += dt
	for d.sincePrev >= gridStep {
		from := d.prev.status
		d.prev, d.next = d.next, d.advance(d.next)
		d.sincePrev -= gridStep
		d.elapsed += gridStep
		if d.prev.status != from {
			d.transitions = append(d.transitions, Transition{At: d.elapsed, From: from, To: d.prev.status, BatteryPct: d.prev.battery})
		}
		if d.anomalous && d.elapsed >= d.nextEpisode {
			d.startEpisode()
		}
	}
}

// startEpisode starts an episode now, at a grid point, of a kind the drone's
// state allows: an overheat only in the air, a battery sag only with enough
// real charge to clear it afterwards. The next starts 2–4 min later.
func (d *Drone) startEpisode() {
	kinds := []string{EpisodeWeakSignal}
	if d.prev.status == contract.StatusFlying || d.prev.status == contract.StatusReturning {
		kinds = append(kinds, EpisodeOverheat)
	}
	if d.prev.battery >= sagMinPct {
		kinds = append(kinds, EpisodeBatterySag)
	}
	e := Episode{Kind: kinds[d.episodeRng.IntN(len(kinds))], Start: d.elapsed}
	d.episode = &e
	d.episodes = append(d.episodes, e)
	d.nextEpisode = d.elapsed + time.Duration(uniform(d.episodeRng, float64(minEpisodeGap), float64(maxEpisodeGap))).Truncate(gridStep)
}

// TakeEpisodes returns the episodes started since the last call, oldest
// first, and forgets them.
func (d *Drone) TakeEpisodes() []Episode {
	e := d.episodes
	d.episodes = nil
	return e
}

// TakeTransitions returns the status changes since the last call (or since
// New), oldest first, and forgets them. However long a Step, no change is
// missed, even one that a later change within the same Step undid.
func (d *Drone) TakeTransitions() []Transition {
	t := d.transitions
	d.transitions = nil
	return t
}

// advance returns s one grid step later.
func (d *Drone) advance(s state) state {
	const dt = float64(gridStep / time.Second)
	airborne := s.status == contract.StatusFlying || s.status == contract.StatusReturning

	s.turbulence = ou(d.rng, s.turbulence, turbulenceSigma, turbulenceTau, dt)
	s.sigNoise = ou(d.rng, s.sigNoise, signalSigma, signalTau, dt)
	if airborne {
		s.throttle = clamp(d.cruise+s.turbulence, minThrottle, maxThrottle)
	} else {
		s.throttle = 0
	}
	heat := d.ambient + heatPerLoad*s.throttle
	s.motorTemp += (heat - s.motorTemp) * (1 - math.Exp(-dt/thermalTau))
	if airborne {
		s.battery = max(0, s.battery-(drainBase+drainLoad*s.throttle)/60*dt)
	}

	switch s.status {
	case contract.StatusIdle:
		s.idleLeft -= gridStep
		if s.idleLeft <= 0 {
			s.status, s.target = contract.StatusFlying, 0
		}
	case contract.StatusFlying:
		if d.moveTo(&s.pos, d.route[s.target], dt) {
			s.target = (s.target + 1) % len(d.route)
		}
		if s.battery < returnBelow {
			s.status = contract.StatusReturning
		}
	case contract.StatusReturning:
		if d.moveTo(&s.pos, point{}, dt) {
			s.status = contract.StatusCharging
		}
	case contract.StatusCharging:
		s.battery += chargeRate / 60 * dt
		if s.battery >= 100 {
			s.battery = 100
			s.status = contract.StatusIdle
			s.idleLeft = time.Duration(uniform(d.rng, float64(minIdle), float64(maxIdle)))
		}
	}
	return s
}

// moveTo flies pos toward p for dt seconds without overshooting, and reports
// whether the drone has arrived; an arrived drone is exactly at p.
func (d *Drone) moveTo(pos *point, p point, dt float64) bool {
	dist := pos.dist(p)
	step := d.speed * dt
	if dist-step < arrivalRadius {
		*pos = p
		return true
	}
	pos.x += (p.x - pos.x) / dist * step
	pos.y += (p.y - pos.y) / dist * step
	return false
}

// Snapshot returns the drone's current state. Between grid points the
// values are interpolated and the status is the one at the last grid point.
// It does not advance the model.
func (d *Drone) Snapshot() Snapshot {
	f := float64(d.sincePrev) / float64(gridStep)
	a, b := d.prev, d.next
	pos := d.pos()
	dist := max(math.Hypot(pos.x, pos.y), refDistance)
	s := Snapshot{
		Status:     a.status,
		Lat:        d.homeLat + pos.y/metersPerDeg,
		Lon:        d.homeLon + pos.x/(metersPerDeg*math.Cos(d.homeLat*math.Pi/180)),
		BatteryPct: lerp(a.battery, b.battery, f),
		SignalDBm:  signalAtRef - 10*pathLossExp*math.Log10(dist/refDistance) + lerp(a.sigNoise, b.sigNoise, f),
		MotorTempC: lerp(a.motorTemp, b.motorTemp, f),
	}
	if d.episode != nil {
		d.episode.pull(&s, d.elapsed+d.sincePrev)
	}
	for _, e := range d.warning {
		e.pull(&s, d.elapsed+d.sincePrev)
	}
	return s
}

// pull pulls the episode's reading in s toward its target at model time t.
// It only ever makes the reading worse: one already past the target stays
// as it is.
func (e Episode) pull(s *Snapshot, t time.Duration) {
	w := e.weight(t)
	switch e.Kind {
	case EpisodeOverheat:
		s.MotorTempC = max(s.MotorTempC, lerp(s.MotorTempC, overheatTargetC, w))
	case EpisodeBatterySag:
		s.BatteryPct = min(s.BatteryPct, lerp(s.BatteryPct, sagTargetPct, w))
	default:
		s.SignalDBm = min(s.SignalDBm, lerp(s.SignalDBm, weakTargetDBm, w))
	}
}

// HomeDistance returns how far the drone is from its home base now, in
// meters (interpolated, like Snapshot).
func (d *Drone) HomeDistance() float64 { return d.pos().dist(point{}) }

// pos returns the interpolated position, in meters east and north of home.
func (d *Drone) pos() point {
	f := float64(d.sincePrev) / float64(gridStep)
	return point{lerp(d.prev.pos.x, d.next.pos.x, f), lerp(d.prev.pos.y, d.next.pos.y, f)}
}

func lerp(a, b, f float64) float64 { return a + (b-a)*f }

// ou advances an Ornstein–Uhlenbeck process x, with stationary standard
// deviation sigma and correlation time tau, by dt seconds (exact update).
func ou(rng *rand.Rand, x, sigma, tau, dt float64) float64 {
	a := math.Exp(-dt / tau)
	return x*a + sigma*math.Sqrt(1-a*a)*rng.NormFloat64()
}

func clamp(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }
