package metrics

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/ingest"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/stream"
)

// testSources are fixed counts, one distinct number per series.
func testSources() Sources {
	return Sources{
		Ingest: func() ingest.Stats {
			return ingest.Stats{
				Batches:          map[string]int64{ingest.ResultAccepted: 10, ingest.ResultBusy: 2},
				InvalidItems:     3,
				InvalidByKind:    map[string]int64{ingest.ItemLog: 1, ingest.ItemTelemetry: 2, ingest.ItemCommandReport: 0, ingest.ItemDropCount: 0},
				ClockSkewedItems: map[string]int64{ingest.SkewFuture: 4, ingest.SkewTooOld: 5},
				CommandReports:   map[string]int64{"applied": 6, ingest.ReportUnknown: 1},
			}
		},
		Shards: func() shard.Stats {
			return shard.Stats{
				DuplicateBatches: 7,
				Logs:             map[string]int64{shard.ResultAccepted: 100, shard.ResultDuplicate: 8},
				Telemetry:        map[string]int64{shard.ResultCurrent: 50, shard.ResultStale: 9, shard.ResultHistory: 11, shard.ResultDuplicate: 12},
				AlertTransitions: map[shard.Transition]int64{
					{From: "", To: alerts.StatusActive}:                          3,
					{From: alerts.StatusAcknowledged, To: alerts.StatusResolved}: 1,
				},
				AgentDrops: map[string]int64{"DEBUG": 40, "ERROR": 0},
			}
		},
		InboxDepths: func() []int { return []int{0, 3} },
		Summary:     func() shard.FleetSummary { return shard.FleetSummary{Online: 990, Offline: 10, Unknown: 1} },
		OpenAlerts: func() []alerts.Alert {
			return []alerts.Alert{{Rule: "motor_overheat"}, {Rule: "motor_overheat"}, {Rule: "low_battery"}}
		},
		Writer: func() store.WriterStats {
			return store.WriterStats{
				Telemetry: store.TableStats{Queued: 20, Written: 1000, Duplicates: 2, Shed: 13, OutOfRange: 14},
				Logs:      store.TableStats{Rejected: 15, Failed: 16, Retries: 17},
			}
		},
		WriterLags: func() (time.Duration, time.Duration) { return 1500 * time.Millisecond, 0 },
		Commands: func() commands.Stats {
			return commands.Stats{Moved: map[commands.Status]int64{commands.StatusPending: 5, commands.StatusTimedOut: 2}, LateResults: 18}
		},
		Stream: func() stream.Stats {
			return stream.Stats{Clients: 4, Skipped: map[string]int64{stream.StreamLogs: 19, stream.StreamTelemetry: 0}, Resyncs: 21}
		},
		Rules: []string{"low_battery", "motor_overheat", "weak_signal"},
	}
}

// series gathers the registry into "name{label=value,...}" → value, labels
// in name order; a histogram gives its sample count.
func series(t *testing.T, m *Metrics) map[string]float64 {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, f := range families {
		for _, metric := range f.GetMetric() {
			var labels []string
			for _, l := range metric.GetLabel() {
				labels = append(labels, l.GetName()+"="+l.GetValue())
			}
			key := f.GetName()
			if len(labels) > 0 {
				key += "{" + strings.Join(labels, ",") + "}"
			}
			out[key] = value(metric)
		}
	}
	return out
}

func value(m *dto.Metric) float64 {
	switch {
	case m.Counter != nil:
		return m.GetCounter().GetValue()
	case m.Gauge != nil:
		return m.GetGauge().GetValue()
	case m.Histogram != nil:
		return float64(m.GetHistogram().GetSampleCount())
	default:
		return m.GetUntyped().GetValue()
	}
}

