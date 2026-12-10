package gen

import (
	"math"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/agent"
	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/model"
)

// Model ranges: what the drone model can report (edge layer design,
// "Telemetry generation"), with room for noise.
const (
	minTempC, maxTempC     = 15.0, 95.0 // ambient ~20 °C to the overheat target
	minSignal, maxSignal   = -125.0, -30.0
	maxHomeM               = 5200.0 // routes stay within ~5 km
	metersPerDeg           = 111_320.0
	floatTolerance         = 1e-9
	propertyMinHistoryMins = 40
)

// oneDrone runs a single drone's history with its raw frames kept from
// the start, so every alert and command can be checked against them.
func oneDrone(t *rapid.T, rules []alerts.Rule) (Config, plan, *droneOut) {
	history := time.Duration(rapid.IntRange(propertyMinHistoryMins, 90).Draw(t, "history_min")) * time.Minute
	cfg := Config{
		Seed: rapid.Uint64().Draw(t, "seed"), End: end.Truncate(time.Second), Rules: rules, KernelRate: 1,
		CommandTimeout: time.Duration(rapid.IntRange(5, 60).Draw(t, "timeout_s")) * time.Second,
		History:        history, Recent: history,
	}
	frames := int(history / time.Second)
	p := plan{
		id:          droneID(rapid.IntRange(1, 9999).Draw(t, "drone")),
		role:        role(rapid.IntRange(int(roleNominal), int(roleOffline)).Draw(t, "role")),
		anomalousAt: -1,
		frames:      frames,
		command:     commandKind(rapid.IntRange(int(cmdNone), int(cmdTimedOut)).Draw(t, "command")),
	}
	if p.role == roleOffline {
		p.frames -= rapid.IntRange(int(cfg.CommandTimeout/time.Second)+180, frames/2).Draw(t, "silent_s")
	}
	if p.role == roleNominal && rapid.Bool().Draw(t, "anomalous") {
		// As makePlans: the stretch ends well before start-up.
		p.anomalousAt = rapid.IntRange(0, p.frames-int(windowSpan/time.Second)).Draw(t, "anomalous_at")
	}
	return cfg, p, runDrone(cfg, p)
}

// The properties of one drone's history, whatever its seed, role, length
// and command: frames one second apart within the model's ranges; rollups
// that are exactly the frames' minutes; alerts that the frames open and
// resolve; logs of its last minutes, numbered by time, where the drone was;
// a command that fits the history.
func TestDroneHistoryProperties(t *testing.T) {
	rules := shippedRules(t)
	byRule := map[string]alerts.Rule{}
	for _, r := range rules {
		byRule[r.ID] = r
	}
	rapid.Check(t, func(t *rapid.T) {
		cfg, p, out := oneDrone(t, rules)
		frames := out.telemetry
		epoch := cfg.End.Add(-cfg.History)
		if len(frames) != p.frames || out.drone.Latest != frames[len(frames)-1].TelemetryFrame {
			t.Fatalf("%d frames, want %d", len(frames), p.frames)
		}
		at := func(ts time.Time) contract.TelemetryFrame {
			return frames[int(ts.Sub(epoch)/time.Second)].TelemetryFrame
		}
		checkFrames(t, out, epoch)
		checkRollups(t, out)
		checkAlerts(t, p, out, byRule, at)
		checkLogs(t, out, at)
		checkCommand(t, cfg, p, out, at)
	})
}

func checkFrames(t *rapid.T, out *droneOut, epoch time.Time) {
	home := out.drone.Home
	for k, f := range out.telemetry {
		dy := (f.Location.Lat - home.Lat) * metersPerDeg
		dx := (f.Location.Lon - home.Lon) * metersPerDeg * math.Cos(home.Lat*math.Pi/180)
		switch {
		case f.Seq != int64(k) || !f.Timestamp.Equal(epoch.Add(time.Duration(k)*time.Second)) || f.BootID != out.drone.BootID:
			t.Fatalf("frame %d: %+v", k, f)
		case f.BatteryPct < 0 || f.BatteryPct > 100, f.MotorTempC < minTempC || f.MotorTempC > maxTempC,
			f.SignalDBm < minSignal || f.SignalDBm > maxSignal, math.Hypot(dx, dy) > maxHomeM:
			t.Fatalf("frame %d out of the model's ranges: %+v", k, f)
		}
		switch f.Status {
		case contract.StatusIdle, contract.StatusFlying, contract.StatusReturning, contract.StatusCharging:
		default:
			t.Fatalf("frame %d: status %q", k, f.Status)
		}
	}
}

