package simulator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/simulator/model"
)

func TestParseFleetMix(t *testing.T) {
	mix, err := ParseFleetMix(" nominal=85, anomalous = 10 ,flaky=5")
	if err != nil || !slices.Equal(mix, []Share{{ScenarioNominal, 85}, {ScenarioAnomalous, 10}, {ScenarioFlaky, 5}}) {
		t.Fatalf("%v %v", mix, err)
	}
	for in, want := range map[string]string{
		"nominal=90,anomalous=5":   "add up to 95",
		"nominal=100,chaotic=0":    `unknown scenario "chaotic"`,
		"nominal":                  "want scenario=percent",
		"nominal=x":                "want scenario=percent",
		"nominal=-5,anomalous=105": "want scenario=percent",
		"nominal=50,nominal=50":    "nominal given twice",
		"":                         "want scenario=percent",
	} {
		if _, err := ParseFleetMix(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = DroneID(i + 1)
	}
	return out
}

func tally(a map[string]string) map[string]int {
	out := map[string]int{}
	for _, s := range a {
		out[s]++
	}
	return out
}

// The fleet matches the mix as closely as whole drones allow, the same way
// for the same seed, and spread over the drone IDs.
func TestAssignScenarios(t *testing.T) {
	mix := []Share{{ScenarioNominal, 85}, {ScenarioAnomalous, 10}, {ScenarioFlaky, 5}}
	a := assignScenarios(ids(1000), mix, 42)
	if got := tally(a); got[ScenarioNominal] != 850 || got[ScenarioAnomalous] != 100 || got[ScenarioFlaky] != 50 {
		t.Fatalf("1,000 drones: %v", got)
	}
	// 7 drones: 5.95, 0.7 and 0.35 drones; the largest remainders get the two left over.
	if got := tally(assignScenarios(ids(7), mix, 42)); got[ScenarioNominal] != 6 || got[ScenarioAnomalous] != 1 || got[ScenarioFlaky] != 0 {
		t.Fatalf("7 drones: %v", got)
	}
	if b := assignScenarios(ids(1000), mix, 42); fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatal("not the same for the same seed")
	}
	if c := assignScenarios(ids(1000), mix, 43); fmt.Sprint(a) == fmt.Sprint(c) {
		t.Fatal("the same for another seed")
	}
	firstHundred := 0
	for _, id := range ids(100) {
		if a[id] == ScenarioAnomalous {
			firstHundred++
		}
	}
	if firstHundred == 0 || firstHundred == 100 {
		t.Fatalf("%d of the first 100 drones are anomalous: not spread", firstHundred)
	}
}

// --scenario overrides FLEET_MIX; with neither, every drone is nominal; an
// unknown scenario is refused.
func TestFleetScenarios(t *testing.T) {
	scenariosOf := func(cfg FleetConfig) map[string]int {
		t.Helper()
		f, err := NewFleet(cfg, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, d := range f.Drones() {
			out[d.Scenario]++
			if anomalous := f.byID[d.DroneID].sensors.drone.Anomalous(); anomalous != (d.Scenario == ScenarioAnomalous) {
				t.Fatalf("%s: %s, but its model anomalous = %v", d.DroneID, d.Scenario, anomalous)
			}
		}
		return out
	}
	mix := []Share{{ScenarioNominal, 50}, {ScenarioAnomalous, 50}}
	if got := scenariosOf(FleetConfig{Count: 10}); got[ScenarioNominal] != 10 {
		t.Fatalf("no mix: %v", got)
	}
	if got := scenariosOf(FleetConfig{Count: 10, Mix: mix}); got[ScenarioNominal] != 5 || got[ScenarioAnomalous] != 5 {
		t.Fatalf("mix: %v", got)
	}
	if got := scenariosOf(FleetConfig{Count: 10, Mix: mix, Scenario: ScenarioFlaky}); got[ScenarioFlaky] != 10 {
		t.Fatalf("--scenario: %v", got)
	}
	if _, err := NewFleet(FleetConfig{Count: 1, Scenario: "chaotic"}, slog.New(slog.DiscardHandler)); !errors.Is(err, ErrUnknownScenario) {
		t.Fatalf("unknown scenario: %v", err)
	}
}

// A drone's scenario switches through the control API, whatever its state.
func TestControlSwitchesScenarios(t *testing.T) {
	h := startControl(t, 2, 50*time.Millisecond)
	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.api.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = jsonDecode(resp, &out)
		return resp.StatusCode, out
	}
	if code, out := post("/control/drones/drn-0001/scenario", `{"scenario": "anomalous"}`); code != http.StatusOK || out["scenario"] != ScenarioAnomalous {
		t.Fatalf("switch: %d %v", code, out)
	}
	if d := h.list(t)["drn-0001"]; d.Scenario != ScenarioAnomalous || !h.fleet.byID["drn-0001"].sensors.drone.Anomalous() {
		t.Fatalf("listed as %+v", d)
	}
	// Again, and back.
	if code, _ := post("/control/drones/drn-0001/scenario", `{"scenario": "anomalous"}`); code != http.StatusOK {
		t.Fatalf("again: %d", code)
	}
	if code, out := post("/control/drones/drn-0001/scenario", `{"scenario": "nominal"}`); code != http.StatusOK || out["scenario"] != ScenarioNominal {
		t.Fatalf("back: %d %v", code, out)
	}
	// A killed drone switches too.
	var info DroneInfo
	if code := h.call(t, http.MethodPost, "/control/drones/drn-0002/kill", &info); code != http.StatusOK {
		t.Fatalf("kill: %d", code)
	}
	if code, out := post("/control/drones/drn-0002/scenario", `{"scenario": "flaky"}`); code != http.StatusOK || out["scenario"] != ScenarioFlaky {
		t.Fatalf("killed drone: %d %v", code, out)
	}
	for path, c := range map[string]struct {
		body   string
		status int
		err    string
	}{
		"/control/drones/drn-0001/scenario": {`{"scenario": "chaotic"}`, http.StatusBadRequest, "unknown scenario"},
		"/control/drones/drn-0002/scenario": {`not json`, http.StatusBadRequest, "want {"},
		"/control/drones/drn-0009/scenario": {`{"scenario": "nominal"}`, http.StatusNotFound, "no such drone"},
	} {
		if code, out := post(path, c.body); code != c.status || !strings.Contains(fmt.Sprint(out["error"]), c.err) {
			t.Errorf("%s %s: %d %v", path, c.body, code, out)
		}
	}
}

