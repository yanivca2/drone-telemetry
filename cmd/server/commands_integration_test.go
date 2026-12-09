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

	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/wstest"
)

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
