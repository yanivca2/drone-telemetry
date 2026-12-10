package ingest

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"drone-telemetry/internal/contract"
)

// Value ranges a stored item must fall in (central server design, "Ingestion
// API"). The design fixes battery and location; the signal and temperature
// bounds are sanity limits, far outside anything a drone reports.
const (
	minSignalDBm  = -200.0
	maxSignalDBm  = 0.0
	minMotorTempC = -100.0
	maxMotorTempC = 300.0
)

// maxItemErrors bounds the item errors kept for the log line; every invalid
// item is still counted.
const maxItemErrors = 10

var (
	knownLevels = set(contract.LevelDebug, contract.LevelInfo, contract.LevelWarn,
		contract.LevelError, contract.LevelCritical, contract.LevelUnknown)
	// Agents send kernel and agent logs; server logs are the server's own.
	agentSources   = set(contract.SourceKernel, contract.SourceAgent)
	knownStatuses  = set(contract.StatusIdle, contract.StatusFlying, contract.StatusReturning, contract.StatusCharging)
	knownReportSts = set(contract.CommandReceived, contract.CommandCompleted, contract.CommandFailed)
)

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

// validUUID reports whether s is a UUID in its canonical text form.
func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range []byte(s) {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isHex(c) {
				return false
			}
		}
	}
	return true
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// errInvalidEnvelope marks a batch rejected whole.
var errInvalidEnvelope = errors.New("invalid batch")

// validateEnvelope checks what the whole batch depends on.
func validateEnvelope(b *contract.DecodedBatch) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errInvalidEnvelope, fmt.Sprintf(format, args...))
	}
	switch {
	case b.V != contract.Version:
		return bad("unsupported version %d", b.V)
	case !contract.ValidDroneID(b.DroneID):
		return bad("drone_id %q is not well formed", b.DroneID)
	case !validUUID(b.BootID):
		return bad("boot_id %q is not a UUID", b.BootID)
	case b.BatchSeq < 0:
		return bad("batch_seq %d is negative", b.BatchSeq)
	case hasNUL(b.FirmwareVer):
		return bad("firmware_ver holds a NUL byte")
	}
	if err := validateLocation(b.HomeLocation); err != nil {
		return bad("home_location: %v", err)
	}
	return nil
}

// timeWindow is the span of timestamps the server takes logs and frames in,
// by its own clock: from now minus TELEMETRY_RETENTION to now plus
// CLOCK_SKEW_MAX. A zero bound leaves that side open.
type timeWindow struct{ from, to time.Time }

// ahead reports whether ts lies past w's end; tooOld, before its start.
func (w timeWindow) ahead(ts time.Time) bool  { return !w.to.IsZero() && ts.After(w.to) }
func (w timeWindow) tooOld(ts time.Time) bool { return !w.from.IsZero() && ts.Before(w.from) }

// skewed counts an item at ts in b if it lies outside w, and reports whether
// it does.
func (w timeWindow) skewed(b *contract.DecodedBatch, ts contract.Timestamp) bool {
	switch {
	case w.ahead(ts.Time):
		b.ClockAhead.Add(ts)
	case w.tooOld(ts.Time):
		b.ClockTooOld.Add(ts)
	default:
		return false
	}
	return true
}

