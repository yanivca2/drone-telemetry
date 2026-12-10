package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/config"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/obs"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/stream"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/wstest"
)

func TestMain(m *testing.M) {
	testutil.RunAsHelperProcess(main)
	// With the integration tag, runTests first starts PostgreSQL.
	os.Exit(runTests(m))
}

// shippedRules is the rule file the stack ships with.
var shippedRules = filepath.Join("..", "..", "deploy", "alerts.yaml")

func testConfig() Config {
	cfg, err := loadConfig(config.FromMap(map[string]string{"HTTP_ADDR": "127.0.0.1:0", "PPROF_ADDR": "127.0.0.1:0", "ALERT_RULES_FILE": shippedRules, "SEED": "false"}))
	if err != nil {
		panic(err)
	}
	return cfg
}

// exampleBatch is a batch with one log and one frame, stamped now (the
// server drops items outside its clock window), and the log's timestamp.
func exampleBatch() (body, logTimestamp string) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	logTimestamp = now.Format("2006-01-02T15:04:05.000Z")
	return `{"v":1,"drone_id":"drn-0001","boot_id":"6f1c1f5e-0000-4000-8000-000000000001","batch_seq":0,"firmware_ver":"0.1.0","home_location":{"lat":52.3,"lon":4.8},
 "logs":[{"seq":0,"source":"kernel","level":"INFO","timestamp":"` + logTimestamp + `","message":"hello","location":{"lat":52.37,"lon":4.89},"firmware_ver":"0.1.0"}],
 "telemetry":[{"seq":0,"timestamp":"` + now.Add(time.Second).Format("2006-01-02T15:04:05.000Z") + `","location":{"lat":52.37,"lon":4.89},"battery_pct":99.5,"signal_dbm":-60,"motor_temp_c":20,"status":"IDLE"}]}`, logTimestamp
}

// The "Done when" check: a posted batch reaches a WebSocket client.
// discardSink drops the shards' rows.
type discardSink struct{}

func (discardSink) Telemetry(string, *fleet.Frame, time.Time)         {}
func (discardSink) Log(string, string, *contract.LogEntry, time.Time) {}
func (discardSink) Drone(shard.DroneRow)                              {}
func (discardSink) Alert(alerts.Change)                               {}

// testHandler wires the routes with shards that store nothing.
func testHandler(t *testing.T) (http.Handler, *stream.Broker) {
	t.Helper()
	cfg := testConfig()
	broker := stream.New(stream.Config{ClientBuffer: cfg.WSClientBuffer, AllowedOrigins: cfg.WSAllowedOrigins})
	shards := shard.New(shard.Config{Count: 2, Inbox: 8, StaleAfter: cfg.StaleAfter, Sink: discardSink{}, Publisher: broker})
	t.Cleanup(func() { _ = shards.Close(context.Background()) })
	handler, _ := newHandler(cfg, slog.New(slog.DiscardHandler), broker, shards, nil, apiDB{}, nil, alwaysReady)
	return handler, broker
}

// The dashboard API is served under /api/, with CORS for the dashboard.
func TestAPIRoutesAreServed(t *testing.T) {
	handler, _ := testHandler(t)
	for _, path := range []string{"/api/fleet/summary", "/api/drones", "/api/alert-rules", "/api/openapi.json"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Origin", "http://localhost:3000")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Fatalf("%s: %d %v", path, rec.Code, rec.Header())
		}
	}
}

