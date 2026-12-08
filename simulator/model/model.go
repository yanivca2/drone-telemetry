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
	}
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
	return Snapshot{
		Status:     a.status,
		Lat:        d.homeLat + pos.y/metersPerDeg,
		Lon:        d.homeLon + pos.x/(metersPerDeg*math.Cos(d.homeLat*math.Pi/180)),
		BatteryPct: lerp(a.battery, b.battery, f),
		SignalDBm:  signalAtRef - 10*pathLossExp*math.Log10(dist/refDistance) + lerp(a.sigNoise, b.sigNoise, f),
		MotorTempC: lerp(a.motorTemp, b.motorTemp, f),
	}
}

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
