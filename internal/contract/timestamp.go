package contract

import (
	"fmt"
	"time"
)

// timestampLayout is RFC 3339 in UTC with exactly three fractional digits,
// for example "2026-12-07T10:41:03.120Z".
const timestampLayout = "2006-01-02T15:04:05.000Z07:00"

// Timestamp is a time that travels as RFC 3339 in UTC with millisecond
// precision. Unlike time.Time it always writes three fractional digits, so a
// timestamp survives a decode and encode unchanged. Decoded and constructed
// timestamps are in UTC and truncated to the millisecond, so the value stored,
// streamed and sent again is always the same.
type Timestamp struct{ time.Time }

// NewTimestamp returns t in UTC, truncated to the millisecond.
func NewTimestamp(t time.Time) Timestamp { return Timestamp{t.UTC().Truncate(time.Millisecond)} }

// MarshalJSON writes the time in UTC, truncated to the millisecond.
func (t Timestamp) MarshalJSON() ([]byte, error) {
	u := t.UTC()
	if y := u.Year(); y < 0 || y > 9999 {
		return nil, fmt.Errorf("contract: timestamp year %d outside RFC 3339's 0-9999", y)
	}
	return []byte(`"` + u.Format(timestampLayout) + `"`), nil
}

// UnmarshalJSON accepts any RFC 3339 time and keeps it in UTC, truncated to the millisecond.
func (t *Timestamp) UnmarshalJSON(data []byte) error {
	if len(data) < 2 || data[0] != '"' || data[len(data)-1] != '"' {
		return fmt.Errorf("contract: timestamp must be an RFC 3339 string, got %s", data)
	}
	parsed, err := time.Parse(time.RFC3339Nano, string(data[1:len(data)-1]))
	if err != nil {
		return fmt.Errorf("contract: timestamp: %w", err)
	}
	*t = NewTimestamp(parsed)
	return nil
}
