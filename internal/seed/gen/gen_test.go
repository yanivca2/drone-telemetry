package gen

import (
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
)

// end is start-up in the tests: not on a whole second, as in real life.
var end = time.Date(2026, 12, 10, 12, 0, 0, 750_000_000, time.UTC)

// shippedRules are the alert rules the stack runs with.
func shippedRules(t *testing.T) []alerts.Rule {
	t.Helper()
	rules, err := alerts.LoadFile(filepath.Join("..", "..", "..", "deploy", "alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// smallConfig is a fleet of 25 drones over 2 h, with 40 episodes.
func smallConfig(t *testing.T) Config {
	return Config{
		Seed: 42, DroneCount: 25, End: end, Rules: shippedRules(t), CommandTimeout: 30 * time.Second,
		KernelRate: 1, Warning: append(slices.Clone(DefaultWarning), "drn-0999"), History: 2 * time.Hour, Episodes: 40,
	}
}

func generate(t *testing.T, cfg Config) *Set {
	t.Helper()
	set, err := Generate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func byDrone[T any](items []T, id func(T) string) map[string][]T {
	out := map[string][]T{}
	for _, it := range items {
		out[id(it)] = append(out[id(it)], it)
	}
	return out
}

// The fleet: DRONE_COUNT Nominal drones (Warning ones among them) and the
// ten Offline drones, each with a drone row and history up to its last
// frame; telemetry_1m reaches back the whole history, raw telemetry and
// logs only the last minutes.
func TestFleetShape(t *testing.T) {
	cfg := smallConfig(t)
	set := generate(t, cfg)
	start := end.Truncate(time.Second)
	if want := start.Add(-2 * time.Hour); !set.Epoch.Equal(want) || !set.WarningAt.Equal(start.Add(-2*time.Minute)) {
		t.Fatalf("epoch %v, want %v; warning at %v", set.Epoch, want, set.WarningAt)
	}
	if len(set.Drones) != 35 || set.Drones[0].ID != "drn-0001" || set.Drones[24].ID != "drn-0025" || set.Drones[25].ID != "drn-9001" {
		t.Fatalf("%d drones: %v …", len(set.Drones), set.Drones[0].ID)
	}
	rollups := byDrone(set.Rollups, func(r Rollup) string { return r.DroneID })
	frames := byDrone(set.Telemetry, func(f Frame) string { return f.DroneID })
	for _, d := range set.Drones {
		if d.FirmwareVer != agent.FirmwareVer || d.BootID == "" || d.Offline != strings.HasPrefix(d.ID, "drn-9") {
			t.Errorf("drone %+v", d)
		}
		last := start.Add(-time.Second)
		if d.Offline {
			last = d.LastSeenAt
		}
		if !d.LastSeenAt.Equal(last) || !d.Latest.Timestamp.Equal(last) {
			t.Errorf("%s: last seen %v, latest frame %v, want %v", d.ID, d.LastSeenAt, d.Latest.Timestamp, last)
		}
		rs := rollups[d.ID]
		if first := rs[0].Bucket; first.After(set.Epoch) || set.Epoch.Sub(first) >= time.Minute {
			t.Errorf("%s: first minute %v, epoch %v", d.ID, first, set.Epoch)
		}
		for i := 1; i < len(rs); i++ {
			if rs[i].Bucket.Sub(rs[i-1].Bucket) != time.Minute {
				t.Fatalf("%s: minutes %v then %v", d.ID, rs[i-1].Bucket, rs[i].Bucket)
			}
		}
		fs := frames[d.ID]
		if len(fs) != int(DefaultRecent/time.Second) || fs[len(fs)-1].TelemetryFrame != d.Latest || fs[0].BootID != d.BootID {
			t.Errorf("%s: %d raw frames, the last %+v", d.ID, len(fs), fs[len(fs)-1])
		}
	}
}

// The "Done when" check: the same configuration gives the same set; another
// seed another.
func TestSameSeedSameSet(t *testing.T) {
	cfg := smallConfig(t)
	a, b := generate(t, cfg), generate(t, cfg)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two runs with the same seed differ")
	}
	cfg.Seed = 7
	if c := generate(t, cfg); reflect.DeepEqual(a.Drones, c.Drones) || reflect.DeepEqual(a.Alerts, c.Alerts) {
		t.Fatal("another seed gives the same set")
	}
}

// The "Done when" check: every telemetry_1m row has all six extremes, each
// bounding its average, and the extremes make a band, not a line.
func TestRollupsHaveAllSixExtremes(t *testing.T) {
	set := generate(t, smallConfig(t))
	var band [3]bool
	for _, r := range set.Rollups {
		for i, m := range [3][3]float64{
			{r.BatteryMin, r.BatteryAvg, r.BatteryMax},
			{r.TempMin, r.TempAvg, r.TempMax},
			{r.SignalMin, r.SignalAvg, r.SignalMax},
		} {
			if !(m[0] <= m[1]+1e-9 && m[1] <= m[2]+1e-9) || math.IsNaN(m[1]) {
				t.Fatalf("%s %v: metric %d min %v, avg %v, max %v", r.DroneID, r.Bucket, i, m[0], m[1], m[2])
			}
			band[i] = band[i] || m[0] < m[2]
		}
		if r.Samples < 1 || r.Samples > 60 {
			t.Fatalf("%s %v: %d samples", r.DroneID, r.Bucket, r.Samples)
		}
	}
	if band != [3]bool{true, true, true} {
		t.Fatalf("no band for some metric: %v", band)
	}
}

// The "Done when" check: every Resolved alert matches a spike in the
// chart: a minute between its opening and its resolution whose extreme
// breaches the rule. There are about as many as the episodes asked for, and
// only the Warning drones end with open alerts.
func TestResolvedAlertsMatchChartSpikes(t *testing.T) {
	cfg := smallConfig(t)
	set := generate(t, cfg)
	rules := map[string]alerts.Rule{}
	for _, r := range cfg.Rules {
		rules[r.ID] = r
	}
	rollups := byDrone(set.Rollups, func(r Rollup) string { return r.DroneID })
	resolved := 0
	for _, a := range set.Alerts {
		if a.Status != alerts.StatusResolved {
			continue
		}
		resolved++
		r := rules[a.Rule]
		spike := slices.ContainsFunc(rollups[a.DroneID], func(m Rollup) bool {
			if m.Bucket.Before(a.OpenedAt.Truncate(time.Minute)) || m.Bucket.After(a.ResolvedAt) {
				return false
			}
			switch r.Metric {
			case "battery_pct":
				return r.Breach.Holds(m.BatteryMin)
			case "motor_temp_c":
				return r.Breach.Holds(m.TempMax)
			default:
				return r.Breach.Holds(m.SignalMin)
			}
		})
		if !spike || !a.ResolvedAt.After(a.OpenedAt) || !a.ResolvedAt.Before(end) {
			t.Errorf("alert %+v: no spike in its minutes", a)
		}
	}
	if resolved < cfg.Episodes*9/10 || resolved > cfg.Episodes {
		t.Errorf("%d Resolved alerts, want about %d", resolved, cfg.Episodes)
	}
}

// The "Done when" check: the Warning drones end mid-breach with an Active
// motor_overheat and an Acknowledged low_battery alert, and no other drone
// ends with an open alert. Warning drones outside the fleet are left out.
func TestWarningDronesEndMidBreach(t *testing.T) {
	set := generate(t, smallConfig(t))
	open := map[string][]alerts.Alert{}
	for _, a := range set.Alerts {
		if a.Status.Open() {
			open[a.DroneID] = append(open[a.DroneID], a)
		}
	}
	if len(open) != len(DefaultWarning) {
		t.Fatalf("open alerts on %d drones: %v", len(open), open)
	}
	for _, id := range DefaultWarning {
		got := map[string]alerts.Alert{}
		for _, a := range open[id] {
			got[a.Rule] = a
		}
		overheat, battery := got["motor_overheat"], got["low_battery"]
		if len(got) != 2 || overheat.Status != alerts.StatusActive || battery.Status != alerts.StatusAcknowledged ||
			!battery.AcknowledgedAt.Equal(battery.OpenedAt.Add(ackDelay)) || !overheat.LastBreachAt.Equal(end.Truncate(time.Second).Add(-time.Second)) {
			t.Errorf("%s: open alerts %+v", id, got)
		}
	}
	if slices.ContainsFunc(set.Drones, func(d Drone) bool { return d.ID == "drn-0999" }) {
		t.Error("a Warning drone outside the fleet was seeded")
	}
}

// The "Done when" check: Offline drones have no data after their last-seen
// time, which is about OFFLINE_FOR ago; their signal fades without a
// breach, and their last logs are radio warnings.
func TestOfflineDronesStopAtLastSeen(t *testing.T) {
	set := generate(t, smallConfig(t))
	offline := map[string]time.Time{}
	for _, d := range set.Drones {
		if !d.Offline {
			continue
		}
		offline[d.ID] = d.LastSeenAt
		if ago := end.Sub(d.LastSeenAt); ago < DefaultOfflineFor-offlineJitter || ago > DefaultOfflineFor+offlineJitter+time.Second {
			t.Errorf("%s: last seen %v ago", d.ID, ago)
		}
		if d.Latest.SignalDBm > fadeFloorDBm {
			t.Errorf("%s: last signal %v dBm, not faded", d.ID, d.Latest.SignalDBm)
		}
	}
	if len(offline) != offlineCount {
		t.Fatalf("%d Offline drones", len(offline))
	}
	after := func(id string, at time.Time) bool { seen, ok := offline[id]; return ok && at.After(seen) }
	for _, r := range set.Rollups {
		if after(r.DroneID, r.Bucket) {
			t.Fatalf("rollup after last seen: %+v", r)
		}
	}
	for _, f := range set.Telemetry {
		if after(f.DroneID, f.Timestamp.Time) {
			t.Fatalf("frame after last seen: %+v", f)
		}
	}
	warnings := map[string]int{}
	for _, l := range set.Logs {
		if after(l.DroneID, l.Timestamp.Time) {
			t.Fatalf("log after last seen: %+v", l)
		}
		if _, ok := offline[l.DroneID]; ok && l.Level == contract.LevelWarn && strings.HasPrefix(l.Message, "radio: ") {
			warnings[l.DroneID]++
		}
	}
	for _, a := range set.Alerts {
		if _, ok := offline[a.DroneID]; ok {
			t.Errorf("alert on an Offline drone: %+v", a)
		}
	}
	for id := range offline {
		if warnings[id] < radioWarnings {
			t.Errorf("%s: %d radio warnings", id, warnings[id])
		}
	}
}

// A dozen commands: Completed, Failed and Timed Out, each on its own drone,
// the Timed Out ones on Offline drones after they fell silent.
func TestCommandHistory(t *testing.T) {
	cfg := smallConfig(t)
	set := generate(t, cfg)
	drones := map[string]Drone{}
	for _, d := range set.Drones {
		drones[d.ID] = d
	}
	count := map[commands.Status]int{}
	seen := map[string]bool{}
	for i, c := range set.Commands {
		count[c.Status]++
		if seen[c.DroneID] || i > 0 && c.CreatedAt.Before(set.Commands[i-1].CreatedAt) || !c.ExpiresAt.Equal(c.CreatedAt.Add(cfg.CommandTimeout)) {
			t.Errorf("command %+v", c)
		}
		seen[c.DroneID] = true
		d := drones[c.DroneID]
		if c.Status == commands.StatusTimedOut {
			if !d.Offline || !c.CreatedAt.After(d.LastSeenAt) || !c.FinishedAt.Equal(c.ExpiresAt) || !c.DeliveredAt.IsZero() || c.FinishedAt.After(end) {
				t.Errorf("timed-out command %+v, drone last seen %v", c, d.LastSeenAt)
			}
		} else if d.Offline || !c.FinishedAt.Before(c.ExpiresAt) || c.DeliveredAt.Before(c.CreatedAt) {
			t.Errorf("command %+v", c)
		}
	}
	if count[commands.StatusCompleted] != 7 || count[commands.StatusFailed] != 3 || count[commands.StatusTimedOut] != 2 {
		t.Errorf("commands by status: %v", count)
	}
}

// A fleet too small for every command gets those it has drones for; an
// empty one only the Offline drones.
func TestSmallFleets(t *testing.T) {
	cfg := smallConfig(t)
	cfg.DroneCount, cfg.Warning = 4, nil
	set := generate(t, cfg)
	if len(set.Drones) != 14 || len(set.Commands) > 4+timedOutCount {
		t.Fatalf("%d drones, %d commands", len(set.Drones), len(set.Commands))
	}
	cfg.DroneCount = 0
	if set = generate(t, cfg); len(set.Drones) != offlineCount || len(set.Alerts) != 0 {
		t.Fatalf("%d drones, %d alerts", len(set.Drones), len(set.Alerts))
	}
}

// With DRONE_ID_OFFSET, the Nominal fleet is numbered as the simulator
// numbers it; Warning drones outside it are left out.
func TestIDOffset(t *testing.T) {
	cfg := smallConfig(t)
	cfg.DroneCount, cfg.IDOffset = 3, 6 // drn-0007 … drn-0009
	set := generate(t, cfg)
	var ids []string
	for _, d := range set.Drones[:3] {
		ids = append(ids, d.ID)
	}
	if strings.Join(ids, ",") != "drn-0007,drn-0008,drn-0009" || set.Drones[3].ID != "drn-9001" {
		t.Fatalf("drones %v, then %s", ids, set.Drones[3].ID)
	}
	open := 0
	for _, a := range set.Alerts {
		if a.Status.Open() {
			open++
		}
	}
	if open != 2 { // drn-0007's
		t.Fatalf("%d open alerts", open)
	}
}

// The default shape is the data layer design's: 24 h of history, the last
// 15 min raw, Offline drones silent for about 90 min, about 200 episodes.
func TestDefaults(t *testing.T) {
	c := Config{End: end}.withDefaults()
	if c.History != 24*time.Hour || c.Recent != 15*time.Minute || c.OfflineFor != 90*time.Minute || c.Episodes != 200 ||
		!c.End.Equal(end.Truncate(time.Second)) {
		t.Fatalf("defaults %+v", c)
	}
	if ids := OfflineIDs(); len(ids) != 10 || ids[0] != "drn-9001" || ids[9] != "drn-9010" {
		t.Fatalf("Offline drones %v", ids)
	}
}

// A configuration the generator cannot use is refused, with every reason.
func TestConfigErrors(t *testing.T) {
	_, err := Generate(Config{DroneCount: 9001, History: time.Hour})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"drone count 9001 from offset 0", "no end time", "kernel log rate 0", "command timeout 0s", "history 1h0m0s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	for _, c := range []Config{{DroneCount: -1}, {DroneCount: 1, IDOffset: -1}, {DroneCount: 1, IDOffset: 9000}} {
		c.End, c.KernelRate, c.CommandTimeout = end, 1, time.Second
		if _, err := Generate(c); err == nil || !strings.Contains(err.Error(), "below the Offline drones' IDs") {
			t.Errorf("%d drones from %d: %v", c.DroneCount, c.IDOffset, err)
		}
	}
}
