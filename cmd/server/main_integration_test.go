//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"drone-telemetry/internal/seed/gen"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/pgtest"
	"drone-telemetry/internal/testutil/wstest"
)

func runTests(m *testing.M) int { return pgtest.Run(m) }

// startTimeout covers migrating a fresh database before "ready", with room
// for a busy machine running every package's tests at once.
const startTimeout = 10 * time.Second

// dbConfig is testConfig with a fresh, empty database.
func dbConfig(t *testing.T) Config {
	t.Helper()
	cfg := testConfig()
	cfg.DatabaseURL = pgtest.NewDatabase(t)
	return cfg
}

// The schema is migrated at startup (E5.1): run creates the tables before it serves.
func TestRunMigratesTheDatabase(t *testing.T) {
	cfg := dbConfig(t)
	ctx, cancel := context.WithCancel(t.Context())
	var logs testutil.SyncBuffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), cfg) }()
	testutil.Eventually(t, startTimeout, func() bool { return strings.Contains(logs.String(), `"msg":"ready"`) })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run = %v", err)
	}

	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var tables int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM pg_tables WHERE schemaname = 'public'
		AND tablename IN ('drones', 'telemetry', 'telemetry_1m', 'logs', 'alerts', 'commands')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 6 {
		t.Fatalf("tables after startup = %d, want 6", tables)
	}
	// Partitions for the current hour are made at startup.
	hour := time.Now().UTC().Format("2006010215")
	var current bool
	if err := conn.QueryRow(t.Context(), `SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL`,
		"telemetry_p"+hour, "logs_p"+hour).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if !current {
		t.Fatal("no partitions for the current hour after startup")
	}
}

func TestRunServesAndShutsDownClosingWebSockets(t *testing.T) {
	var logs testutil.SyncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	cfg := dbConfig(t)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), cfg) }()

	var addr string
	testutil.Eventually(t, startTimeout, func() bool {
		for line := range strings.SplitSeq(logs.String(), "\n") {
			var entry struct{ Msg, Addr string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "ready" {
				addr = entry.Addr
				return true
			}
		}
		return false
	})

	ws := wstest.Dial(t, "ws://"+addr+"/ws")
	ws.Subscribe("l", "logs", nil)
	// The server applies the subscription after Dial returns, so keep
	// posting until one batch reaches it.
	stopPosting := make(chan struct{})
	batch, _ := exampleBatch()
	go func() {
		for {
			select {
			case <-stopPosting:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if resp, err := http.Post("http://"+addr+"/v1/ingest", "application/json", bytes.NewBufferString(batch)); err == nil { //nolint:noctx // test
				_ = resp.Body.Close()
			}
		}
	}()
	ws.Read()
	close(stopPosting)

	cancel()
	if code := ws.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("close code = %v, want 1001 going away", code)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	if !strings.Contains(logs.String(), `"msg":"shutting down"`) {
		t.Errorf("log does not record the shutdown:\n%s", logs.String())
	}
}

func TestRunFailsWhenTheAddressIsTaken(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cfg := dbConfig(t)
	cfg.HTTPAddr = ln.Addr().String()
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil {
		t.Fatal("run succeeded on a taken address")
	}
	// The debug port too.
	cfg.HTTPAddr, cfg.PprofAddr = "127.0.0.1:0", ln.Addr().String()
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), cfg.PprofAddr) {
		t.Fatalf("run on a taken debug address = %v", err)
	}
}

