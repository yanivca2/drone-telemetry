//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/pgtest"
	"drone-telemetry/internal/testutil/wstest"
)

// startRun runs the server in-process on cfg until the test ends, and
// returns its address.
func startRun(t *testing.T, cfg Config) string {
	t.Helper()
	addr, _ := startStoppable(t, cfg)
	return addr
}

// startStoppable runs the server in-process on cfg and returns its address
// and a stop that shuts it down gracefully and waits; the test's end stops
// it too.
func startStoppable(t *testing.T, cfg Config) (string, func()) {
	t.Helper()
	var logs testutil.SyncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), cfg) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run = %v", err)
		}
	})
	t.Cleanup(stop)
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
	return addr, stop
}

// loadBatch is a batch of drone with frames and WARN logs numbered from
// first, all stamped now.
func loadBatch(drone, boot string, batchSeq int64, firmware string, home contract.Location, first int64, items int) contract.Batch {
	b := contract.Batch{V: contract.Version, DroneID: drone, BootID: boot, BatchSeq: batchSeq, FirmwareVer: firmware, HomeLocation: home}
	ts := contract.NewTimestamp(time.Now())
	loc := contract.Location{Lat: 52.37, Lon: 4.89}
	for i := range int64(items) {
		b.Telemetry = append(b.Telemetry, contract.TelemetryFrame{Seq: first + i, Timestamp: ts, Location: loc,
			BatteryPct: 80, SignalDBm: -60, MotorTempC: 40, Status: contract.StatusFlying})
		b.Logs = append(b.Logs, contract.LogEntry{Seq: first + i, Source: contract.SourceKernel, Level: contract.LevelWarn,
			Timestamp: ts, Message: "load", Location: &loc, FirmwareVer: firmware})
	}
	return b
}

