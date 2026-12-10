// Package metrics serves the server's Prometheus metrics at /metrics
// (central server design, "Configuration and observability"). The counts
// live in the components that do the work, as plain atomics behind their
// Stats methods; a scrape reads them, so the hot paths carry no metrics
// library. The one exception is shard_process_seconds, a histogram the shard
// workers feed through ObserveShardProcess.
package metrics

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/ingest"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/stream"
)

// Sources are where a scrape reads the counts. Every field must be set; the
// functions are called on each scrape, so they may read components made
// after New.
type Sources struct {
	Ingest      func() ingest.Stats
	Shards      func() shard.Stats
	InboxDepths func() []int
	Summary     func() shard.FleetSummary
	OpenAlerts  func() []alerts.Alert
	Writer      func() store.WriterStats
	WriterLags  func() (telemetry, logs time.Duration)
	Commands    func() commands.Stats
	Stream      func() stream.Stats
	// Rules are the alert rules' IDs: alerts_open has a series for each,
	// zero while none of its alerts is open.
	Rules []string
}

// Metrics is the server's metric registry.
type Metrics struct {
	reg     *prometheus.Registry
	process prometheus.Histogram
}

// processBuckets bound shard_process_seconds: one batch takes a worker from
// a few microseconds to, under load, a few milliseconds; 10 µs to about 0.7 s.
var processBuckets = prometheus.ExponentialBuckets(10e-6, 4, 9)

// New returns the registry, with the Go runtime's and the process's own
// metrics (memory, goroutines) beside the server's.
func New(src Sources) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		process: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "shard_process_seconds", Help: "Time a shard worker took to apply one batch.", Buckets: processBuckets,
		}),
	}
	m.reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.process,
		&collector{src: src},
	)
	return m
}

// ObserveShardProcess records how long a shard worker took to apply a batch
// (shard.Config.ProcessTime).
func (m *Metrics) ObserveShardProcess(d time.Duration) { m.process.Observe(d.Seconds()) }

// Handler serves the metrics in the Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// Registry is the registry itself, for tests.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc(name, help, labels, nil)
}

// The metrics a scrape reads from Sources.
var (
	ingestBatches = desc("ingest_batches_total", "Ingest batches by result: accepted, invalid, too_large, busy (429), unavailable (503).", "result")
	ingestItems   = desc("ingest_items_total",
		"Logs, telemetry frames and other batch items by kind and result: accepted, duplicate, history, stale or invalid.", "kind", "result")
	ingestDupBatches = desc("ingest_duplicate_batches_total", "Batches skipped whole as exact repeats.")
	ingestSkew       = desc("ingest_clock_skew_items_total", "Items dropped for their timestamps: future or too_old.", "reason")
	ingestReports    = desc("ingest_command_reports_total", "Command reports carried in batches, by outcome: applied, repeat, late or unknown.", "outcome")
	inboxDepth       = desc("shard_inbox_depth", "Messages queued for each shard worker.", "shard")
	writeLag         = desc("db_write_lag_seconds", "How long the oldest row the database writer holds has waited since it was received.", "table")
	rowsShed         = desc("db_rows_shed_total", "Rows the database writer shed because its queue was full.", "table")
	rowsOutOfRange   = desc("db_rows_out_of_range_total", "Rows no partition holds: older than retention, too far ahead, or not covered.", "table")
	rows             = desc("db_rows_total", "Rows the database writer finished with, by result: written, duplicate, rejected or failed.", "table", "result")
	queueRows        = desc("db_queue_rows", "Rows the database writer holds, queued or being written.", "table")
	flushRetries     = desc("db_flush_retries_total", "Database writer flushes that failed and will be retried.", "table")
	drones           = desc("drones", "Drones by presence: online, offline or unknown.", "status")
	alertsOpen       = desc("alerts_open", "Open alerts (Active or Acknowledged) by rule.", "rule")
	alertMoves       = desc("alert_transitions_total", "Alerts moved between states; from is none for an alert opening.", "from", "to")
	commandsByState  = desc("commands_total", "Commands created (pending) and moved to each later state.", "state")
	lateResults      = desc("command_late_results_total", "Command reports that came after their command had ended.")
	wsClients        = desc("ws_clients", "Dashboard WebSocket clients connected.")
	wsSkipped        = desc("ws_skipped_total", "Events dashboard clients missed on the logs and telemetry streams, reported by skipped markers.", "stream")
	wsResyncs        = desc("ws_resyncs_total", "Resyncs sent to dashboard clients that missed events on a state stream.")
	agentDrops       = desc("agent_logs_dropped_total", "Logs the agents report dropping, by level.", "level")
)

