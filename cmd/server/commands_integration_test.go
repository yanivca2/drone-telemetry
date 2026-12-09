//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"drone-telemetry/agent"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/wstest"
)

// pgxExec runs one statement on the database at url.
func pgxExec(t *testing.T, url, sql string) (int64, error) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(t.Context()) }()
	tag, err := conn.Exec(t.Context(), sql)
	return tag.RowsAffected(), err
}

// sendCommandTo posts a command and returns the status and body.
func sendCommandTo(t *testing.T, addr, drone, key, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/api/drones/"+drone+"/commands", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// A command sent through the real server is stored as Pending with its
// deadline, published on the commands stream, read back, and not sent
// twice for a repeated Idempotency-Key.
func TestACommandIsStoredPublishedAndReadBack(t *testing.T) {
	cfg := dbConfig(t)
	cfg.CommandTimeout = 45 * time.Second
	addr := startRun(t, cfg)
	if code := postBatch(http.DefaultClient, addr, loadBatch("drn-0001", "6f1c1f5e-0000-4000-8000-0000000000c1", 1, "1.0",
		contract.Location{Lat: 52.3, Lon: 4.9}, 1, 1)); code != http.StatusAccepted {
		t.Fatalf("ingest = %d", code)
	}
	ws := wstest.Dial(t, "ws://"+addr+"/ws")
	ws.Subscribe("c", "commands", map[string]string{"drone_id": "drn-0001"})

	// The drone's row is written within a flush interval; until then the
	// server asks to try again.
	key := uuid.NewString()
	var code int
	var body []byte
	testutil.Eventually(t, 5*time.Second, func() bool {
		code, body = sendCommandTo(t, addr, "drn-0001", key, `{"type": "RETURN_TO_BASE"}`)
		return code != http.StatusServiceUnavailable
	})
	var sent commands.State
	if err := json.Unmarshal(body, &sent); code != http.StatusAccepted || err != nil || sent.Status != commands.StatusPending ||
		sent.ExpiresAt.Sub(sent.CreatedAt) != 45*time.Second {
		t.Fatalf("send = %d %s", code, body)
	}

	var ev struct {
		Type string         `json:"type"`
		Data commands.State `json:"data"`
	}
	ws.ReadJSON(&ev)
	if ev.Type != "event" || ev.Data.Kind != commands.KindCommand || ev.Data.CommandID != sent.CommandID {
		t.Fatalf("stream = %+v", ev)
	}

	if code, body = sendCommandTo(t, addr, "drn-0001", key, `{"type": "RETURN_TO_BASE"}`); code != http.StatusAccepted ||
		!strings.Contains(string(body), sent.CommandID) {
		t.Fatalf("repeat = %d %s", code, body)
	}
	// The repeat is the same command, published again as it stands.
	ws.ReadJSON(&ev)
	if ev.Data.CommandID != sent.CommandID || ev.Data.Status != commands.StatusPending {
		t.Fatalf("repeat on the stream = %+v", ev)
	}

	resp, err := http.Get("http://" + addr + "/api/commands/" + sent.CommandID) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	var got commands.State
	_ = json.NewDecoder(resp.Body).Decode(&got)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || got.CommandID != sent.CommandID || !got.CreatedAt.Equal(sent.CreatedAt) {
		t.Fatalf("get = %d %+v", resp.StatusCode, got)
	}
	resp, err = http.Get("http://" + addr + "/api/drones/drn-0001/commands") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Commands []commands.State }
	_ = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if len(list.Commands) != 1 || list.Commands[0].CommandID != sent.CommandID {
		t.Fatalf("list = %+v", list)
	}
}

