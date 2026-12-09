package model

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/internal/contract"
)

const simSeed = 42

// next lists the allowed state changes.
var next = map[string]string{
	contract.StatusIdle:      contract.StatusFlying,
	contract.StatusFlying:    contract.StatusReturning,
	contract.StatusReturning: contract.StatusCharging,
	contract.StatusCharging:  contract.StatusIdle,
}

// checkInvariants steps d for total in steps of dt and fails t on any value
// outside the nominal ranges or any state change the state machine forbids.
// It returns how often each status was seen.
func checkInvariants(t interface {
	Helper()
	Fatalf(string, ...any)
}, d *Drone, total, dt time.Duration) map[string]int {
	t.Helper()
	seen := map[string]int{}
	prev := d.Snapshot()
	for elapsed := time.Duration(0); elapsed < total; elapsed += dt {
		d.Step(dt)
		s := d.Snapshot()
		seen[s.Status]++
		if s.Status != prev.Status && next[prev.Status] != s.Status {
			t.Fatalf("at %v: %s -> %s is not an allowed transition", elapsed, prev.Status, s.Status)
		}
		switch {
		case s.BatteryPct < 20 || s.BatteryPct > 100:
			t.Fatalf("at %v: battery %.2f%% outside [20, 100]", elapsed, s.BatteryPct)
		case math.Hypot(d.pos().x, d.pos().y) > maxRouteRange+1e-6:
			t.Fatalf("at %v: %.0f m from home", elapsed, math.Hypot(d.pos().x, d.pos().y))
		case s.MotorTempC < ambientC-ambientJit-1e-9 || s.MotorTempC > 80:
			t.Fatalf("at %v: motor temperature %.1f °C outside the nominal range", elapsed, s.MotorTempC)
		case s.SignalDBm < -95 || s.SignalDBm > -30:
			t.Fatalf("at %v: signal %.1f dBm outside the nominal range", elapsed, s.SignalDBm)
		case s.Status != contract.StatusFlying && s.Status != contract.StatusReturning && math.Hypot(d.pos().x, d.pos().y) > maxSpeed:
			// Within a second of takeoff the position already moves toward the first waypoint.
			t.Fatalf("at %v: %s away from home", elapsed, s.Status)
		}
		prev = s
	}
	return seen
}

func TestNominalDroneTwoHours(t *testing.T) {
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("drn-%04d", i)
		t.Run(id, func(t *testing.T) {
			seen := checkInvariants(t, New(id, simSeed), 2*time.Hour, time.Second)
			for status := range next {
				if seen[status] == 0 {
					t.Errorf("never %s in 2 h (seen %v)", status, seen)
				}
			}
		})
	}
}

func TestNominalDroneInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := fmt.Sprintf("drn-%04d", rapid.IntRange(0, 9999).Draw(t, "drone"))
		seed := rapid.Uint64().Draw(t, "seed")
		dt := time.Duration(rapid.IntRange(200, 5000).Draw(t, "dt_ms")) * time.Millisecond
		checkInvariants(t, New(id, seed), 2*time.Hour, dt)
	})
}

func trace(id string, seed uint64, steps int) []Snapshot {
	d := New(id, seed)
	out := make([]Snapshot, steps)
	for i := range out {
		d.Step(time.Second)
		out[i] = d.Snapshot()
	}
	return out
}

func TestSameSeedGivesSameTrace(t *testing.T) {
	const steps = 2 * 3600
	a, b := trace("drn-0001", simSeed, steps), trace("drn-0001", simSeed, steps)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("step %d: %+v != %+v", i, a[i], b[i])
		}
	}
	for _, other := range []struct {
		id   string
		seed uint64
	}{{"drn-0002", simSeed}, {"drn-0001", simSeed + 1}} {
		if o := trace(other.id, other.seed, steps); o[steps-1] == a[steps-1] {
			t.Errorf("%s with seed %d gave the same trace as drn-0001 with seed %d", other.id, other.seed, simSeed)
		}
	}
}

