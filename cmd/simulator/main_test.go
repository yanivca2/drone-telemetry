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
	"slices"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/config"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/kerneltest"
)

func TestMain(m *testing.M) {
	testutil.RunAsHelperProcess(main)
	os.Exit(m.Run())
}

func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "simcmd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// --scenario runs every drone in one scenario; anything else is refused.
func TestParseFlags(t *testing.T) {
	var cfg Config
	if err := parseFlags(&cfg, []string{"--scenario=anomalous"}); err != nil || cfg.Scenario != "anomalous" {
		t.Fatalf("%v %q", err, cfg.Scenario)
	}
	if err := parseFlags(&cfg, nil); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--scenario=chaotic"}, {"--speed=fast"}, {"extra"}} {
		if err := parseFlags(&Config{}, args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	cfg, err := loadConfig(config.FromMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerURL != "http://server:8080" || cfg.TelemetryInterval != time.Second || cfg.IngestTimeout != 10*time.Second ||
		cfg.SocketDir != "/tmp/kernel" || cfg.RestartDelay != time.Second ||
		cfg.StopTimeout != 5*time.Second || cfg.ReconnectMin != 100*time.Millisecond || cfg.ReconnectMax != 5*time.Second ||
		cfg.LogLevel != "info" || cfg.SimSeed != 42 || cfg.DroneCount != 1000 || cfg.DroneIDOffset != 0 ||
		cfg.CKernelDrones != nil || cfg.KernelLogRate != 1 || cfg.ControlAddr != ":9090" ||
		cfg.RingHigh != 50000 || cfg.RingLow != 10000 || cfg.RingTelemetry != 600 || cfg.RingLowDebugPct != 80 ||
		cfg.BatchMaxItems != 500 || cfg.BatchMaxBytes != 256<<10 || cfg.BatchMaxWait != time.Second ||
		cfg.RetryBackoffBase != 250*time.Millisecond || cfg.RetryBackoffMax != 30*time.Second ||
		cfg.CommandPollWait != 25*time.Second || cfg.CommandDedupIDs != 1000 || cfg.CommandDedupTTL != 10*time.Minute || cfg.CommandOutboxSize != 1000 || strings.Join(cfg.WarningAtStart, ",") != "drn-0007,drn-0013,drn-0021" ||
		fmt.Sprint(cfg.FleetMix) != "[{nominal 85} {anomalous 10} {flaky 5}]" || cfg.Scenario != "" {
		t.Fatalf("defaults = %+v", cfg)
	}
	if _, err := loadConfig(config.FromMap(map[string]string{"FLEET_MIX": "nominal=90"})); err == nil || !strings.Contains(err.Error(), "FLEET_MIX") {
		t.Fatalf("a bad FLEET_MIX: %v", err)
	}
	if cfg, err := loadConfig(config.FromMap(map[string]string{"SIM_SEED": "7"})); err != nil || cfg.SimSeed != 7 {
		t.Fatalf("SIM_SEED=7: %+v, %v", cfg, err)
	}
	if cfg, err := loadConfig(config.FromMap(map[string]string{"DRONE_COUNT": "5", "DRONE_ID_OFFSET": "100"})); err != nil ||
		cfg.DroneCount != 5 || cfg.DroneIDOffset != 100 {
		t.Fatalf("DRONE_COUNT=5, DRONE_ID_OFFSET=100: %+v, %v", cfg, err)
	}
	if cfg, err := loadConfig(config.FromMap(map[string]string{"C_KERNEL_DRONES": "5", "KERNEL_LOG_RATE": "20/s"})); err != nil ||
		cfg.CKernelDrones == nil || *cfg.CKernelDrones != 5 || cfg.KernelLogRate != 20 {
		t.Fatalf("C_KERNEL_DRONES=5, KERNEL_LOG_RATE=20/s: %+v, %v", cfg, err)
	}
	if cfg, err := loadConfig(config.FromMap(map[string]string{"RING_HIGH": "5", "RING_LOW": "6", "RING_TELEMETRY": "7", "RING_LOW_DEBUG_PCT": "100"})); err != nil ||
		cfg.RingHigh != 5 || cfg.RingLow != 6 || cfg.RingTelemetry != 7 || cfg.RingLowDebugPct != 100 {
		t.Fatalf("ring settings: %+v, %v", cfg, err)
	}
	if cfg, err := loadConfig(config.FromMap(map[string]string{"BATCH_MAX_ITEMS": "50", "BATCH_MAX_BYTES": "64KB", "BATCH_MAX_WAIT": "2s"})); err != nil ||
		cfg.BatchMaxItems != 50 || cfg.BatchMaxBytes != 64<<10 || cfg.BatchMaxWait != 2*time.Second {
		t.Fatalf("batch settings: %+v, %v", cfg, err)
	}
	for name, value := range map[string]string{
		"DRONE_COUNT": "0", "DRONE_ID_OFFSET": "-1", "C_KERNEL_DRONES": "some", "KERNEL_LOG_RATE": "5/min",
		"RING_HIGH": "0", "RING_LOW": "0", "RING_TELEMETRY": "0", "RING_LOW_DEBUG_PCT": "101",
		"BATCH_MAX_ITEMS": "0", "BATCH_MAX_BYTES": "1GB", "BATCH_MAX_WAIT": "0s",
	} {
		if _, err := loadConfig(config.FromMap(map[string]string{name: value})); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s=%s: %v", name, value, err)
		}
	}
	for _, bad := range []string{"-1", "x"} {
		if _, err := loadConfig(config.FromMap(map[string]string{"SIM_SEED": bad})); err == nil || !strings.Contains(err.Error(), "SIM_SEED") {
			t.Fatalf("SIM_SEED=%s: %v", bad, err)
		}
	}
	if _, err := loadConfig(config.FromMap(map[string]string{"TELEMETRY_INTERVAL": "0s"})); err == nil {
		t.Fatal("bad interval accepted")
	}
	if _, err := loadConfig(config.FromMap(map[string]string{"RETRY_BACKOFF_BASE": "1m", "RETRY_BACKOFF_MAX": "30s"})); err == nil ||
		!strings.Contains(err.Error(), "RETRY_BACKOFF_BASE") {
		t.Fatalf("retry base above max: %v", err)
	}
	if _, err := loadConfig(config.FromMap(map[string]string{"KERNEL_RECONNECT_MIN": "10s", "KERNEL_RECONNECT_MAX": "2s"})); err == nil ||
		!strings.Contains(err.Error(), "KERNEL_RECONNECT_MIN") {
		t.Fatalf("min above max: %v", err)
	}
}

func TestGeneratorCommandDefaultsToTodaysMockgenCommand(t *testing.T) {
	const sock = "/tmp/kernel/drn-0001.sock"
	for env, want := range map[string][]string{
		"":                            {"mockgen", "--rate", "1", sock},
		"MOCKGEN_PATH=/opt/my gen/mg": {"/opt/my gen/mg", "--rate", "1", sock}, // a path with a space stays one argument
	} {
		vars := map[string]string{}
		if k, v, ok := strings.Cut(env, "="); ok {
			vars[k] = v
		}
		cfg, err := loadConfig(config.FromMap(vars))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.GeneratorCmd.For(sock, cfg.KernelLogRate); !slices.Equal(got, want) {
			t.Errorf("%q: command %q, want %q", env, got, want)
		}
	}
}

func TestGeneratorCommandFromKernelGenCmd(t *testing.T) {
	cfg, err := loadConfig(config.FromMap(map[string]string{
		"KERNEL_GEN_CMD": "/usr/bin/othergen --socket {socket} --quiet", "MOCKGEN_PATH": "ignored",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, sock := range []string{"/tmp/kernel/drn-0001.sock", "/tmp/kernel/drn-0042.sock"} {
		want := []string{"/usr/bin/othergen", "--socket", sock, "--quiet"}
		if got := cfg.GeneratorCmd.For(sock, 5); !slices.Equal(got, want) {
			t.Errorf("command %q, want %q", got, want)
		}
	}
	if _, err := loadConfig(config.FromMap(map[string]string{"KERNEL_GEN_CMD": "/usr/bin/othergen --quiet"})); err == nil ||
		!strings.Contains(err.Error(), "KERNEL_GEN_CMD") || !strings.Contains(err.Error(), "{socket}") {
		t.Fatalf("template without {socket}: %v", err)
	}
}

func TestMainRejectsAGeneratorCommandWithoutTheSocket(t *testing.T) {
	out, code := testutil.RunHelperProcess(t, "TestMainRejectsAGeneratorCommandWithoutTheSocket", "KERNEL_GEN_CMD=mockgen --quiet")
	if code != 2 || !strings.Contains(out, "KERNEL_GEN_CMD") || !strings.Contains(out, "{socket}") {
		t.Fatalf("exit %d, want 2 with an error naming KERNEL_GEN_CMD and {socket}:\n%s", code, out)
	}
}

func TestRunLogsReadyAndReturnsWhenCanceled(t *testing.T) {
	var buf testutil.SyncBuffer
	cfg, _ := loadConfig(config.FromMap(map[string]string{
		"SERVER_URL": "http://127.0.0.1:1", "DRONE_COUNT": "2", "CONTROL_ADDR": "127.0.0.1:0", "KERNEL_SOCKET_DIR": shortDir(t),
		"MOCKGEN_PATH": kerneltest.BuildMockgen(t), // ready means the agent reached the generator
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&buf, nil)), cfg) }()

	testutil.Eventually(t, 2*time.Second, func() bool { return strings.Contains(buf.String(), `"msg":"ready"`) })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	for _, want := range []string{`"msg":"shutting down"`, `"drones":2`, `"first":"drn-0001"`, `"last":"drn-0002"`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log lacks %s:\n%s", want, buf.String())
		}
	}
}

func TestRunReportsAFailedStart(t *testing.T) {
	var buf testutil.SyncBuffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	cfg, _ := loadConfig(config.FromMap(map[string]string{"SERVER_URL": "not a url", "DRONE_COUNT": "2", "CONTROL_ADDR": "127.0.0.1:0", "MOCKGEN_PATH": "true"}))
	if err := run(t.Context(), logger, cfg); err == nil {
		t.Fatal("run succeeded with a bad server URL")
	}
	if strings.Contains(buf.String(), `"msg":"ready"`) {
		t.Fatal(`logged "ready" for a simulator that failed to start`)
	}
}

func TestRunFailsWhenTheGeneratorIsMissing(t *testing.T) {
	cfg, _ := loadConfig(config.FromMap(map[string]string{"MOCKGEN_PATH": filepath.Join(t.TempDir(), "missing")}))
	err := run(t.Context(), slog.New(slog.DiscardHandler), cfg)
	if err == nil || !strings.Contains(err.Error(), "MOCKGEN_PATH") {
		t.Fatalf("run = %v, want an error naming MOCKGEN_PATH", err)
	}
	cfg, _ = loadConfig(config.FromMap(map[string]string{"KERNEL_GEN_CMD": "no-such-generator-x {socket}", "MOCKGEN_PATH": "mockgen"}))
	err = run(t.Context(), slog.New(slog.DiscardHandler), cfg)
	if err == nil || !strings.Contains(err.Error(), "KERNEL_GEN_CMD") || strings.Contains(err.Error(), "MOCKGEN_PATH") {
		t.Fatalf("run = %v, want an error naming KERNEL_GEN_CMD only", err)
	}
}

func TestMainExitsCleanlyOnSIGTERM(t *testing.T) {
	t.Setenv("SERVER_URL", "http://127.0.0.1:1")
	t.Setenv("CONTROL_ADDR", "127.0.0.1:0")
	t.Setenv("DRONE_COUNT", "1")
	t.Setenv("KERNEL_SOCKET_DIR", shortDir(t))
	t.Setenv("MOCKGEN_PATH", kerneltest.BuildMockgen(t))
	out := testutil.RunUntilSIGTERM(t, "TestMainExitsCleanlyOnSIGTERM", `"msg":"ready"`, 5*time.Second)
	for _, want := range []string{`"service":"simulator"`, `"msg":"shutting down"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}

func TestReadyFileExistsOnlyWhileReady(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	if err := os.WriteFile(ready, nil, 0o600); err != nil { // a stale file from an earlier run
		t.Fatal(err)
	}
	cfg, _ := loadConfig(config.FromMap(map[string]string{
		"SERVER_URL": "http://127.0.0.1:1", "DRONE_COUNT": "2", "CONTROL_ADDR": "127.0.0.1:0", "KERNEL_SOCKET_DIR": shortDir(t), "MOCKGEN_PATH": kerneltest.BuildMockgen(t), "READY_FILE": ready,
	}))
	var logs testutil.SyncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), cfg) }()

	testutil.Eventually(t, 2*time.Second, func() bool { return strings.Contains(logs.String(), `"msg":"ready"`) })
	if _, err := os.Stat(ready); err != nil {
		t.Fatalf("ready file missing while ready: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ready); !os.IsNotExist(err) {
		t.Fatalf("ready file left after stopping: %v", err)
	}
}

func TestReadyFileThatCannotBeWrittenIsLogged(t *testing.T) {
	cfg, _ := loadConfig(config.FromMap(map[string]string{
		"SERVER_URL": "http://127.0.0.1:1", "DRONE_COUNT": "2", "CONTROL_ADDR": "127.0.0.1:0", "KERNEL_SOCKET_DIR": shortDir(t), "MOCKGEN_PATH": kerneltest.BuildMockgen(t),
		"READY_FILE": filepath.Join(t.TempDir(), "missing-dir", "ready"),
	}))
	var logs testutil.SyncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), cfg) }()
	testutil.Eventually(t, 2*time.Second, func() bool { return strings.Contains(logs.String(), "cannot write the ready file") })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunWithoutCDronesNeedsNoGenerator(t *testing.T) {
	var buf testutil.SyncBuffer
	cfg, err := loadConfig(config.FromMap(map[string]string{
		"SERVER_URL": "http://127.0.0.1:1", "DRONE_COUNT": "2", "CONTROL_ADDR": "127.0.0.1:0", "C_KERNEL_DRONES": "0",
		"MOCKGEN_PATH": filepath.Join(t.TempDir(), "missing"),
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&buf, nil)), cfg) }()
	testutil.Eventually(t, 5*time.Second, func() bool { return strings.Contains(buf.String(), `"msg":"ready"`) })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"c_kernel_drones":0`) {
		t.Fatalf("ready log lacks the C drone count:\n%s", buf.String())
	}
}

func TestRunServesTheControlAPI(t *testing.T) {
	var buf testutil.SyncBuffer
	cfg, err := loadConfig(config.FromMap(map[string]string{
		"SERVER_URL": "http://127.0.0.1:1", "DRONE_COUNT": "2", "C_KERNEL_DRONES": "0", "CONTROL_ADDR": "127.0.0.1:0",
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&buf, nil)), cfg) }()

	var addr string
	testutil.Eventually(t, 5*time.Second, func() bool {
		for line := range strings.Lines(buf.String()) {
			var rec struct{ Msg, Addr string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "control API listening" {
				addr = rec.Addr
				return true
			}
		}
		return false
	})
	// The API may answer 503 until the fleet has started its drones.
	testutil.Eventually(t, 5*time.Second, func() bool {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/control/drones/drn-0002/kill", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("kill drn-0002: %s", resp.Status)
		}
		return resp.StatusCode == http.StatusOK
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunFailsWhenTheControlAddressIsTaken(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cfg, _ := loadConfig(config.FromMap(map[string]string{"C_KERNEL_DRONES": "0", "DRONE_COUNT": "1", "CONTROL_ADDR": ln.Addr().String()}))
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil || !strings.Contains(err.Error(), "CONTROL_ADDR") {
		t.Fatalf("run = %v, want an error naming CONTROL_ADDR", err)
	}
}

func TestRunReportsABadFleetConfig(t *testing.T) {
	cfg, _ := loadConfig(config.FromMap(map[string]string{"C_KERNEL_DRONES": "0", "CONTROL_ADDR": "127.0.0.1:0"}))
	cfg.DroneCount = 0 // loadConfig refuses it; run must too
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil {
		t.Fatal("run accepted 0 drones")
	}
}

// With a seeded server, the drones continue its history; with an unseeded
// one, they start fresh. Either way the fleet runs.
func TestRunAsksTheServerForTheSeededHistory(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusOK, `{"v":1,"epoch":"2026-12-09T12:00:00.000Z","warning_at":"2026-12-10T11:58:00.000Z"}`, `"msg":"continuing the seeded history"`},
		{http.StatusNotFound, `{"error":"not seeded"}`, `"msg":"no seeded history: the drones start fresh"`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/seed" {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
				return
			}
			w.WriteHeader(http.StatusAccepted) // ingest and command polls
		}))
		cfg, err := loadConfig(config.FromMap(map[string]string{
			"SERVER_URL": srv.URL, "DRONE_COUNT": "2", "C_KERNEL_DRONES": "0", "CONTROL_ADDR": "127.0.0.1:0",
		}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		var buf testutil.SyncBuffer
		done := make(chan error, 1)
		go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&buf, nil)), cfg) }()
		testutil.Eventually(t, 10*time.Second, func() bool { return strings.Contains(buf.String(), `"msg":"ready"`) })
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if !strings.Contains(buf.String(), tc.want) {
			t.Errorf("logs lack %s:\n%s", tc.want, buf.String())
		}
	}
}
