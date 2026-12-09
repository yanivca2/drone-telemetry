package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"drone-telemetry/internal/commands"
)

// Commands keeps commands in the commands table (data layer design,
// "Write paths and idempotency": commands). It implements commands.Store.
type Commands struct{ DB Querier }

// Querier runs a query: the pool, or a transaction (in which now() stays
// put, which tests use to set deadlines exactly).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// commandColumns are the columns scanCommand reads.
const commandColumns = `command_id::text, drone_id, type, params, status, coalesce(idempotency_key, ''),
	created_at, expires_at, delivered_at, finished_at, coalesce(result->>'detail', ''), late_result`

// The database's clock decides every command time and deadline: it sets
// created_at and expires_at, and the report updates and the sweeper compare
// against it, so they always agree on whether a deadline has passed.

// Create inserts a Pending command created now that expires timeout later.
// A repeat of a drone's idempotency key meets commands_idempotency and
// inserts nothing; the first command is returned instead.
func (s Commands) Create(ctx context.Context, c commands.Command, timeout time.Duration) (commands.Command, bool, error) {
	params, _ := json.Marshal(c.Params) //nolint:errchkjson // plain values
	var key *string
	if c.IdempotencyKey != "" {
		key = &c.IdempotencyKey
	}
	// A failed query reports its error through the rows.
	rows, _ := s.DB.Query(ctx, `INSERT INTO commands
		(command_id, drone_id, type, params, status, idempotency_key, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, now(), now() + $7::interval)
		ON CONFLICT (drone_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
		RETURNING `+commandColumns,
		c.ID, c.DroneID, c.Type, params, c.Status, key, timeout)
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
	rows, _ = s.DB.Query(ctx, `SELECT `+commandColumns+` FROM commands
		WHERE drone_id = $1 AND idempotency_key = $2`, c.DroneID, c.IdempotencyKey)
	first, err := pgx.CollectExactlyOneRow(rows, scanCommand)
	if err != nil {
		return commands.Command{}, false, fmt.Errorf("store: command for idempotency key: %w", err)
	}
	return first, false, nil
}

// Get returns a command, and false if there is no such command.
func (s Commands) Get(ctx context.Context, id string) (commands.Command, bool, error) {
	rows, _ := s.DB.Query(ctx, `SELECT `+commandColumns+` FROM commands WHERE command_id = $1::uuid`, id)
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
	rows, _ := s.DB.Query(ctx, `SELECT `+commandColumns+` FROM commands WHERE drone_id = $1
		ORDER BY created_at DESC, command_id DESC LIMIT $2`, droneID, limit)
	found, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return nil, fmt.Errorf("store: recent commands: %w", err)
	}
	return found, nil
}

// Pending returns a drone's Pending commands whose deadline has not come,
// oldest first, through the partial index commands_open.
func (s Commands) Pending(ctx context.Context, droneID string) ([]commands.Command, error) {
	rows, _ := s.DB.Query(ctx, `SELECT `+commandColumns+` FROM commands
		WHERE drone_id = $1 AND status = 'PENDING' AND expires_at > now()
		ORDER BY created_at, command_id`, droneID)
	found, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return nil, fmt.Errorf("store: pending commands: %w", err)
	}
	return found, nil
}

// Move applies a report's transition with a guarded UPDATE: the command
// moves to `to` only from a status commands.From allows, and only before
// its deadline, so a repeat or a late report matches no row and changes
// nothing (moved false). The move is timed now: delivered_at for a
// receipt, finished_at for a result; detail, the agent's reason, goes into
// result.
func (s Commands) Move(ctx context.Context, id, droneID string, to commands.Status, detail string) (commands.Command, bool, error) {
	set, args := `delivered_at = now()`, []any{id, droneID, to}
	if to != commands.StatusDelivered {
		set = `finished_at = now(), result = jsonb_strip_nulls(jsonb_build_object('detail', nullif($4::text, '')))`
		args = append(args, detail)
	}
	rows, _ := s.DB.Query(ctx, `UPDATE commands SET status = $3, `+set+`
		WHERE command_id = $1::uuid AND drone_id = $2 AND status IN `+statusList(commands.From(to))+`
		AND expires_at > now()
		RETURNING `+commandColumns, args...)
	moved, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return commands.Command{}, false, fmt.Errorf("store: move command: %w", err)
	}
	if len(moved) == 0 {
		return commands.Command{}, false, nil
	}
	return moved[0], true, nil
}

// RecordLate keeps a report that came after its command's deadline or end,
// with the time it came (received_at), for debugging and the dashboard;
// the command's status does not change. A copy of the kept report's state
// is not kept again, and a receipt never replaces a result (it holds the
// reason), so repeats leave it as it is: kept is false. A kept report
// returns the command as it now stands.
func (s Commands) RecordLate(ctx context.Context, id, state string, report []byte) (commands.Command, bool, error) {
	rows, _ := s.DB.Query(ctx, `UPDATE commands
		SET late_result = $2::jsonb || jsonb_build_object('received_at', now())
		WHERE command_id = $1::uuid
		AND (late_result IS NULL OR (late_result->>'state' <> $3 AND $3 <> 'received'))
		RETURNING `+commandColumns, id, report, state)
	kept, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return commands.Command{}, false, fmt.Errorf("store: record late result: %w", err)
	}
	if len(kept) == 0 {
		return commands.Command{}, false, nil
	}
	return kept[0], true, nil
}

// Sweep times out every open command whose deadline has come, and returns
// them, through the partial index commands_expiry (whose predicate the
// literal status list matches).
func (s Commands) Sweep(ctx context.Context) ([]commands.Command, error) {
	rows, _ := s.DB.Query(ctx, `UPDATE commands SET status = $1, finished_at = now()
		WHERE status IN `+statusList(commands.From(commands.StatusTimedOut))+` AND expires_at <= now()
		RETURNING `+commandColumns, commands.StatusTimedOut)
	swept, err := pgx.CollectRows(rows, scanCommand)
	if err != nil {
		return nil, fmt.Errorf("store: sweep commands: %w", err)
	}
	return swept, nil
}

// statusList writes statuses as an SQL list, ('PENDING', 'DELIVERED'). They
// are the package's own constants, never input.
func statusList(st []commands.Status) string {
	quoted := make([]string, len(st))
	for i, s := range st {
		quoted[i] = "'" + string(s) + "'"
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// scanCommand reads a row of commandColumns.
func scanCommand(row pgx.CollectableRow) (commands.Command, error) {
	var c commands.Command
	var delivered, finished *time.Time
	// params is jsonb, decoded into Params.
	// late_result is jsonb too, read into LateResult when there is one.
	if err := row.Scan(&c.ID, &c.DroneID, &c.Type, &c.Params, &c.Status, &c.IdempotencyKey,
		&c.CreatedAt, &c.ExpiresAt, &delivered, &finished, &c.Detail, &c.LateResult); err != nil {
		return c, err
	}
	if c.LateResult != nil {
		c.LateResult.ReceivedAt = c.LateResult.ReceivedAt.UTC()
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
