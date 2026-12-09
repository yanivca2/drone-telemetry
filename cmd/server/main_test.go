package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"drone-telemetry/internal/config"
	"drone-telemetry/internal/stream"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/wstest"
)

func TestMain(m *testing.M) {
	testutil.RunAsHelperProcess(main)
	os.Exit(m.Run())
}

func testConfig() Config {
	cfg, err := loadConfig(config.FromMap(map[string]string{"HTTP_ADDR": "127.0.0.1:0"}))
	if err != nil {
		panic(err)
	}
	return cfg
}

const exampleBatch = `{"v":1,"drone_id":"drn-0001","boot_id":"b1","batch_seq":0,
 "logs":[{"seq":0,"source":"kernel","level":"INFO","timestamp":"2026-12-08T12:00:00.000Z","message":"hello","location":{"lat":52.37,"lon":4.89},"firmware_ver":"0.1.0"}],
 "telemetry":[{"seq":0,"timestamp":"2026-12-08T12:00:01.000Z","location":{"lat":52.37,"lon":4.89},"battery_pct":99.5,"signal_dbm":-60,"motor_temp_c":20,"status":"IDLE"}]}`

// The "Done when" check: a posted batch reaches a WebSocket client.
func TestPostedBatchReachesWebSocketClients(t *testing.T) {
	handler, broker := newHandler(testConfig(), slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	ws := wstest.Dial(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws")
	testutil.Eventually(t, 2*time.Second, func() bool { return broker.Clients() == 1 })

	resp, err := http.Post(srv.URL+"/v1/ingest", "application/json", strings.NewReader(exampleBatch)) //nolint:noctx // test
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
		logMsg.Data["drone_id"] != "drn-0001" || logMsg.Data["message"] != "hello" || logMsg.Data["timestamp"] != "2026-12-08T12:00:00.000Z" {
		t.Fatalf("log message = %+v", logMsg)
	}
	if frameMsg.Stream != "telemetry" || frameMsg.Seq != 2 || frameMsg.Data["battery_pct"] != 99.5 {
		t.Fatalf("telemetry message = %+v", frameMsg)
	}
}

func TestHealthz(t *testing.T) {
	handler, _ := newHandler(testConfig(), slog.New(slog.DiscardHandler))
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
	if cfg.HTTPAddr != ":8080" || cfg.IngestMaxBody != 1<<20 || cfg.IngestMaxInflated != 16<<20 || cfg.WSClientBuffer != 1024 ||
		cfg.ShutdownTimeout != 10*time.Second || len(cfg.WSAllowedOrigins) != 2 ||
		cfg.IngestReadTimeout != 10*time.Second || cfg.IdleTimeout != time.Minute {
		t.Fatalf("defaults = %+v", cfg)
	}
	if _, err = loadConfig(config.FromMap(map[string]string{"WS_CLIENT_BUFFER": "0", "SHUTDOWN_TIMEOUT": "soon"})); err == nil {
		t.Fatal("bad values accepted")
	}
	cfg, err = loadConfig(config.FromMap(map[string]string{"INGEST_MAX_BODY_BYTES": "2MB", "INGEST_MAX_DECOMPRESSED_BYTES": "32MB"}))
	if err != nil || cfg.IngestMaxBody != 2<<20 || cfg.IngestMaxInflated != 32<<20 {
		t.Fatalf("ingest limits: %+v, %v", cfg, err)
	}
}

func TestRunServesAndShutsDownClosingWebSockets(t *testing.T) {
	var logs testutil.SyncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), testConfig()) }()

	var addr string
	testutil.Eventually(t, 2*time.Second, func() bool {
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
	// Dial returns before the server registers the client, so keep posting
	// until one batch reaches it.
	stopPosting := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopPosting:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if resp, err := http.Post("http://"+addr+"/v1/ingest", "application/json", bytes.NewBufferString(exampleBatch)); err == nil { //nolint:noctx // test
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
	cfg := testConfig()
	cfg.HTTPAddr = ln.Addr().String()
	if err := run(t.Context(), slog.New(slog.DiscardHandler), cfg); err == nil {
		t.Fatal("run succeeded on a taken address")
	}
}

func TestMainExitsCleanlyOnSIGTERM(t *testing.T) {
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	out := testutil.RunUntilSIGTERM(t, "TestMainExitsCleanlyOnSIGTERM", `"msg":"ready"`, 5*time.Second)
	for _, want := range []string{`"service":"server"`, `"msg":"shutting down"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}