// The drone model's sensors pass each episode that starts to their hook.
func TestSensorsPassEpisodesOn(t *testing.T) {
	var got []model.Episode
	m := newModelSensors(model.New("drn-0001", 42))
	m.onEpisode = func(e model.Episode) { got = append(got, e) }
	t0 := time.Unix(1_800_000_000, 0)
	m.Read(t0)
	m.setAnomalous(true)
	m.Read(t0.Add(5 * time.Second))
	if len(got) != 0 {
		t.Fatalf("too early: %v", got)
	}
	m.Read(t0.Add(15 * time.Second))
	if len(got) != 1 || got[0].Start != 10*time.Second {
		t.Fatalf("episodes = %+v", got)
	}
}

// expectErrorEpisode checks that a breach episode makes the drone's kernel
// log a burst of ERROR and CRITICAL.
func expectErrorEpisode(t *testing.T, h *controlHarness, id string) {
	t.Helper()
	errorsLogged := func() int64 {
		c := h.list(t)[id].Counters.Levels
		return c[contract.LevelError].Logged + c[contract.LevelCritical].Logged
	}
	testutil.Eventually(t, 10*time.Second, func() bool { return logged(h.list(t)[id]) > 0 }) // its kernel is up
	before := errorsLogged()
	h.fleet.byID[id].sensors.onEpisode(model.Episode{Kind: model.EpisodeOverheat})
	testutil.Eventually(t, 10*time.Second, func() bool { return errorsLogged() >= before+5 })
}

func TestEpisodesBurstAGoKernel(t *testing.T) {
	expectErrorEpisode(t, startControl(t, 1, 50*time.Millisecond), "drn-0001")
}

func TestEpisodesBurstTheCGenerator(t *testing.T) {
	expectErrorEpisode(t, startControlWith(t, 1, 50*time.Millisecond, 1), "drn-0001")
}

// An episode while the drone's kernel is down only logs: there is nothing to
// burst.
func TestAnEpisodeWithNoKernelIsSkipped(t *testing.T) {
	var logs testutil.SyncBuffer
	f, err := NewFleet(FleetConfig{Count: 1}, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	d := f.byID["drn-0001"]
	d.sensors.onEpisode(model.Episode{}) // no kernel yet
	d.kernel.ErrorEpisode = func() error { return ErrNoGenerator }
	d.sensors.onEpisode(model.Episode{})
	if !strings.Contains(logs.String(), "no kernel error episode") {
		t.Fatalf("logs:\n%s", logs.String())
	}
}

func jsonDecode(resp *http.Response, out any) error { return json.NewDecoder(resp.Body).Decode(out) }