// TestTraceDoesNotDependOnStepSize checks that however elapsed time is split
// into Step calls, the drone is in exactly the same state at the same time.
func TestTraceDoesNotDependOnStepSize(t *testing.T) {
	const total = 2 * time.Hour
	const unit = 100 * time.Millisecond
	ref := New("drn-0005", simSeed)
	want := make([]Snapshot, total/unit)
	for i := range want {
		ref.Step(unit)
		want[i] = ref.Snapshot()
	}
	for _, dt := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 7 * time.Second, time.Hour} {
		d := New("drn-0005", simSeed)
		for elapsed := dt; elapsed <= total; elapsed += dt {
			d.Step(dt)
			if got := d.Snapshot(); got != want[elapsed/unit-1] {
				t.Fatalf("steps of %v, at %v: %+v, want %+v", dt, elapsed, got, want[elapsed/unit-1])
			}
		}
	}
}

func TestSnapshotInterpolatesBetweenSeconds(t *testing.T) {
	d := New("drn-0007", simSeed)
	for d.Snapshot().Status != contract.StatusFlying {
		d.Step(time.Second)
	}
	d.Step(time.Minute)
	a := d.Snapshot()
	d.Step(500 * time.Millisecond)
	mid := d.Snapshot()
	d.Step(500 * time.Millisecond)
	b := d.Snapshot()
	for _, v := range [][3]float64{{a.Lat, mid.Lat, b.Lat}, {a.BatteryPct, mid.BatteryPct, b.BatteryPct}, {a.MotorTempC, mid.MotorTempC, b.MotorTempC}} {
		if math.Abs(v[1]-(v[0]+v[2])/2) > 1e-9 {
			t.Errorf("half a second in: %v, want halfway between %v and %v", v[1], v[0], v[2])
		}
	}
}

func TestNonPositiveStepDoesNothing(t *testing.T) {
	d := New("drn-0001", simSeed)
	before := *d
	d.Step(0)
	d.Step(-time.Second)
	if d.Snapshot() != before.Snapshot() || d.sincePrev != before.sincePrev || d.next != before.next {
		t.Fatalf("state changed: %+v -> %+v", before.Snapshot(), d.Snapshot())
	}
}

func TestHomesSpreadAroundTheNetherlands(t *testing.T) {
	cities := map[[2]float64]bool{}
	for i := range 1000 {
		d := New(fmt.Sprintf("drn-%04d", i), simSeed)
		lat, lon := d.Home()
		if lat < 50.7 || lat > 53.4 || lon < 3.3 || lon > 7.2 {
			t.Fatalf("drn-%04d: home %.3f,%.3f is outside the Netherlands", i, lat, lon)
		}
		if s := d.Snapshot(); s.Lat != lat || s.Lon != lon {
			t.Fatalf("drn-%04d starts at %.5f,%.5f, not home", i, s.Lat, s.Lon)
		}
		for _, c := range baseCities {
			if math.Abs(lat-c.lat) <= baseJitter && math.Abs(lon-c.lon) <= baseJitter {
				cities[[2]float64{c.lat, c.lon}] = true
			}
		}
	}
	if len(cities) != len(baseCities) {
		t.Errorf("homes near %d of %d base cities", len(cities), len(baseCities))
	}
}

func TestPositionMatchesDistanceFromHome(t *testing.T) {
	d := New("drn-0003", simSeed)
	for d.Snapshot().Status != contract.StatusReturning {
		d.Step(time.Second)
	}
	s := d.Snapshot()
	lat, lon := d.Home()
	dy := (s.Lat - lat) * metersPerDeg
	dx := (s.Lon - lon) * metersPerDeg * math.Cos(lat*math.Pi/180)
	if got, want := math.Hypot(dx, dy), math.Hypot(d.pos().x, d.pos().y); math.Abs(got-want) > 0.01 {
		t.Fatalf("lat/lon is %.2f m from home, model says %.2f m", got, want)
	}
}

