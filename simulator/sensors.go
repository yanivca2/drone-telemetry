package simulator

import (
	"sync"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/model"
)

// modelSensors lets the agent read a drone model as its sensors. Each read
// advances the model by the time since the previous read; the first read
// starts the model's clock.
type modelSensors struct {
	mu          sync.Mutex // the control API switches the scenario while the agent reads
	drone       *model.Drone
	start, last time.Time
	// onEpisode, if set, is called for each breach episode that starts.
	onEpisode func(model.Episode)
	// history, if its epoch is set, is the seeded history the drone's live
	// data continues; warning starts the drone in a warning episode
	// (WARNING_AT_START).
	history History
	warning bool
}

// History is where the demo seed's history starts (model time 0 of every
// drone model) and when its Warning drones' warning episode began, as the
// server's GET /v1/seed tells them. The zero History means no seed.
type History struct {
	Epoch     time.Time
	WarningAt time.Time
}

// setAnomalous switches the drone's model to or from the anomalous scenario.
func (m *modelSensors) setAnomalous(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drone.SetAnomalous(on)
}

// ReturnToBase implements agent.Actuator: the drone model, brought up to
// now, turns home from there. The next read reports the change.
func (m *modelSensors) ReturnToBase(now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stepTo(now)
	return m.drone.ReturnToBase()
}

// stepTo advances the model to now; the first call starts its clock. The
// caller holds mu.
func (m *modelSensors) stepTo(now time.Time) {
	if m.start.IsZero() {
		m.start, m.last = now, now
		if e := m.history.Epoch; !e.IsZero() && now.After(e) && now.Sub(e) <= maxFastForward {
			m.fastForward(now)
		} else if m.warning {
			m.drone.StartWarning()
		}
	}
	if now.After(m.last) {
		m.drone.Step(now.Sub(m.last))
		m.last = now
	}
}

// maxFastForward is how far past the seed's epoch a drone still continues
// its history: the seed's 24 h, plus the 24 h the longest chart shows. A
// seed older than that has nothing visible left to continue, so the drones
// start fresh, and a simulator restarted weeks later does not spend minutes
// replaying them. It describes the seed, not a setting.
const maxFastForward = 48 * time.Hour

// fastForward runs the model from the seed's epoch to now, as the seed
// generator ran it, so the drone's first live reading continues its seeded
// history: a Warning drone starts its warning episode where the seed did.
// What happened meanwhile is history, not news: no status change or episode
// is reported. An anomalous drone turns anomalous only now, so its first
// episode comes about 10 s into its live run. The caller holds mu.
func (m *modelSensors) fastForward(now time.Time) {
	anomalous := m.drone.Anomalous()
	m.drone.SetAnomalous(false)
	if w := m.history.WarningAt; m.warning && w.After(m.history.Epoch) && w.Before(now) {
		m.drone.Step(w.Sub(m.history.Epoch))
		m.drone.StartWarning()
		m.drone.Step(now.Sub(w))
	} else {
		m.drone.Step(now.Sub(m.history.Epoch))
		if m.warning {
			m.drone.StartWarning()
		}
	}
	m.drone.TakeTransitions()
	m.drone.TakeEpisodes()
	m.drone.SetAnomalous(anomalous)
	m.start = m.history.Epoch
}

// flight is the model's flight status, battery and distance from home as
// of the last reading; it does not advance the model.
func (m *modelSensors) flight() (status string, batteryPct, homeM float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.drone.Snapshot()
	return s.Status, s.BatteryPct, m.drone.HomeDistance()
}

// newModelSensors returns sensors backed by drone.
func newModelSensors(drone *model.Drone) *modelSensors { return &modelSensors{drone: drone} }

// Home implements agent.Sensors: the model's home base.
func (m *modelSensors) Home() contract.Location {
	lat, lon := m.drone.Home()
	return contract.Location{Lat: lat, Lon: lon}
}

// Read implements agent.Sensors. A breach episode that started is passed to
// onEpisode after the model is unlocked: the hook takes the fleet's drone
// lock, which SetScenario holds while it switches the model.
func (m *modelSensors) Read(now time.Time) agent.Reading {
	r, episodes := m.read(now)
	if m.onEpisode != nil {
		for _, e := range episodes {
			m.onEpisode(e)
		}
	}
	return r
}

// read advances the model to now and returns its reading and the episodes
// that started meanwhile.
func (m *modelSensors) read(now time.Time) (agent.Reading, []model.Episode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stepTo(now)
	s := m.drone.Snapshot()
	r := agent.Reading{
		Location:   contract.Location{Lat: s.Lat, Lon: s.Lon},
		BatteryPct: s.BatteryPct, SignalDBm: s.SignalDBm, MotorTempC: s.MotorTempC, Status: s.Status,
	}
	for _, t := range m.drone.TakeTransitions() {
		r.Changes = append(r.Changes, agent.StatusChange{At: m.start.Add(t.At), From: t.From, To: t.To, BatteryPct: t.BatteryPct})
	}
	return r, m.drone.TakeEpisodes()
}