func TestPostedBatchReachesWebSocketClients(t *testing.T) {
	handler, broker := testHandler(t)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	ws := wstest.Dial(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws")
	ws.Subscribe("l", stream.StreamLogs, nil)
	ws.Subscribe("t", stream.StreamTelemetry, map[string]string{"drone_id": "drn-0001"})
	testutil.Eventually(t, 2*time.Second, func() bool {
		return broker.Subscriptions(stream.StreamLogs) == 1 && broker.Subscriptions(stream.StreamTelemetry) == 1
	})

	body, logTimestamp := exampleBatch()
	resp, err := http.Post(srv.URL+"/v1/ingest", "application/json", strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("ingest answered %d, want 202", resp.StatusCode)
	}

	var logMsg, frameMsg struct {
		stream.Message
		Data map[string]any `json:"data"`
	}
	ws.ReadJSON(&logMsg)
	ws.ReadJSON(&frameMsg)
	if logMsg.Type != "event" || logMsg.Stream != "logs" || logMsg.Seq != 1 ||
		logMsg.Data["drone_id"] != "drn-0001" || logMsg.Data["message"] != "hello" || logMsg.Data["timestamp"] != logTimestamp {
		t.Fatalf("log message = %+v", logMsg)
	}
	if frameMsg.Stream != "telemetry" || frameMsg.Seq != 2 || frameMsg.Data["battery_pct"] != 99.5 {
		t.Fatalf("telemetry message = %+v", frameMsg)
	}
}

// frameBatch posts one batch of telemetry frames for drone, each given as
// seq and age (how long before now it was taken).
func frameBatch(t *testing.T, url, drone string, batchSeq int, frames ...[2]int) {
	t.Helper()
	now := time.Now().UTC()
	var items []string
	for _, f := range frames {
		ts := now.Add(-time.Duration(f[1]) * time.Second).Format("2006-01-02T15:04:05.000Z")
		items = append(items, fmt.Sprintf(`{"seq":%d,"timestamp":%q,"location":{"lat":52.3,"lon":4.8},"battery_pct":%d,"signal_dbm":-60,"motor_temp_c":20,"status":"FLYING"}`, f[0], ts, f[0]))
	}
	body := fmt.Sprintf(`{"v":1,"drone_id":%q,"boot_id":"6f1c1f5e-0000-4000-8000-000000000001","batch_seq":%d,"firmware_ver":"0.1.0","home_location":{"lat":52.3,"lon":4.8},"logs":[],"telemetry":[%s]}`,
		drone, batchSeq, strings.Join(items, ","))
	resp, err := http.Post(url+"/v1/ingest", "application/json", strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("ingest answered %d, want 202", resp.StatusCode)
	}
}

// The "Done when" check for the per-drone telemetry stream: a subscriber to
// one drone gets only that drone's accepted frames, each with its class: a
// late frame as history, a backlog frame as stale, a duplicate not at all.
func TestTelemetryStreamCarriesEveryAcceptedFrameWithItsClass(t *testing.T) {
	handler, broker := testHandler(t)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	ws := wstest.Dial(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws")
	ws.Subscribe("t", stream.StreamTelemetry, map[string]string{"drone_id": "drn-0001"})
	testutil.Eventually(t, 2*time.Second, func() bool { return broker.Subscriptions(stream.StreamTelemetry) == 1 })

	stale := int(testConfig().StaleAfter/time.Second) + 30
	frameBatch(t, srv.URL, "drn-0001", 0, [2]int{10, 5})               // current
	frameBatch(t, srv.URL, "drn-0002", 0, [2]int{10, 5})               // another drone
	frameBatch(t, srv.URL, "drn-0001", 1, [2]int{8, 7}, [2]int{10, 5}) // late, then a duplicate
	frameBatch(t, srv.URL, "drn-0001", 2, [2]int{11, stale})           // newer seq, but old: a backlog
	frameBatch(t, srv.URL, "drn-0001", 3, [2]int{12, 0})               // current again

	var got []string
	for range 4 {
		var m struct {
			stream.Message
			Data struct {
				DroneID string `json:"drone_id"`
				Seq     int    `json:"seq"`
				Class   string `json:"class"`
			} `json:"data"`
		}
		ws.ReadJSON(&m)
		if m.Type != "event" || m.Stream != "telemetry" || m.Data.DroneID != "drn-0001" {
			t.Fatalf("message = %+v", m)
		}
		got = append(got, fmt.Sprintf("%d %s", m.Data.Seq, m.Data.Class))
	}
	if want := "[10 current 8 history 11 stale 12 current]"; fmt.Sprint(got) != want {
		t.Fatalf("frames = %v, want %s", got, want)
	}
	ws.ExpectNoMessage(200 * time.Millisecond)
}

func TestHealthz(t *testing.T) {
	handler, _ := testHandler(t)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("healthz = %d %s", rec.Code, rec.Body)
	}
}

func TestLoadConfig(t *testing.T) {
	cfg, err := loadConfig(config.FromMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://fleet:fleet@postgres:5432/fleet?sslmode=disable" || cfg.HTTPAddr != ":8080" || cfg.IngestMaxBody != 1<<20 || cfg.IngestMaxInflated != 16<<20 || cfg.WSClientBuffer != 1024 ||
		cfg.ShutdownTimeout != 10*time.Second || cfg.StartupTimeout != 2*time.Minute || len(cfg.WSAllowedOrigins) != 2 ||
		cfg.IngestReadTimeout != 10*time.Second || cfg.IdleTimeout != time.Minute || cfg.DBMaxConns != 20 ||
		cfg.Writer.FlushInterval != 200*time.Millisecond || cfg.Writer.FlushRows != 5000 || cfg.Writer.QueueRows != 50000 ||
		cfg.Retention.Telemetry != 6*time.Hour || cfg.Retention.Logs != 2*time.Hour || cfg.Retention.Ahead != 3 ||
		cfg.PartitionUpkeep != 5*time.Minute || cfg.PartitionLock != 2*time.Second ||
		cfg.ShardCount != 32 || cfg.ShardInbox != 256 || cfg.StaleAfter != 30*time.Second || cfg.DedupKeys != 2048 ||
		cfg.DroneRowInterval != 5*time.Second || cfg.ClockSkewMax != 5*time.Minute ||
		cfg.ClockSkewLog != time.Hour || cfg.OfflineAfter != 10*time.Second || cfg.PresenceSweep != time.Second ||
		cfg.WSPingInterval != 15*time.Second || cfg.WSWriteTimeout != 10*time.Second || cfg.WSMaxSubs != 64 ||
		cfg.FleetDeltas != 250*time.Millisecond || cfg.FleetSummary != time.Second || cfg.APIPageSize != 100 || cfg.APIDBTimeout != 5*time.Second || cfg.WSLogRate != 200 || cfg.APILogLimitMax != 1000 ||
		cfg.AlertRulesFile != "/config/alerts.yaml" || cfg.AlertPublish != 5*time.Second ||
		cfg.CommandTimeout != 30*time.Second || cfg.CommandPollWait != 25*time.Second || cfg.CommandPollMax != time.Minute ||
		cfg.CommandSweep != time.Second ||
		cfg.RollupInterval != time.Minute || cfg.RollupWindow != 3*time.Minute || cfg.RollupRetention != 7*24*time.Hour ||
		cfg.EventRetention != 30*24*time.Hour || cfg.EventInterval != 24*time.Hour ||
		cfg.HealthInterval != 2*time.Second || cfg.WriteLagMax != 10*time.Second || cfg.PprofAddr != ":6060" ||
		!cfg.Seed || cfg.SimSeed != 42 || cfg.DroneCount != 1000 || cfg.DroneIDOffset != 0 || cfg.KernelLogRate != 1 ||
		strings.Join(cfg.WarningAtStart, ",") != "drn-0007,drn-0013,drn-0021" {
		t.Fatalf("defaults = %+v", cfg)
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"WS_CLIENT_BUFFER": "0", "SHUTDOWN_TIMEOUT": "soon"})); err == nil {
		t.Fatal("bad values accepted")
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"PARTITION_UPKEEP_INTERVAL": "1h"})); err == nil ||
		!strings.Contains(err.Error(), "less than 1h") {
		t.Fatalf("an hourly upkeep interval: err = %v, want it refused", err)
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"COMMAND_POLL_WAIT": "61s"})); err == nil ||
		!strings.Contains(err.Error(), "COMMAND_POLL_MAX_WAIT") {
		t.Fatalf("a default wait past the longest: err = %v, want it refused", err)
	}
	// Every minute is recomputed at least once after it ends.
	if _, err = loadConfig(config.FromMap(map[string]string{"ROLLUP_INTERVAL": "2m", "ROLLUP_WINDOW": "2m59s"})); err == nil ||
		!strings.Contains(err.Error(), "ROLLUP_WINDOW") {
		t.Fatalf("a rollup window shorter than the interval plus a minute: err = %v, want it refused", err)
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"ROLLUP_INTERVAL": "2m", "ROLLUP_WINDOW": "3m"})); err != nil {
		t.Fatalf("a rollup window of exactly the interval plus a minute: %v", err)
	}
	// An item ingest takes must fit before the last hour made ahead.
	if _, err = loadConfig(config.FromMap(map[string]string{"PARTITIONS_AHEAD": "1"})); err == nil ||
		!strings.Contains(err.Error(), "CLOCK_SKEW_MAX") {
		t.Fatalf("a clock window past the partitions ahead: err = %v, want it refused", err)
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"PARTITIONS_AHEAD": "2", "CLOCK_SKEW_MAX": "1h"})); err != nil {
		t.Fatalf("CLOCK_SKEW_MAX of exactly the hours ahead: %v", err)
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"KERNEL_LOG_RATE": "fast"})); err == nil ||
		!strings.Contains(err.Error(), "KERNEL_LOG_RATE") {
		t.Fatalf("a bad kernel log rate: err = %v, want it refused", err)
	}
	cfg, err = loadConfig(config.FromMap(map[string]string{"INGEST_MAX_BODY_BYTES": "2MB", "INGEST_MAX_DECOMPRESSED_BYTES": "32MB"}))
	if err != nil || cfg.IngestMaxBody != 2<<20 || cfg.IngestMaxInflated != 32<<20 {
		t.Fatalf("ingest limits: %+v, %v", cfg, err)
	}
}