// validateItems drops the items that fail validation, and the drop counts
// that do not name a known level or are negative, counting each in
// InvalidItems and describing the first few in ItemErrors. Drop counts are
// totals the agent repeats in every batch, so one bad entry must not cost
// the batches that carry it. Valid logs and frames whose timestamp lies
// outside w are dropped too, and counted in ClockAhead or ClockTooOld: a drone whose clock
// was reset (say to 1970 after a reboot) would otherwise send data that is
// never current, or that no partition can hold.
func validateItems(b *contract.DecodedBatch, w timeWindow) {
	invalid := func(err error) {
		b.InvalidItems++
		if len(b.ItemErrors) < maxItemErrors {
			b.ItemErrors = append(b.ItemErrors, err)
		}
	}
	for level, n := range b.Dropped {
		if !knownLevels[level] || n < 0 {
			invalid(fmt.Errorf("dropped: %q: %d is not a known level's count", level, n))
			delete(b.Dropped, level)
		}
	}
	// Each error is formatted only when there is one: boxing the seq for an
	// error message on every item would allocate on the hot path.
	b.Logs = keep(b.Logs, func(l contract.LogEntry) bool {
		if err := validateLog(&l); err != nil {
			b.InvalidLogs++
			invalid(fmt.Errorf("log seq %d: %w", l.Seq, err))
			return false
		}
		return !w.skewed(b, l.Timestamp)
	})
	b.Telemetry = keep(b.Telemetry, func(f contract.TelemetryFrame) bool {
		if err := validateFrame(&f); err != nil {
			b.InvalidFrames++
			invalid(fmt.Errorf("telemetry seq %d: %w", f.Seq, err))
			return false
		}
		return !w.skewed(b, f.Timestamp)
	})
	b.CommandReports = keep(b.CommandReports, func(r contract.CommandReport) bool {
		err := validateReport(&r)
		if err != nil {
			b.InvalidReports++
			invalid(fmt.Errorf("command report %q: %w", r.CommandID, err))
		}
		return err == nil
	})
}

// keep filters items in place.
func keep[T any](items []T, ok func(T) bool) []T {
	out := items[:0]
	for _, it := range items {
		if ok(it) {
			out = append(out, it)
		}
	}
	return out
}

func validateLog(l *contract.LogEntry) error {
	switch {
	case !agentSources[l.Source]:
		return fmt.Errorf("unknown source %q", l.Source)
	case !knownLevels[l.Level]:
		return fmt.Errorf("unknown level %q", l.Level)
	case hasNUL(l.Message) || hasNUL(l.FirmwareVer):
		return errors.New("text holds a NUL byte")
	case l.Location != nil:
		return validateLocation(*l.Location)
	}
	return nil
}

func validateFrame(f *contract.TelemetryFrame) error {
	switch {
	case !inRange(f.BatteryPct, 0, 100):
		return fmt.Errorf("battery_pct %v outside 0-100", f.BatteryPct)
	case !inRange(f.SignalDBm, minSignalDBm, maxSignalDBm):
		return fmt.Errorf("signal_dbm %v outside %v-%v", f.SignalDBm, minSignalDBm, maxSignalDBm)
	case !inRange(f.MotorTempC, minMotorTempC, maxMotorTempC):
		return fmt.Errorf("motor_temp_c %v outside %v-%v", f.MotorTempC, minMotorTempC, maxMotorTempC)
	case !knownStatuses[f.Status]:
		return fmt.Errorf("unknown status %q", f.Status)
	case f.LogsDropped < 0:
		return fmt.Errorf("logs_dropped %d is negative", f.LogsDropped)
	}
	return validateLocation(f.Location)
}

func validateReport(r *contract.CommandReport) error {
	switch {
	case !validUUID(r.CommandID):
		return errors.New("command_id is not a UUID")
	case !knownReportSts[r.State]:
		return fmt.Errorf("unknown state %q", r.State)
	case hasNUL(r.Detail):
		return errors.New("detail holds a NUL byte")
	}
	return nil
}

func validateLocation(l contract.Location) error {
	if !inRange(l.Lat, -90, 90) || !inRange(l.Lon, -180, 180) {
		return fmt.Errorf("location (%v, %v) outside lat -90-90, lon -180-180", l.Lat, l.Lon)
	}
	return nil
}

// inRange reports whether v is a number in [lo, hi]; NaN is not.
func inRange(v, lo, hi float64) bool { return !math.IsNaN(v) && v >= lo && v <= hi }

func hasNUL(s string) bool { return strings.IndexByte(s, 0) >= 0 }
