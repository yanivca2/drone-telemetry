// Command load measures the stack under the simulated fleet (plan task
// E13.4, `make load`): for a while (10 minutes by default) a WebSocket
// client subscribed to the telemetry of a sample of drones times each live
// frame from its timestamp to its arrival (frame to dashboard), and the
// server's /metrics is read every few seconds for its memory, goroutines and
// counts. It writes a Markdown report and exits 1 if the p95 latency is over
// its limit, or memory or goroutines grew.
//
//	go run ./tests/load -duration 10m -out tests/load/RESULTS.md
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type options struct {
	WSURL, MetricsURL, ControlURL string
	Drones                        int
	Duration, Warmup, Every       time.Duration
	Settle                        time.Duration // the server's uptime before measuring
	P95Max                        time.Duration
	FleetMin                      int     // the smallest fleet the verdict holds for
	HeapGrowthMax, GoroutineMax   float64 // fitted growth over the run, as a share of the mean
	Out                           string
}

func main() {
	var o options
	flag.StringVar(&o.WSURL, "ws", "ws://localhost:8080/ws", "the server's WebSocket")
	flag.StringVar(&o.MetricsURL, "metrics", "http://localhost:8080/metrics", "the server's metrics")
	flag.StringVar(&o.ControlURL, "control", "http://localhost:9090", "the simulator's control API")
	flag.IntVar(&o.Drones, "drones", 60, "drones whose telemetry is timed (at most WS_MAX_SUBSCRIPTIONS)")
	flag.DurationVar(&o.Duration, "duration", 10*time.Minute, "how long to measure")
	flag.DurationVar(&o.Warmup, "warmup", time.Minute, "how long to let the stack settle first, at least")
	flag.DurationVar(&o.Settle, "settle", 35*time.Minute,
		"the server's uptime to wait for before measuring: its per-drone dedup memory (DEDUP_KEYS keys per stream, one a second) fills for about 34 min, then stays")
	flag.DurationVar(&o.Every, "every", 10*time.Second, "how often to read /metrics")
	flag.DurationVar(&o.P95Max, "p95-max", 2*time.Second, "the p95 latency target")
	flag.IntVar(&o.FleetMin, "fleet-min", 1000, "the fewest drones the run must see running (the design's target is 1,000)")
	flag.Float64Var(&o.HeapGrowthMax, "heap-growth-max", 0.10, "the most the heap's fitted line may rise over the run, as a share of its mean")
	flag.Float64Var(&o.GoroutineMax, "goroutine-growth-max", 0.05, "the same for goroutines")
	flag.StringVar(&o.Out, "out", "tests/load/RESULTS.md", "the report to write")
	flag.Parse()

	r, err := run(context.Background(), o, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(2)
	}
	if err := writeReport(o.Out, r.markdown()); err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(2)
	}
	fmt.Printf("load: report written to %s\n", o.Out)
	if !r.passed() {
		fmt.Println("load: FAIL:", strings.Join(r.failures(), "; "))
		os.Exit(1)
	}
	fmt.Println("load: OK")
}

// The /metrics series the run samples and reports.
var (
	gauges = []string{"go_memstats_heap_alloc_bytes", "process_resident_memory_bytes", "go_goroutines"}
	counts = []string{
		`ingest_batches_total{result="accepted"}`, `ingest_batches_total{result="busy"}`, `ingest_batches_total{result="unavailable"}`,
		`ingest_items_total{kind="telemetry",result="accepted"}`, `ingest_items_total{kind="telemetry",result="duplicate"}`,
		`ingest_items_total{kind="log",result="accepted"}`, `ingest_items_total{kind="log",result="duplicate"}`,
		`db_rows_shed_total{table="telemetry"}`, `db_rows_shed_total{table="logs"}`,
		`agent_logs_dropped_total{level="DEBUG"}`, `agent_logs_dropped_total{level="INFO"}`,
		`agent_logs_dropped_total{level="ERROR"}`, `agent_logs_dropped_total{level="CRITICAL"}`,
		`ws_skipped_total{stream="telemetry"}`,
	}
)