// Through the real server, a waiting long-poll answers within 100 ms of a
// new command, with the agent's view of it; and shutting down answers a
// waiting poll at once instead of waiting out its 25 s.
func TestALongPollWakesOnACommandAndEndsAtShutdown(t *testing.T) {
	cfg := dbConfig(t)
	addr, stop := startStoppable(t, cfg)
	if code := postBatch(http.DefaultClient, addr, loadBatch("drn-0002", "6f1c1f5e-0000-4000-8000-0000000000c2", 1, "1.0",
		contract.Location{Lat: 52.3, Lon: 4.9}, 1, 1)); code != http.StatusAccepted {
		t.Fatalf("ingest = %d", code)
	}
	type answer struct {
		code int
		list contract.CommandList
		at   time.Time
	}
	poll := func() <-chan answer {
		out := make(chan answer, 1)
		go func() {
			resp, err := http.Get("http://" + addr + "/v1/agents/drn-0002/commands?wait=25s") //nolint:noctx // test
			if err != nil {
				out <- answer{}
				return
			}
			var a answer
			a.code = resp.StatusCode
			_ = json.NewDecoder(resp.Body).Decode(&a.list)
			_ = resp.Body.Close()
			a.at = time.Now()
			out <- a
		}()
		return out
	}

	// The drone's row first, so the command can be stored.
	testutil.Eventually(t, 5*time.Second, func() bool {
		code, _ := sendCommandTo(t, addr, "drn-0002", "warm-up", `{"type": "RETURN_TO_BASE"}`)
		return code == http.StatusAccepted
	})
	if a := <-poll(); a.code != http.StatusOK || len(a.list.Commands) != 1 {
		t.Fatalf("poll with one waiting = %+v", a)
	}
	// Answer the warm-up command so the next poll waits.
	if _, err := pgxExec(t, cfg.DatabaseURL, `UPDATE commands SET status = 'DELIVERED'`); err != nil {
		t.Fatal(err)
	}
	waiting := poll()
	time.Sleep(300 * time.Millisecond)
	sent := time.Now()
	code, body := sendCommandTo(t, addr, "drn-0002", "", `{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 2000}}`)
	var c commands.State
	_ = json.Unmarshal(body, &c)
	a := <-waiting
	if code != http.StatusAccepted || a.code != http.StatusOK || len(a.list.Commands) != 1 || a.list.Commands[0].CommandID != c.CommandID ||
		*a.list.Commands[0].Params.IntervalMS != 2000 || !a.list.Commands[0].ExpiresAt.Equal(c.ExpiresAt.Truncate(time.Millisecond)) {
		t.Fatalf("woken poll = %+v for %s", a, body)
	}
	if d := a.at.Sub(sent); d > 100*time.Millisecond {
		t.Fatalf("poll answered %v after the command; want within 100 ms", d)
	}

	// Handing it out changed nothing: it is still Pending.
	resp, err := http.Get("http://" + addr + "/api/commands/" + c.CommandID) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	var now commands.State
	_ = json.NewDecoder(resp.Body).Decode(&now)
	_ = resp.Body.Close()
	if now.Status != commands.StatusPending {
		t.Fatalf("after hand-out: %s", now.Status)
	}
	if _, err := pgxExec(t, cfg.DatabaseURL, `UPDATE commands SET status = 'DELIVERED'`); err != nil {
		t.Fatal(err)
	}
	waiting = poll()
	time.Sleep(300 * time.Millisecond)
	began := time.Now()
	stop()
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("shutdown took %v with a poll waiting", d)
	}
	if a := <-waiting; a.code != http.StatusOK || len(a.list.Commands) != 0 {
		t.Fatalf("poll at shutdown = %+v", a)
	}
}

