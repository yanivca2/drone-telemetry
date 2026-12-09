//go:build integration

package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

type droneRow struct {
	firmware         string
	homeLat, homeLon float64
	lat, lon         *float64
	locationAt       *time.Time
	boot             *string
	lastSeq          *int64
	latest           map[string]any
}

func readDrone(t *testing.T, pool *pgxpool.Pool, id string) droneRow {
	t.Helper()
	var r droneRow
	var latest []byte
	if err := pool.QueryRow(t.Context(), `SELECT firmware_ver, home_location[1], home_location[0], location[1], location[0],
		location_at, boot_id::text, last_seq, latest FROM drones WHERE drone_id = $1`, id).Scan(
		&r.firmware, &r.homeLat, &r.homeLon, &r.lat, &r.lon, &r.locationAt, &r.boot, &r.lastSeq, &latest); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	if latest != nil {
		if err := json.Unmarshal(latest, &r.latest); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestDroneWriterRows(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	// A seeded drone: its row and home exist before the server hears from it.
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0007', '0.9', point(5.1, 52.1))`)

	w := NewDroneWriter(pool, 20*time.Millisecond, nil)
	w.Start(t.Context())
	w.Add(DroneUpdate{DroneID: "drn-0001", Create: true, Home: home, FirmwareVer: "1.0", UpdateFirmware: true})
	w.Add(DroneUpdate{DroneID: "drn-0007", Create: true, Home: home, FirmwareVer: "1.0", UpdateFirmware: true})
	w.Add(DroneUpdate{DroneID: "drn-0008", Create: true, Home: home, FirmwareVer: "1.0"}) // from a boot left behind
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := readDrone(t, pool, "drn-0001"); r.firmware != "1.0" || r.homeLat != 52.3 || r.homeLon != 4.8 || r.lat != nil || r.latest != nil {
		t.Fatalf("new drone = %+v", r)
	}
	if r := readDrone(t, pool, "drn-0007"); r.homeLat != 52.1 || r.homeLon != 5.1 || r.firmware != "1.0" {
		t.Fatalf("seeded drone = %+v, want its seeded home and the firmware it reports", r)
	}
	mustExec(t, pool, `UPDATE drones SET firmware_ver = '2.0' WHERE drone_id = 'drn-0008'`)
	w = NewDroneWriter(pool, 20*time.Millisecond, nil)
	w.Start(t.Context())
	w.Add(DroneUpdate{DroneID: "drn-0008", Create: true, Home: home, FirmwareVer: "1.0"})
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := readDrone(t, pool, "drn-0008"); r.firmware != "2.0" {
		t.Fatalf("drone created again = %+v, want its firmware kept without UpdateFirmware", r)
	}

	// Later: another home is ignored, new firmware and the latest state are written.
	var updatedAt time.Time
	w = NewDroneWriter(pool, 20*time.Millisecond, nil)
	w.Start(t.Context())
	ts := contract.NewTimestamp(time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC))
	w.Add(DroneUpdate{DroneID: "drn-0001", Create: true, Home: contract.Location{Lat: 1, Lon: 1}, FirmwareVer: "2.0", UpdateFirmware: true,
		Latest: &LatestState{BootID: testBoot, TelemetryFrame: contract.TelemetryFrame{Seq: 42, Timestamp: ts,
			Location: contract.Location{Lat: 52.4, Lon: 4.9}, BatteryPct: 77, Status: contract.StatusFlying}}})
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := readDrone(t, pool, "drn-0001")
	if r.firmware != "2.0" || r.homeLat != 52.3 || r.lat == nil || *r.lat != 52.4 || *r.lon != 4.9 ||
		!r.locationAt.Equal(ts.Time) || *r.boot != testBoot || *r.lastSeq != 42 ||
		r.latest["battery_pct"] != 77.0 || r.latest["boot_id"] != testBoot || r.latest["status"] != "FLYING" {
		t.Fatalf("drone after updates = %+v", r)
	}

	// The same firmware again changes nothing, not even updated_at.
	if err := pool.QueryRow(t.Context(), `SELECT updated_at FROM drones WHERE drone_id = 'drn-0001'`).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	w = NewDroneWriter(pool, 20*time.Millisecond, nil)
	w.Start(t.Context())
	w.Add(DroneUpdate{DroneID: "drn-0001", FirmwareVer: "2.0", UpdateFirmware: true})
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var again time.Time
	if err := pool.QueryRow(t.Context(), `SELECT updated_at FROM drones WHERE drone_id = 'drn-0001'`).Scan(&again); err != nil {
		t.Fatal(err)
	}
	if !again.Equal(updatedAt) {
		t.Fatal("an unchanged firmware rewrote the row")
	}
	if st := w.Stats(); st.Written != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestDroneWriterRetriesAndDrops(t *testing.T) {
	t.Parallel()
	pool, url := migrated(t)
	tuned, err := pgxpool.New(t.Context(), url+"&statement_timeout=100")
	if err != nil {
		t.Fatal(err)
	}
	defer tuned.Close()
	var logs testutil.SyncBuffer
	w := NewDroneWriter(tuned, 20*time.Millisecond, testLogger(&logs))
	w.Start(t.Context())

	// The table is locked: flushes time out and are retried.
	conn := openConn(t, url)
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), "LOCK TABLE drones IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	w.Add(DroneUpdate{DroneID: "drn-0001", Create: true, FirmwareVer: "1.0"})
	testutil.Eventually(t, 10*time.Second, func() bool { return strings.Contains(logs.String(), "retrying") })
	w.Add(DroneUpdate{DroneID: "drn-0001", FirmwareVer: "1.1", UpdateFirmware: true}) // newer, merged with the retry
	_ = tx.Rollback(context.Background())
	// The newer change goes out merged with the retry, or right after it.
	testutil.Eventually(t, 10*time.Second, func() bool {
		st := w.Stats()
		return st.Written >= 1 && st.Pending == 0 && readDrone(t, pool, "drn-0001").firmware == "1.1"
	})

	// A change the database refuses (text with a NUL) is dropped, not
	// retried, and costs no other drone its change in the same flush.
	one := NewDroneWriter(pool, time.Hour, testLogger(&logs))
	one.Add(DroneUpdate{DroneID: "drn-0002", Create: true, FirmwareVer: "1\x00"})
	one.Add(DroneUpdate{DroneID: "drn-0003", Create: true, FirmwareVer: "1.0"})
	if !one.flush(t.Context()) {
		t.Fatal("a refused flush was kept for retrying")
	}
	if st := one.Stats(); st.Written != 1 || st.Failed != 1 || st.Pending != 0 || readDrone(t, pool, "drn-0003").firmware != "1.0" {
		t.Fatalf("stats = %+v", st)
	}
	// A latest state with a boot that is not a UUID is skipped.
	w.Add(DroneUpdate{DroneID: "drn-0001", Latest: &LatestState{BootID: "boot-1"}})
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "latest state not written") || !strings.Contains(logs.String(), "refused") {
		t.Fatalf("logs:\n%s", logs.String())
	}
}