// An invalid rule file stops the server at startup, with a message naming
// the file, the rule and the problem.
func TestRunFailsOnInvalidAlertRules(t *testing.T) {
	cfg := testConfig()
	cfg.AlertRulesFile = filepath.Join(t.TempDir(), "alerts.yaml")
	if err := os.WriteFile(cfg.AlertRulesFile, []byte("rules:\n  - {id: hot, metric: motor_temp_c, breach: \"> 85\", clear: \">= 90\", severity: CRITICAL}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(t.Context(), slog.New(slog.DiscardHandler), cfg)
	if err == nil || !strings.Contains(err.Error(), "alert rules "+cfg.AlertRulesFile+": rule 1 (hot): clear \">= 90\": must point the other way") {
		t.Fatalf("run = %v, want the rule file refused", err)
	}
	cfg.AlertRulesFile = filepath.Join(t.TempDir(), "missing.yaml")
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), "alert rules: open") {
		t.Fatalf("run = %v, want a missing rule file refused", err)
	}
}

func TestRunFailsOnABadDatabaseURL(t *testing.T) {
	cfg := testConfig()
	cfg.DatabaseURL = "postgres://host:notaport/db"
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), "parse database URL") {
		t.Fatalf("run = %v, want a parse error", err)
	}
}

func TestRunFailsWhenTheDatabaseIsUnreachable(t *testing.T) {
	cfg := testConfig()
	cfg.DatabaseURL = "postgres://u:p@127.0.0.1:1/db?sslmode=disable"
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), "connect to database") {
		t.Fatalf("run = %v, want a database connect error", err)
	}
}