func TestMotorTemperatureLagsThrottle(t *testing.T) {
	d := New("drn-0004", simSeed)
	for d.Snapshot().Status == contract.StatusIdle {
		d.Step(time.Second)
	}
	atTakeoff := d.Snapshot().MotorTempC
	d.Step(time.Second)
	afterOne := d.Snapshot().MotorTempC
	d.Step(5 * time.Minute)
	cruising := d.Snapshot().MotorTempC
	if rise := afterOne - atTakeoff; rise <= 0 || rise > 1 {
		t.Errorf("first second of flight warmed the motor by %.2f °C; want a small rise", rise)
	}
	if cruising < d.ambient+20 {
		t.Errorf("after 5 min of flight the motor is %.1f °C; want well above ambient %.1f °C", cruising, d.ambient)
	}

	for d.Snapshot().Status != contract.StatusCharging {
		d.Step(time.Second)
	}
	d.Step(10 * time.Minute)
	if got := d.Snapshot().MotorTempC; got > d.ambient+2 {
		t.Errorf("after 10 min at base the motor is %.1f °C; want near ambient %.1f °C", got, d.ambient)
	}
}

func TestSignalFallsWithDistance(t *testing.T) {
	d := New("drn-0006", simSeed)
	var near, far []float64
	for range 2 * 3600 {
		d.Step(time.Second)
		switch dist := math.Hypot(d.pos().x, d.pos().y); {
		case dist <= refDistance:
			near = append(near, d.Snapshot().SignalDBm)
		case dist >= 3000:
			far = append(far, d.Snapshot().SignalDBm)
		}
	}
	if len(near) == 0 || len(far) == 0 {
		t.Fatalf("got %d samples near home and %d far away", len(near), len(far))
	}
	if mn, mf := mean(near), mean(far); mn-mf < 25 {
		t.Errorf("mean signal %.1f dBm near home, %.1f dBm 3+ km away; want a drop of at least 25 dB", mn, mf)
	}
}

func TestBatteryDrainsInFlightAndChargesAtBase(t *testing.T) {
	d := New("drn-0002", simSeed)
	for d.Snapshot().Status != contract.StatusFlying {
		d.Step(time.Second)
	}
	start := d.Snapshot().BatteryPct
	d.Step(10 * time.Minute)
	if used := start - d.Snapshot().BatteryPct; used < 8 || used > 12 {
		t.Errorf("10 min of flight used %.1f%%; want about 1%% a minute", used)
	}
	for d.Snapshot().Status != contract.StatusCharging {
		d.Step(time.Second)
	}
	low := d.Snapshot().BatteryPct
	d.Step(time.Minute)
	if gained := d.Snapshot().BatteryPct - low; math.Abs(gained-chargeRate) > 0.1 {
		t.Errorf("1 min of charging gained %.2f%%, want %.1f%%", gained, chargeRate)
	}
}

func mean(xs []float64) float64 {
	var sum float64
	for _, x := range xs {
		sum += x
	}
	return sum / float64(len(xs))
}

func TestTransitionsAreRecordedWhateverTheStepSize(t *testing.T) {
	fine, coarse := New("drn-0008", simSeed), New("drn-0008", simSeed)
	var want []Transition
	status := fine.Snapshot().Status
	for i := 1; i <= 4*3600; i++ {
		fine.Step(time.Second)
		got := fine.TakeTransitions()
		if s := fine.Snapshot().Status; s != status {
			if len(got) != 1 || got[0] != (Transition{At: time.Duration(i) * time.Second, From: status, To: s, BatteryPct: fine.Snapshot().BatteryPct}) {
				t.Fatalf("at %ds: %s -> %s, transitions %+v", i, status, s, got)
			}
			status = s
		} else if len(got) != 0 {
			t.Fatalf("at %ds: transitions %+v without a status change", i, got)
		}
		want = append(want, got...)
	}
	coarse.Step(4 * time.Hour)
	if got := coarse.TakeTransitions(); len(want) < 8 || !slices.Equal(got, want) {
		t.Fatalf("one 4 h step: %+v\nwant %+v", got, want)
	}
	if got := coarse.TakeTransitions(); got != nil {
		t.Fatalf("transitions taken twice: %+v", got)
	}
}