func checkRollups(t *rapid.T, out *droneOut) {
	want := map[time.Time]*Rollup{}
	for _, f := range out.telemetry {
		b := f.Timestamp.Truncate(time.Minute)
		r := want[b]
		if r == nil {
			r = &Rollup{DroneID: f.DroneID, Bucket: b, BatteryMin: 101, TempMin: 1000, SignalMin: 0, BatteryMax: -1, TempMax: -1000, SignalMax: -1000}
			want[b] = r
		}
		r.Samples++
		r.BatteryAvg += f.BatteryPct
		r.TempAvg += f.MotorTempC
		r.SignalAvg += f.SignalDBm
		r.BatteryMin, r.BatteryMax = min(r.BatteryMin, f.BatteryPct), max(r.BatteryMax, f.BatteryPct)
		r.TempMin, r.TempMax = min(r.TempMin, f.MotorTempC), max(r.TempMax, f.MotorTempC)
		r.SignalMin, r.SignalMax = min(r.SignalMin, f.SignalDBm), max(r.SignalMax, f.SignalDBm)
	}
	if len(out.rollups) != len(want) {
		t.Fatalf("%d rollups, want %d", len(out.rollups), len(want))
	}
	for _, r := range out.rollups {
		w := want[r.Bucket]
		n := float64(w.Samples)
		if w == nil || r.Samples != w.Samples || r.DroneID != w.DroneID ||
			math.Abs(r.BatteryAvg-w.BatteryAvg/n) > floatTolerance || math.Abs(r.TempAvg-w.TempAvg/n) > floatTolerance ||
			math.Abs(r.SignalAvg-w.SignalAvg/n) > floatTolerance ||
			r.BatteryMin != w.BatteryMin || r.BatteryMax != w.BatteryMax || r.TempMin != w.TempMin ||
			r.TempMax != w.TempMax || r.SignalMin != w.SignalMin || r.SignalMax != w.SignalMax {
			t.Fatalf("rollup %+v, frames give %+v", r, w)
		}
	}
}

// checkAlerts: each alert opens on a breaching frame and, if resolved,
// resolves on a clearing one with every frame in between short of clear;
// open ones still breach or hover at the end. Only a Warning drone ends
// with open alerts, and it has both of its own.
func checkAlerts(t *rapid.T, p plan, out *droneOut, rules map[string]alerts.Rule, at func(time.Time) contract.TelemetryFrame) {
	open := map[string]alerts.Status{}
	for _, a := range out.alerts {
		r := rules[a.Rule]
		first := at(a.OpenedAt)
		if !r.Breach.Holds(r.Value(&first)) || a.DroneID != p.id {
			t.Fatalf("alert %+v opened on %+v", a, first)
		}
		if a.Status.Open() {
			open[a.Rule] = a.Status
			continue
		}
		last := at(a.ResolvedAt)
		if !r.Clear.Holds(r.Value(&last)) {
			t.Fatalf("alert %+v resolved on %+v", a, last)
		}
		for ts := a.OpenedAt; ts.Before(a.ResolvedAt); ts = ts.Add(time.Second) {
			if f := at(ts); r.Clear.Holds(r.Value(&f)) {
				t.Fatalf("alert %+v: cleared at %v already", a, ts)
			}
		}
	}
	want := map[string]alerts.Status{}
	if p.role == roleWarning {
		want = map[string]alerts.Status{"motor_overheat": alerts.StatusActive, "low_battery": alerts.StatusAcknowledged}
	}
	if len(open) != len(want) || open["motor_overheat"] != want["motor_overheat"] || open["low_battery"] != want["low_battery"] {
		t.Fatalf("role %d: open alerts %v", p.role, open)
	}
	if p.role == roleOffline && len(out.alerts) > 0 {
		t.Fatalf("Offline drone with alerts: %+v", out.alerts)
	}
}

func checkLogs(t *rapid.T, out *droneOut, at func(time.Time) contract.TelemetryFrame) {
	for i, l := range out.logs {
		if i > 0 && l.Timestamp.Before(out.logs[i-1].Timestamp.Time) {
			t.Fatalf("log %d before the one before it", i)
		}
		f := at(l.Timestamp.Truncate(time.Second))
		if l.Seq != int64(i) || l.Level == contract.LevelDebug || l.Location == nil || *l.Location != f.Location ||
			l.FirmwareVer != agent.FirmwareVer || l.BootID != out.drone.BootID || l.Timestamp.After(out.drone.LastSeenAt) {
			t.Fatalf("log %d: %+v", i, l)
		}
	}
}

