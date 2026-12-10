//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/pgtest"
)

// crashDrone is the overheating drone of the crash test; calmDrone gets a
// command that is still Pending when the server dies.
const (
	crashDrone = "drn-0001"
	calmDrone  = "drn-0002"
	crashBoot  = "6f1c1f5e-0000-4000-8000-000000000001"
	calmBoot1  = "6f1c1f5e-0000-4000-8000-000000000002"
	calmBoot2  = "6f1c1f5e-0000-4000-8000-000000000003" // the calm drone's boot after it rebooted
)

// Crash recovery (E11.4; central server design, "Server restart"): the
// server is killed with SIGKILL while drones post, then started again on the
// same database. The drones reload as UNKNOWN and turn Online when they post
// again; the open alert and the Pending command are restored; and the
// breach, still going, keeps its one alert: none is opened twice. A drone
// that rebooted before the crash still knows the boot it left, so that
// boot's late batch, even stamped ahead (a skewed clock), stays history.
func TestCrashRecovery(t *testing.T) {
	dbURL := pgtest.NewDatabase(t)
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("PPROF_ADDR", "127.0.0.1:0")
	t.Setenv("ALERT_RULES_FILE", shippedRules)
	t.Setenv("SEED", "false")
	t.Setenv("DATABASE_URL", dbURL)
	t.Setenv("COMMAND_TIMEOUT", "5m") // the command must still be Pending after the restart
	start := func() (string, *testutil.Helper) {
		t.Helper()
		h := testutil.StartHelper(t, "TestCrashRecovery", `"msg":"ready"`, 60*time.Second)
		var entry struct{ Addr string }
		if err := json.Unmarshal([]byte(h.ReadyLine), &entry); err != nil {
			t.Fatalf("ready line %q: %v", h.ReadyLine, err)
		}
		return entry.Addr, h
	}
	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	query := func(sql string, args ...any) string {
		t.Helper()
		var out string
		if err := conn.QueryRow(t.Context(), sql, args...).Scan(&out); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return out
	}
	client := &http.Client{Timeout: 5 * time.Second}
	getJSON := func(addr, path string, v any) int {
		t.Helper()
		resp, err := client.Get("http://" + addr + path) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return resp.StatusCode
	}

	// Both drones post every 50 ms to target, the server they know: the
	// crash drone overheating, the calm one nominal. Posts to a dead server
	// fail; with no target (nil) the load pauses, while the restarted server
	// is checked. Each round reads target once, so no post of a paused round
	// reaches the new server.
	var (
		target   atomic.Pointer[string]
		calmBoot atomic.Pointer[string]
		stop     = make(chan struct{})
		wg       sync.WaitGroup
	)
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	addrA, serverA := start()
	target.Store(&addrA)
	calmBoot.Store(new(calmBoot1))
	wg.Go(func() {
		for seq := int64(0); ; seq++ {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			to := target.Load()
			if to == nil {
				continue
			}
			hot := loadBatch(crashDrone, crashBoot, seq, "1.0.0", home, seq, 1)
			hot.Telemetry[0].MotorTempC = 92
			postBatch(client, *to, hot)
			postBatch(client, *to, loadBatch(calmDrone, *calmBoot.Load(), seq, "1.0.0", home, seq, 1))
		}
	})
	defer func() { close(stop); wg.Wait() }()

	// Before the crash: the alert is open and stored, both drones' rows hold
	// their latest state, and a command to the calm drone is Pending.
	testutil.Eventually(t, 15*time.Second, func() bool {
		var n int
		_ = conn.QueryRow(t.Context(), `SELECT count(*) FROM alerts WHERE drone_id = $1 AND status = 'ACTIVE' AND breach_count >= 3`, crashDrone).Scan(&n)
		var rows int
		_ = conn.QueryRow(t.Context(), `SELECT count(*) FROM drones WHERE latest IS NOT NULL`).Scan(&rows)
		return n == 1 && rows == 2
	})
	alertID := query(`SELECT alert_id::text FROM alerts WHERE drone_id = $1`, crashDrone)
	// The calm drone reboots; its row takes the new boot at once.
	calmBoot.Store(new(calmBoot2))
	testutil.Eventually(t, 15*time.Second, func() bool {
		var boot string
		_ = conn.QueryRow(t.Context(), `SELECT latest->>'boot_id' FROM drones WHERE drone_id = $1`, calmDrone).Scan(&boot)
		return boot == calmBoot2
	})
	status, body := sendCommandTo(t, addrA, calmDrone, "", `{"type": "RETURN_TO_BASE"}`)
	if status != http.StatusAccepted {
		t.Fatalf("send command: %d %s", status, body)
	}
	var cmd struct {
		CommandID string `json:"command_id"`
	}
	if err := json.Unmarshal(body, &cmd); err != nil {
		t.Fatal(err)
	}
	// kill -9, mid-load; the load pauses until the restarted server is
	// checked.
	serverA.Kill()
	target.Store(nil)
	addrB, _ := start()

	// Drones reload as UNKNOWN, with the open alert.
	type droneDetail struct {
		Drone struct {
			Status     string `json:"status"`
			OpenAlerts int    `json:"open_alerts"`
		} `json:"drone"`
	}
	for _, id := range []string{crashDrone, calmDrone} {
		var d droneDetail
		if code := getJSON(addrB, "/api/drones/"+id, &d); code != http.StatusOK || d.Drone.Status != "UNKNOWN" {
			t.Fatalf("%s after the crash: %d %+v, want UNKNOWN", id, code, d)
		}
		if want := map[string]int{crashDrone: 1, calmDrone: 0}[id]; d.Drone.OpenAlerts != want {
			t.Fatalf("%s has %d open alerts after the crash, want %d", id, d.Drone.OpenAlerts, want)
		}
	}
	type feed struct {
		Alerts []struct {
			AlertID     string `json:"alert_id"`
			Rule        string `json:"rule"`
			BreachCount int    `json:"breach_count"`
		} `json:"alerts"`
	}
	var restored feed
	getJSON(addrB, "/api/alerts", &restored)
	if len(restored.Alerts) != 1 || restored.Alerts[0].AlertID != alertID || restored.Alerts[0].Rule != "motor_overheat" {
		t.Fatalf("alert feed after the crash: %+v, want the one open alert %s", restored.Alerts, alertID)
	}
	breachesBefore := restored.Alerts[0].BreachCount // as the restarted server holds it

	// The Pending command is restored: still Pending, and handed to the
	// drone's long-poll.
	var c struct {
		Status string `json:"status"`
	}
	if getJSON(addrB, "/api/commands/"+cmd.CommandID, &c); c.Status != "PENDING" {
		t.Fatalf("command after the crash: %+v, want PENDING", c)
	}
	var list contract.CommandList
	getJSON(addrB, "/v1/agents/"+calmDrone+"/commands?wait=1s", &list)
	if len(list.Commands) != 1 || list.Commands[0].CommandID != cmd.CommandID {
		t.Fatalf("long-poll after the crash: %+v, want the Pending command", list)
	}

	// A late batch of the boot the calm drone left before the crash, its
	// clock ahead: history, so the drone's state stays on its new boot.
	type latest struct {
		Latest struct {
			BootID string `json:"boot_id"`
		} `json:"latest"`
	}
	late := loadBatch(calmDrone, calmBoot1, 1_000_000, "1.0.0", home, 1_000_000, 1)
	late.Telemetry[0].Timestamp = contract.NewTimestamp(time.Now().Add(time.Minute))
	if code := postBatch(client, addrB, late); code != http.StatusAccepted {
		t.Fatalf("late batch: %d", code)
	}
	testutil.Eventually(t, 10*time.Second, func() bool {
		var d struct {
			Drone struct {
				Status string `json:"status"`
			} `json:"drone"`
		}
		getJSON(addrB, "/api/drones/"+calmDrone, &d)
		return d.Drone.Status == "ONLINE" // the batch was applied
	})
	var l latest
	if getJSON(addrB, "/api/drones/"+calmDrone, &l); l.Latest.BootID != calmBoot2 {
		t.Fatalf("after a late batch of the boot it left, %s's state is from boot %s, want %s", calmDrone, l.Latest.BootID, calmBoot2)
	}

	// The drones post again: Online, and the breach still going updates its
	// one alert.
	target.Store(&addrB)
	testutil.Eventually(t, 15*time.Second, func() bool {
		var d droneDetail
		getJSON(addrB, "/api/drones/"+crashDrone, &d)
		return d.Drone.Status == "ONLINE"
	})
	// The restarted server itself counts the new breaches on the same alert,
	// in memory and in the database, and opens no other.
	testutil.Eventually(t, 15*time.Second, func() bool {
		var now feed
		getJSON(addrB, "/api/alerts", &now)
		var n int
		_ = conn.QueryRow(t.Context(), `SELECT count(*) FROM alerts WHERE alert_id = $1 AND status = 'ACTIVE' AND breach_count > $2`,
			alertID, breachesBefore).Scan(&n)
		return len(now.Alerts) == 1 && now.Alerts[0].AlertID == alertID && now.Alerts[0].BreachCount > breachesBefore && n == 1
	})
	if n := query(`SELECT count(*)::text FROM alerts WHERE drone_id = $1`, crashDrone); n != "1" {
		t.Fatalf("%s alerts stored for %s, want the one alert carried on", n, crashDrone)
	}
	t.Logf("alert %s carried on from %d breaches", alertID, breachesBefore)
}
