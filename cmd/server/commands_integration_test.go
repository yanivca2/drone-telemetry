//go:build integration

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
