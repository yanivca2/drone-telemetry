package gen

import (
	"encoding/binary"
	"io"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/agent"
	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/model"
)

// Warning drones: the warning episode starts warningLead before start-up,
// and the battery alert it opens is acknowledged ackDelay after opening.
const (
	warningLead = 2 * time.Minute
	ackDelay    = 30 * time.Second
)

// An Offline drone's signal fades toward fadeFloorDBm over its last
// fadeFor: weakening, but never a weak-signal breach (below -100 dBm).
const (
	fadeFor      = 10 * time.Minute
	fadeFloorDBm = -97.0
)

// droneOut is one drone's share of the seed.
type droneOut struct {
	drone     Drone
	rollups   []Rollup
	telemetry []Frame
	logs      []Log
	alerts    []alerts.Alert
	commands  []commands.Command
}

// history is what runDrone gathers while the model runs, for the logs and
// commands made afterwards.
type history struct {
	epoch time.Time
	// recentFrom is the first frame of the drone's last minutes; locations
	// holds each frame's location from there.
	recentFrom int
	locations  []contract.Location
	// episodes and transitions are the model's, at wall times.
	episodes    []time.Time
	transitions []transition
}

type transition struct {
	at       time.Time
	from, to string
	battery  float64
}

// frameTime returns the time of frame k.
func (h *history) frameTime(k int) time.Time { return h.epoch.Add(time.Duration(k) * time.Second) }

// recent reports whether t falls in the drone's last minutes, up to its
// last frame, given how many frames it has.
func (h *history) recent(t time.Time, frames int) bool {
	return !t.Before(h.frameTime(h.recentFrom)) && !t.After(h.frameTime(frames-1))
}

// location returns where the drone was at t, a time in its last minutes.
func (h *history) location(t time.Time) contract.Location {
	return h.locations[int(t.Sub(h.frameTime(h.recentFrom))/time.Second)]
}

// ids makes the drone's UUIDs, from its own seeded stream.
type ids struct{ r io.Reader }

func (g ids) next() string { return uuid.Must(uuid.NewRandomFromReader(g.r)).String() }

// runDrone fast-forwards one drone's model over its history and gathers
// everything the seed holds of it.
func runDrone(cfg Config, p plan) *droneOut {
	epoch := cfg.End.Add(-cfg.History)
	var key [32]byte
	h := hashID(p.id)
	binary.LittleEndian.PutUint64(key[0:], cfg.Seed)
	binary.LittleEndian.PutUint64(key[8:], h)
	binary.LittleEndian.PutUint64(key[16:], droneStream)
	idGen := ids{rand.NewChaCha8(key)}
	rng := rand.New(rand.NewPCG(cfg.Seed^h, droneStream)) //nolint:gosec // G404: a seeded, replayable demo, not security.

	m := model.New(p.id, cfg.Seed)
	lat, lon := m.Home()
	out := &droneOut{drone: Drone{
		ID: p.id, FirmwareVer: agent.FirmwareVer, Home: contract.Location{Lat: lat, Lon: lon},
		BootID: idGen.next(), Offline: p.role == roleOffline,
	}}
	hist := &history{epoch: epoch, recentFrom: max(0, p.frames-int(cfg.Recent/time.Second))}
	al := alerts.NewDrone(p.id, cfg.Rules, idGen.next)
	metrics := map[string]string{} // by rule ID
	for _, r := range cfg.Rules {
		metrics[r.ID] = r.Metric
	}
	byID := map[string]alerts.Alert{}
	var order []string
	ackAt := -1 // the frame at which to acknowledge the warning's battery alert
	episodes := 0
	warningAt := p.frames - int(warningLead/time.Second)
	lastSeen := epoch.Add(time.Duration(p.frames-1) * time.Second)

	var acc rollupAcc
	for k := range p.frames {
		t := hist.frameTime(k)
		if k == p.anomalousAt {
			m.SetAnomalous(true)
		}
		if p.role == roleWarning && k == warningAt {
			m.StartWarning()
		}
		s := m.Snapshot()
		if p.role == roleOffline {
			fade(&s, t, lastSeen)
		}
		f := contract.TelemetryFrame{
			Seq: int64(k), Timestamp: contract.NewTimestamp(t), Location: contract.Location{Lat: s.Lat, Lon: s.Lon},
			BatteryPct: s.BatteryPct, SignalDBm: s.SignalDBm, MotorTempC: s.MotorTempC, Status: s.Status,
		}
		if r, done := acc.add(p.id, t, &f); done {
			out.rollups = append(out.rollups, r)
		}
		if k >= hist.recentFrom {
			out.telemetry = append(out.telemetry, Frame{DroneID: p.id, BootID: out.drone.BootID, TelemetryFrame: f})
			hist.locations = append(hist.locations, f.Location)
		}
		for _, c := range al.Observe(alerts.Fresh, &f, t) {
			if c.Event == alerts.Opened {
				order = append(order, c.Alert.ID)
				if p.role == roleWarning && metrics[c.Alert.Rule] == "battery_pct" {
					ackAt = k + int(ackDelay/time.Second)
				}
			}
			byID[c.Alert.ID] = c.Alert
		}
		if k == ackAt {
			for _, a := range al.Open() {
				if metrics[a.Rule] == "battery_pct" {
					a, _, _ = al.Acknowledge(a.ID, t) // open, just listed
					byID[a.ID] = a
				}
			}
		}
		out.drone.Latest = f
		if k == p.frames-1 {
			break // nothing happens after the last frame
		}

		m.Step(time.Second)
		for _, e := range m.TakeEpisodes() {
			hist.episodes = append(hist.episodes, epoch.Add(e.Start))
			if episodes++; m.Anomalous() && episodes >= episodesPerDrone {
				m.SetAnomalous(false)
			}
		}
		for _, tr := range m.TakeTransitions() {
			hist.transitions = append(hist.transitions, transition{epoch.Add(tr.At), tr.From, tr.To, tr.BatteryPct})
		}
	}
	out.rollups = append(out.rollups, acc.flush(p.id)) // every drone has a frame at least
	out.drone.LastSeenAt = lastSeen
	for _, id := range order {
		out.alerts = append(out.alerts, byID[id])
	}

	out.commands = makeCommand(cfg, p, hist, rng, idGen)
	var agentLogs []contract.LogEntry
	for _, c := range out.commands {
		agentLogs = append(agentLogs, commandLogs(c)...)
	}
	out.logs = makeLogs(cfg, p, hist, rng, agentLogs, out.drone.BootID)
	return out
}

