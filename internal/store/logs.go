package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
)

// StoredLog is a log line read back from the database, keyed by drone, boot
// and seq.
type StoredLog struct {
	DroneID string
	BootID  string
	contract.LogEntry
	// At is the stored timestamp at full (microsecond) precision, for a
	// cursor: LogEntry.Timestamp is the wire form, in milliseconds.
	At time.Time
}

// LogCursor marks a line in the backfill order (timestamp, drone, boot and
// seq, all descending): a page holds the lines after it.
type LogCursor struct {
	Timestamp time.Time
	DroneID   string
	BootID    string
	Seq       int64
}

// LogQuery selects lines for the live log view's backfill (central server
// design, GET /api/logs). Empty fields match everything.
type LogQuery struct {
	DroneID string
	Levels  []string // any of these; only stored levels (INFO and up) can match
	Source  string
	// Before, if set, takes the lines after this one in the backfill
	// order; with only a time, the lines strictly older.
	Before *LogCursor
	Limit  int
}

// levelNames maps stored level numbers back to names.
var levelNames = func() map[int16]string {
	m := make(map[int16]string, len(logLevels))
	for name, n := range logLevels {
		m[n] = name
	}
	return m
}()

// ReadLogs returns up to q.Limit stored lines matching q, newest first: by
// timestamp, then drone, boot and seq, all descending, so a cursor at the
// last line continues without skipping or repeating lines with the same
// timestamp. Queries go through the data layer's backfill indexes:
// logs (drone_id, timestamp DESC) for one drone, the partial
// logs (timestamp DESC) WHERE level >= 2 fleet-wide when only WARN and up
// are asked for, and logs (timestamp DESC) fleet-wide otherwise.
func ReadLogs(ctx context.Context, pool *pgxpool.Pool, q LogQuery) ([]StoredLog, error) {
	sql, args, err := logsSQL(q)
	if err != nil || sql == "" {
		return []StoredLog{}, err
	}
	// A failed Query returns rows that carry its error, which CollectRows reports.
	rows, _ := pool.Query(ctx, sql, args...) //nolint:errcheck // see above
	lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoredLog, error) {
		var l StoredLog
		var level int16
		var errorCode pgtype.Int4
		var flowID pgtype.Int8
		var location pgtype.Point
		var firmware pgtype.Text
		scanErr := row.Scan(&l.DroneID, &l.BootID, &l.Seq, &l.At, &l.Source, &level, &errorCode, &flowID, &l.Message, &location, &firmware)
		l.Timestamp = contract.NewTimestamp(l.At)
		l.Level = levelNames[level]
		l.ErrorCode = errorCode.Int32
		l.FlowID = uint32(flowID.Int64) //nolint:gosec // stored from a uint32
		if location.Valid {
			l.Location = &contract.Location{Lat: location.P.Y, Lon: location.P.X}
		}
		l.FirmwareVer = firmware.String
		return l, scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("store: read logs: %w", err)
	}
	return lines, nil
}

// logsSQL builds ReadLogs's query; "" when nothing stored can match.
func logsSQL(q LogQuery) (string, []any, error) {
	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if q.DroneID != "" {
		where = append(where, "drone_id = "+arg(q.DroneID))
	}
	if len(q.Levels) > 0 {
		levels := make([]int16, 0, len(q.Levels))
		lowest := int16(9)
		for _, name := range q.Levels {
			if n, ok := logLevels[name]; ok {
				levels = append(levels, n)
				lowest = min(lowest, n)
			}
		}
		if len(levels) == 0 {
			return "", nil, nil // DEBUG only: never stored
		}
		where = append(where, "level = ANY("+arg(levels)+")")
		if lowest >= 2 {
			where = append(where, "level >= 2") // lets the planner use the partial index
		}
	}
	if q.Source != "" {
		where = append(where, "source = "+arg(q.Source))
	}
	if c := q.Before; c != nil {
		ts := arg(c.Timestamp)
		if c.DroneID == "" {
			where = append(where, "timestamp < "+ts)
		} else {
			boot, err := parseUUID(c.BootID)
			if err != nil {
				return "", nil, fmt.Errorf("store: read logs: cursor: %w", err)
			}
			// The time bound alone lets the indexes narrow the scan; the row
			// comparison settles lines that share the cursor's timestamp.
			where = append(where, "timestamp <= "+ts,
				fmt.Sprintf("(timestamp, drone_id, boot_id, seq) < (%s, %s, %s, %s)", ts, arg(c.DroneID), arg(boot), arg(c.Seq)))
		}
	}
	sql := `SELECT drone_id, boot_id::text, seq, timestamp, source, level, error_code, flow_id, message, location, firmware_ver FROM logs`
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	sql += " ORDER BY timestamp DESC, drone_id DESC, boot_id DESC, seq DESC LIMIT " + arg(q.Limit)
	return sql, args, nil
}