// run waits out the warm-up, then measures for the duration.
func run(ctx context.Context, o options, progress io.Writer) (*report, error) {
	drones, total, err := sampleDrones(ctx, o.ControlURL, o.Drones)
	if err != nil {
		return nil, err
	}
	m, err := scrapeAll(ctx, o.MetricsURL)
	if err != nil {
		return nil, err
	}
	uptime := time.Since(time.Unix(0, int64(m["process_start_time_seconds"]*1e9)))
	wait := max(o.Warmup, o.Settle-uptime)
	fmt.Fprintf(progress, "load: %d drones running; timing the telemetry of %d; server up %v; settling for %v\n",
		total, len(drones), uptime.Round(time.Second), wait.Round(time.Second))
	select {
	case <-time.After(wait):
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	r := &report{opts: o, started: time.Now(), uptime: uptime + wait, fleet: total, sampled: len(drones), gauges: map[string][]sample{}}
	ctx, cancel := context.WithTimeout(ctx, o.Duration)
	defer cancel()
	before, err := scrapeAll(ctx, o.MetricsURL)
	if err != nil {
		return nil, err
	}
	// A server that restarts mid-run measures another process: memory starts
	// over and the counts' changes are meaningless.
	sameServer := func(m map[string]float64) error {
		if m[startSeries] != before[startSeries] {
			return errors.New("metrics: the server restarted during the run")
		}
		return nil
	}
	var wg sync.WaitGroup
	var wsErr error
	wg.Go(func() { wsErr = r.listen(ctx, o.WSURL, drones) })
	ticker := time.NewTicker(o.Every)
	defer ticker.Stop()
	for done := false; !done; {
		now := time.Now()
		m, scrapeErr := scrapeAll(context.WithoutCancel(ctx), o.MetricsURL)
		if scrapeErr == nil {
			scrapeErr = sameServer(m)
		}
		if scrapeErr != nil {
			cancel()
			wg.Wait()
			return nil, scrapeErr
		}
		for _, g := range gauges {
			r.gauges[g] = append(r.gauges[g], sample{At: now.Sub(r.started), Value: m[g]})
		}
		fmt.Fprintf(progress, "load: %3.0f s  heap %5.1f MB  goroutines %5.0f  frames timed %d\n",
			now.Sub(r.started).Seconds(), m["go_memstats_heap_alloc_bytes"]/1e6, m["go_goroutines"], r.frames())
		select {
		case <-ticker.C:
		case <-ctx.Done():
			done = true
		}
	}
	wg.Wait()
	if wsErr != nil && !errors.Is(wsErr, context.DeadlineExceeded) {
		return nil, wsErr
	}
	after, err := scrapeAll(context.WithoutCancel(ctx), o.MetricsURL)
	if err == nil {
		err = sameServer(after)
	}
	if err != nil {
		return nil, err
	}
	r.elapsed = time.Since(r.started)
	r.counts = map[string]float64{}
	for _, c := range counts {
		r.counts[c] = after[c] - before[c]
	}
	return r, nil
}

// sampleDrones picks up to n running drones spread over the fleet, leaving
// out flaky ones, whose network delays batches on purpose. It also returns
// how many drones run.
func sampleDrones(ctx context.Context, controlURL string, n int) ([]string, int, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, controlURL+"/control/drones", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("control API: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Drones []struct {
			DroneID  string `json:"drone_id"`
			State    string `json:"state"`
			Scenario string `json:"scenario"`
		} `json:"drones"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, 0, fmt.Errorf("control API: %w", err)
	}
	var running, steady []string
	for _, d := range body.Drones {
		if d.State == "running" {
			running = append(running, d.DroneID)
			if d.Scenario != "flaky" {
				steady = append(steady, d.DroneID)
			}
		}
	}
	return spread(steady, n), len(running), nil
}

// spread picks up to n of ids, evenly spaced.
func spread(ids []string, n int) []string {
	if len(ids) <= n {
		return ids
	}
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, ids[i*len(ids)/n])
	}
	return out
}

// startSeries is the server process's start time: it changes on a restart.
const startSeries = "process_start_time_seconds"

// scrapeAll reads /metrics and checks that every series the run reads is
// there: a missing one would read as 0, and a gauge of zeros looks flat.
func scrapeAll(ctx context.Context, url string) (map[string]float64, error) {
	m, err := scrape(ctx, url)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, k := range slices.Concat(gauges, counts, []string{startSeries}) {
		if _, ok := m[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("metrics: missing %s", strings.Join(missing, ", "))
	}
	return m, nil
}

// scrape reads /metrics as series → value, the series as written.
func scrape(ctx context.Context, url string) (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("metrics: %s", resp.Status)
	}
	return parseMetrics(resp.Body)
}

func parseMetrics(r io.Reader) (map[string]float64, error) {
	out := map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexByte(line, ' ')
		if i < 0 {
			return nil, fmt.Errorf("metrics: bad line %q", line)
		}
		v, err := strconv.ParseFloat(line[i+1:], 64)
		if err != nil {
			return nil, fmt.Errorf("metrics: bad line %q: %w", line, err)
		}
		out[line[:i]] = v
	}
	return out, sc.Err()
}

// listen subscribes to the drones' telemetry and times every frame until
// ctx ends.
func (r *report) listen(ctx context.Context, url string, drones []string) error {
	conn, _, err := websocket.Dial(ctx, url, nil) //nolint:bodyclose // closed by the library on success
	if err != nil {
		return fmt.Errorf("websocket: %w", err)
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	for i, d := range drones {
		sub, _ := json.Marshal(map[string]any{"type": "subscribe", "sub": "t" + strconv.Itoa(i), "stream": "telemetry", "filter": map[string]string{"drone_id": d}})
		if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
			return fmt.Errorf("websocket: %w", err)
		}
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("websocket: %w", err)
		}
		r.record(data, time.Now())
	}
}

// message is what the run reads of a /ws message.
type message struct {
	Type  string `json:"type"`
	Sub   string `json:"sub"`
	Count int    `json:"count"`
	Code  string `json:"code"`
	Data  struct {
		Timestamp time.Time `json:"timestamp"`
		Class     string    `json:"class"`
	} `json:"data"`
}

// record times one message received at.
func (r *report) record(data []byte, at time.Time) {
	var m message
	if json.Unmarshal(data, &m) != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch m.Type {
	case "event":
		// Late frames (stale or history) are timed too: they are the slow
		// tail, which leaving out would hide.
		if m.Data.Class != "current" {
			r.latency.Late++
		}
		if r.perSub == nil {
			r.perSub = map[string]int{}
		}
		r.perSub[m.Sub]++
		d := at.Sub(m.Data.Timestamp)
		if d < 0 {
			r.latency.Negative++
			d = 0
		}
		r.latencies = append(r.latencies, d)
	case "skipped":
		r.skipped += m.Count
	case "resync", "error":
		r.problems = append(r.problems, m.Type+" "+m.Code)
	}
}

func (r *report) frames() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.latencies)
}

// report is a run's measurements.
type report struct {
	opts           options
	started        time.Time
	uptime         time.Duration // the server's when measuring began
	elapsed        time.Duration
	fleet, sampled int

	mu        sync.Mutex
	latencies []time.Duration
	latency   latencySummary // Negative and Late, as counted
	perSub    map[string]int // frames per subscription
	skipped   int
	problems  []string

	gauges map[string][]sample
	counts map[string]float64
}

func (r *report) summary() latencySummary {
	s := summarize(r.latencies)
	s.Negative, s.Late = r.latency.Negative, r.latency.Late
	return s
}

func (r *report) failures() []string {
	var out []string
	if s := r.summary(); s.Count == 0 {
		out = append(out, "no frame timed")
	} else if s.P95 > r.opts.P95Max {
		out = append(out, fmt.Sprintf("p95 latency %v over %v", s.P95.Round(time.Millisecond), r.opts.P95Max))
	}
	if s := r.summary(); s.Negative*1000 > s.Count {
		// Many frames from the future: the clocks disagree, so every latency is off.
		out = append(out, fmt.Sprintf("%d of %d frames arrived before their own timestamp", s.Negative, s.Count))
	}
	if r.fleet < r.opts.FleetMin {
		out = append(out, fmt.Sprintf("%d drones running, want at least %d", r.fleet, r.opts.FleetMin))
	}
	if silent := r.sampled - len(r.perSub); silent > 0 {
		out = append(out, fmt.Sprintf("%d of %d sampled drones sent no frame", silent, r.sampled))
	}
	if r.skipped > 0 {
		out = append(out, fmt.Sprintf("%d frames missed (skipped)", r.skipped))
	}
	if len(r.problems) > 0 {
		out = append(out, fmt.Sprintf("%d resyncs or errors", len(r.problems)))
	}
	for _, g := range []struct {
		name  string
		limit float64
	}{{"go_memstats_heap_alloc_bytes", r.opts.HeapGrowthMax}, {"process_resident_memory_bytes", r.opts.HeapGrowthMax}, {"go_goroutines", r.opts.GoroutineMax}} {
		if t := fit(r.gauges[g.name]); !t.flat(g.limit) {
			out = append(out, fmt.Sprintf("%s grew %.1f%% (limit %.0f%%)", g.name, 100*t.Relative, 100*g.limit))
		}
	}
	return out
}

func (r *report) passed() bool { return len(r.failures()) == 0 }

func (r *report) markdown() string {
	var b strings.Builder
	s := r.summary()
	verdict := "PASS"
	if !r.passed() {
		verdict = "FAIL: " + strings.Join(r.failures(), "; ")
	}
	fmt.Fprintf(&b, "%s\n## Load test: latency, memory and goroutines (E13.4)\n\n", sectionStart)
	fmt.Fprintf(&b, "Written by `make load` (`tests/load`) on %s, on %s/%s with %d CPUs.\n\n",
		r.started.UTC().Format("2006-01-02 15:04 MST"), runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	fmt.Fprintf(&b, "**Verdict: %s**\n\n", verdict)
	fmt.Fprintf(&b, "The simulated fleet of %d drones ran for %v, starting once the server had been up %v "+
		"(its per-drone dedup memory, `DEDUP_KEYS` keys per stream at one a second, fills for about 34 minutes and then holds steady, so memory is measured after that). A WebSocket client subscribed to the telemetry of %d of them, spread over the fleet "+
		"(flaky drones left out: their network delays batches on purpose), and timed each frame from its timestamp to its arrival. "+
		"The server's `/metrics` was read every %v.\n\n",
		r.fleet, r.elapsed.Round(time.Second), r.uptime.Round(time.Minute), r.sampled, r.opts.Every)

	fmt.Fprintf(&b, "### Frame to dashboard latency\n\n| Frames | p50 | p95 | p99 | Max | Target |\n| --- | --- | --- | --- | --- | --- |\n")
	fmt.Fprintf(&b, "| %d | %v | %v | %v | %v | p95 under %v |\n\n", s.Count, ms(s.P50), ms(s.P95), ms(s.P99), ms(s.Max), r.opts.P95Max)
	fmt.Fprintf(&b, "Late frames (stale or history), timed with the rest: %d. Frames received before their own timestamp (clock skew between the containers), counted as 0: %d. "+
		"Sampled drones that sent no frame: %d. Telemetry the client missed (skipped markers): %d. Resyncs or errors: %d. Each of these but the late frames fails the run "+
		"(frames from the future only past 0.1%%).\n\n", s.Late, s.Negative, r.sampled-len(r.perSub), r.skipped, len(r.problems))

	fmt.Fprintf(&b, "### Server memory and goroutines\n\n| Gauge | First | Last | Min | Max | Fitted growth over the run | Limit |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, g := range gauges {
		t := fit(r.gauges[g])
		limit := r.opts.HeapGrowthMax
		format := func(v float64) string { return fmt.Sprintf("%.1f MB", v/1e6) }
		if g == "go_goroutines" {
			limit = r.opts.GoroutineMax
			format = func(v float64) string { return fmt.Sprintf("%.0f", v) }
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %+.1f%% | %.0f%% |\n", g, format(t.First), format(t.Last), format(t.Min), format(t.Max), 100*t.Relative, 100*limit)
	}
	fmt.Fprintf(&b, "\nThe fitted growth is the least-squares line's rise over the run, as a share of the gauge's mean: a leak shows as steady growth, while GC sawtooth averages out.\n\n")

	fmt.Fprintf(&b, "### Counts over the run\n\n| Series | Change |\n| --- | --- |\n")
	for _, c := range counts {
		fmt.Fprintf(&b, "| `%s` | %.0f |\n", c, r.counts[c])
	}
	if len(r.problems) > 0 {
		slices.Sort(r.problems)
		fmt.Fprintf(&b, "\nWebSocket problems: %s\n", strings.Join(slices.Compact(r.problems), ", "))
	}
	fmt.Fprintf(&b, "\nRerun with `make load` (`LOAD_DURATION` sets the length).\n%s\n", sectionEnd)
	return b.String()
}

// The markers around the run's section of the report file: the file holds
// other results too (E5.8's), which a run leaves as they are.
const (
	sectionStart = "<!-- make load: start -->"
	sectionEnd   = "<!-- make load: end -->"
)

// writeReport puts section into the file at path: in place of the last
// run's section, or after what the file holds. A missing file is made.
func writeReport(path, section string) error {
	old, err := os.ReadFile(path) //nolint:gosec // G304: the report path the user gave
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, []byte(mergeReport(string(old), section)), 0o644) //nolint:gosec // G306: a report in the repository
}

func mergeReport(old, section string) string {
	start, end := strings.Index(old, sectionStart), strings.Index(old, sectionEnd)
	if start >= 0 && end > start {
		return old[:start] + section + strings.TrimPrefix(old[end+len(sectionEnd):], "\n")
	}
	if old == "" {
		return section
	}
	return strings.TrimRight(old, "\n") + "\n\n" + section
}

func ms(d time.Duration) string { return fmt.Sprintf("%d ms", d.Milliseconds()) }