type collector struct{ src Sources }

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{
		ingestBatches, ingestItems, ingestDupBatches, ingestSkew, ingestReports, inboxDepth, writeLag, rowsShed, rowsOutOfRange, rows,
		queueRows, flushRetries, drones, alertsOpen, alertMoves, commandsByState, lateResults, wsClients, wsSkipped, wsResyncs, agentDrops,
	} {
		ch <- d
	}
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	counter := func(d *prometheus.Desc, v int64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), labels...)
	}
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}

	in := c.src.Ingest()
	for result, n := range in.Batches {
		counter(ingestBatches, n, result)
	}
	for kind, n := range in.InvalidByKind {
		counter(ingestItems, n, kind, "invalid")
	}
	for reason, n := range in.ClockSkewedItems {
		counter(ingestSkew, n, reason)
	}
	for outcome, n := range in.CommandReports {
		counter(ingestReports, n, outcome)
	}

	sh := c.src.Shards()
	for result, n := range sh.Logs {
		counter(ingestItems, n, ingest.ItemLog, result)
	}
	for result, n := range sh.Telemetry {
		if result == shard.ResultCurrent {
			result = shard.ResultAccepted // the latest state: accepted, as the design names it
		}
		counter(ingestItems, n, ingest.ItemTelemetry, result)
	}
	counter(ingestDupBatches, sh.DuplicateBatches)
	for t, n := range sh.AlertTransitions {
		from := "none"
		if t.From != "" {
			from = label(string(t.From))
		}
		counter(alertMoves, n, from, label(string(t.To)))
	}
	for level, n := range sh.AgentDrops {
		counter(agentDrops, n, level)
	}
	for i, n := range c.src.InboxDepths() {
		gauge(inboxDepth, float64(n), strconv.Itoa(i))
	}

	wr := c.src.Writer()
	telemetryLag, logsLag := c.src.WriterLags()
	gauge(writeLag, telemetryLag.Seconds(), "telemetry")
	gauge(writeLag, logsLag.Seconds(), "logs")
	for table, st := range map[string]store.TableStats{"telemetry": wr.Telemetry, "logs": wr.Logs} {
		counter(rowsShed, st.Shed, table)
		counter(rowsOutOfRange, st.OutOfRange, table)
		counter(rows, st.Written, table, "written")
		counter(rows, st.Duplicates, table, "duplicate")
		counter(rows, st.Rejected, table, "rejected")
		counter(rows, st.Failed, table, "failed")
		gauge(queueRows, float64(st.Queued), table)
		counter(flushRetries, st.Retries, table)
	}

	sum := c.src.Summary()
	gauge(drones, float64(sum.Online), "online")
	gauge(drones, float64(sum.Offline), "offline")
	gauge(drones, float64(sum.Unknown), "unknown")
	open := make(map[string]int, len(c.src.Rules))
	for _, r := range c.src.Rules {
		open[r] = 0
	}
	for _, a := range c.src.OpenAlerts() {
		open[a.Rule]++
	}
	for rule, n := range open {
		gauge(alertsOpen, float64(n), rule)
	}

	cmd := c.src.Commands()
	for status, n := range cmd.Moved {
		counter(commandsByState, n, label(string(status)))
	}
	counter(lateResults, cmd.LateResults)

	ws := c.src.Stream()
	gauge(wsClients, float64(ws.Clients))
	for s, n := range ws.Skipped {
		counter(wsSkipped, n, s)
	}
	counter(wsResyncs, ws.Resyncs)
}

// label turns a state such as TIMED_OUT into a label value: timed_out.
func label(state string) string { return strings.ToLower(state) }
