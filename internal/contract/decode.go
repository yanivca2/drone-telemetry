package contract

import (
	"encoding/json"
	"errors"
	"fmt"
)

// DecodedBatch is a received batch after DecodeBatch: the envelope and the
// items that decoded, plus the number of items that did not.
type DecodedBatch struct {
	Batch
	// InvalidItems counts logs, telemetry frames and command reports that were
	// dropped because they were malformed or lacked a required field.
	InvalidItems int
	// InvalidLogs, InvalidFrames and InvalidReports count the invalid items
	// of each kind among InvalidItems; the rest are invalid drop counts.
	InvalidLogs, InvalidFrames, InvalidReports int
	// ItemErrors describes the first few invalid items, for logging.
	ItemErrors []error
	// ClockAhead and ClockTooOld count the logs and telemetry frames the
	// server dropped for their timestamps: too far ahead of its clock, or
	// older than what it keeps.
	ClockAhead, ClockTooOld SkewedItems
}

// ClockSkewed is how many items were dropped for their timestamps.
func (b *DecodedBatch) ClockSkewed() int { return b.ClockAhead.Count + b.ClockTooOld.Count }

// SkewedItems counts items dropped for one clock skew reason; Example is the
// first one's timestamp.
type SkewedItems struct {
	Count   int
	Example Timestamp
}

// Add counts an item timestamped ts.
func (s *SkewedItems) Add(ts Timestamp) {
	if s.Count == 0 {
		s.Example = ts
	}
	s.Count++
}

// maxItemErrors bounds DecodedBatch.ItemErrors; InvalidItems still counts every one.
const maxItemErrors = 10

// ErrInvalidEnvelope wraps the reason a batch's envelope could not be decoded.
var ErrInvalidEnvelope = errors.New("contract: invalid batch envelope")

// DecodeBatch decodes a received batch. Each item is decoded on its own, so a
// malformed item, or one that lacks a required field, is dropped and counted
// instead of failing the whole batch. An envelope that is not valid JSON or
// lacks v, drone_id, boot_id, batch_seq, firmware_ver or home_location returns an error wrapping
// ErrInvalidEnvelope. Unknown fields are ignored, so newer senders can add some.
//
// It checks structure only; range checks such as battery 0-100 belong to the
// server's validation.
//
// The result shares no memory with data, which the server reuses for the next
// request: keep it that way (no unsafe strings, no retained raw slices).
func DecodeBatch(data []byte) (DecodedBatch, error) {
	var wire struct {
		V            *int    `json:"v"`
		DroneID      *string `json:"drone_id"`
		BootID       *string `json:"boot_id"`
		BatchSeq     *int64  `json:"batch_seq"`
		FirmwareVer  *string `json:"firmware_ver"`
		HomeLocation *struct {
			Lat *float64 `json:"lat"`
			Lon *float64 `json:"lon"`
		} `json:"home_location"`
		Dropped        map[string]int64  `json:"dropped"`
		CommandReports []json.RawMessage `json:"command_reports"`
		Logs           []json.RawMessage `json:"logs"`
		Telemetry      []json.RawMessage `json:"telemetry"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return DecodedBatch{}, fmt.Errorf("%w: %w", ErrInvalidEnvelope, err)
	}
	switch {
	case wire.V == nil:
		return DecodedBatch{}, fmt.Errorf("%w: missing v", ErrInvalidEnvelope)
	case wire.DroneID == nil || *wire.DroneID == "":
		return DecodedBatch{}, fmt.Errorf("%w: missing drone_id", ErrInvalidEnvelope)
	case wire.BootID == nil || *wire.BootID == "":
		return DecodedBatch{}, fmt.Errorf("%w: missing boot_id", ErrInvalidEnvelope)
	case wire.BatchSeq == nil:
		return DecodedBatch{}, fmt.Errorf("%w: missing batch_seq", ErrInvalidEnvelope)
	case wire.FirmwareVer == nil || *wire.FirmwareVer == "":
		return DecodedBatch{}, fmt.Errorf("%w: missing firmware_ver", ErrInvalidEnvelope)
	case wire.HomeLocation == nil || wire.HomeLocation.Lat == nil || wire.HomeLocation.Lon == nil:
		return DecodedBatch{}, fmt.Errorf("%w: missing home_location", ErrInvalidEnvelope)
	}

	out := DecodedBatch{Batch: Batch{
		V: *wire.V, DroneID: *wire.DroneID, BootID: *wire.BootID, BatchSeq: *wire.BatchSeq,
		FirmwareVer: *wire.FirmwareVer, HomeLocation: Location{Lat: *wire.HomeLocation.Lat, Lon: *wire.HomeLocation.Lon}, Dropped: wire.Dropped,
	}}
	invalid := func(kind string, i int, err error) {
		out.InvalidItems++
		if len(out.ItemErrors) < maxItemErrors {
			out.ItemErrors = append(out.ItemErrors, fmt.Errorf("%s[%d]: %w", kind, i, err))
		}
	}
	for i, raw := range wire.Logs {
		if l, err := decodeLog(raw); err != nil {
			out.InvalidLogs++
			invalid("logs", i, err)
		} else {
			out.Logs = append(out.Logs, l)
		}
	}
	for i, raw := range wire.Telemetry {
		if f, err := decodeFrame(raw); err != nil {
			out.InvalidFrames++
			invalid("telemetry", i, err)
		} else {
			out.Telemetry = append(out.Telemetry, f)
		}
	}
	for i, raw := range wire.CommandReports {
		if r, err := decodeReport(raw); err != nil {
			out.InvalidReports++
			invalid("command_reports", i, err)
		} else {
			out.CommandReports = append(out.CommandReports, r)
		}
	}
	return out, nil
}

func decodeLog(raw json.RawMessage) (LogEntry, error) {
	var w struct {
		Seq         *int64     `json:"seq"`
		Source      *string    `json:"source"`
		Level       *string    `json:"level"`
		Timestamp   *Timestamp `json:"timestamp"`
		ErrorCode   int32      `json:"error_code"`
		FlowID      uint32     `json:"flow_id"`
		Message     *string    `json:"message"`
		Location    *Location  `json:"location"`
		FirmwareVer string     `json:"firmware_ver"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return LogEntry{}, err
	}
	if err := required(map[string]bool{
		"seq": w.Seq != nil, "source": w.Source != nil, "level": w.Level != nil,
		"timestamp": w.Timestamp != nil, "message": w.Message != nil,
	}); err != nil {
		return LogEntry{}, err
	}
	if *w.Seq < 0 {
		return LogEntry{}, fmt.Errorf("seq %d is negative", *w.Seq)
	}
	return LogEntry{
		Seq: *w.Seq, Source: *w.Source, Level: *w.Level, Timestamp: *w.Timestamp,
		ErrorCode: w.ErrorCode, FlowID: w.FlowID, Message: *w.Message,
		Location: w.Location, FirmwareVer: w.FirmwareVer,
	}, nil
}

