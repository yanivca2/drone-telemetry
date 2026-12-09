package store

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

func TestDroneUpdatesMerge(t *testing.T) {
	t.Parallel()
	home := contract.Location{Lat: 52.3, Lon: 4.8}
	first := &LatestState{BootID: testBoot, TelemetryFrame: contract.TelemetryFrame{Seq: 1}}
	second := &LatestState{BootID: testBoot, TelemetryFrame: contract.TelemetryFrame{Seq: 2}}
	u := DroneUpdate{DroneID: "drn-0001", Create: true, Home: home, FirmwareVer: "1.0", Latest: first}
	u.merge(&DroneUpdate{DroneID: "drn-0001", FirmwareVer: "1.0"})
	if !u.Create || u.Home != home || u.Latest != first || u.UpdateFirmware {
		t.Fatalf("after an empty update: %+v", u)
	}
	u.merge(&DroneUpdate{DroneID: "drn-0001", FirmwareVer: "2.0", UpdateFirmware: true, Latest: second})
	if !u.Create || u.FirmwareVer != "2.0" || !u.UpdateFirmware || u.Latest != second {
		t.Fatalf("after a firmware and latest update: %+v", u)
	}
	u.merge(&DroneUpdate{DroneID: "drn-0001", FirmwareVer: "1.0", Latest: first}) // firmware unchanged
	if u.FirmwareVer != "2.0" || !u.UpdateFirmware {
		t.Fatalf("an update without a firmware change lost the pending one: %+v", u)
	}
	var v DroneUpdate
	v.merge(&DroneUpdate{DroneID: "drn-0002", Create: true, Home: home, FirmwareVer: "1.0"})
	if !v.Create || v.Home != home || v.FirmwareVer != "1.0" {
		t.Fatalf("a create merged into nothing: %+v", v)
	}
	v.UpdateFirmware, v.FirmwareVer = true, "3.0"
	v.merge(&DroneUpdate{DroneID: "drn-0002", Create: true, Home: home, FirmwareVer: "1.0"})
	if v.FirmwareVer != "3.0" {
		t.Fatalf("a create overwrote a pending firmware change: %+v", v)
	}

	// The newest presence wins; an update without one keeps it.
	seen := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	v.merge(&DroneUpdate{DroneID: "drn-0002", Status: "ONLINE", LastSeenAt: seen})
	v.merge(&DroneUpdate{DroneID: "drn-0002", Status: "OFFLINE", LastSeenAt: seen.Add(time.Second)})
	v.merge(&DroneUpdate{DroneID: "drn-0002", Latest: first})
	v.merge(&DroneUpdate{DroneID: "drn-0002", LastSeenAt: seen}) // older: ignored
	if v.Status != "OFFLINE" || !v.LastSeenAt.Equal(seen.Add(time.Second)) {
		t.Fatalf("presence after merges: %+v", v)
	}
}

func TestDroneWriterMergesPendingChanges(t *testing.T) {
	t.Parallel()
	w := NewDroneWriter(nil, time.Hour, nil)
	w.Add(DroneUpdate{DroneID: "drn-0001", Create: true, FirmwareVer: "1.0"})
	w.Add(DroneUpdate{DroneID: "drn-0001", FirmwareVer: "2.0", UpdateFirmware: true})
	w.Add(DroneUpdate{DroneID: "drn-0002", Create: true, FirmwareVer: "1.0"})
	if st := w.Stats(); st.Pending != 2 {
		t.Fatalf("stats = %+v, want 2 drones pending", st)
	}
	if u := w.pending["drn-0001"]; !u.Create || u.FirmwareVer != "2.0" {
		t.Fatalf("merged = %+v", u)
	}
	// Never started: Close reports what is left without waiting.
	if err := w.Close(t.Context()); err == nil || !strings.Contains(err.Error(), "2 drones") {
		t.Fatalf("Close = %v", err)
	}
}

func TestDroneWriterKeepsChangesWhileTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w := NewDroneWriter(pool, 10*time.Millisecond, nil)
	w.Start(t.Context())
	w.Add(DroneUpdate{DroneID: "drn-0001", Create: true, FirmwareVer: "1.0"})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "1 drones") {
		t.Fatalf("Close = %v, want the change reported unwritten", err)
	}
	if st := w.Stats(); st.Failed != 0 || st.Pending != 1 {
		t.Fatalf("stats = %+v", st)
	}
	if err := w.Close(t.Context()); err == nil {
		t.Fatal("a second Close forgot the change")
	}
}

// A change added while a flush is in flight is merged with that flush's
// changes if it fails, the newer values winning.
func TestDroneWriterMergesIntoAFailedFlush(t *testing.T) {
	t.Parallel()
	// A server that accepts connections and never answers: each flush waits
	// out the 1 s connect timeout, then fails in a way worth retrying.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			defer func() { _ = c.Close() }()
		}
	}()
	pool, err := pgxpool.New(t.Context(), "postgres://u:p@"+ln.Addr().String()+"/db?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Flushes 2 s apart, so a failed flush's changes wait in pending a while.
	w := NewDroneWriter(pool, 2*time.Second, nil)
	w.Start(t.Context())
	w.Add(DroneUpdate{DroneID: "drn-0001", Create: true, FirmwareVer: "1.0"})
	testutil.Eventually(t, 10*time.Second, func() bool { return w.Stats().Pending == 0 }) // taken by a flush
	w.Add(DroneUpdate{DroneID: "drn-0001", FirmwareVer: "2.0", UpdateFirmware: true})
	testutil.Eventually(t, 10*time.Second, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		u := w.pending["drn-0001"]
		return u != nil && u.Create && u.FirmwareVer == "2.0" && u.UpdateFirmware
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil {
		t.Fatal("Close reported the change written")
	}
}

// A flush the database refuses is written again drone by drone: only the
// refused drone's change is dropped, and one that fails for a reason worth
// retrying waits for the next flush.
func TestDroneWriterRefusedFlushCostsOnlyTheRefused(t *testing.T) {
	t.Parallel()
	var logs testutil.SyncBuffer
	w := NewDroneWriter(nil, time.Hour, slog.New(slog.NewTextHandler(&logs, nil)))
	refused := &pgconn.PgError{Code: "22021"}
	var calls int
	w.send = func(_ context.Context, us map[string]*DroneUpdate) error {
		calls++
		if len(us) > 1 {
			return refused
		}
		switch {
		case us["drn-bad"] != nil:
			return refused
		case us["drn-busy"] != nil:
			return &pgconn.PgError{Code: "57014"}
		}
		return nil
	}
	for _, id := range []string{"drn-good", "drn-bad", "drn-busy"} {
		w.Add(DroneUpdate{DroneID: id, Create: true, FirmwareVer: "1.0"})
	}
	if w.flush(t.Context()) {
		t.Fatal("flush reported done with a change to retry")
	}
	if st := w.Stats(); calls != 4 || st.Written != 1 || st.Failed != 1 || st.Pending != 1 || w.pending["drn-busy"] == nil {
		t.Fatalf("calls = %d, stats = %+v, pending = %v", calls, st, w.pending)
	}
	if out := logs.String(); !strings.Contains(out, "drn-bad") || !strings.Contains(out, "retrying") {
		t.Fatalf("logs:\n%s", out)
	}
}

func TestDroneWriterWithNothingToWrite(t *testing.T) {
	t.Parallel()
	w := NewDroneWriter(nil, time.Millisecond, nil)
	w.Start(t.Context())
	if err := w.Close(t.Context()); err != nil { // its final flush finds nothing
		t.Fatalf("Close = %v", err)
	}
}
