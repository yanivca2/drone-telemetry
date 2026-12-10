package contract

import "slices"

// Version is the current batch format version, sent as "v". A sender raises
// it when the format changes; a receiver may accept older versions for a while.
const Version = 1

// Batch is one drone's ingest batch. A retry resends the same batch with the
// same BatchSeq, so the server can skip a repeat whole.
type Batch struct {
	V        int    `json:"v"`
	DroneID  string `json:"drone_id"`
	BootID   string `json:"boot_id"`
	BatchSeq int64  `json:"batch_seq"`
	// FirmwareVer is the firmware the drone runs, and HomeLocation its home
	// base. Every batch carries them, so the server can create the drone's
	// row the first time it hears from it, whenever that is.
	FirmwareVer  string   `json:"firmware_ver"`
	HomeLocation Location `json:"home_location"`
	// Dropped counts, per level, the logs the agent has dropped since it
	// started (in this boot). Being totals, they stay right when a batch is
	// repeated or arrives out of order. Absent when nothing was dropped.
	Dropped map[string]int64 `json:"dropped,omitempty"`
	// CommandReports repeats command reports the server has not confirmed yet.
	CommandReports []CommandReport  `json:"command_reports,omitempty"`
	Logs           []LogEntry       `json:"logs,omitempty"`
	Telemetry      []TelemetryFrame `json:"telemetry,omitempty"`
}

// Log sources. Agents send kernel and agent logs; the server writes its own
// (for example the restart marker).
const (
	SourceKernel = "kernel"
	SourceAgent  = "agent"
	SourceServer = "server"
)

// Sources lists every log source.
var Sources = []string{SourceKernel, SourceAgent, SourceServer}

// IsSource reports whether s is one of Sources.
func IsSource(s string) bool { return slices.Contains(Sources, s) }

// Seqs of logs the server writes itself, one per kind, so two kinds never
// share a key (drone_id, boot_id, seq, timestamp). Agents number items from
// 0 upwards, so a negative seq never collides with theirs.
const (
	ServerSeq          = -1 // the restart marker
	ServerSeqClockSkew = -2 // the clock skew log
)

// Log levels, lowest to highest. UNKNOWN marks a kernel level the decoder did not recognize.
const (
	LevelDebug    = "DEBUG"
	LevelInfo     = "INFO"
	LevelWarn     = "WARN"
	LevelError    = "ERROR"
	LevelCritical = "CRITICAL"
	LevelUnknown  = "UNKNOWN"
)

// Levels lists every log level, lowest first, UNKNOWN last.
var Levels = []string{LevelDebug, LevelInfo, LevelWarn, LevelError, LevelCritical, LevelUnknown}

// IsLevel reports whether l is one of Levels.
func IsLevel(l string) bool { return slices.Contains(Levels, l) }

// LogEntry is one kernel or agent log line, enriched by the agent.
//
// Zero values do not mean "absent": decode received batches with DecodeBatch,
// which rejects items that lack a required field.
type LogEntry struct {
	// Seq numbers log entries within one boot of the agent, from 0.
	Seq       int64     `json:"seq"`
	Source    string    `json:"source"`
	Level     string    `json:"level"`
	Timestamp Timestamp `json:"timestamp"`
	ErrorCode int32     `json:"error_code"`
	FlowID    uint32    `json:"flow_id"`
	Message   string    `json:"message"`
	// Location is where the drone was when the entry was logged; nil for
	// logs the server writes itself.
	Location    *Location `json:"location,omitempty"`
	FirmwareVer string    `json:"firmware_ver,omitempty"`
}

// Drone statuses reported in telemetry.
const (
	StatusIdle      = "IDLE"
	StatusFlying    = "FLYING"
	StatusReturning = "RETURNING"
	StatusCharging  = "CHARGING"
)

// TelemetryFrame is one reading of the drone's state. As with LogEntry, decode
// received frames with DecodeBatch, which requires every field.
type TelemetryFrame struct {
	// Seq numbers frames within one boot of the agent, from 0, separately from logs.
	Seq        int64     `json:"seq"`
	Timestamp  Timestamp `json:"timestamp"`
	Location   Location  `json:"location"`
	BatteryPct float64   `json:"battery_pct"`
	SignalDBm  float64   `json:"signal_dbm"`
	MotorTempC float64   `json:"motor_temp_c"`
	Status     string    `json:"status"`
	// LogsDropped is how many logs the agent dropped since its previous
	// frame; absent means none.
	LogsDropped int64 `json:"logs_dropped,omitempty"`
}

// Location is a position in degrees.
type Location struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// Command report states.
const (
	CommandReceived  = "received"
	CommandCompleted = "completed"
	CommandFailed    = "failed"
)

// CommandReport is a step in running a command, repeated in batches until the
// server confirms it.
type CommandReport struct {
	CommandID string    `json:"command_id"`
	State     string    `json:"state"`
	Timestamp Timestamp `json:"timestamp"`
	// Detail explains a failure.
	Detail string `json:"detail,omitempty"`
}

// SeedInfo is the server's answer to GET /v1/seed: where the demo seed's
// history starts (model time 0 of every drone model) and when its Warning
// drones' warning episode began. The simulator fast-forwards its drone
// models from Epoch, so each drone's live data continues its seeded history.
type SeedInfo struct {
	V         int       `json:"v"`
	Epoch     Timestamp `json:"epoch"`
	WarningAt Timestamp `json:"warning_at"`
}