// A database that accepts connections but never answers must not hold the
// server in start-up for good (unhealthy to Compose, but never restarted):
// STARTUP_TIMEOUT bounds the whole start-up.
func TestRunFailsWhenStartUpExceedsItsTimeout(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	go func() { // accept every connection and hold it, answering nothing
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	cfg := testConfig()
	cfg.DatabaseURL = "postgres://u:p@" + ln.Addr().String() + "/db?sslmode=disable"
	cfg.StartupTimeout = 200 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- run(t.Context(), slog.New(slog.DiscardHandler), cfg) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "STARTUP_TIMEOUT") {
			t.Fatalf("run = %v, want the start-up timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not give up on a database that never answers")
	}
}

// knownDrones hands the shards each stored drone with its latest frame and
// the boots it had left, its open alerts, and whether it starts Offline.
func TestKnownDrones(t *testing.T) {
	a := alerts.Alert{ID: "6f1c1f5e-0000-4000-8000-0000000000a1", DroneID: "drn-0001", Rule: "low_battery"}
	latest := &store.LatestState{BootID: "b", TelemetryFrame: contract.TelemetryFrame{Seq: 3}, OldBoots: []string{"a"}}
	got := knownDrones([]store.StoredDrone{
		{DroneID: "drn-0001", FirmwareVer: "1.0", Latest: latest},
		{DroneID: "drn-0002", FirmwareVer: "0.9"},
	}, map[string][]alerts.Alert{"drn-0001": {a}}, map[string]bool{"drn-0002": true})
	if len(got) != 2 || got[0].Offline || !got[1].Offline || got[0].Latest == nil || got[0].Latest.BootID != "b" || got[0].Latest.Seq != 3 ||
		fmt.Sprint(got[0].OldBoots) != "[a]" || len(got[0].OpenAlerts) != 1 || got[1].Latest != nil || got[1].OldBoots != nil {
		t.Fatalf("known = %+v", got)
	}
}

