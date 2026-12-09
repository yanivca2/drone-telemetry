package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/commands"
)

// Commands keeps commands in the commands table (data layer design,
// "Write paths and idempotency": commands). It implements commands.Store.
type Commands struct{ Pool *pgxpool.Pool }

// commandColumns are the columns scanCommand reads.
const commandColumns = `command_id::text, drone_id, type, params, status, coalesce(idempotency_key, ''),
	created_at, expires_at, delivered_at, finished_at, coalesce(result->>'detail', '')`

// Create inserts a Pending command. A repeat of a drone's idempotency key
// meets commands_idempotency and inserts nothing; the first command is
// returned instead.
func (s Commands) Create(ctx context.Context, c commands.Command) (commands.Command, bool, error) {
	params, _ := json.Marshal(c.Params) //nolint:errchkjson // plain values
	var key *string
	if c.IdempotencyKey != "" {
		key = &c.IdempotencyKey
	}
	// A failed query reports its error through the rows.
	rows, _ := s.Pool.Query(ctx, `INSERT INTO commands
		(command_id, drone_id, type, params, status, idempotency_key, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (drone_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
		RETURNING `+commandColumns,
		c.ID, c.DroneID, c.Type, params, c.Status, key, c.CreatedAt, c.ExpiresAt)
	made, err := pgx.CollectRows(rows, scanCommand)
	switch {
	case isForeignKey(err):
		return commands.Command{}, false, commands.ErrDroneNotStored
	case err != nil:
		return commands.Command{}, false, fmt.Errorf("store: create command: %w", err)
	case len(made) == 1:
		return made[0], true, nil
	}
	// The key was used before: the first command with it. Commands are
	// never deleted while their key can matter, so it is there.
	rows, _ = s.Pool.Query(ctx, `SELECT `+commandColumns+` FROM commands
		WHERE drone_id = $1 AND idempotency_key = $2`, c.DroneID, c.IdempotencyKey)
	first, err := pgx.CollectExactlyOneRow(rows, scanCommand)
	if err != nil {
		return commands.Command{}, false, fmt.Errorf("store: command for idempotency key: %w", err)
	}
	return first, false, nil
}

// Get returns a command, and false if there is no such command.
func (s Commands) Get(ctx context.Context, id string) (commands.Command, bool, error) {
	rows, _ := s.Pool.Query(ctx, `SELECT `+commandColumns+` FROM commands WHERE command_id = $1::uuid`, id)
	c, err := pgx.CollectExactlyOneRow(rows, scanCommand)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return commands.Command{}, false, nil
	case err != nil:
		return commands.Command{}, false, fmt.Errorf("store: get command: %w", err)
	}
	return c, true, nil
}

// Recent returns a drone's newest commands, newest first, at most limit.
func (s Commands) Recent(ctx context.Context, droneID string, limit int) ([]commands.Command, error) {
	rows, _ := s.Pool.Query(ctx, `SELECT `+commandColumns+` FROM commands WHERE drone_id = $1
		ORDER BY created_at DESC, command_id DESC LIMIT $2`, droneID, limit)
	found, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return nil, fmt.Errorf("store: recent commands: %w", err)
	}
	return found, nil
}

// Pending returns a drone's Pending commands that expire after now, oldest
// first, through the partial index commands_open.
func (s Commands) Pending(ctx context.Context, droneID string, now time.Time) ([]commands.Command, error) {
	rows, _ := s.Pool.Query(ctx, `SELECT `+commandColumns+` FROM commands
		WHERE drone_id = $1 AND status = 'PENDING' AND expires_at > $2
		ORDER BY created_at, command_id`, droneID, now)
	found, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return nil, fmt.Errorf("store: pending commands: %w", err)
	}
	return found, nil
}

// scanCommand reads a row of commandColumns.
func scanCommand(row pgx.CollectableRow) (commands.Command, error) {
	var c commands.Command
	var delivered, finished *time.Time
	// params is jsonb, decoded into Params.
	if err := row.Scan(&c.ID, &c.DroneID, &c.Type, &c.Params, &c.Status, &c.IdempotencyKey,
		&c.CreatedAt, &c.ExpiresAt, &delivered, &finished, &c.Detail); err != nil {
		return c, err
	}
	c.CreatedAt, c.ExpiresAt = c.CreatedAt.UTC(), c.ExpiresAt.UTC()
	if delivered != nil {
		c.DeliveredAt = delivered.UTC()
	}
	if finished != nil {
		c.FinishedAt = finished.UTC()
	}
	return c, nil
}
