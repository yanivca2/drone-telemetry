package model

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
)

// shippedRules are the alert rules the stack runs with, so the episodes are
// checked against the thresholds the server really uses.
func shippedRules(t *testing.T) map[string]alerts.Rule {
	t.Helper()
	rules, err := alerts.LoadFile(filepath.Join("..", "..", "deploy", "alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]alerts.Rule{}
	for _, r := range rules {
		switch r.Metric {
		case "motor_temp_c":
			byKind[EpisodeOverheat] = r
		case "battery_pct":
			byKind[EpisodeBatterySag] = r
		case "signal_dbm":
			byKind[EpisodeWeakSignal] = r
		}
	}
	return byKind
}

func reading(s Snapshot) *contract.TelemetryFrame {
	return &contract.TelemetryFrame{BatteryPct: s.BatteryPct, MotorTempC: s.MotorTempC, SignalDBm: s.SignalDBm}
}

// The "Done when" check: every episode of anomalous drones crosses its
// rule's breach threshold, for at least the rule's `for`, and by its end
// has crossed back to the clear threshold. Each kind shows up.
func TestEpisodesBreachThenClearTheirRules(t *testing.T) {
	rules := shippedRules(t)
	seen := map[string]int{}
	for n := range 20 {
		d := New(fmt.Sprintf("drn-%04d", n+1), 42)
		d.SetAnomalous(true)
		var samples []Snapshot // one a second, from model time 0
		var episodes []Episode
		for range int((90 * time.Minute) / time.Second) {
			samples = append(samples, d.Snapshot())
			d.Step(time.Second)
			episodes = append(episodes, d.TakeEpisodes()...)
		}
		for _, e := range episodes {
			end := e.End()
			if end+5*time.Second >= time.Duration(len(samples))*time.Second {
				continue // runs past the samples
			}
			seen[e.Kind]++
			r := rules[e.Kind]
			// The longest run of breaching samples during the episode.
			run, longest := 0, 0
			for s := e.Start / time.Second; s < end/time.Second; s++ {
				if r.Breach.Holds(r.Value(reading(samples[s]))) {
					run++
					longest = max(longest, run)
				} else {
					run = 0
				}
			}
			if lasted := time.Duration(longest) * time.Second; lasted <= r.For || lasted < 30*time.Second {
				t.Errorf("drone %d, %s at %v: breached for %v", n+1, e.Kind, e.Start, lasted)
			}
			if v := r.Value(reading(samples[end/time.Second])); !r.Clear.Holds(v) {
				t.Errorf("drone %d, %s at %v: %v at its end, not clear", n+1, e.Kind, e.Start, v)
			}
		}
	}
	for _, kind := range []string{EpisodeOverheat, EpisodeBatterySag, EpisodeWeakSignal} {
		if seen[kind] == 0 {
			t.Errorf("no %s episode", kind)
		}
	}
}

// Episodes start 10 s after the drone turns anomalous, then 2–4 min apart,
// each over before the next; turned off, no new one starts, and the one
// under way runs to its end.
func TestEpisodeTiming(t *testing.T) {
	d := New("drn-0001", 42)
	d.Step(1500 * time.Millisecond)
	if d.Anomalous() {
		t.Fatal("anomalous from the start")
	}
	d.SetAnomalous(true)
	d.SetAnomalous(true) // again: the first episode does not move
	var episodes []Episode
	for range 3600 {
		d.Step(time.Second)
		episodes = append(episodes, d.TakeEpisodes()...)
	}
	if len(episodes) < 15 || episodes[0].Start != 11*time.Second {
		t.Fatalf("%d episodes, the first at %v", len(episodes), episodes[0].Start)
	}
	for i := 1; i < len(episodes); i++ {
		gap := episodes[i].Start - episodes[i-1].Start
		if gap < minEpisodeGap || gap > maxEpisodeGap || episodes[i].Start < episodes[i-1].End() {
			t.Fatalf("episode %d starts %v after the one before", i, gap)
		}
	}
	// Off in the middle of an episode: it runs to its end; no new one starts.
	last := episodes[len(episodes)-1]
	for d.elapsed < last.Start+maxEpisodeGap+time.Minute {
		if d.elapsed > last.Start+5*time.Second && d.Anomalous() {
			d.SetAnomalous(false)
			if d.episode.weight(d.elapsed) == 0 && d.elapsed < last.End() {
				t.Fatal("the episode under way stopped")
			}
		}
		d.Step(time.Second)
		if e := d.TakeEpisodes(); len(e) > 0 {
			t.Fatalf("an episode started after turning off: %+v", e)
		}
	}
}

// The scenario never changes the flight: an anomalous drone flies exactly
// as its nominal twin, and with the same seed has the same episodes.
func TestEpisodesLeaveTheFlightAlone(t *testing.T) {
	nominal, a, b := New("drn-0042", 7), New("drn-0042", 7), New("drn-0042", 7)
	a.SetAnomalous(true)
	b.SetAnomalous(true)
	for range 1800 {
		for _, d := range []*Drone{nominal, a, b} {
			d.Step(time.Second)
		}
		n, x, y := nominal.Snapshot(), a.Snapshot(), b.Snapshot()
		if n.Lat != x.Lat || n.Lon != x.Lon || n.Status != x.Status || x != y {
			t.Fatalf("at %v: nominal %+v, anomalous %+v and %+v", a.elapsed, n, x, y)
		}
		if ea, eb := a.TakeEpisodes(), b.TakeEpisodes(); fmt.Sprint(ea) != fmt.Sprint(eb) {
			t.Fatalf("episodes differ: %v, %v", ea, eb)
		}
	}
}

// Off and on again in the middle of an episode: the next waits for its end.
func TestEpisodeOnAgainWaitsForTheOneUnderWay(t *testing.T) {
	d := New("drn-0001", 42)
	d.SetAnomalous(true)
	var first []Episode
	for len(first) == 0 {
		d.Step(time.Second)
		first = d.TakeEpisodes()
	}
	d.Step(30 * time.Second)
	d.SetAnomalous(false)
	d.SetAnomalous(true)
	var next []Episode
	for len(next) == 0 {
		d.Step(time.Second)
		next = d.TakeEpisodes()
	}
	if next[0].Start < first[0].End() {
		t.Fatalf("the next episode starts at %v, before the one under way ends at %v", next[0].Start, first[0].End())
	}
}

// A warning episode is an overheat and a battery sag at once, held for
// WarningHold whatever the drone does, then gone: the readings are again
// those of a twin drone that never had one.
func TestWarningEpisodeHoldsBothBreaches(t *testing.T) {
	rules := shippedRules(t)
	d, twin := New("drn-0007", 42), New("drn-0007", 42)
	d.Step(90*time.Second + 300*time.Millisecond)
	twin.Step(90*time.Second + 300*time.Millisecond)
	d.StartWarning()
	got := d.TakeEpisodes()
	if len(got) != 2 || got[0].Kind != EpisodeOverheat || got[1].Kind != EpisodeBatterySag ||
		got[0].Start != 90*time.Second || got[0].End() != 90*time.Second+overheatRise+WarningHold+overheatFall {
		t.Fatalf("episodes %+v", got)
	}
	for _, at := range []time.Duration{time.Minute, WarningHold} { // from rise to the end of the hold
		d.Step(at - (d.elapsed - 90*time.Second))
		s := d.Snapshot()
		for _, kind := range []string{EpisodeOverheat, EpisodeBatterySag} {
			if r := rules[kind]; !r.Breach.Holds(r.Value(reading(s))) {
				t.Errorf("%v into the warning: %s not breached: %+v", at, kind, s)
			}
		}
	}
	end := got[0].End()
	d.Step(end - d.elapsed)
	twin.Step(end - twin.elapsed)
	if s, w := d.Snapshot(), twin.Snapshot(); s != w {
		t.Fatalf("after the warning: %+v, without one %+v", s, w)
	}
}
