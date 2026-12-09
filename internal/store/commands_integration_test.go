//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/commands"
)

func pendingCommand(drone, key string, at time.Time) commands.Command {
	return commands.Command{ID: uuid.Must(uuid.NewV7()).String(), DroneID: drone, Type: commands.ReturnToBase,
		Status: commands.StatusPending, IdempotencyKey: key, CreatedAt: at, ExpiresAt: at.Add(30 * time.Second)}
}

// A command round-trips; a repeated idempotency key returns the first
// command, also under concurrent creates; keys are per drone.
func TestCommandsCreate(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES
		('drn-0001', '1.0', point(4.9, 52.3)), ('drn-0002', '1.0', point(4.9, 52.3))`)
	s := Commands{Pool: pool}
	ctx := t.Context()

	n := 750
	c := pendingCommand("drn-0001", "", at0)
	c.Type, c.Params = commands.SetReportingInterval, commands.Params{IntervalMS: &n}
	got, created, err := s.Create(ctx, c)
	if err != nil || !created {
		t.Fatalf("create = %v, %v", created, err)
	}
	if got.ID != c.ID || got.Type != c.Type || *got.Params.IntervalMS != 750 || got.Status != commands.StatusPending ||
		!got.CreatedAt.Equal(at0) || !got.ExpiresAt.Equal(at0.Add(30*time.Second)) || got.CreatedAt.Location() != time.UTC ||
		!got.DeliveredAt.IsZero() || !got.FinishedAt.IsZero() || got.Detail != "" || got.IdempotencyKey != "" {
		t.Fatalf("stored %+v", got)
	}
	if again, ok, gerr := s.Get(ctx, c.ID); gerr != nil || !ok || again.ID != c.ID {
		t.Fatalf("get = %+v, %v, %v", again, ok, gerr)
	}

	// Ten racing creates with one key make one command.
	ids := make([]string, 10)
	var made atomic.Int32
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			raced, isNew, cerr := s.Create(ctx, pendingCommand("drn-0001", "click-1", at0))
			if cerr != nil {
				t.Error(cerr)
			}
			if isNew {
				made.Add(1)
			}
			ids[i] = raced.ID
		})
	}
	wg.Wait()
	if made.Load() != 1 {
		t.Fatalf("%d racing creates made a command; want exactly 1", made.Load())
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("one key gave commands %v", ids)
		}
	}
	first, created, err := s.Create(ctx, pendingCommand("drn-0001", "click-1", at0.Add(time.Minute)))
	if err != nil || created || first.ID != ids[0] || first.IdempotencyKey != "click-1" || !first.CreatedAt.Equal(at0) {
		t.Fatalf("repeat = %+v, %v, %v", first, created, err)
	}
	if other, created, _ := s.Create(ctx, pendingCommand("drn-0002", "click-1", at0)); !created || other.ID == first.ID {
		t.Fatal("a key is per drone")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM commands`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("%d commands, %v; want 3", count, err)
	}
}

func TestCommandsCreateForADroneNotStored(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	_, _, err := Commands{Pool: pool}.Create(t.Context(), pendingCommand("drn-0404", "", at0))
	if !errors.Is(err, commands.ErrDroneNotStored) {
		t.Fatalf("err = %v", err)
	}
}

func TestCommandsGetAndRecent(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES
		('drn-0001', '1.0', point(4.9, 52.3)), ('drn-0002', '1.0', point(4.9, 52.3))`)
	s := Commands{Pool: pool}
	ctx := t.Context()
	var ids []string
	for i := range 5 {
		c := pendingCommand("drn-0001", "", at0.Add(time.Duration(i)*time.Second))
		if _, _, err := s.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	// Two at the same time sort by ID, newest (v7) first.
	same := pendingCommand("drn-0001", "", at0.Add(4*time.Second))
	if _, _, err := s.Create(ctx, same); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(ctx, pendingCommand("drn-0002", "", at0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `UPDATE commands SET status = 'FAILED', delivered_at = $2, finished_at = $3, result = '{"detail": "expired"}'
		WHERE command_id = $1`, ids[0], at0.Add(time.Second), at0.Add(2*time.Second))

	recent, err := s.Recent(ctx, "drn-0001", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 3 || recent[0].ID != same.ID || recent[1].ID != ids[4] || recent[2].ID != ids[3] {
		t.Fatalf("recent = %v", recent)
	}
	all, _ := s.Recent(ctx, "drn-0001", 20)
	if len(all) != 6 {
		t.Fatalf("%d commands of drn-0001; want 6", len(all))
	}
	old := all[5]
	if old.ID != ids[0] || old.Status != commands.StatusFailed || old.Detail != "expired" ||
		!old.DeliveredAt.Equal(at0.Add(time.Second)) || !old.FinishedAt.Equal(at0.Add(2*time.Second)) {
		t.Fatalf("finished command %+v", old)
	}
	if _, ok, err := s.Get(ctx, uuid.NewString()); ok || err != nil {
		t.Fatalf("get of no command = %v, %v", ok, err)
	}
}

func TestCommandsReportDatabaseErrors(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.9, 52.3))`)
	s := Commands{Pool: pool}
	// A row whose params no command has fails to read.
	mustExec(t, pool, `INSERT INTO commands (command_id, drone_id, type, params, status, idempotency_key, expires_at)
		VALUES ($1, 'drn-0001', 'RETURN_TO_BASE', '[1]', 'PENDING', 'bad', now())`, idA)
	if _, _, err := s.Get(t.Context(), idA); err == nil {
		t.Fatal("read a command with bad params")
	}
	if _, err := s.Recent(t.Context(), "drn-0001", 5); err == nil {
		t.Fatal("listed a command with bad params")
	}
	if _, _, err := s.Create(t.Context(), pendingCommand("drn-0001", "bad", at0)); err == nil {
		t.Fatal("returned a command with bad params")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := s.Create(ctx, pendingCommand("drn-0001", "", at0)); err == nil || errors.Is(err, commands.ErrDroneNotStored) {
		t.Fatalf("create on a canceled context = %v", err)
	}
}

