//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/pgtest"
	"drone-telemetry/internal/testutil/wstest"
)

// startRun runs the server in-process on cfg until the test ends, and
// returns its address.
func startRun(t *testing.T, cfg Config) string {
	t.Helper()
	var logs testutil.SyncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewJSONHandler(&logs, nil)), cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run = %v", err)
		}
	})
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
	return addr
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
	// Dial returns before the broker registers the client: post another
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