// checkCommand: a Completed Return to Base is followed by RETURNING; a
// Failed one came while the drone charged; a Timed Out one after the drone
// fell silent.
func checkCommand(t *rapid.T, cfg Config, p plan, out *droneOut, at func(time.Time) contract.TelemetryFrame) {
	if len(out.commands) == 0 {
		// Only a Set Reporting Interval always finds its moment.
		if p.command == cmdInterval {
			t.Fatal("no Set Reporting Interval command")
		}
		return
	}
	c := out.commands[0]
	if len(out.commands) != 1 || c.DroneID != p.id || !c.ExpiresAt.Equal(c.CreatedAt.Add(cfg.CommandTimeout)) {
		t.Fatalf("commands %+v", out.commands)
	}
	switch p.command {
	case cmdReturned:
		before, after := at(c.FinishedAt.Add(-time.Second)), at(c.FinishedAt)
		if c.Status != commands.StatusCompleted || before.Status != contract.StatusFlying || after.Status != contract.StatusReturning {
			t.Fatalf("%+v: %s then %s", c, before.Status, after.Status)
		}
	case cmdCharging:
		if f := at(c.FinishedAt); c.Status != commands.StatusFailed || f.Status != contract.StatusCharging || c.Detail != model.ErrCharging.Error() {
			t.Fatalf("%+v: drone %s", c, f.Status)
		}
	case cmdInterval:
		if c.Status != commands.StatusCompleted || c.Type != commands.SetReportingInterval || *c.Params.IntervalMS != historyIntervalMS {
			t.Fatalf("%+v", c)
		}
	default:
		if c.Status != commands.StatusTimedOut || !c.CreatedAt.After(out.drone.LastSeenAt) || c.FinishedAt.After(cfg.End) {
			t.Fatalf("%+v, last seen %v", c, out.drone.LastSeenAt)
		}
	}
	// The agent logs the command when it finishes, if that is in its last minutes.
	logged := false
	for _, l := range out.logs {
		logged = logged || strings.Contains(l.Message, c.ID)
	}
	if want := c.Status != commands.StatusTimedOut; logged != want {
		t.Fatalf("%+v logged: %v", c, logged)
	}
}

// Commands that find no moment in the history to fit are left out: no
// turn home or charge in a short flight, no room for a timeout before
// start-up.
func TestCommandsWithoutAFittingMoment(t *testing.T) {
	cfg := Config{Seed: 42, End: end.Truncate(time.Second), Rules: shippedRules(t), KernelRate: 1,
		CommandTimeout: time.Hour, History: 5 * time.Minute, Recent: 5 * time.Minute}
	for _, kind := range []commandKind{cmdReturned, cmdCharging, cmdTimedOut} {
		out := runDrone(cfg, plan{id: "drn-0001", anomalousAt: -1, frames: 300, command: kind})
		if len(out.commands) != 0 {
			t.Errorf("command %d: %+v", kind, out.commands)
		}
	}
}

// The agent's words for each command outcome.
func TestCommandLogs(t *testing.T) {
	interval := 1000
	at := end.Truncate(time.Second)
	for _, tc := range []struct {
		c    commands.Command
		want []string
	}{
		{commands.Command{ID: "c1", Type: commands.SetReportingInterval, Params: commands.Params{IntervalMS: &interval}, Status: commands.StatusCompleted, FinishedAt: at},
			[]string{"INFO reporting interval set to 1s", "INFO command SET_REPORTING_INTERVAL c1 completed"}},
		{commands.Command{ID: "c2", Type: commands.ReturnToBase, Status: commands.StatusCompleted, FinishedAt: at},
			[]string{"INFO command RETURN_TO_BASE c2 completed"}},
		{commands.Command{ID: "c3", Type: commands.ReturnToBase, Status: commands.StatusFailed, Detail: "already charging at base", FinishedAt: at},
			[]string{"WARN command RETURN_TO_BASE c3 failed: already charging at base"}},
		{commands.Command{ID: "c4", Type: commands.ReturnToBase, Status: commands.StatusTimedOut, FinishedAt: at}, nil},
	} {
		var got []string
		for _, l := range commandLogs(tc.c) {
			if l.Source != contract.SourceAgent || !l.Timestamp.Equal(at) {
				t.Errorf("%s: %+v", tc.c.ID, l)
			}
			got = append(got, l.Level+" "+l.Message)
		}
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: %q, want %q", tc.c.ID, got, tc.want)
		}
	}
}

// Each breach episode in a drone's last minutes brings a burst of kernel
// ERROR logs, as on a live anomalous drone; without one, ERRORs are rare.
func TestEpisodesBringKernelErrors(t *testing.T) {
	from := end.Truncate(time.Second)
	count := func(episodes ...time.Time) int {
		n := 0
		for _, l := range kernelLogs(42, 5, from, from.Add(10*time.Minute), episodes) {
			if l.Level == contract.LevelError || l.Level == contract.LevelCritical {
				n++
			}
		}
		return n
	}
	quiet, burst := count(), count(from.Add(-time.Minute), from.Add(3*time.Minute))
	if burst < quiet+20 {
		t.Fatalf("%d ERROR logs with an episode, %d without", burst, quiet)
	}
}
