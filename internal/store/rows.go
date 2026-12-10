package store

import (
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"drone-telemetry/internal/contract"
)

// TelemetryRow is one telemetry frame to store.
type TelemetryRow struct {
	DroneID    string
	BootID     string // a UUID
	ReceivedAt time.Time
	contract.TelemetryFrame
}

// LogRow is one log line to store. DEBUG lines are live-only and never stored.
type LogRow struct {
	DroneID    string
	BootID     string // a UUID
	ReceivedAt time.Time
	contract.LogEntry
}

// logLevels are the level numbers stored in logs.level (data layer design):
// ordered, so "WARN and above" is level >= 2. DEBUG is absent: never stored.
var logLevels = map[string]int16{
	contract.LevelInfo:     1,
	contract.LevelWarn:     2,
	contract.LevelError:    3,
	contract.LevelCritical: 4,
	contract.LevelUnknown:  9,
}

// TelemetryColumns and LogColumns are the columns of the telemetry and logs
// tables, in the order Values returns a row.
var (
	TelemetryColumns = []string{"drone_id", "boot_id", "seq", "timestamp", "received_at",
		"location", "battery_pct", "signal_dbm", "motor_temp_c", "status"}
	LogColumns = []string{"drone_id", "boot_id", "seq", "timestamp", "received_at",
		"source", "level", "error_code", "flow_id", "message", "location", "firmware_ver"}
)

func parseUUID(s string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		return u, fmt.Errorf("boot_id %q is not a UUID", s)
	}
	return u, nil
}

// logSources are the sources logs.source accepts.
var logSources = map[string]bool{contract.SourceKernel: true, contract.SourceAgent: true, contract.SourceServer: true}

// checkText rejects text PostgreSQL cannot store: a NUL byte.
func checkText(fields ...string) error {
	for _, f := range fields {
		if strings.IndexByte(f, 0) >= 0 {
			return fmt.Errorf("text %q holds a NUL byte", f)
		}
	}
	return nil
}

// point is a location as PostgreSQL's point(lon, lat).
func point(l contract.Location) pgtype.Point {
	return pgtype.Point{P: pgtype.Vec2{X: l.Lon, Y: l.Lat}, Valid: true}
}

// Values returns the row in TelemetryColumns order.
func (r *TelemetryRow) Values() ([]any, error) {
	boot, err := parseUUID(r.BootID)
	if err != nil {
		return nil, err
	}
	if err = checkText(r.DroneID, r.Status); err != nil {
		return nil, err
	}
	return []any{r.DroneID, boot, r.Seq, r.Timestamp.Time, r.ReceivedAt,
		point(r.Location), float32(r.BatteryPct), float32(r.SignalDBm), float32(r.MotorTempC), r.Status}, nil
}

// Values returns the row in LogColumns order.
func (r *LogRow) Values() ([]any, error) {
	boot, err := parseUUID(r.BootID)
	if err != nil {
		return nil, err
	}
	level, ok := logLevels[r.Level]
	if !ok {
		return nil, fmt.Errorf("log level %q is not stored", r.Level)
	}
	if !logSources[r.Source] {
		return nil, fmt.Errorf("log source %q is unknown", r.Source)
	}
	if err = checkText(r.DroneID, r.Message, r.FirmwareVer); err != nil {
		return nil, err
	}
	location := pgtype.Point{}
	if r.Location != nil {
		location = point(*r.Location)
	}
	firmware := pgtype.Text{String: r.FirmwareVer, Valid: r.FirmwareVer != ""}
	return []any{r.DroneID, boot, r.Seq, r.Timestamp.Time, r.ReceivedAt,
		r.Source, level, r.ErrorCode, int64(r.FlowID), r.Message, location, firmware}, nil
}