// postReport posts an agent's report directly and returns the status and body.
func postReport(t *testing.T, addr, drone, id, state string) (int, string) {
	t.Helper()
	body := `{"v": 1, "command_id": "` + id + `", "state": "` + state + `", "timestamp": "` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`
	resp, err := http.Post("http://"+addr+"/v1/agents/"+drone+"/commands/"+id+"/result", "application/json", strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func getCommand(t *testing.T, addr, id string) commands.State {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/api/commands/" + id) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var c commands.State
	_ = json.NewDecoder(resp.Body).Decode(&c)
	return c
}

// Through the real server: reports move a command to Delivered and
// Completed, each published; an unanswered command times out; a result
// after Timed Out changes nothing and publishes nothing.
func TestReportsAndTheSweeperThroughTheServer(t *testing.T) {
	cfg := dbConfig(t)
	cfg.CommandTimeout = 2 * time.Second
	cfg.CommandSweep = 100 * time.Millisecond
	addr := startRun(t, cfg)
	if code := postBatch(http.DefaultClient, addr, loadBatch("drn-0003", "6f1c1f5e-0000-4000-8000-0000000000c3", 1, "1.0",
		contract.Location{Lat: 52.3, Lon: 4.9}, 1, 1)); code != http.StatusAccepted {
		t.Fatalf("ingest = %d", code)
	}
	ws := wstest.Dial(t, "ws://"+addr+"/ws")
	ws.Subscribe("c", "commands", map[string]string{"drone_id": "drn-0003"})
	next := func() commands.State {
		t.Helper()
		var ev struct {
			Data commands.State `json:"data"`
		}
		ws.ReadJSON(&ev)
		return ev.Data
	}
	var sent commands.State
	testutil.Eventually(t, 5*time.Second, func() bool {
		code, body := sendCommandTo(t, addr, "drn-0003", "", `{"type": "RETURN_TO_BASE"}`)
		_ = json.Unmarshal(body, &sent)
		return code == http.StatusAccepted
	})
	if ev := next(); ev.Status != commands.StatusPending {
		t.Fatalf("event %+v", ev)
	}
	if code, body := postReport(t, addr, "drn-0003", sent.CommandID, "received"); code != http.StatusOK || !strings.Contains(body, "applied") {
		t.Fatalf("received = %d %s", code, body)
	}
	if ev := next(); ev.Status != commands.StatusDelivered || ev.DeliveredAt == nil {
		t.Fatalf("event %+v", ev)
	}
	if code, body := postReport(t, addr, "drn-0003", sent.CommandID, "completed"); code != http.StatusOK || !strings.Contains(body, "applied") {
		t.Fatalf("completed = %d %s", code, body)
	}
	if ev := next(); ev.Status != commands.StatusCompleted || ev.FinishedAt == nil {
		t.Fatalf("event %+v", ev)
	}

	// Never answered: Timed Out by the sweeper, then a late result.
	_, body := sendCommandTo(t, addr, "drn-0003", "", `{"type": "RETURN_TO_BASE"}`)
	var lost commands.State
	_ = json.Unmarshal(body, &lost)
	if ev := next(); ev.CommandID != lost.CommandID || ev.Status != commands.StatusPending {
		t.Fatalf("event %+v", ev)
	}
	if ev := next(); ev.CommandID != lost.CommandID || ev.Status != commands.StatusTimedOut {
		t.Fatalf("event %+v; want the timeout", ev)
	}
	timedOut := getCommand(t, addr, lost.CommandID)
	if code, body := postReport(t, addr, "drn-0003", lost.CommandID, "completed"); code != http.StatusOK || !strings.Contains(body, "late") {
		t.Fatalf("late completed = %d %s", code, body)
	}
	if after := getCommand(t, addr, lost.CommandID); after.Status != commands.StatusTimedOut || !after.FinishedAt.Equal(*timedOut.FinishedAt) ||
		after.LateResult == nil || after.LateResult.State != "completed" || after.LateResult.ReceivedAt.Before(after.ExpiresAt) {
		t.Fatalf("after a late result: %+v", after)
	}
	// The late result is published once, still Timed Out; a copy of it adds nothing.
	if ev := next(); ev.Status != commands.StatusTimedOut || ev.LateResult == nil {
		t.Fatalf("event %+v; want the late result", ev)
	}
	if code, body := postReport(t, addr, "drn-0003", lost.CommandID, "completed"); code != http.StatusOK || !strings.Contains(body, "late") {
		t.Fatalf("late copy = %d %s", code, body)
	}
	ws.ExpectNoMessage(300 * time.Millisecond)
	if n, err := pgxExec(t, cfg.DatabaseURL, `UPDATE commands SET late_result = late_result
		WHERE command_id = '`+lost.CommandID+`' AND late_result->>'state' = 'completed'`); err != nil || n != 1 {
		t.Fatalf("late_result not kept: %d, %v", n, err)
	}
	if code, _ := postReport(t, addr, "drn-0003", "6f1c1f5e-0000-4000-8000-0000000000ff", "received"); code != http.StatusNotFound {
		t.Fatalf("unknown command = %d", code)
	}
}

// obeying is a drone that always turns home.
type obeying struct{ calls atomic.Int32 }

func (o *obeying) ReturnToBase(time.Time) error { o.calls.Add(1); return nil }

type idle struct{}

func (idle) Read(time.Time) agent.Reading {
	return agent.Reading{Location: contract.Location{Lat: 52.3, Lon: 4.9}, BatteryPct: 80, SignalDBm: -60, MotorTempC: 30, Status: contract.StatusFlying}
}
func (idle) Home() contract.Location { return contract.Location{Lat: 52.3, Lon: 4.9} }

// A real agent against the real server: Return to Base sent through the
// API is collected by the agent's long-poll, run once, and reaches
// Completed through Delivered, each step on the commands stream.
func TestAnAgentRunsACommandSentThroughTheAPI(t *testing.T) {
	cfg := dbConfig(t)
	addr := startRun(t, cfg)
	drone := &obeying{}
	a, err := agent.New(agent.Config{DroneID: "drn-0004", ServerURL: "http://" + addr, TelemetryInterval: 100 * time.Millisecond,
		RequestTimeout: 5 * time.Second, Sensors: idle{}, Actuator: drone, Commands: true, CommandPollWait: 5 * time.Second,
		KernelSource: func(context.Context) (io.ReadCloser, error) { return nil, errors.New("no kernel") },
		Logger:       slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	ws := wstest.Dial(t, "ws://"+addr+"/ws")
	ws.Subscribe("c", "commands", map[string]string{"drone_id": "drn-0004"})
	var sent commands.State
	testutil.Eventually(t, 10*time.Second, func() bool { // until the agent's first batch made the drone's row
		code, body := sendCommandTo(t, addr, "drn-0004", "", `{"type": "RETURN_TO_BASE"}`)
		_ = json.Unmarshal(body, &sent)
		return code == http.StatusAccepted
	})
	var seen []commands.Status
	for len(seen) < 3 {
		var ev struct {
			Data commands.State `json:"data"`
		}
		ws.ReadJSON(&ev)
		if ev.Data.CommandID == sent.CommandID {
			seen = append(seen, ev.Data.Status)
		}
	}
	if seen[0] != commands.StatusPending || seen[1] != commands.StatusDelivered || seen[2] != commands.StatusCompleted {
		t.Fatalf("stream %v", seen)
	}
	if got := getCommand(t, addr, sent.CommandID); got.Status != commands.StatusCompleted || drone.calls.Load() != 1 {
		t.Fatalf("command %+v, ran %d times", got, drone.calls.Load())
	}
}

// dropReports is a transport that loses every direct command report post
// and passes everything else.
type dropReports struct{ dropped atomic.Int32 }

func (d *dropReports) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/result") {
		d.dropped.Add(1)
		return nil, errors.New("report lost on the way")
	}
	return http.DefaultTransport.RoundTrip(r)
}

// With every direct report post lost, commands still reach their final
// states: the reports ride in the agent's batches.
func TestCommandsFinishWhenEveryDirectReportIsLost(t *testing.T) {
	cfg := dbConfig(t)
	addr := startRun(t, cfg)
	lossy := &dropReports{}
	a, err := agent.New(agent.Config{DroneID: "drn-0005", ServerURL: "http://" + addr, TelemetryInterval: 100 * time.Millisecond,
		RequestTimeout: 5 * time.Second, Sensors: idle{}, Actuator: &obeying{}, Commands: true, CommandPollWait: 5 * time.Second,
		HTTPClient:   &http.Client{Transport: lossy},
		KernelSource: func(context.Context) (io.ReadCloser, error) { return nil, errors.New("no kernel") },
		Logger:       slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	send := func(body string) string {
		var c commands.State
		testutil.Eventually(t, 10*time.Second, func() bool {
			code, b := sendCommandTo(t, addr, "drn-0005", "", body)
			_ = json.Unmarshal(b, &c)
			return code == http.StatusAccepted
		})
		return c.CommandID
	}
	rtb := send(`{"type": "RETURN_TO_BASE"}`)
	sri := send(`{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 500}}`)
	testutil.Eventually(t, 15*time.Second, func() bool {
		return getCommand(t, addr, rtb).Status == commands.StatusCompleted && getCommand(t, addr, sri).Status == commands.StatusCompleted
	})
	if got := getCommand(t, addr, rtb); got.DeliveredAt == nil {
		t.Fatalf("receipt never arrived: %+v", got)
	}
	if lossy.dropped.Load() == 0 {
		t.Fatal("no direct report was even tried")
	}
}
