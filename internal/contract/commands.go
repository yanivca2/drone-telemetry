package contract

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
