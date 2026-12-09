package simulator

import (
	"reflect"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/model"
)

func TestModelSensorsStepTheModelByElapsedTime(t *testing.T) {
	start := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sensors := newModelSensors(model.New("drn-0001", 42))
	reference := model.New("drn-0001", 42)

	check := func(now time.Time, elapsed time.Duration) {
		t.Helper()
		reference.Step(elapsed)
		s := reference.Snapshot()
		want := agent.Reading{
			Location:   contract.Location{Lat: s.Lat, Lon: s.Lon},
			BatteryPct: s.BatteryPct, SignalDBm: s.SignalDBm, MotorTempC: s.MotorTempC, Status: s.Status,
		}
		for _, c := range reference.TakeTransitions() {
			want.Changes = append(want.Changes, agent.StatusChange{At: start.Add(c.At), From: c.From, To: c.To, BatteryPct: c.BatteryPct})
		}
		if got := sensors.Read(now); !reflect.DeepEqual(got, want) {
			t.Fatalf("read at %v = %+v, want %+v", now.Sub(start), got, want)
		}
	}
	check(start, 0) // the first read starts the clock
	check(start.Add(1003*time.Millisecond), 1003*time.Millisecond)
	check(start.Add(1003*time.Millisecond), 0) // same time: no step
	check(start.Add(time.Second), 0)           // backwards: ignored
	check(start.Add(30*time.Minute), 30*time.Minute-1003*time.Millisecond)
}

func TestModelSensorsReportChangingValues(t *testing.T) {
	start := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sensors := newModelSensors(model.New("drn-0001", 42))
	first := sensors.Read(start)
	statuses := map[string]bool{first.Status: true}
	var moved bool
	for i := 1; i <= 2*3600; i++ {
		r := sensors.Read(start.Add(time.Duration(i) * time.Second))
		statuses[r.Status] = true
		moved = moved || r.Location != first.Location
	}
	if !moved || len(statuses) != 4 {
		t.Fatalf("in 2 h: moved %v, statuses %v", moved, statuses)
	}
}

// TestModelSensorsReportEveryChange checks that one long read reports every
// status change it covers, at the time it happened, exactly as short reads do.
func TestModelSensorsReportEveryChange(t *testing.T) {
	start := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	short, long := newModelSensors(model.New("drn-0002", 42)), newModelSensors(model.New("drn-0002", 42))
	var want []agent.StatusChange
	status := short.Read(start).Status
	for i := 1; i <= 4*3600; i++ {
		r := short.Read(start.Add(time.Duration(i) * time.Second))
		for _, c := range r.Changes {
			if c.From != status || !c.At.Equal(start.Add(time.Duration(i)*time.Second)) {
				t.Fatalf("change %+v at read %d, after status %s", c, i, status)
			}
			status = c.To
		}
		if status != r.Status {
			t.Fatalf("read %d: status %s, but changes end at %s", i, r.Status, status)
		}
		want = append(want, r.Changes...)
	}
	long.Read(start)
	got := long.Read(start.Add(4 * time.Hour)).Changes
	if len(want) < 8 || !reflect.DeepEqual(got, want) {
		t.Fatalf("one 4 h read reported %d changes, 1 s reads %d:\n%+v\n%+v", len(got), len(want), got, want)
	}
}

func TestModelSensorsReportTheModelsHome(t *testing.T) {
	d := model.New("drn-0001", 1)
	lat, lon := d.Home()
	if got := newModelSensors(d).Home(); got != (contract.Location{Lat: lat, Lon: lon}) {
		t.Fatalf("Home = %+v, want (%v, %v)", got, lat, lon)
	}
}