// alwaysReady is a /readyz that is always ready.
var alwaysReady = obs.NewHealth(obs.HealthConfig{Ready: func() bool { return true }})

// /readyz answers 200 only while the server is ready and its writes go
// through, and lets the dashboard's origin read it.
func TestReadyz(t *testing.T) {
	cfg := testConfig()
	broker := stream.New(stream.Config{ClientBuffer: cfg.WSClientBuffer})
	shards := shard.New(shard.Config{Count: 1, Inbox: 1, Sink: discardSink{}, Publisher: broker})
	t.Cleanup(func() { _ = shards.Close(context.Background()) })
	var ready, failing atomic.Bool
	health := obs.NewHealth(obs.HealthConfig{Ready: ready.Load, Checks: []obs.Check{{Reason: ReasonWritesFailing, Failed: failing.Load}}})
	handler, _ := newHandler(cfg, slog.New(slog.DiscardHandler), broker, shards, nil, apiDB{}, nil, health)
	get := func() (int, string, http.Header) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
		req.Header.Set("Origin", "http://localhost:3000")
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), rec.Header()
	}
	if code, body, _ := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, `"not ready"`) {
		t.Fatalf("not ready: %d %s", code, body)
	}
	ready.Store(true)
	code, body, h := get()
	if code != http.StatusOK || !strings.Contains(body, `"ready"`) || h.Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Fatalf("ready: %d %s %v", code, body, h)
	}
	failing.Store(true)
	if code, body, _ := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, `"degraded"`) || !strings.Contains(body, ReasonWritesFailing) {
		t.Fatalf("degraded: %d %s", code, body)
	}
}

