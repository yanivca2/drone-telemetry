// Package commands holds the command lifecycle (central server design,
// "Command service"): the five states and the moves between them, the
// command types and their parameters, and the service that creates,
// delivers and finishes commands. The rules have no I/O; the service reaches
// the database and the live streams only through the interfaces it is given.
package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"drone-telemetry/internal/contract"
)

// Status is where a command is in its lifecycle. The values are those of
// commands.status in the database.
type Status string

// A command is Pending until the agent confirms receipt, then Delivered
// until it reports a result. Completed, Failed and Timed Out are final: a
// command in one of them never changes again.
const (
	StatusPending   Status = "PENDING"
	StatusDelivered Status = "DELIVERED"
	StatusCompleted Status = "COMPLETED"
	StatusFailed    Status = "FAILED"
	StatusTimedOut  Status = "TIMED_OUT"
)

// Final reports whether a command with this status can no longer change.
func (s Status) Final() bool {
	return s == StatusCompleted || s == StatusFailed || s == StatusTimedOut
}

// open are the statuses a command may leave.
var open = []Status{StatusPending, StatusDelivered}

// From returns the statuses a command may move to `to` from: the guard of
// that move's UPDATE. Receipt comes only from Pending; a result or a
// timeout from Pending or Delivered (a receipt may have been lost). Nothing
// moves a command back to Pending, or out of a final state.
func From(to Status) []Status {
	switch to {
	case StatusDelivered:
		return []Status{StatusPending}
	case StatusCompleted, StatusFailed, StatusTimedOut:
		return slices.Clone(open)
	default:
		return nil
	}
}

// Move reports whether a command in status from may move to status to.
func Move(from, to Status) bool { return slices.Contains(From(to), from) }

// Outcome is what a report did to its command.
type Outcome string

// A report is Applied when it moved its command; a Repeat when it asks for
// what already happened (the same report again, or a receipt after the
// result); Late when it reaches a command that already ended otherwise
// (timed out, or finished with the other result). Only an applied report
// changes the command; a late one is kept for debugging.
const (
	Applied Outcome = "applied"
	Repeat  Outcome = "repeat"
	Late    Outcome = "late"
)

// Judge returns what a report asking for status to does to a command in
// status current.
func Judge(current, to Status) Outcome {
	switch {
	case Move(current, to):
		return Applied
	case current == to, to == StatusDelivered && current != StatusTimedOut:
		return Repeat
	default: // final already, and not as the report says
		return Late
	}
}

// ReportStatus returns the status an agent's report asks for: received is
// Delivered, completed and failed their final states.
func ReportStatus(state string) (Status, bool) {
	switch state {
	case contract.CommandReceived:
		return StatusDelivered, true
	case contract.CommandCompleted:
		return StatusCompleted, true
	case contract.CommandFailed:
		return StatusFailed, true
	default:
		return "", false
	}
}

// Type is what a command asks the drone to do.
type Type string

// The commands a drone understands.
const (
	ReturnToBase         Type = "RETURN_TO_BASE"
	SetReportingInterval Type = "SET_REPORTING_INTERVAL"
)

// The reporting intervals Set Reporting Interval accepts, in milliseconds.
// They are part of the command's contract with the agent, which refuses
// anything outside them too, not a setting.
const (
	MinIntervalMS = 200
	MaxIntervalMS = 60_000
)

// Params are a command's parameters: interval_ms for Set Reporting
// Interval, none for Return to Base. Agents receive them as they are.
type Params = contract.CommandParams

// ErrInvalid marks a command the server refuses to create.
var ErrInvalid = errors.New("invalid command")

