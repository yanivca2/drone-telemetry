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
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/commands"
)

// The database's clock sets command times and decides deadlines, so these
// tests steer it through the timeout a command is created with (a negative
// one makes a command already past its deadline) and by setting created_at
// where order matters.

const open = time.Hour // a deadline far off

func pendingCommand(drone, key string) commands.Command {
	return commands.Command{ID: uuid.Must(uuid.NewV7()).String(), DroneID: drone, Type: commands.ReturnToBase,
		Status: commands.StatusPending, IdempotencyKey: key}
}

func twoDrones(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location) VALUES
		('drn-0001', '1.0', point(4.9, 52.3)), ('drn-0002', '1.0', point(4.9, 52.3))`)
}

// create stores a Pending command of drone that expires timeout from now.
func create(t *testing.T, s Commands, drone string, timeout time.Duration) commands.Command {
	t.Helper()
	c, _, err := s.Create(t.Context(), pendingCommand(drone, ""), timeout)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustGet(t *testing.T, s Commands, id string) commands.Command {
	t.Helper()
	c, ok, err := s.Get(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("get %s = %v, %v", id, ok, err)
	}
	return c
}

// A command round-trips with the database's times; a repeated idempotency
// key returns the first command, also under concurrent creates; keys are
// per drone.
func TestCommandsCreate(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	twoDrones(t, pool)
	s := Commands{DB: pool}
	ctx := t.Context()

	n := 750
	c := pendingCommand("drn-0001", "")
	c.Type, c.Params = commands.SetReportingInterval, commands.Params{IntervalMS: &n}
	before := time.Now()
	got, created, err := s.Create(ctx, c, 30*time.Second)
	if err != nil || !created {
		t.Fatalf("create = %v, %v", created, err)
	}
	if got.ID != c.ID || got.Type != c.Type || *got.Params.IntervalMS != 750 || got.Status != commands.StatusPending ||
		got.ExpiresAt.Sub(got.CreatedAt) != 30*time.Second || got.CreatedAt.Location() != time.UTC ||
		got.CreatedAt.Before(before.Add(-time.Minute)) || got.CreatedAt.After(time.Now().Add(time.Minute)) ||
		!got.DeliveredAt.IsZero() || !got.FinishedAt.IsZero() || got.Detail != "" || got.IdempotencyKey != "" || got.LateResult != nil {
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
			raced, isNew, cerr := s.Create(ctx, pendingCommand("drn-0001", "click-1"), open)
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
	firstAt := mustGet(t, s, ids[0]).CreatedAt
	first, created, err := s.Create(ctx, pendingCommand("drn-0001", "click-1"), 2*open)
	if err != nil || created || first.ID != ids[0] || first.IdempotencyKey != "click-1" || !first.CreatedAt.Equal(firstAt) ||
		first.ExpiresAt.Sub(first.CreatedAt) != open {
		t.Fatalf("repeat = %+v, %v, %v", first, created, err)
	}
	if other, created, _ := s.Create(ctx, pendingCommand("drn-0002", "click-1"), open); !created || other.ID == first.ID {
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
	_, _, err := Commands{DB: pool}.Create(t.Context(), pendingCommand("drn-0404", ""), open)
	if !errors.Is(err, commands.ErrDroneNotStored) {
		t.Fatalf("err = %v", err)
	}
}

func TestCommandsGetAndRecent(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	twoDrones(t, pool)
	s := Commands{DB: pool}
	ctx := t.Context()
	var ids []string
	for i := range 5 {
		c := create(t, s, "drn-0001", open)
		mustExec(t, pool, `UPDATE commands SET created_at = $2 WHERE command_id = $1`, c.ID, at0.Add(time.Duration(i)*time.Second))
		ids = append(ids, c.ID)
	}
	// Two at the same time sort by ID, newest (v7) first.
	same := create(t, s, "drn-0001", open)
	mustExec(t, pool, `UPDATE commands SET created_at = $2 WHERE command_id = $1`, same.ID, at0.Add(4*time.Second))
	create(t, s, "drn-0002", open)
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
	s := Commands{DB: pool}
	// A row whose params no command has fails to read.
	mustExec(t, pool, `INSERT INTO commands (command_id, drone_id, type, params, status, idempotency_key, expires_at)
		VALUES ($1, 'drn-0001', 'RETURN_TO_BASE', '[1]', 'PENDING', 'bad', now())`, idA)
	if _, _, err := s.Get(t.Context(), idA); err == nil {
		t.Fatal("read a command with bad params")
	}
	if _, err := s.Recent(t.Context(), "drn-0001", 5); err == nil {
		t.Fatal("listed a command with bad params")
	}
	if _, _, err := s.Create(t.Context(), pendingCommand("drn-0001", "bad"), open); err == nil {
		t.Fatal("returned a command with bad params")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := s.Create(ctx, pendingCommand("drn-0001", ""), open); err == nil || errors.Is(err, commands.ErrDroneNotStored) {
		t.Fatalf("create on a canceled context = %v", err)
	}
}

// Pending lists a drone's Pending commands before their deadline, oldest
// first.
func TestCommandsPending(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	twoDrones(t, pool)
	s := Commands{DB: pool}
	ctx := t.Context()
	expired := create(t, s, "drn-0001", -time.Second)
	newer := create(t, s, "drn-0001", open)
	older := create(t, s, "drn-0001", open)
	mustExec(t, pool, `UPDATE commands SET created_at = created_at - interval '1 minute' WHERE command_id = $1`, older.ID)
	delivered := create(t, s, "drn-0001", open)
	create(t, s, "drn-0002", open)
	mustExec(t, pool, `UPDATE commands SET status = 'DELIVERED' WHERE command_id = $1`, delivered.ID)

	got, err := s.Pending(ctx, "drn-0001")
	if err != nil || len(got) != 2 || got[0].ID != older.ID || got[1].ID != newer.ID {
		t.Fatalf("pending = %+v, %v; want [%s %s], not expired %s or delivered %s", got, err, older.ID, newer.ID, expired.ID, delivered.ID)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Pending(ctx2, "drn-0001"); err == nil {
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
	rows, err := s.DB.Query(t.Context(), `SELECT status, delivered_at, finished_at, result::text, late_result::text
		FROM commands WHERE command_id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("no command %s", id)
	}
	if err := rows.Scan(&r.status, &r.delivered, &r.finished, &r.result, &r.late); err != nil {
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
	twoDrones(t, pool)
	s := Commands{DB: pool}
	ctx := t.Context()
	a, b := create(t, s, "drn-0001", open), create(t, s, "drn-0001", open)
	if _, moved, err := s.Move(ctx, a.ID, "drn-0002", commands.StatusDelivered, ""); moved || err != nil {
		t.Fatalf("another drone moved it: %v, %v", moved, err)
	}
	got, moved, err := s.Move(ctx, a.ID, "drn-0001", commands.StatusDelivered, "")
	if err != nil || !moved || got.Status != commands.StatusDelivered || got.DeliveredAt.Before(got.CreatedAt) {
		t.Fatalf("receipt = %+v, %v, %v", got, moved, err)
	}
	if _, again, _ := s.Move(ctx, a.ID, "drn-0001", commands.StatusDelivered, ""); again {
		t.Fatal("a repeated receipt moved it")
	}
	got, moved, err = s.Move(ctx, a.ID, "drn-0001", commands.StatusCompleted, "")
	if err != nil || !moved || got.Status != commands.StatusCompleted || got.FinishedAt.Before(got.DeliveredAt) || got.Detail != "" {
		t.Fatalf("result = %+v, %v, %v", got, moved, err)
	}
	if r := readCommand(t, s, a.ID); r.result == nil || *r.result != "{}" {
		t.Fatalf("row %+v", r)
	}
	for _, to := range []commands.Status{commands.StatusFailed, commands.StatusTimedOut, commands.StatusDelivered} {
		if _, out, _ := s.Move(ctx, a.ID, "drn-0001", to, "x"); out {
			t.Fatalf("a completed command moved to %s", to)
		}
	}
	// A failure straight from Pending keeps its reason.
	got, moved, _ = s.Move(ctx, b.ID, "drn-0001", commands.StatusFailed, "already charging")
	if !moved || got.Detail != "already charging" || !got.DeliveredAt.IsZero() {
		t.Fatalf("failure = %+v, %v", got, moved)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := s.Move(ctx2, b.ID, "drn-0001", commands.StatusFailed, ""); err == nil {
		t.Fatal("no error on a canceled context")
	}
}

// The deadline decides, by the database's clock, to the microsecond.
// Inside one transaction now() stays put, so deadlines are set exactly: a
// report a microsecond before expires_at moves the command; one at it, or
// after, does not, though nothing has swept it, and such a command is no
// longer handed out; the sweep takes exactly those at or past it.
func TestCommandsDeadline(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	twoDrones(t, pool)
	ctx := t.Context()
	tx, berr := pool.Begin(ctx)
	if berr != nil {
		t.Fatal(berr)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	s := Commands{DB: tx}
	at := func(offset string) commands.Command {
		t.Helper()
		c, _, err := s.Create(ctx, pendingCommand("drn-0001", ""), open)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE commands SET expires_at = now() + $2::interval WHERE command_id = $1`, c.ID, offset); err != nil {
			t.Fatal(err)
		}
		return c
	}
	before, exactly, after := at("1 microsecond"), at("0"), at("-1 microsecond")
	sweptOut := at("1 microsecond") // stays open through the sweep

	if got, _ := s.Pending(ctx, "drn-0001"); len(got) != 2 || got[0].ID != before.ID || got[1].ID != sweptOut.ID {
		t.Fatalf("pending = %+v; want only the two before their deadline", got)
	}
	if _, moved, err := s.Move(ctx, before.ID, "drn-0001", commands.StatusDelivered, ""); err != nil || !moved {
		t.Fatalf("a microsecond before the deadline: %v, %v", moved, err)
	}
	for _, c := range []commands.Command{exactly, after} {
		for _, to := range []commands.Status{commands.StatusDelivered, commands.StatusCompleted} {
			if _, moved, err := s.Move(ctx, c.ID, "drn-0001", to, ""); err != nil || moved {
				t.Fatalf("%s at or after the deadline: %v, %v", to, moved, err)
			}
		}
		if r := readCommand(t, s, c.ID); r.status != "PENDING" {
			t.Fatalf("at or after the deadline, unswept: %s", r.status)
		}
	}
	swept, err := s.Sweep(ctx)
	if err != nil || len(swept) != 2 {
		t.Fatalf("sweep = %+v, %v", swept, err)
	}
	for _, c := range swept {
		if c.ID != exactly.ID && c.ID != after.ID {
			t.Fatalf("swept %s, which was before its deadline", c.ID)
		}
	}
}

// The sweep times out open commands whose deadline has come, and nothing
// else; RecordLate keeps a late report aside, with when it came, once.
func TestCommandsSweepAndLateResults(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	twoDrones(t, pool)
	s := Commands{DB: pool}
	ctx := t.Context()
	due := create(t, s, "drn-0001", -time.Millisecond)
	delivered := create(t, s, "drn-0001", open)
	later := create(t, s, "drn-0001", open)
	done := create(t, s, "drn-0001", open)
	for _, m := range []struct {
		id string
		to commands.Status
	}{{delivered.ID, commands.StatusDelivered}, {done.ID, commands.StatusCompleted}} {
		if _, moved, err := s.Move(ctx, m.id, "drn-0001", m.to, ""); err != nil || !moved {
			t.Fatalf("move to %s = %v, %v", m.to, moved, err)
		}
	}
	// Delivered, then its deadline passes.
	mustExec(t, pool, `UPDATE commands SET expires_at = now() - interval '1 millisecond' WHERE command_id = $1`, delivered.ID)

	swept, err := s.Sweep(ctx)
	if err != nil || len(swept) != 2 {
		t.Fatalf("sweep = %+v, %v", swept, err)
	}
	for _, c := range swept {
		if c.Status != commands.StatusTimedOut || c.FinishedAt.Before(c.ExpiresAt) || (c.ID != due.ID && c.ID != delivered.ID) {
			t.Fatalf("swept %+v", c)
		}
	}
	if again, _ := s.Sweep(ctx); len(again) != 0 {
		t.Fatalf("swept twice: %+v", again)
	}

	// A late result: no move, the row stays Timed Out, the report is kept
	// with when it came.
	if _, moved, _ := s.Move(ctx, due.ID, "drn-0001", commands.StatusCompleted, ""); moved {
		t.Fatal("a result after Timed Out moved it")
	}
	stood, kept, err := s.RecordLate(ctx, due.ID, "completed", []byte(`{"state": "completed"}`))
	if err != nil || !kept || stood.LateResult == nil || stood.LateResult.State != "completed" || stood.LateResult.ReceivedAt.Before(stood.ExpiresAt) ||
		stood.LateResult.ReceivedAt.Location() != time.UTC || stood.Status != commands.StatusTimedOut {
		t.Fatalf("record late = %+v (%+v), %v, %v", stood, stood.LateResult, kept, err)
	}
	if r := readCommand(t, s, due.ID); r.status != "TIMED_OUT" || r.late == nil || r.result != nil {
		t.Fatalf("row after a late result %+v", r)
	}
	// A copy, or a receipt after it, is not kept again; another result is.
	for _, state := range []string{"completed", "received"} {
		if _, kept, err := s.RecordLate(ctx, due.ID, state, []byte(`{"state": "`+state+`", "copy": true}`)); err != nil || kept {
			t.Fatalf("%s: kept again = %v, %v", state, kept, err)
		}
	}
	if _, kept, _ := s.RecordLate(ctx, due.ID, "failed", []byte(`{"state": "failed", "detail": "expired"}`)); !kept {
		t.Fatal("a late failure after a late completion was not kept")
	}
	if got := mustGet(t, s, due.ID).LateResult; got.State != "failed" || got.Detail != "expired" {
		t.Fatalf("late_result %+v", got)
	}
	// A receipt is kept when it is all there is.
	if _, kept, _ := s.RecordLate(ctx, delivered.ID, "received", []byte(`{"state": "received"}`)); !kept {
		t.Fatal("a first late receipt was not kept")
	}
	if r := readCommand(t, s, done.ID); r.status != "COMPLETED" {
		t.Fatalf("the sweep changed a completed command: %s", r.status)
	}
	if r := readCommand(t, s, later.ID); r.status != "PENDING" {
		t.Fatalf("the sweep changed a command before its deadline: %s", r.status)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Sweep(ctx2); err == nil {
		t.Fatal("sweep: no error on a canceled context")
	}
	if _, _, err := s.RecordLate(ctx2, due.ID, "failed", []byte(`{}`)); err == nil {
		t.Fatal("record late: no error on a canceled context")
	}
}