// Right after an acknowledge answers, the alert feed and the summary's
// counts agree on it.
func TestAcknowledgeAgreesWithTheFeedAndTheSummary(t *testing.T) {
	cfg := testConfig()
	broker := stream.New(stream.Config{ClientBuffer: cfg.WSClientBuffer})
	open := func(id, drone, rule string) alerts.Alert {
		return alerts.Alert{ID: id, DroneID: drone, Rule: rule, Severity: alerts.SeverityWarn, Status: alerts.StatusActive,
			OpenedAt: time.Now().Add(-time.Minute), FirstValue: 1, LastValue: 1, PeakValue: 1, BreachCount: 1, LastBreachAt: time.Now()}
	}
	shards := shard.New(shard.Config{Count: 4, Inbox: 8, Sink: discardSink{}, Publisher: broker, Known: []shard.KnownDrone{
		{DroneID: "drn-0001", OpenAlerts: []alerts.Alert{open("6f1c1f5e-0000-4000-8000-0000000000a1", "drn-0001", "low_battery")}},
		{DroneID: "drn-0002", OpenAlerts: []alerts.Alert{open("6f1c1f5e-0000-4000-8000-0000000000a2", "drn-0002", "weak_signal")}},
	}})
	t.Cleanup(func() { _ = shards.Close(context.Background()) })
	handler, _ := newHandler(cfg, slog.New(slog.DiscardHandler), broker, shards, nil, apiDB{}, nil, alwaysReady)
	do := func(method, path string, v any) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), v) != nil {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}
	var acked shard.AlertState
	do(http.MethodPost, "/api/alerts/6f1c1f5e-0000-4000-8000-0000000000a2/ack", &acked)
	var feed struct{ Alerts []shard.AlertState }
	do(http.MethodGet, "/api/alerts", &feed)
	var sum shard.FleetSummary
	do(http.MethodGet, "/api/fleet/summary", &sum)
	unacked := 0
	for _, a := range feed.Alerts {
		if a.Status == alerts.StatusActive {
			unacked++
		}
	}
	if acked.Status != alerts.StatusAcknowledged || len(feed.Alerts) != 2 || sum.OpenAlerts != 2 || sum.UnacknowledgedAlerts != 1 || unacked != 1 {
		t.Fatalf("acked %+v, feed %+v, summary %+v", acked, feed.Alerts, sum)
	}
}

// heldSink holds the shard worker in its first log write until released.
type heldSink struct {
	discardSink
	held chan struct{}
}

func (s heldSink) Log(string, string, *contract.LogEntry, time.Time) { <-s.held }

// /readyz degrades when the writer's oldest row has waited longer than
// DB_WRITE_LAG_MAX, and when a shard worker is on one message longer than
// HEALTH_CHECK_INTERVAL; neither holds on an idle server.
func TestReadyChecks(t *testing.T) {
	cfg := testConfig()
	cfg.WriteLagMax, cfg.HealthInterval = 10*time.Second, 20*time.Millisecond
	now := time.Now()
	writer := store.NewWriter(nil, store.WriterConfig{FlushInterval: time.Hour, FlushRows: 10, QueueRows: 10, Clock: testutil.NewFakeClock(now)})
	sink := heldSink{held: make(chan struct{})}
	shards := shard.New(shard.Config{Count: 1, Inbox: 4, StaleAfter: cfg.StaleAfter, Sink: sink, Publisher: stream.New(stream.Config{})})
	t.Cleanup(func() { _ = shards.Close(context.Background()) })
	failed := func() []string {
		var out []string
		for _, c := range readyChecks(cfg, writer, shards) {
			if c.Failed() {
				out = append(out, c.Reason)
			}
		}
		return out
	}
	if got := failed(); len(got) != 0 {
		t.Fatalf("idle server fails %v", got)
	}

	row := store.TelemetryRow{DroneID: "drn-0001", BootID: "6f1c1f5e-0000-4000-8000-000000000001", ReceivedAt: now.Add(-11 * time.Second),
		TelemetryFrame: contract.TelemetryFrame{Timestamp: contract.NewTimestamp(now), Status: contract.StatusIdle}}
	writer.AddTelemetry(row)
	body, _ := exampleBatch()
	b, err := contract.DecodeBatch([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := shards.Route(&b); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Join(failed(), ",") == ReasonWritesLagging+","+ReasonShardsStalled
	})
	close(sink.held)
	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Join(failed(), ",") == ReasonWritesLagging })
}