// postBatch posts b and returns the status, or 0 if the request failed.
func postBatch(client *http.Client, addr string, b contract.Batch) int {
	body, _ := json.Marshal(b)                                                                       //nolint:errchkjson // test data
	resp, err := client.Post("http://"+addr+"/v1/ingest", "application/json", bytes.NewReader(body)) //nolint:noctx // test
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

type droneRecord struct {
	firmware         string
	homeLat, homeLon float64
	hasLatest        bool
	lastSeq          *int64
}

func readDroneRow(t *testing.T, conn *pgx.Conn, id string) (droneRecord, bool) {
	t.Helper()
	var r droneRecord
	err := conn.QueryRow(t.Context(), `SELECT firmware_ver, home_location[1], home_location[0], latest IS NOT NULL, last_seq
		FROM drones WHERE drone_id = $1`, id).Scan(&r.firmware, &r.homeLat, &r.homeLon, &r.hasLatest, &r.lastSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

// The drone's row: created on first sight from the batch's firmware and
// home; a later home is ignored, new firmware is written, the latest state
// follows, and a seeded drone keeps its seeded home.
func TestDroneRowsFollowBatches(t *testing.T) {
	cfg := dbConfig(t)
	cfg.DroneRowInterval = 10 * time.Millisecond
	if err := store.MigrateUp(t.Context(), cfg.DatabaseURL); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err = conn.Exec(t.Context(), `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0007', '0.9', point(5.1, 52.1))`); err != nil {
		t.Fatal(err)
	}
	addr := startRun(t, cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	const boot = "6f1c1f5e-0000-4000-8000-000000000001"

	post := func(drone string, batchSeq int64, firmware string, home contract.Location) {
		t.Helper()
		if status := postBatch(client, addr, loadBatch(drone, boot, batchSeq, firmware, home, batchSeq, 1)); status != http.StatusAccepted {
			t.Fatalf("post: status %d", status)
		}
	}
	rowIs := func(id string, ok func(droneRecord) bool) {
		t.Helper()
		testutil.Eventually(t, 10*time.Second, func() bool {
			r, found := readDroneRow(t, conn, id)
			return found && ok(r)
		})
	}

	post("drn-0001", 0, "1.0.0", home)
	rowIs("drn-0001", func(r droneRecord) bool {
		return r.firmware == "1.0.0" && r.homeLat == 52.3 && r.homeLon == 4.8 && r.hasLatest && *r.lastSeq == 0
	})
	post("drn-0001", 1, "1.0.0", contract.Location{Lat: 10, Lon: 10}) // another home: ignored
	post("drn-0001", 2, "2.0.0", home)                                // new firmware: written
	rowIs("drn-0001", func(r droneRecord) bool {
		return r.firmware == "2.0.0" && r.homeLat == 52.3 && r.homeLon == 4.8 && *r.lastSeq == 2
	})
	post("drn-0007", 0, "1.0.0", home)
	rowIs("drn-0007", func(r droneRecord) bool {
		return r.firmware == "1.0.0" && r.homeLat == 52.1 && r.homeLon == 5.1 && r.hasLatest
	})
}

// The "Done when" check: SIGTERM in the middle of load loses no batch the
// server accepted, and the server stops within SHUTDOWN_TIMEOUT.
func TestSIGTERMUnderLoadLosesNoAcceptedBatch(t *testing.T) {
	dbURL := pgtest.NewDatabase(t)
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("PPROF_ADDR", "127.0.0.1:0")
	t.Setenv("ALERT_RULES_FILE", shippedRules)
	t.Setenv("SEED", "false")
	t.Setenv("DATABASE_URL", dbURL)
	const drones, items = 16, 5

	// What each drone's server accepted. A request that got no answer may
	// or may not have been stored; that drone stops posting after it.
	type sent struct {
		items   int
		lastSeq int64 // last frame seq accepted, -1 if none
		unknown int64 // last frame seq of the unanswered batch, -1 if none
	}
	var (
		mu       sync.Mutex
		accepted = map[string]*sent{}
		batches  atomic.Int64
		stop     atomic.Bool
		wg       sync.WaitGroup
		signalAt time.Time
	)
	out := testutil.RunUntilSIGTERMAfter(t, "TestSIGTERMUnderLoadLosesNoAcceptedBatch", `"msg":"ready"`, 60*time.Second, func(ready string) error {
		var entry struct{ Addr string }
		if err := json.Unmarshal([]byte(ready), &entry); err != nil {
			return fmt.Errorf("ready line %q: %w", ready, err)
		}
		for d := range drones {
			drone := fmt.Sprintf("drn-%04d", d+1)
			st := &sent{lastSeq: -1, unknown: -1}
			accepted[drone] = st
			wg.Go(func() {
				client := &http.Client{Timeout: 5 * time.Second}
				boot := fmt.Sprintf("6f1c1f5e-0000-4000-8000-%012d", d+1)
				for seq := int64(0); !stop.Load(); seq++ {
					b := loadBatch(drone, boot, seq, "1.0.0", contract.Location{Lat: 52.3, Lon: 4.8}, seq*items, items)
					switch postBatch(client, entry.Addr, b) {
					case http.StatusAccepted:
						mu.Lock()
						st.items += items
						st.lastSeq = seq*items + items - 1
						mu.Unlock()
						batches.Add(1)
					case 0: // no answer: stored or not, this drone is done
						mu.Lock()
						st.unknown = seq*items + items - 1
						mu.Unlock()
						return
					default: // refused (busy or shutting down): not stored
						time.Sleep(10 * time.Millisecond)
					}
				}
			})
		}
		// Signal mid-load.
		deadline := time.Now().Add(30 * time.Second)
		for batches.Load() < 300 {
			if time.Now().After(deadline) {
				return fmt.Errorf("only %d batches accepted in 30 s", batches.Load())
			}
			time.Sleep(5 * time.Millisecond)
		}
		signalAt = time.Now()
		return nil
	})
	shutdown := time.Since(signalAt)
	stop.Store(true)
	wg.Wait()

	if shutdown > 10*time.Second {
		t.Errorf("shutdown took %v, want within 10 s", shutdown)
	}
	for _, want := range []string{`"msg":"shutting down"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s", want)
		}
	}
	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	total := 0
	for drone, st := range accepted {
		total += st.items
		var frames, logs int
		if err := conn.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM telemetry WHERE drone_id = $1), (SELECT count(*) FROM logs WHERE drone_id = $1)`,
			drone).Scan(&frames, &logs); err != nil {
			t.Fatal(err)
		}
		// Frame and log seqs run per batch, so a batch refused or unanswered
		// leaves a gap and an unanswered one may add its items.
		most := st.items
		if st.unknown >= 0 {
			most += items
		}
		if frames < st.items || frames > most || logs < st.items || logs > most {
			t.Errorf("%s: %d frames and %d logs stored, %d of each accepted (at most %d stored)", drone, frames, logs, st.items, most)
		}
		if st.lastSeq < 0 {
			continue
		}
		r, found := readDroneRow(t, conn, drone)
		if !found || !r.hasLatest || r.lastSeq == nil || (*r.lastSeq != st.lastSeq && *r.lastSeq != st.unknown) {
			t.Errorf("%s: row = %+v (found %v), want its last accepted frame %d", drone, r, found, st.lastSeq)
		}
	}
	t.Logf("%d batches (%d frames, %d logs) accepted; stopped %v after SIGTERM", batches.Load(), total, total, shutdown.Round(time.Millisecond))
}

// A drone reboots with its clock reset to 1970. The new boot's items are
// dropped at ingest, nothing of them reaches the database, the drone's state
// stays on the old boot, and one CRITICAL server log says why.
func TestRebootWithAResetClockIsLoggedNotStored(t *testing.T) {
	cfg := dbConfig(t)
	cfg.DroneRowInterval = 10 * time.Millisecond
	addr := startRun(t, cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	const bootA, bootB = "6f1c1f5e-0000-4000-8000-00000000000a", "6f1c1f5e-0000-4000-8000-00000000000b"
	post := func(b contract.Batch) {
		t.Helper()
		if status := postBatch(client, addr, b); status != http.StatusAccepted {
			t.Fatalf("post: status %d", status)
		}
	}
	post(loadBatch("drn-0001", bootA, 0, "1.0.0", home, 0, 2))
	for seq := range int64(2) { // two batches of the new boot, its clock at 1970
		b := loadBatch("drn-0001", bootB, seq, "1.0.0", home, seq*3, 3)
		epoch := contract.NewTimestamp(time.Unix(5+seq, 0))
		for i := range b.Telemetry {
			b.Telemetry[i].Timestamp, b.Logs[i].Timestamp = epoch, epoch
		}
		post(b)
	}

	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	count := func(query string) (n int) {
		t.Helper()
		if err := conn.QueryRow(t.Context(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Each table has its own writer, so wait for both.
	testutil.Eventually(t, 10*time.Second, func() bool {
		return count(`SELECT count(*) FROM logs WHERE source = 'server'`) == 1 &&
			count(`SELECT count(*) FROM telemetry WHERE boot_id = '`+bootA+`'`) == 2
	})
	var msg, boot string
	var level int16
	var seq int64
	if err := conn.QueryRow(t.Context(), `SELECT level, message, boot_id::text, seq FROM logs WHERE source = 'server'`).Scan(&level, &msg, &boot, &seq); err != nil {
		t.Fatal(err)
	}
	if level != 4 || !strings.HasPrefix(msg, "clock skew: timestamps rejected") || !strings.Contains(msg, "older than the retention window") || boot != bootB || seq != contract.ServerSeqClockSkew {
		t.Fatalf("server log = level %d %q boot %s seq %d", level, msg, boot, seq)
	}
	if n := count(`SELECT count(*) FROM telemetry WHERE boot_id = '` + bootB + `'`); n != 0 {
		t.Fatalf("%d frames of the reset boot stored", n)
	}
	testutil.Eventually(t, 10*time.Second, func() bool {
		r, found := readDroneRow(t, conn, "drn-0001")
		return found && r.hasLatest && *r.lastSeq == 1
	})
	var latestBoot string
	if err := conn.QueryRow(t.Context(), `SELECT boot_id::text FROM drones WHERE drone_id = 'drn-0001'`).Scan(&latestBoot); err != nil || latestBoot != bootA {
		t.Fatalf("drone row boot = %s (%v), want the old boot", latestBoot, err)
	}
	// Still one log: the second skewed batch came within the hour.
	if n := count(`SELECT count(*) FROM logs WHERE source = 'server'`); n != 1 {
		t.Fatalf("%d server logs, want 1", n)
	}
}

// A long query holds an expired partition at start-up, so upkeep cannot drop
// it: the server still opens, because the partitions ingest needs exist, and
// leaves the drop to a later pass.
func TestServerStartsWhenAnOldPartitionCannotBeDropped(t *testing.T) {
	cfg := dbConfig(t)
	cfg.PartitionLock = 200 * time.Millisecond
	if err := store.MigrateUp(t.Context(), cfg.DatabaseURL); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	old := time.Now().UTC().Add(-cfg.Retention.Logs - 3*time.Hour).Truncate(time.Hour)
	name := "logs_p" + old.Format("2006010215")
	if _, err = conn.Exec(t.Context(), fmt.Sprintf(`CREATE TABLE %s PARTITION OF logs FOR VALUES FROM ('%s') TO ('%s')`,
		name, old.Format(time.RFC3339), old.Add(time.Hour).Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = tx.Exec(t.Context(), "LOCK TABLE "+name+" IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}

	addr := startRun(t, cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	if status := postBatch(client, addr, loadBatch("drn-0001", "6f1c1f5e-0000-4000-8000-0000000000c1", 0, "1.0.0",
		contract.Location{Lat: 52.3, Lon: 4.8}, 0, 1)); status != http.StatusAccepted {
		t.Fatalf("post: status %d", status)
	}
}

// Two clock skew logs of the same drone and boot, an interval apart: both
// use seq -2, and both are stored and both streamed; neither the shard's
// duplicate filter nor the store's key takes the second for a repeat.
func TestClockSkewLogsAnIntervalApartAreBothKept(t *testing.T) {
	cfg := dbConfig(t)
	cfg.ClockSkewLog = 300 * time.Millisecond
	addr := startRun(t, cfg)
	ws := wstest.Dial(t, "ws://"+addr+"/ws")
	ws.Subscribe("l", "logs", nil)
	client := &http.Client{Timeout: 5 * time.Second}
	const boot = "6f1c1f5e-0000-4000-8000-0000000000d1"
	ahead := contract.NewTimestamp(time.Now().Add(time.Hour)) // past CLOCK_SKEW_MAX
	post := func(seq int64) {
		t.Helper()
		b := loadBatch("drn-0001", boot, seq, "1.0.0", contract.Location{Lat: 52.3, Lon: 4.8}, seq, 1)
		b.Telemetry[0].Timestamp, b.Logs[0].Timestamp = ahead, ahead
		if status := postBatch(client, addr, b); status != http.StatusAccepted {
			t.Fatalf("post: status %d", status)
		}
	}
	// The broker applies the subscription after Dial returns: post another
	// drone's batches until one reaches it, so neither clock skew log is missed.
	stopPosting := make(chan struct{})
	posted := make(chan struct{})
	go func() {
		defer close(posted)
		for seq := int64(0); ; seq++ {
			select {
			case <-stopPosting:
				return
			case <-time.After(20 * time.Millisecond):
			}
			postBatch(client, addr, loadBatch("drn-0002", boot, seq, "1.0.0", contract.Location{Lat: 52.3, Lon: 4.8}, seq, 1))
		}
	}()
	var first struct{ Stream string }
	ws.ReadJSON(&first)
	close(stopPosting)
	<-posted
	post(0)
	time.Sleep(2 * cfg.ClockSkewLog) // well past the interval, whatever the inbox delay
	post(1)

	var streamed []string
	for len(streamed) < 2 {
		var m struct {
			Stream string
			Data   struct {
				Source, Message string
				Seq             int64
			}
		}
		ws.ReadJSON(&m) // fails the test after a few seconds without a message
		if m.Stream == "logs" && m.Data.Source == contract.SourceServer {
			if m.Data.Seq != contract.ServerSeqClockSkew || !strings.Contains(m.Data.Message, "timestamps ahead of server time") {
				t.Fatalf("streamed server log = %+v", m.Data)
			}
			streamed = append(streamed, m.Data.Message)
		}
	}

	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	testutil.Eventually(t, 10*time.Second, func() bool {
		var n int
		err := conn.QueryRow(t.Context(), `SELECT count(*) FROM logs WHERE source = 'server' AND seq = -2 AND boot_id = '`+boot+`'`).Scan(&n)
		return err == nil && n == 2
	})
}

func readPresence(t *testing.T, conn *pgx.Conn, id string) (string, *time.Time) {
	t.Helper()
	var status string
	var seen *time.Time
	err := conn.QueryRow(t.Context(), `SELECT status, last_seen_at FROM drones WHERE drone_id = $1`, id).Scan(&status, &seen)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) { // no row yet: no status
		t.Fatal(err)
	}
	return status, seen
}

// Presence end to end: a drone's flips reach its row, and after a restart
// every drone starts UNKNOWN with its stored state. One that reports turns
// Online and keeps its ordering (a late frame stays history); a silent one
// turns Offline OFFLINE_AFTER after the start.
func TestPresenceAcrossARestart(t *testing.T) {
	cfg := dbConfig(t)
	cfg.DroneRowInterval = 10 * time.Millisecond
	cfg.OfflineAfter = 2 * time.Second
	if err := store.MigrateUp(t.Context(), cfg.DatabaseURL); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	// A seeded drone that will never report, left ONLINE by an earlier run.
	if _, err = conn.Exec(t.Context(), `INSERT INTO drones (drone_id, firmware_ver, home_location, status) VALUES ('drn-0007', '0.9', point(5.1, 52.1), 'ONLINE')`); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	const boot = "6f1c1f5e-0000-4000-8000-000000000001"
	post := func(addr string, b contract.Batch) {
		t.Helper()
		if status := postBatch(client, addr, b); status != http.StatusAccepted {
			t.Fatalf("post: status %d", status)
		}
	}
	statusIs := func(id, want string) {
		t.Helper()
		testutil.Eventually(t, 10*time.Second, func() bool { s, _ := readPresence(t, conn, id); return s == want })
	}

	addr, stop := startStoppable(t, cfg)
	statusIs("drn-0007", "OFFLINE") // UNKNOWN at the start, silent since
	post(addr, loadBatch("drn-0001", boot, 0, "1.0.0", home, 0, 1))
	statusIs("drn-0001", "ONLINE")
	_, firstSeen := readPresence(t, conn, "drn-0001")
	if firstSeen == nil || time.Since(*firstSeen) > time.Minute {
		t.Fatalf("last_seen_at = %v, want about now", firstSeen)
	}
	statusIs("drn-0001", "OFFLINE")
	if _, seen := readPresence(t, conn, "drn-0001"); seen == nil || !seen.Equal(*firstSeen) {
		t.Fatalf("last_seen_at after going offline = %v, want %v", seen, firstSeen)
	}
	post(addr, loadBatch("drn-0001", boot, 1, "1.0.0", home, 10, 1)) // back: frame 10 is the latest
	statusIs("drn-0001", "ONLINE")
	testutil.Eventually(t, 10*time.Second, func() bool { r, _ := readDroneRow(t, conn, "drn-0001"); return *r.lastSeq == 10 })
	stop()

	// The restart: everything is UNKNOWN by the time the server is ready.
	cfg.OfflineAfter = 3 * time.Second
	addr, _ = startStoppable(t, cfg)
	for _, id := range []string{"drn-0001", "drn-0007"} {
		if s, _ := readPresence(t, conn, id); s != "UNKNOWN" {
			t.Fatalf("%s after the restart = %s, want UNKNOWN", id, s)
		}
	}
	// A late frame of the stored boot is history: the latest stays frame 10.
	post(addr, loadBatch("drn-0001", boot, 2, "1.0.0", home, 5, 1))
	statusIs("drn-0001", "ONLINE")
	statusIs("drn-0007", "OFFLINE")
	if r, _ := readDroneRow(t, conn, "drn-0001"); *r.lastSeq != 10 {
		t.Fatalf("last_seq = %d after a late frame, want 10", *r.lastSeq)
	}
}

// The area search end to end: a batch's position reaches the drone's row,
// and GET /api/drones?bbox finds the drone there, through the database.
func TestAreaSearchFindsADroneByItsLatestPosition(t *testing.T) {
	cfg := dbConfig(t)
	cfg.DroneRowInterval = 10 * time.Millisecond
	addr := startRun(t, cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	const boot = "6f1c1f5e-0000-4000-8000-0000000000a1"
	// loadBatch puts the drone at 52.37, 4.89 (Amsterdam).
	if status := postBatch(client, addr, loadBatch("drn-0001", boot, 0, "1.0.0", contract.Location{Lat: 52.3, Lon: 4.8}, 0, 1)); status != http.StatusAccepted {
		t.Fatalf("post: status %d", status)
	}
	inBox := func(bbox string) []string {
		t.Helper()
		resp, err := client.Get("http://" + addr + "/api/drones?bbox=" + bbox) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var page struct {
			Drones []struct {
				DroneID string `json:"drone_id"`
			} `json:"drones"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&page) != nil {
			t.Fatalf("bbox %s: status %d", bbox, resp.StatusCode)
		}
		var ids []string
		for _, d := range page.Drones {
			ids = append(ids, d.DroneID)
		}
		return ids
	}
	testutil.Eventually(t, 10*time.Second, func() bool { return fmt.Sprint(inBox("4.8,52.3,5.0,52.4")) == "[drn-0001]" })
	if got := inBox("5.0,51.0,6.0,52.0"); len(got) != 0 {
		t.Fatalf("outside the box: %v", got)
	}
}

// The log backfill end to end: lines stored through ingest come back newest
// first, and paging with next_before goes through each once.
func TestLogBackfillPagesThroughStoredLines(t *testing.T) {
	cfg := dbConfig(t)
	addr := startRun(t, cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	const boot = "6f1c1f5e-0000-4000-8000-0000000000b1"
	if status := postBatch(client, addr, loadBatch("drn-0001", boot, 0, "1.0.0", contract.Location{Lat: 52.3, Lon: 4.8}, 0, 5)); status != http.StatusAccepted {
		t.Fatalf("post: status %d", status)
	}
	type page struct {
		Lines []struct {
			Seq   int64
			Level string
		}
		NextBefore *string `json:"next_before"`
	}
	get := func(query string) page {
		t.Helper()
		resp, err := client.Get("http://" + addr + "/api/logs?drone_id=drn-0001&severity=warn&limit=2" + query) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var p page
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&p) != nil {
			t.Fatalf("status %d", resp.StatusCode)
		}
		return p
	}
	testutil.Eventually(t, 10*time.Second, func() bool { return len(get("").Lines) == 2 })
	var seqs []int64
	for p := get(""); ; {
		for _, l := range p.Lines {
			if l.Level != "WARN" {
				t.Fatalf("level %s", l.Level)
			}
			seqs = append(seqs, l.Seq)
		}
		if p.NextBefore == nil {
			break
		}
		p = get("&before=" + *p.NextBefore)
	}
	// loadBatch stamps every line with the same time: the order is by seq, descending.
	if fmt.Sprint(seqs) != "[4 3 2 1 0]" {
		t.Fatalf("paged through %v", seqs)
	}
}

// The alert engine end to end, across a restart: a breach opens one alert,
// and after the restart the breach carrying on updates that same alert,
// which resolves once the drone cools down. The database never holds a
// second alert.
func TestABreachAcrossARestartIsOneAlert(t *testing.T) {
	cfg := dbConfig(t)
	if err := store.MigrateUp(t.Context(), cfg.DatabaseURL); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	client := &http.Client{Timeout: 5 * time.Second}
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	const boot = "6f1c1f5e-0000-4000-8000-000000000001"
	hot := func(addr string, batchSeq, seq int64, temp float64) {
		t.Helper()
		b := loadBatch("drn-0001", boot, batchSeq, "1.0.0", home, seq, 1)
		b.Telemetry[0].MotorTempC = temp
		if status := postBatch(client, addr, b); status != http.StatusAccepted {
			t.Fatalf("post: status %d", status)
		}
	}
	type row struct {
		ID     string
		Status string
		Last   float32
		Count  int
	}
	rows := func() []row {
		t.Helper()
		r, err := conn.Query(t.Context(), `SELECT alert_id::text, status, last_value, breach_count FROM alerts ORDER BY opened_at`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(r, pgx.RowToStructByPos[row])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	stored := func(want string) {
		t.Helper()
		testutil.Eventually(t, 10*time.Second, func() bool { return fmt.Sprint(rows()) == want })
	}
	apiAlerts := func(addr string) string {
		t.Helper()
		resp, err := client.Get("http://" + addr + "/api/drones/drn-0001") //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var d struct {
			Drone struct {
				OpenAlerts    int    `json:"open_alerts"`
				WorstSeverity string `json:"worst_severity"`
			}
			Alerts []shard.AlertState
		}
		if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
			t.Fatal(err)
		}
		out := fmt.Sprintf("%d %s", d.Drone.OpenAlerts, d.Drone.WorstSeverity)
		for _, a := range d.Alerts {
			out += fmt.Sprintf(" %s/%s/%v/%d", a.Rule, a.Status, a.LastValue, a.BreachCount)
		}
		return out
	}

	addr, stop := startStoppable(t, cfg)
	hot(addr, 0, 0, 90)
	hot(addr, 1, 1, 92)
	testutil.Eventually(t, 10*time.Second, func() bool { return len(rows()) == 1 && rows()[0].Count == 2 })
	id := rows()[0].ID
	stored(fmt.Sprintf("[{%s ACTIVE 92 2}]", id))
	stop()

	// The restart, mid-breach: the same alert carries on.
	addr, _ = startStoppable(t, cfg)
	if got := apiAlerts(addr); got != "1 CRITICAL motor_overheat/ACTIVE/92/2" {
		t.Fatalf("after the restart: %s", got)
	}
	hot(addr, 2, 2, 95)
	stored(fmt.Sprintf("[{%s ACTIVE 95 3}]", id))
	hot(addr, 3, 3, 70)
	stored(fmt.Sprintf("[{%s RESOLVED 95 3}]", id))
	testutil.Eventually(t, 10*time.Second, func() bool { return apiAlerts(addr) == "0 " })
}

// After a restart, the open alerts the database holds are in the feed on the
// first request /readyz calls ready. Acknowledging one goes to the database;
// a resolved alert answers 409, an unknown one 404.
func TestOpenAlertsAreServedOnceReady(t *testing.T) {
	cfg := dbConfig(t)
	if err := store.MigrateUp(t.Context(), cfg.DatabaseURL); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	const (
		open     = "6f1c1f5e-0000-4000-8000-0000000000a1"
		resolved = "6f1c1f5e-0000-4000-8000-0000000000a2"
	)
	if _, err = conn.Exec(t.Context(), `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0007', '0.9', point(5.1, 52.1));
		INSERT INTO alerts (alert_id, drone_id, rule, severity, status, opened_at, first_value, last_value, peak_value, breach_count, last_breach_at)
		VALUES ('`+open+`', 'drn-0007', 'motor_overheat', 'CRITICAL', 'ACTIVE', now() - interval '5 minutes', 86, 88, 91, 4, now() - interval '1 minute');
		INSERT INTO alerts (alert_id, drone_id, rule, severity, status, opened_at, resolved_at, first_value, last_value, peak_value, breach_count, last_breach_at)
		VALUES ('`+resolved+`', 'drn-0007', 'low_battery', 'WARN', 'RESOLVED', now() - interval '1 hour', now() - interval '50 minutes', 19, 18, 17, 3, now() - interval '55 minutes')`); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	request := func(method, url string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}

	addr := startRun(t, cfg)
	testutil.Eventually(t, 10*time.Second, func() bool {
		code, _ := request(http.MethodGet, "http://"+addr+"/readyz")
		return code == http.StatusOK
	})
	_, body := request(http.MethodGet, "http://"+addr+"/api/alerts")
	var feed struct{ Alerts []shard.AlertState }
	if err := json.Unmarshal(body, &feed); err != nil || len(feed.Alerts) != 1 || feed.Alerts[0].AlertID != open || feed.Alerts[0].PeakValue != 91 {
		t.Fatalf("feed on the first ready request: %s", body)
	}

	if code, ackBody := request(http.MethodPost, "http://"+addr+"/api/alerts/"+open+"/ack"); code != http.StatusOK {
		t.Fatalf("acknowledge: %d %s", code, ackBody)
	}
	testutil.Eventually(t, 10*time.Second, func() bool {
		var status string
		return conn.QueryRow(t.Context(), `SELECT status FROM alerts WHERE alert_id = $1`, open).Scan(&status) == nil && status == "ACKNOWLEDGED"
	})
	if code, _ := request(http.MethodPost, "http://"+addr+"/api/alerts/"+resolved+"/ack"); code != http.StatusConflict {
		t.Fatalf("acknowledge a resolved alert: %d", code)
	}
	if code, _ := request(http.MethodPost, "http://"+addr+"/api/alerts/6f1c1f5e-0000-4000-8000-0000000000ff/ack"); code != http.StatusNotFound {
		t.Fatalf("acknowledge an unknown alert: %d", code)
	}
	_, body = request(http.MethodGet, "http://"+addr+"/api/alerts?status=resolved")
	if err := json.Unmarshal(body, &feed); err != nil || len(feed.Alerts) != 1 || feed.Alerts[0].AlertID != resolved {
		t.Fatalf("resolved: %s", body)
	}
}
