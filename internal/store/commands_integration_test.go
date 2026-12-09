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
