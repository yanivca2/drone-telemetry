package simulator

import (
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/model"
)

// modelSensors lets the agent read a drone model as its sensors. Each read
// advances the model by the time since the previous read; the first read
// starts the model's clock.
type modelSensors struct {
	drone       *model.Drone
	start, last time.Time
}

// newModelSensors returns sensors backed by drone.
func newModelSensors(drone *model.Drone) *modelSensors { return &modelSensors{drone: drone} }

// Home implements agent.Sensors: the model's home base.
func (m *modelSensors) Home() contract.Location {
	lat, lon := m.drone.Home()
	return contract.Location{Lat: lat, Lon: lon}
}

// Read implements agent.Sensors.
func (m *modelSensors) Read(now time.Time) agent.Reading {
	if m.start.IsZero() {
		m.start, m.last = now, now
	}
	if now.After(m.last) {
		m.drone.Step(now.Sub(m.last))
		m.last = now
	}
	s := m.drone.Snapshot()
	r := agent.Reading{
		Location:   contract.Location{Lat: s.Lat, Lon: s.Lon},
		BatteryPct: s.BatteryPct, SignalDBm: s.SignalDBm, MotorTempC: s.MotorTempC, Status: s.Status,
	}
	for _, t := range m.drone.TakeTransitions() {
		r.Changes = append(r.Changes, agent.StatusChange{At: m.start.Add(t.At), From: t.From, To: t.To, BatteryPct: t.BatteryPct})
	}
	return r
}
