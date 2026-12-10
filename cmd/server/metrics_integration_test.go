//go:build integration

package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// metricNames are the design's metrics (central server design,
// "Configuration and observability"), and the runtime's the load test reads.
var metricNames = []string{
	"ingest_batches_total", "ingest_items_total", "ingest_clock_skew_items_total",
	"shard_inbox_depth", "shard_process_seconds",
	"db_write_lag_seconds", "db_rows_shed_total", "db_rows_out_of_range_total",
	"drones", "alerts_open", "alert_transitions_total",
	"commands_total", "command_late_results_total",
	"ws_clients", "ws_skipped_total", "ws_resyncs_total",
	"agent_logs_dropped_total",
	"go_goroutines", "go_memstats_heap_alloc_bytes", "process_resident_memory_bytes",
}

// After a batch, /metrics lists every metric the design names, with the
// batch counted.
func TestMetricsListsEveryDesignMetric(t *testing.T) {
	addr := startRun(t, dbConfig(t))
	b := loadBatch("drn-0001", "6f1c1f5e-0000-4000-8000-00000000a001", 0, "1.0.0", contract.Location{Lat: 52.37, Lon: 4.89}, 0, 3)
	b.Dropped = map[string]int64{contract.LevelDebug: 4}
	if code := postBatch(http.DefaultClient, addr, b); code != http.StatusAccepted {
		t.Fatalf("ingest = %d", code)
	}
	var body string
	testutil.Eventually(t, startTimeout, func() bool {
		resp, err := http.Get("http://" + addr + "/metrics") //nolint:noctx // a test against a local server
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		body = string(raw)
		return resp.StatusCode == http.StatusOK &&
			strings.Contains(body, `ingest_items_total{kind="telemetry",result="accepted"} 3`) &&
			strings.Contains(body, `agent_logs_dropped_total{level="DEBUG"} 4`)
	})
	for _, name := range metricNames {
		if !strings.Contains(body, "\n# TYPE "+name+" ") {
			t.Errorf("%s missing", name)
		}
	}
}
