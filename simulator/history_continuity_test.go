package simulator

import (
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/seed/gen"
	"drone-telemetry/simulator/model"
)

// seedEnd is when the tests' seed ends: start-up.
var seedEnd = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// seededSet is a small seed of 25 drones over 2 h, ending at seedEnd,
// generated once for all the tests: generating is costly under the race
// detector, and the tests only read it.
var seededSet = sync.OnceValues(func() (*gen.Set, error) {
	rules, err := alerts.LoadFile(filepath.Join("..", "deploy", "alerts.yaml"))
	if err != nil {
		return nil, err
	}
	return gen.Generate(gen.Config{
		Seed: 42, DroneCount: 25, End: seedEnd, Rules: rules, CommandTimeout: 30 * time.Second,
		KernelRate: 1, Warning: gen.DefaultWarning, History: 2 * time.Hour,
	})
})

func seed(t *testing.T) *gen.Set {
	t.Helper()
	set, err := seededSet()
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// liveSensors are a drone's sensors as the fleet makes them, continuing set.
func liveSensors(id string, set *gen.Set, anomalous bool) *modelSensors {
	m := newModelSensors(model.New(id, 42))
	m.history = History{Epoch: set.Epoch, WarningAt: set.WarningAt}
	m.warning = slices.Contains(gen.DefaultWarning, id)
	m.setAnomalous(anomalous)
	return m
}

func sameReading(r agent.Reading, f contract.TelemetryFrame) bool {
	return r.Location == f.Location && r.BatteryPct == f.BatteryPct && r.SignalDBm == f.SignalDBm &&
		r.MotorTempC == f.MotorTempC && r.Status == f.Status
}

// The "Done when" check: each drone's live data continues its seeded
// history with no jump. Read at the moment of its last seeded frame, the
// live model gives exactly that frame, Warning drones included (still mid-
// breach), whatever the drone's live scenario; one tick later it has moved
// no more than the seeded history ever moves in a tick.
func TestLiveDataContinuesTheSeededHistory(t *testing.T) {
	set := seed(t)
	frames := map[string][]contract.TelemetryFrame{}
	for _, f := range set.Telemetry {
		frames[f.DroneID] = append(frames[f.DroneID], f.TelemetryFrame)
	}
	for _, d := range set.Drones {
		if d.Offline {
			continue // no simulator runs them
		}
		for _, anomalous := range []bool{false, true} {
			m := liveSensors(d.ID, set, anomalous)
			last := d.Latest
			if r := m.Read(last.Timestamp.Time); !sameReading(r, last) || len(r.Changes) != 0 {
				t.Fatalf("%s (anomalous %v): live %+v, seeded %+v", d.ID, anomalous, r, last)
			}
			next := m.Read(last.Timestamp.Add(time.Second))
			var step [4]float64 // the largest change in one tick of the seeded raw history
			fs := frames[d.ID]
			for i := 1; i < len(fs); i++ {
				a, b := fs[i-1], fs[i]
				step[0] = max(step[0], math.Abs(b.BatteryPct-a.BatteryPct))
				step[1] = max(step[1], math.Abs(b.MotorTempC-a.MotorTempC))
				step[2] = max(step[2], math.Abs(b.SignalDBm-a.SignalDBm))
				step[3] = max(step[3], math.Hypot(b.Location.Lat-a.Location.Lat, b.Location.Lon-a.Location.Lon))
			}
			moved := [4]float64{math.Abs(next.BatteryPct - last.BatteryPct), math.Abs(next.MotorTempC - last.MotorTempC),
				math.Abs(next.SignalDBm - last.SignalDBm), math.Hypot(next.Location.Lat-last.Location.Lat, next.Location.Lon-last.Location.Lon)}
			for i := range moved {
				if moved[i] > step[i]+1e-9 {
					t.Errorf("%s: one tick on, metric %d moved %v, the history at most %v", d.ID, i, moved[i], step[i])
				}
			}
		}
	}
}

// The Warning drones' live data agrees with their seeded alerts: they are
// still mid-breach well after start-up, then the warning ends by itself.
func TestWarningDronesStayInBreachLive(t *testing.T) {
	end, set := seedEnd, seed(t)
	for _, id := range gen.DefaultWarning {
		m := liveSensors(id, set, false)
		for _, at := range []time.Duration{30 * time.Second, 5 * time.Minute, 12 * time.Minute} {
			if r := m.Read(end.Add(at)); r.MotorTempC <= 85 || r.BatteryPct >= 20 {
				t.Errorf("%s, %v after start-up: %+v, not breaching", id, at, r)
			}
		}
		if r := m.Read(end.Add(model.WarningHold + 2*time.Minute)); r.MotorTempC > 80 {
			t.Errorf("%s: still overheating after the warning: %+v", id, r)
		}
	}
}

// An anomalous drone's fast-forward brings no episode: it turns anomalous
// only when it goes live, and its first episode follows about 10 s later.
// Nothing of the fast-forward is reported, not even the warning's
// episodes; a drone with no seed and on WARNING_AT_START starts its warning
// at once, and reports it.
func TestFastForwardReportsNothingOfThePast(t *testing.T) {
	end, set := seedEnd, seed(t)
	var episodes []model.Episode
	m := liveSensors("drn-0007", set, true)
	m.onEpisode = func(e model.Episode) { episodes = append(episodes, e) }
	m.Read(end)
	if len(episodes) != 0 {
		t.Fatalf("episodes of the past reported: %+v", episodes)
	}
	for s := 1; s <= 12 && len(episodes) == 0; s++ {
		m.Read(end.Add(time.Duration(s) * time.Second))
	}
	if len(episodes) != 1 || m.start != set.Epoch {
		t.Fatalf("no first live episode 10 s in: %+v, start %v", episodes, m.start)
	}

	fresh := newModelSensors(model.New("drn-0007", 42))
	fresh.warning = true
	fresh.onEpisode = func(e model.Episode) { episodes = append(episodes, e) }
	episodes = nil
	if r := fresh.Read(end); len(episodes) != 2 || fresh.start != end {
		t.Fatalf("no warning at once without a seed: %+v, %+v", episodes, r)
	}
}

// A seed whose warning lies outside its history (a clock gone back, or no
// warning recorded) starts the Warning drones' warning when they go live;
// a first reading before the epoch starts the drone fresh.
func TestWarningOutsideTheHistoryStartsLive(t *testing.T) {
	end, set := seedEnd, seed(t)
	m := liveSensors("drn-0013", set, false)
	m.history.WarningAt = time.Time{}
	m.Read(end)
	if r := m.Read(end.Add(time.Minute)); r.MotorTempC <= 85 || r.BatteryPct >= 20 || m.start != set.Epoch {
		t.Fatalf("no warning a minute after going live: %+v", r)
	}
	early := liveSensors("drn-0001", set, false)
	if early.Read(set.Epoch.Add(-time.Hour)); early.start != set.Epoch.Add(-time.Hour) {
		t.Fatalf("a reading before the epoch: start %v", early.start)
	}
	// Long after the seed, nothing is left to continue: the drone starts
	// fresh, a Warning drone with its warning at once.
	late, fresh := liveSensors("drn-0013", set, false), newModelSensors(model.New("drn-0013", 42))
	fresh.warning = true
	at := set.Epoch.Add(maxFastForward + time.Second)
	if r, w := late.Read(at), fresh.Read(at); late.start != at || !reflect.DeepEqual(r, w) {
		t.Fatalf("a seed past %v: start %v, %+v; fresh %+v", maxFastForward, late.start, r, w)
	}
}