func decodeFrame(raw json.RawMessage) (TelemetryFrame, error) {
	var w struct {
		Seq         *int64     `json:"seq"`
		Timestamp   *Timestamp `json:"timestamp"`
		Location    *Location  `json:"location"`
		BatteryPct  *float64   `json:"battery_pct"`
		SignalDBm   *float64   `json:"signal_dbm"`
		MotorTempC  *float64   `json:"motor_temp_c"`
		Status      *string    `json:"status"`
		LogsDropped int64      `json:"logs_dropped"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return TelemetryFrame{}, err
	}
	if err := required(map[string]bool{
		"seq": w.Seq != nil, "timestamp": w.Timestamp != nil, "location": w.Location != nil,
		"battery_pct": w.BatteryPct != nil, "signal_dbm": w.SignalDBm != nil,
		"motor_temp_c": w.MotorTempC != nil, "status": w.Status != nil,
	}); err != nil {
		return TelemetryFrame{}, err
	}
	if *w.Seq < 0 {
		return TelemetryFrame{}, fmt.Errorf("seq %d is negative", *w.Seq)
	}
	return TelemetryFrame{
		Seq: *w.Seq, Timestamp: *w.Timestamp, Location: *w.Location,
		BatteryPct: *w.BatteryPct, SignalDBm: *w.SignalDBm, MotorTempC: *w.MotorTempC, Status: *w.Status,
		LogsDropped: w.LogsDropped,
	}, nil
}

func decodeReport(raw json.RawMessage) (CommandReport, error) {
	var w struct {
		CommandID *string    `json:"command_id"`
		State     *string    `json:"state"`
		Timestamp *Timestamp `json:"timestamp"`
		Detail    string     `json:"detail"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return CommandReport{}, err
	}
	if err := required(map[string]bool{
		"command_id": w.CommandID != nil, "state": w.State != nil, "timestamp": w.Timestamp != nil,
	}); err != nil {
		return CommandReport{}, err
	}
	return CommandReport{CommandID: *w.CommandID, State: *w.State, Timestamp: *w.Timestamp, Detail: w.Detail}, nil
}

// required returns an error naming the first missing field, in a stable order.
func required(present map[string]bool) error {
	for _, name := range []string{
		"seq", "command_id", "source", "level", "state", "timestamp", "message", "location",
		"battery_pct", "signal_dbm", "motor_temp_c", "status",
	} {
		if ok, listed := present[name]; listed && !ok {
			return fmt.Errorf("missing %s", name)
		}
	}
	return nil
}