// Pending lists a drone's unexpired Pending commands, oldest first.
func TestCommandsPending(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES
		('drn-0001', '1.0', point(4.9, 52.3)), ('drn-0002', '1.0', point(4.9, 52.3))`)
	s := Commands{Pool: pool}
	ctx := t.Context()
	create := func(drone string, at time.Time) string {
		c := pendingCommand(drone, "", at)
		if _, _, err := s.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	expired := create("drn-0001", at0.Add(-31*time.Second)) // expires at at0-1s
	newer := create("drn-0001", at0.Add(2*time.Second))
	older := create("drn-0001", at0.Add(time.Second))
	delivered := create("drn-0001", at0)
	create("drn-0002", at0)
	mustExec(t, pool, `UPDATE commands SET status = 'DELIVERED' WHERE command_id = $1`, delivered)

	got, err := s.Pending(ctx, "drn-0001", at0)
	if err != nil || len(got) != 2 || got[0].ID != older || got[1].ID != newer {
		t.Fatalf("pending = %+v, %v; want [%s %s], not expired %s or delivered %s", got, err, older, newer, expired, delivered)
	}
	// Exactly at its expiry a command is expired.
	if got, _ := s.Pending(ctx, "drn-0001", at0.Add(31*time.Second)); len(got) != 1 || got[0].ID != newer {
		t.Fatalf("at older's expiry = %+v", got)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Pending(ctx2, "drn-0001", at0); err == nil {
		t.Fatal("no error on a canceled context")
	}
}

type commandRow struct {
	status              string
	delivered, finished *time.Time
	result, late        *string
}

func readCommand(t *testing.T, s Commands, id string) commandRow {
	t.Helper()
	var r commandRow
	if err := s.Pool.QueryRow(t.Context(), `SELECT status, delivered_at, finished_at, result::text, late_result::text
		FROM commands WHERE command_id = $1`, id).Scan(&r.status, &r.delivered, &r.finished, &r.result, &r.late); err != nil {
		t.Fatal(err)
	}
	return r
}

// Guarded moves against PostgreSQL: receipt only from Pending, a result from
// Pending or Delivered, nothing out of a final state, and only for the
// command's own drone.
func TestCommandsMove(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.9, 52.3))`)
	s := Commands{Pool: pool}
	ctx := t.Context()
	a, b := pendingCommand("drn-0001", "", at0), pendingCommand("drn-0001", "", at0)
	for _, c := range []commands.Command{a, b} {
		if _, _, err := s.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, moved, err := s.Move(ctx, a.ID, "drn-0002", commands.StatusDelivered, at0, ""); moved || err != nil {
		t.Fatalf("another drone moved it: %v, %v", moved, err)
	}
	got, moved, err := s.Move(ctx, a.ID, "drn-0001", commands.StatusDelivered, at0.Add(time.Second), "")
	if err != nil || !moved || got.Status != commands.StatusDelivered || !got.DeliveredAt.Equal(at0.Add(time.Second)) {
		t.Fatalf("receipt = %+v, %v, %v", got, moved, err)
	}
	if _, again, _ := s.Move(ctx, a.ID, "drn-0001", commands.StatusDelivered, at0.Add(2*time.Second), ""); again {
		t.Fatal("a repeated receipt moved it")
	}
	got, moved, err = s.Move(ctx, a.ID, "drn-0001", commands.StatusCompleted, at0.Add(3*time.Second), "")
	if err != nil || !moved || got.Status != commands.StatusCompleted || !got.FinishedAt.Equal(at0.Add(3*time.Second)) || got.Detail != "" {
		t.Fatalf("result = %+v, %v, %v", got, moved, err)
	}
	if r := readCommand(t, s, a.ID); r.result == nil || *r.result != "{}" || !r.delivered.Equal(at0.Add(time.Second)) {
		t.Fatalf("row %+v", r)
	}
	for _, to := range []commands.Status{commands.StatusFailed, commands.StatusTimedOut, commands.StatusDelivered} {
		if _, out, _ := s.Move(ctx, a.ID, "drn-0001", to, at0.Add(time.Minute), "x"); out {
			t.Fatalf("a completed command moved to %s", to)
		}
	}
	// A failure straight from Pending keeps its reason.
	got, moved, _ = s.Move(ctx, b.ID, "drn-0001", commands.StatusFailed, at0, "already charging")
	if !moved || got.Detail != "already charging" || !got.DeliveredAt.IsZero() {
		t.Fatalf("failure = %+v, %v", got, moved)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := s.Move(ctx2, b.ID, "drn-0001", commands.StatusFailed, at0, ""); err == nil {
		t.Fatal("no error on a canceled context")
	}
}

// The sweep times out open commands whose deadline has come, and nothing
// else; a result after it changes nothing, and RecordLate keeps it aside.
func TestCommandsSweepAndLateResults(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES ('drn-0001', '1.0', point(4.9, 52.3))`)
	s := Commands{Pool: pool}
	ctx := t.Context()
	due, delivered, later, done := pendingCommand("drn-0001", "", at0), pendingCommand("drn-0001", "", at0),
		pendingCommand("drn-0001", "", at0.Add(time.Second)), pendingCommand("drn-0001", "", at0)
	for _, c := range []commands.Command{due, delivered, later, done} {
		if _, _, err := s.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	_, _, _ = s.Move(ctx, delivered.ID, "drn-0001", commands.StatusDelivered, at0, "")
	_, _, _ = s.Move(ctx, done.ID, "drn-0001", commands.StatusCompleted, at0, "")

	swept, err := s.Sweep(ctx, at0.Add(30*time.Second)) // due and delivered expire exactly now
	if err != nil || len(swept) != 2 {
		t.Fatalf("sweep = %+v, %v", swept, err)
	}
	for _, c := range swept {
		if c.Status != commands.StatusTimedOut || !c.FinishedAt.Equal(at0.Add(30*time.Second)) || (c.ID != due.ID && c.ID != delivered.ID) {
			t.Fatalf("swept %+v", c)
		}
	}
	if again, _ := s.Sweep(ctx, at0.Add(30*time.Second)); len(again) != 0 {
		t.Fatalf("swept twice: %+v", again)
	}

	// A late result: no move, the row stays Timed Out, the report is kept.
	if _, moved, _ := s.Move(ctx, due.ID, "drn-0001", commands.StatusCompleted, at0.Add(time.Minute), ""); moved {
		t.Fatal("a result after Timed Out moved it")
	}
	if kept, err := s.RecordLate(ctx, due.ID, "completed", []byte(`{"state": "completed"}`)); err != nil || !kept {
		t.Fatalf("record late = %v, %v", kept, err)
	}
	r := readCommand(t, s, due.ID)
	if r.status != "TIMED_OUT" || !r.finished.Equal(at0.Add(30*time.Second)) || r.late == nil || *r.late != `{"state": "completed"}` || r.result != nil {
		t.Fatalf("row after a late result %+v", r)
	}
	// A copy, or a receipt after it, is not kept again; another result is.
	for _, state := range []string{"completed", "received"} {
		if kept, err := s.RecordLate(ctx, due.ID, state, []byte(`{"state": "`+state+`", "copy": true}`)); err != nil || kept {
			t.Fatalf("%s: kept again = %v, %v", state, kept, err)
		}
	}
	if kept, _ := s.RecordLate(ctx, due.ID, "failed", []byte(`{"state": "failed"}`)); !kept {
		t.Fatal("a late failure after a late completion was not kept")
	}
	if r := readCommand(t, s, due.ID); *r.late != `{"state": "failed"}` {
		t.Fatalf("late_result %s", *r.late)
	}
	// A receipt is kept when it is all there is.
	if kept, _ := s.RecordLate(ctx, delivered.ID, "received", []byte(`{"state": "received"}`)); !kept {
		t.Fatal("a first late receipt was not kept")
	}
	if r := readCommand(t, s, done.ID); r.status != "COMPLETED" {
		t.Fatalf("the sweep changed a completed command: %s", r.status)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Sweep(ctx2, at0); err == nil {
		t.Fatal("sweep: no error on a canceled context")
	}
	if _, err := s.RecordLate(ctx2, due.ID, "failed", []byte(`{}`)); err == nil {
		t.Fatal("record late: no error on a canceled context")
	}
}