// pprof is served on the debug port only, and not at all without one.
func TestPprofListensOnTheDebugPortOnly(t *testing.T) {
	addr, logs, _ := startLogged(t, dbConfig(t))
	m := regexp.MustCompile(`"msg":"pprof listening","addr":"([^"]+)"`).FindStringSubmatch(logs.String())
	if m == nil {
		t.Fatalf("no pprof address logged:\n%s", logs.String())
	}
	status := func(url string) int {
		resp, err := http.Get(url) //nolint:noctx // a test against a local server
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := status("http://" + m[1] + "/debug/pprof/goroutine?debug=1"); got != http.StatusOK {
		t.Fatalf("debug port = %d", got)
	}
	if got := status(addr + "/debug/pprof/"); got != http.StatusNotFound {
		t.Fatalf("public port /debug/pprof/ = %d, want 404", got)
	}

	cfg := dbConfig(t)
	cfg.PprofAddr = ""
	_, logs, _ = startLogged(t, cfg)
	if strings.Contains(logs.String(), "pprof listening") {
		t.Fatal("pprof listening without PPROF_ADDR")
	}
}

func TestMainExitsCleanlyOnSIGTERM(t *testing.T) {
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("PPROF_ADDR", "127.0.0.1:0")
	t.Setenv("ALERT_RULES_FILE", shippedRules)
	t.Setenv("SEED", "false")
	t.Setenv("DATABASE_URL", pgtest.NewDatabase(t))
	out := testutil.RunUntilSIGTERM(t, "TestMainExitsCleanlyOnSIGTERM", `"msg":"ready"`, startTimeout)
	for _, want := range []string{`"service":"server"`, `"msg":"database schema up to date"`, `"msg":"shutting down"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}

func TestRunFailsWhenPartitionsCannotBeMade(t *testing.T) {
	cfg := dbConfig(t)
	if err := store.MigrateUp(t.Context(), cfg.DatabaseURL); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	// A partition under another name already holds the current hour.
	hour := time.Now().UTC().Truncate(time.Hour)
	if _, err := conn.Exec(t.Context(), fmt.Sprintf(`CREATE TABLE logs_other PARTITION OF logs FOR VALUES FROM ('%s') TO ('%s')`,
		hour.Format(time.RFC3339), hour.Add(time.Hour).Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), "partitions of logs") {
		t.Fatalf("run = %v, want a partition error", err)
	}
}

// startLogged runs the server on cfg until the test ends or stop is
// called, and returns its address once it is ready, its logs, and stop.
// Unlike startStoppable it shows the logs and allows for a seed.
func startLogged(t *testing.T, cfg Config) (addr string, logs *testutil.SyncBuffer, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	logs = &testutil.SyncBuffer{}
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(logs, nil)), cfg) }()
	testutil.Eventually(t, 4*startTimeout, func() bool { return strings.Contains(logs.String(), `"msg":"ready"`) })
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			if err := <-done; err != nil {
				t.Errorf("run = %v", err)
			}
		}
	}
	t.Cleanup(stop)
	m := regexp.MustCompile(`"msg":"ready","addr":"([^"]+)"`).FindStringSubmatch(logs.String())
	return "http://" + m[1], logs, stop
}

// getJSON GETs url and decodes its JSON answer into v.
func getJSON(t *testing.T, url string, v any) int {
	t.Helper()
	resp, err := http.Get(url) //nolint:noctx // a test against a local server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("%s: %v: %s", url, err, body)
	}
	return resp.StatusCode
}

// With SEED on, the first start loads the demo data before the drones are
// loaded, so the seeded ones are known at once: the Warning drones with
// their open alerts, and the Offline drones, which start Offline (on this
// start only). The simulator can ask where the seeded history starts. A
// later start seeds nothing and marks every drone Unknown, as any restart.
func TestRunSeedsAnEmptyDatabase(t *testing.T) {
	cfg := dbConfig(t)
	cfg.Seed, cfg.DroneCount = true, 21
	// A short history: the test checks the start-up wiring, not the seed's
	// content (internal/seed tests it; the seed drill runs the demo's), and
	// the full 24 h under the race detector outlasts the start-up limit on
	// a busy CI runner.
	cfg.seedShape = gen.Config{History: time.Hour, Recent: 5 * time.Minute, OfflineFor: 20 * time.Minute, Episodes: 10}
	addr, logs, stop := startLogged(t, cfg)
	var info map[string]any
	if status := getJSON(t, addr+"/v1/seed", &info); status != http.StatusOK || info["epoch"] == nil {
		t.Errorf("GET /v1/seed: %d %v", status, info)
	}
	var sum struct{ Total, Offline, Unknown int }
	if getJSON(t, addr+"/api/fleet/summary", &sum); sum.Total != 31 || sum.Offline != 10 || sum.Unknown != 21 {
		t.Errorf("summary after seeding = %+v, want 10 Offline at once", sum)
	}
	stop()
	for _, want := range []string{`"msg":"seed: loaded"`, `"drones":31`, `"msg":"drones loaded","drones":31,"open_alerts":6`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %s:\n%s", want, logs.String())
		}
	}

	addr, logs, _ = startLogged(t, cfg)
	if getJSON(t, addr+"/api/fleet/summary", &sum); sum.Total != 31 || sum.Offline != 0 || sum.Unknown != 31 {
		t.Errorf("summary after a restart = %+v, want every drone Unknown", sum)
	}
	if !strings.Contains(logs.String(), "seed: skipped") {
		t.Errorf("the restart seeded again:\n%s", logs.String())
	}
}

// A seed that cannot be made stops the server at startup.
func TestRunFailsOnABadSeed(t *testing.T) {
	cfg := dbConfig(t)
	cfg.Seed, cfg.DroneCount = true, 9001
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), "drone count 9001 from offset 0") {
		t.Fatalf("run = %v, want a seed error", err)
	}
}
