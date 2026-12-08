package agent

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"

	"drone-telemetry/internal/contract"
)

// Layout of struct kernel_log (kernel/kernel_log.h). Hand-written for now;
// E2.4 generates these constants from the header.
const (
	RecordSize      = 128
	offTimestamp    = 0
	offLogLevel     = 8
	offErrorCode    = 12
	offFlowID       = 16
	offMessage      = 20
	messageLen      = 108
	maxKnownLevelID = 4
)

// levelNames maps kernel_log_level values to contract levels.
var levelNames = [maxKnownLevelID + 1]string{
	contract.LevelDebug, contract.LevelInfo, contract.LevelWarn, contract.LevelError, contract.LevelCritical,
}

// Record is one decoded struct kernel_log.
type Record struct {
	Timestamp time.Time
	Level     string
	ErrorCode int32
	FlowID    uint32
	Message   string
}

// DecodeRecord decodes one little-endian struct kernel_log from b, which must
// hold at least RecordSize bytes. The padding after log_level is ignored, an
// unknown level becomes UNKNOWN, and the message is cut at its first NUL with
// invalid UTF-8 replaced.
func DecodeRecord(b []byte) Record {
	_ = b[RecordSize-1] // one bounds check for all the reads below

	level := contract.LevelUnknown
	if id := b[offLogLevel]; id <= maxKnownLevelID {
		level = levelNames[id]
	}
	msg := b[offMessage : offMessage+messageLen]
	if i := bytes.IndexByte(msg, 0); i >= 0 {
		msg = msg[:i]
	}
	ns := binary.LittleEndian.Uint64(b[offTimestamp:])
	return Record{
		Timestamp: time.Unix(0, int64(ns)).UTC(), //nolint:gosec // G115: ns since 1970 fits int64 until 2262.
		Level:     level,
		ErrorCode: int32(binary.LittleEndian.Uint32(b[offErrorCode:])), //nolint:gosec // G115: the C field is int32_t.
		FlowID:    binary.LittleEndian.Uint32(b[offFlowID:]),
		Message:   strings.ToValidUTF8(string(msg), "�"),
	}
}