// fade weakens an Offline drone's signal over its last minutes, the way a
// drone flying out of range sounds before it falls silent. Like an episode,
// it only ever makes the reading worse.
func fade(s *model.Snapshot, t, lastSeen time.Time) {
	w := min(1, max(0, 1-float64(lastSeen.Sub(t))/float64(fadeFor)))
	s.SignalDBm = min(s.SignalDBm, s.SignalDBm+(fadeFloorDBm-s.SignalDBm)*w)
}

// rollupAcc sums one minute of frames into a telemetry_1m row; the Avg
// fields hold sums until the row is done.
type rollupAcc struct {
	r Rollup
}

// add adds frame f at t. When t starts a new minute it returns the row of
// the minute before.
func (a *rollupAcc) add(droneID string, t time.Time, f *contract.TelemetryFrame) (done Rollup, ok bool) {
	bucket := t.Truncate(time.Minute)
	if a.r.Samples > 0 && !a.r.Bucket.Equal(bucket) {
		done, ok = a.flush(droneID), true
	}
	r := &a.r
	if r.Samples == 0 {
		*r = Rollup{Bucket: bucket, BatteryMin: f.BatteryPct, BatteryMax: f.BatteryPct,
			TempMin: f.MotorTempC, TempMax: f.MotorTempC, SignalMin: f.SignalDBm, SignalMax: f.SignalDBm}
	}
	r.Samples++
	r.BatteryAvg += f.BatteryPct
	r.TempAvg += f.MotorTempC
	r.SignalAvg += f.SignalDBm
	r.BatteryMin, r.BatteryMax = min(r.BatteryMin, f.BatteryPct), max(r.BatteryMax, f.BatteryPct)
	r.TempMin, r.TempMax = min(r.TempMin, f.MotorTempC), max(r.TempMax, f.MotorTempC)
	r.SignalMin, r.SignalMax = min(r.SignalMin, f.SignalDBm), max(r.SignalMax, f.SignalDBm)
	return done, ok
}

// flush returns the minute summed so far, which has a sample at least, and
// starts afresh.
func (a *rollupAcc) flush(droneID string) Rollup {
	r := a.r
	a.r = Rollup{}
	n := float64(r.Samples)
	r.DroneID = droneID
	r.BatteryAvg, r.TempAvg, r.SignalAvg = r.BatteryAvg/n, r.TempAvg/n, r.SignalAvg/n
	return r
}
