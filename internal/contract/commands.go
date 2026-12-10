package contract

// The reporting intervals SET_REPORTING_INTERVAL accepts, in milliseconds:
// part of the command's contract, which the server and the agent both check,
// not a setting.
const (
	MinIntervalMS = 200
	MaxIntervalMS = 60_000
)

// CommandParams are a command's parameters: IntervalMS for
// SET_REPORTING_INTERVAL, none for RETURN_TO_BASE.
type CommandParams struct {
	IntervalMS *int `json:"interval_ms,omitempty"`
}

// Command is a command as an agent's long-poll receives it
// (GET /v1/agents/{drone_id}/commands). The agent runs it at most once, and
// not at all after ExpiresAt.
type Command struct {
	CommandID string        `json:"command_id"`
	Type      string        `json:"type"`
	Params    CommandParams `json:"params"`
	ExpiresAt Timestamp     `json:"expires_at"`
}

// CommandList is a long-poll's answer: the drone's unexpired Pending
// commands, oldest first, or none once the wait is over.
type CommandList struct {
	V        int       `json:"v"`
	Commands []Command `json:"commands"`
}

// CommandResult is a report an agent posts directly
// (POST /v1/agents/{drone_id}/commands/{command_id}/result): a
// CommandReport with the format version. The same report also rides in
// batches' command_reports until either route is confirmed.
type CommandResult struct {
	V int `json:"v"`
	CommandReport
}

// IngestAnswer is the body of the server's 202 to a batch
// (POST /v1/ingest). The batch's items are taken; of its command reports,
// the first CommandReportsApplied were applied (or will never apply, their
// command being unknown), and the rest should ride again: the database may
// have failed midway.
type IngestAnswer struct {
	V                     int `json:"v"`
	CommandReportsApplied int `json:"command_reports_applied"`
}