// Parse checks a command's type and its parameters (raw JSON; empty or null
// for none), and returns them.
func Parse(typ string, raw json.RawMessage) (Type, Params, error) {
	var p Params
	raw = bytes.TrimSpace(raw)
	none := len(raw) == 0 || bytes.Equal(raw, []byte("null"))
	switch Type(typ) {
	case ReturnToBase:
		if !none && !bytes.Equal(bytes.Join(bytes.Fields(raw), nil), []byte("{}")) {
			return "", p, fmt.Errorf("%w: RETURN_TO_BASE takes no params", ErrInvalid)
		}
		return ReturnToBase, p, nil
	case SetReportingInterval:
		if none {
			return "", p, fmt.Errorf("%w: SET_REPORTING_INTERVAL needs params.interval_ms", ErrInvalid)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil || dec.More() {
			return "", p, fmt.Errorf("%w: params: want {\"interval_ms\": <whole milliseconds>}", ErrInvalid)
		}
		if p.IntervalMS == nil {
			return "", p, fmt.Errorf("%w: SET_REPORTING_INTERVAL needs params.interval_ms", ErrInvalid)
		}
		if ms := *p.IntervalMS; ms < MinIntervalMS || ms > MaxIntervalMS {
			return "", p, fmt.Errorf("%w: interval_ms %d: want %d to %d", ErrInvalid, ms, MinIntervalMS, MaxIntervalMS)
		}
		return SetReportingInterval, p, nil
	default:
		return "", p, fmt.Errorf("%w: type %q: want %s or %s", ErrInvalid, typ, ReturnToBase, SetReportingInterval)
	}
}

// MaxIdempotencyKey is the longest Idempotency-Key accepted, in bytes: a
// UUID fits many times over.
const MaxIdempotencyKey = 128

// ValidKey reports whether an Idempotency-Key is acceptable: 1 to
// MaxIdempotencyKey printable ASCII characters.
func ValidKey(key string) bool {
	if key == "" || len(key) > MaxIdempotencyKey {
		return false
	}
	for i := range len(key) {
		if key[i] < 0x21 || key[i] > 0x7e {
			return false
		}
	}
	return true
}

// Command is one command to one drone.
type Command struct {
	ID      string
	DroneID string
	Type    Type
	Params  Params
	Status  Status
	// IdempotencyKey is the creating request's key; "" without one.
	IdempotencyKey string
	// CreatedAt and ExpiresAt are the database's times: the command must
	// reach a final state before ExpiresAt, or it times out.
	CreatedAt time.Time
	ExpiresAt time.Time
	// DeliveredAt and FinishedAt are zero until they happen.
	DeliveredAt time.Time
	FinishedAt  time.Time
	// Detail is the agent's word on the result (why it failed); "" with
	// none.
	Detail string
	// LateResult is a report that came after the command's deadline or
	// end, kept for debugging; nil with none.
	LateResult *LateResult
}

// LateResult is a report that came too late to count: what the drone
// said, and when the server heard it.
type LateResult struct {
	State      string    `json:"state"`
	Detail     string    `json:"detail,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
}

// State is a command as the API and the commands stream show it.
type State struct {
	Kind        string     `json:"kind,omitempty"` // "command" on the stream; absent over REST
	CommandID   string     `json:"command_id"`
	DroneID     string     `json:"drone_id"`
	Type        Type       `json:"type"`
	Params      Params     `json:"params"`
	Status      Status     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	DeliveredAt *time.Time `json:"delivered_at"` // null until the agent confirms receipt
	FinishedAt  *time.Time `json:"finished_at"`  // null until final
	Detail      *string    `json:"detail"`       // null without one
	// IdempotencyKey is the creating request's key, so the dashboard can
	// match the command to the click that sent it; null without one.
	IdempotencyKey *string `json:"idempotency_key"`
	// LateResult is a report that came too late to count; null with none.
	LateResult *LateResult `json:"late_result"`
}

// KindCommand marks a command on the commands stream.
const KindCommand = "command"

// FilterFields lets the broker deliver a command to subscriptions on its
// drone.
func (s State) FilterFields() (droneID, level, source string) { return s.DroneID, "", "" }

// StateOf returns c as the API shows it.
func StateOf(c *Command) State {
	s := State{
		CommandID: c.ID, DroneID: c.DroneID, Type: c.Type, Params: c.Params, Status: c.Status,
		CreatedAt: c.CreatedAt.UTC(), ExpiresAt: c.ExpiresAt.UTC(),
	}
	if !c.DeliveredAt.IsZero() {
		t := c.DeliveredAt.UTC()
		s.DeliveredAt = &t
	}
	if !c.FinishedAt.IsZero() {
		t := c.FinishedAt.UTC()
		s.FinishedAt = &t
	}
	if c.Detail != "" {
		d := c.Detail
		s.Detail = &d
	}
	if c.IdempotencyKey != "" {
		k := c.IdempotencyKey
		s.IdempotencyKey = &k
	}
	s.LateResult = c.LateResult
	return s
}