// Every metric of the design's list reads its count from the sources, under
// the design's names and labels.
func TestEveryMetricReadsItsSource(t *testing.T) {
	t.Parallel()
	m := New(testSources())
	m.ObserveShardProcess(2 * time.Millisecond)
	got := series(t, m)
	want := map[string]float64{
		`ingest_batches_total{result=accepted}`:                  10,
		`ingest_batches_total{result=busy}`:                      2,
		`ingest_items_total{kind=log,result=accepted}`:           100,
		`ingest_items_total{kind=log,result=duplicate}`:          8,
		`ingest_items_total{kind=log,result=invalid}`:            1,
		`ingest_items_total{kind=telemetry,result=accepted}`:     50,
		`ingest_items_total{kind=telemetry,result=stale}`:        9,
		`ingest_items_total{kind=telemetry,result=history}`:      11,
		`ingest_items_total{kind=telemetry,result=duplicate}`:    12,
		`ingest_items_total{kind=telemetry,result=invalid}`:      2,
		`ingest_items_total{kind=command_report,result=invalid}`: 0,
		`ingest_items_total{kind=drop_count,result=invalid}`:     0,
		`ingest_duplicate_batches_total`:                         7,
		`ingest_clock_skew_items_total{reason=future}`:           4,
		`ingest_clock_skew_items_total{reason=too_old}`:          5,
		`ingest_command_reports_total{outcome=applied}`:          6,
		`ingest_command_reports_total{outcome=unknown}`:          1,
		`shard_inbox_depth{shard=0}`:                             0,
		`shard_inbox_depth{shard=1}`:                             3,
		`shard_process_seconds`:                                  1,
		`db_write_lag_seconds{table=telemetry}`:                  1.5,
		`db_write_lag_seconds{table=logs}`:                       0,
		`db_rows_shed_total{table=telemetry}`:                    13,
		`db_rows_out_of_range_total{table=telemetry}`:            14,
		`db_rows_total{result=written,table=telemetry}`:          1000,
		`db_rows_total{result=duplicate,table=telemetry}`:        2,
		`db_rows_total{result=rejected,table=logs}`:              15,
		`db_rows_total{result=failed,table=logs}`:                16,
		`db_queue_rows{table=telemetry}`:                         20,
		`db_flush_retries_total{table=logs}`:                     17,
		`drones{status=online}`:                                  990,
		`drones{status=offline}`:                                 10,
		`drones{status=unknown}`:                                 1,
		`alerts_open{rule=motor_overheat}`:                       2,
		`alerts_open{rule=low_battery}`:                          1,
		`alerts_open{rule=weak_signal}`:                          0,
		`alert_transitions_total{from=none,to=active}`:           3,
		`alert_transitions_total{from=acknowledged,to=resolved}`: 1,
		`commands_total{state=pending}`:                          5,
		`commands_total{state=timed_out}`:                        2,
		`command_late_results_total`:                             18,
		`ws_clients`:                                             4,
		`ws_skipped_total{stream=logs}`:                          19,
		`ws_skipped_total{stream=telemetry}`:                     0,
		`ws_resyncs_total`:                                       21,
		`agent_logs_dropped_total{level=DEBUG}`:                  40,
		`agent_logs_dropped_total{level=ERROR}`:                  0,
	}
	var wrong []string
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			wrong = append(wrong, fmt.Sprintf("%s = %v (present %v), want %v", k, g, ok, v))
		}
	}
	slices.Sort(wrong)
	if len(wrong) > 0 {
		t.Fatalf("wrong series:\n%s", strings.Join(wrong, "\n"))
	}
	// The runtime's and the process's own, for the load test.
	for _, k := range []string{"go_goroutines", "go_memstats_heap_alloc_bytes"} {
		if _, ok := got[k]; !ok {
			t.Errorf("%s missing", k)
		}
	}
}

// The handler serves the text format.
func TestHandlerServesTheTextFormat(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(New(testSources()).Handler())
	defer srv.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `drones{status="online"} 990`) {
		t.Fatalf("status %d, body:\n%s", resp.StatusCode, body)
	}
}