// stepUntil steps d one second at a time until its status is want, for at
// most limit, and reports whether it got there.
func stepUntil(d *Drone, want string, limit time.Duration) bool {
	for range int(limit / time.Second) {
		if d.Snapshot().Status == want {
			return true
		}
		d.Step(time.Second)
	}
	return d.Snapshot().Status == want
}

// Return to Base turns a flying drone home at once, as a recorded status
// change; it then lands, charges and goes on as after any return.
func TestReturnToBaseFromFlight(t *testing.T) {
	d := New("drn-0001", 42)
	if !stepUntil(d, contract.StatusFlying, time.Hour) {
		t.Fatal("never took off")
	}
	d.Step(30*time.Second + 400*time.Millisecond) // in flight, between grid points
	d.TakeTransitions()
	battery := d.Snapshot().BatteryPct
	if err := d.ReturnToBase(); err != nil {
		t.Fatal(err)
	}
	if s := d.Snapshot(); s.Status != contract.StatusReturning {
		t.Fatalf("status %s after Return to Base", s.Status)
	}
	tr := d.TakeTransitions()
	if len(tr) != 1 || tr[0].From != contract.StatusFlying || tr[0].To != contract.StatusReturning ||
		tr[0].At != d.elapsed+d.sincePrev || tr[0].BatteryPct != battery {
		t.Fatalf("transitions %+v", tr)
	}
	// Asking again while returning changes nothing.
	if err := d.ReturnToBase(); err != nil || len(d.TakeTransitions()) != 0 {
		t.Fatalf("again: %v", err)
	}
	if !stepUntil(d, contract.StatusCharging, time.Hour) {
		t.Fatal("never got home")
	}
	if s := d.Snapshot(); math.Abs(s.Lat-d.homeLat) > 1e-9 || math.Abs(s.Lon-d.homeLon) > 1e-9 {
		t.Fatalf("charging at %v,%v; home is %v,%v", s.Lat, s.Lon, d.homeLat, d.homeLon)
	}
	// While charging it refuses.
	if err := d.ReturnToBase(); !errors.Is(err, ErrCharging) {
		t.Fatalf("while charging: %v", err)
	}
	// After that it flies on as usual.
	checkInvariants(t, d, 2*time.Hour, time.Second)
}

// An idle drone at its base returns at once and starts charging.
func TestReturnToBaseWhileIdle(t *testing.T) {
	d := New("drn-0002", 42)
	if d.Snapshot().Status != contract.StatusIdle {
		t.Fatalf("starts %s", d.Snapshot().Status)
	}
	if err := d.ReturnToBase(); err != nil {
		t.Fatal(err)
	}
	d.Step(2 * time.Second)
	if s := d.Snapshot().Status; s != contract.StatusCharging {
		t.Fatalf("status %s two seconds after returning from base", s)
	}
}

func TestReturnToBaseRefusesWithAnEmptyBattery(t *testing.T) {
	d := New("drn-0003", 42)
	d.prev.battery, d.next.battery = 4, 4
	if err := d.ReturnToBase(); !errors.Is(err, ErrBatteryLow) || d.Snapshot().Status != contract.StatusIdle {
		t.Fatalf("err = %v, status %s", err, d.Snapshot().Status)
	}
}

// HomeDistance is the distance from home: zero at base, growing in flight.
func TestHomeDistance(t *testing.T) {
	d := New("drn-0001", 42)
	if got := d.HomeDistance(); got != 0 {
		t.Fatalf("at base: %v m", got)
	}
	if !stepUntil(d, contract.StatusFlying, time.Hour) {
		t.Fatal("never took off")
	}
	d.Step(60 * time.Second)
	if got := d.HomeDistance(); got < 500 {
		t.Fatalf("a minute into the flight: %v m", got)
	}
}
