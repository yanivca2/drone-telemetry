package main

import (
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPercentileByNearestRank(t *testing.T) {
	var d []time.Duration
	for i := 1; i <= 100; i++ {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	for p, want := range map[float64]time.Duration{50: 50 * time.Millisecond, 95: 95 * time.Millisecond, 99: 99 * time.Millisecond, 100: 100 * time.Millisecond, 0.1: time.Millisecond} {
		if got := percentile(d, p); got != want {
			t.Errorf("p%v = %v, want %v", p, got, want)
		}
	}
	if percentile(nil, 95) != 0 {
		t.Error("p95 of nothing")
	}
	s := summarize([]time.Duration{3, 1, 2})
	if s.Count != 3 || s.P50 != 2 || s.Max != 3 {
		t.Errorf("summary = %+v", s)
	}
}

func TestFitFindsGrowthNotSawtooth(t *testing.T) {
	var flatSaw, leak []sample
	for i := range 60 {
		at := time.Duration(i) * 10 * time.Second
		flatSaw = append(flatSaw, sample{at, 100 + float64(i%3)*10}) // GC sawtooth around 110
		leak = append(leak, sample{at, 100 + float64(i)})            // +59 over the run
	}
	if f := fit(flatSaw); !f.flat(0.05) || f.Min != 100 || f.Max != 120 || f.First != 100 {
		t.Errorf("sawtooth = %+v, want flat", f)
	}
	l := fit(leak)
	if math.Abs(l.Growth-59) > 1e-9 || l.flat(0.10) {
		t.Errorf("leak = %+v, want 59 of growth, not flat", l)
	}
	if f := fit(nil); f.Growth != 0 || !f.flat(0) {
		t.Errorf("no samples = %+v", f)
	}
	if f := fit([]sample{{0, 5}, {0, 7}}); f.Growth != 0 || f.Mean != 6 {
		t.Errorf("samples at one time = %+v", f)
	}
	if f := fit([]sample{{0, 0}, {time.Second, 0}}); f.Relative != 0 {
		t.Errorf("all zero = %+v", f)
	}
}

func TestParseMetrics(t *testing.T) {
	m, err := parseMetrics(strings.NewReader("# HELP x y\n# TYPE x gauge\nx 1.5e+09\n" + `ingest_items_total{kind="log",result="accepted"} 42` + "\n\n"))
	if err != nil || m["x"] != 1.5e9 || m[`ingest_items_total{kind="log",result="accepted"}`] != 42 {
		t.Fatalf("parsed %v, %v", m, err)
	}
	for _, bad := range []string{"novalue\n", "x notanumber\n"} {
		if _, err := parseMetrics(strings.NewReader(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestSpreadPicksEvenlyAcrossTheFleet(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e", "f"}
	if got := spread(ids, 3); !slices.Equal(got, []string{"a", "c", "e"}) {
		t.Errorf("spread = %v", got)
	}
	if got := spread(ids, 10); len(got) != 6 {
		t.Errorf("spread of fewer = %v", got)
	}
}

// Every frame is timed, late ones too (they are the slow tail), and counted
// per subscription.
func TestRecordTimesEveryFrame(t *testing.T) {
	r := &report{gauges: map[string][]sample{}}
	at := time.Date(2026, 12, 10, 12, 0, 1, 0, time.UTC)
	r.record([]byte(`{"type":"event","sub":"t0","data":{"timestamp":"2026-12-10T12:00:00.200Z","class":"current"}}`), at)
	r.record([]byte(`{"type":"event","sub":"t0","data":{"timestamp":"2026-12-10T12:00:02Z","class":"current"}}`), at) // ahead: skew
	r.record([]byte(`{"type":"event","sub":"t1","data":{"timestamp":"2026-12-10T12:00:00Z","class":"stale"}}`), at)
	r.record([]byte(`{"type":"skipped","count":4}`), at)
	r.record([]byte(`{"type":"resync"}`), at)
	r.record([]byte(`{"type":"error","code":"too_many_subscriptions"}`), at)
	r.record([]byte(`{"type":"heartbeat"}`), at)
	r.record([]byte(`not json`), at)
	s := r.summary()
	if s.Count != 3 || s.Max != time.Second || s.Negative != 1 || s.Late != 1 || r.skipped != 4 || len(r.problems) != 2 || r.frames() != 3 ||
		r.perSub["t0"] != 2 || r.perSub["t1"] != 1 {
		t.Fatalf("summary = %+v, skipped %d, problems %v", s, r.skipped, r.problems)
	}
}

func TestReportVerdict(t *testing.T) {
	opts := options{P95Max: 2 * time.Second, HeapGrowthMax: 0.10, GoroutineMax: 0.05, Warmup: time.Minute, Every: 10 * time.Second, FleetMin: 1000}
	steady := func(v float64) []sample { return []sample{{0, v}, {time.Minute, v}, {2 * time.Minute, v}} }
	r := &report{opts: opts, fleet: 1000, sampled: 2, perSub: map[string]int{"t0": 1, "t1": 1}, elapsed: 2 * time.Minute, counts: map[string]float64{counts[0]: 120000},
		latencies: []time.Duration{time.Second, 1200 * time.Millisecond},
		gauges:    map[string][]sample{gauges[0]: steady(20e6), gauges[1]: steady(80e6), gauges[2]: steady(2100)}}
	md := r.markdown()
	if !r.passed() || !strings.Contains(md, "**Verdict: PASS**") || !strings.Contains(md, "| 2 | 1000 ms | 1200 ms | 1200 ms | 1200 ms | p95 under 2s |") ||
		!strings.Contains(md, "| `go_goroutines` | 2100 | 2100 | 2100 | 2100 | +0.0% | 5% |") || !strings.Contains(md, "| `"+counts[0]+"` | 120000 |") {
		t.Fatalf("report:\n%s", md)
	}

	r.latencies = []time.Duration{3 * time.Second}
	r.gauges[gauges[2]] = []sample{{0, 2000}, {time.Minute, 2200}, {2 * time.Minute, 2400}}
	r.problems = []string{"resync ", "resync "}
	r.fleet, r.sampled, r.skipped = 999, 3, 5
	r.latency.Negative = 1 // 1 of 1 frames from the future
	md = r.markdown()
	if r.passed() || !strings.Contains(md, "FAIL: p95 latency 3s over 2s; 1 of 1 frames arrived before their own timestamp; 999 drones running, want at least 1000; "+
		"1 of 3 sampled drones sent no frame; 5 frames missed (skipped); 2 resyncs or errors; go_goroutines grew 18.2% (limit 5%)") ||
		!strings.Contains(md, "WebSocket problems: resync \n") {
		t.Fatalf("failing report:\n%s", md)
	}
	r.latencies = nil
	if f := r.failures(); f[0] != "no frame timed" {
		t.Fatalf("failures = %v", f)
	}
}

// The sample comes from the control API's drone list: running drones only,
// flaky ones left out, spread over the fleet.
func TestSampleDronesReadsTheControlAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/control/drones" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"drones":[{"drone_id":"drn-0001","state":"running","scenario":"nominal"},
			{"drone_id":"drn-0002","state":"running","scenario":"flaky"},{"drone_id":"drn-0003","state":"killed","scenario":"nominal"},
			{"drone_id":"drn-0004","state":"running","scenario":"anomalous"},{"drone_id":"drn-0005","state":"running","scenario":"nominal"}]}`))
	}))
	defer srv.Close()
	ids, running, err := sampleDrones(t.Context(), srv.URL, 2)
	if err != nil || running != 4 || !slices.Equal(ids, []string{"drn-0001", "drn-0004"}) {
		t.Fatalf("sample = %v of %d running, %v", ids, running, err)
	}
	if _, _, err := sampleDrones(t.Context(), srv.URL+"/nope", 2); err == nil {
		t.Fatal("a bad answer gave a sample")
	}
	if _, _, err := sampleDrones(t.Context(), "http://127.0.0.1:1", 2); err == nil {
		t.Fatal("no control API gave a sample")
	}
}

// A run replaces its own section of the report and keeps the rest.
func TestMergeReportKeepsOtherResults(t *testing.T) {
	section := sectionStart + "\nnew\n" + sectionEnd + "\n"
	if got := mergeReport("", section); got != section {
		t.Errorf("into nothing: %q", got)
	}
	first := mergeReport("# Load results\n\nE5.8\n\n", section)
	if first != "# Load results\n\nE5.8\n\n"+section {
		t.Errorf("appended: %q", first)
	}
	again := mergeReport(first+"after\n", sectionStart+"\nnewer\n"+sectionEnd+"\n")
	if again != "# Load results\n\nE5.8\n\n"+sectionStart+"\nnewer\n"+sectionEnd+"\nafter\n" {
		t.Errorf("replaced: %q", again)
	}
	if got := mergeReport("x\n"+sectionStart+"\nold\n"+sectionEnd, section); got != "x\n"+section {
		t.Errorf("no newline after the end marker: %q", got)
	}

	dir := t.TempDir()
	path := dir + "/RESULTS.md"
	if err := writeReport(path, section); err != nil {
		t.Fatal(err)
	}
	if err := writeReport(dir, section); err == nil {
		t.Error("wrote over a directory")
	}
}

// A scrape must answer 200 and hold every series the run reads: a missing
// one would read as 0, and zeros look flat.
func TestScrapeAllWantsEverySeries(t *testing.T) {
	full := ""
	for _, k := range append(append(slices.Clone(gauges), counts...), startSeries) {
		full += k + " 1\n"
	}
	body, status := full, http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	if m, err := scrapeAll(t.Context(), srv.URL); err != nil || m[startSeries] != 1 {
		t.Fatalf("full scrape: %v, %v", m, err)
	}
	body = strings.Replace(full, "go_goroutines 1\n", "", 1)
	if _, err := scrapeAll(t.Context(), srv.URL); err == nil || !strings.Contains(err.Error(), "missing go_goroutines") {
		t.Fatalf("missing gauge: %v", err)
	}
	body, status = full, http.StatusServiceUnavailable
	if _, err := scrapeAll(t.Context(), srv.URL); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("503: %v", err)
	}
	if _, err := scrapeAll(t.Context(), "http://127.0.0.1:1"); err == nil {
		t.Fatal("no server scraped")
	}
	body, status = "bad line\n", http.StatusOK
	if _, err := scrapeAll(t.Context(), srv.URL); err == nil {
		t.Fatal("bad body scraped")
	}
}
