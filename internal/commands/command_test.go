package commands

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
)

var all = []Status{StatusPending, StatusDelivered, StatusCompleted, StatusFailed, StatusTimedOut}

// Every pair of states: only the lifecycle's moves are allowed, and nothing
// leaves a final state.
func TestMoves(t *testing.T) {
	t.Parallel()
	allowed := map[[2]Status]bool{
		{StatusPending, StatusDelivered}:   true,
		{StatusPending, StatusCompleted}:   true,
		{StatusPending, StatusFailed}:      true,
		{StatusPending, StatusTimedOut}:    true,
		{StatusDelivered, StatusCompleted}: true,
		{StatusDelivered, StatusFailed}:    true,
		{StatusDelivered, StatusTimedOut}:  true,
	}
	for _, from := range all {
		for _, to := range all {
			if got := Move(from, to); got != allowed[[2]Status{from, to}] {
				t.Errorf("Move(%s, %s) = %v", from, to, got)
			}
		}
		if from.Final() && len(movesFrom(from)) > 0 {
			t.Errorf("final %s can still move to %v", from, movesFrom(from))
		}
	}
	if From(StatusPending) != nil || From("BOGUS") != nil {
		t.Error("something moves a command to Pending or an unknown state")
	}
}

func movesFrom(from Status) []Status {
	var out []Status
	for _, to := range all {
		if Move(from, to) {
			out = append(out, to)
		}
	}
	return out
}

func TestFinal(t *testing.T) {
	t.Parallel()
	for _, s := range all {
		want := s == StatusCompleted || s == StatusFailed || s == StatusTimedOut
		if s.Final() != want {
			t.Errorf("%s.Final() = %v", s, s.Final())
		}
	}
}

func TestFromReturnsACopy(t *testing.T) {
	t.Parallel()
	From(StatusFailed)[0] = StatusCompleted
	if From(StatusFailed)[0] != StatusPending {
		t.Fatal("From shares its slice")
	}
}

func TestReportStatus(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]Status{
		contract.CommandReceived: StatusDelivered, contract.CommandCompleted: StatusCompleted, contract.CommandFailed: StatusFailed,
	} {
		if got, ok := ReportStatus(state); !ok || got != want {
			t.Errorf("ReportStatus(%q) = %s, %v", state, got, ok)
		}
	}
	if _, ok := ReportStatus("timed_out"); ok {
		t.Error("an agent may not report a timeout")
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	ms := func(n int) *int { return &n }
	for _, tc := range []struct {
		typ, params string
		want        Type
		interval    *int
		err         string
	}{
		{typ: "RETURN_TO_BASE", want: ReturnToBase},
		{typ: "RETURN_TO_BASE", params: "null", want: ReturnToBase},
		{typ: "RETURN_TO_BASE", params: " { } ", want: ReturnToBase},
		{typ: "RETURN_TO_BASE", params: `{"interval_ms": 500}`, err: "takes no params"},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": 200}`, want: SetReportingInterval, interval: ms(200)},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": 60000}`, want: SetReportingInterval, interval: ms(60000)},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": 199}`, err: "interval_ms 199: want 200 to 60000"},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": 60001}`, err: "interval_ms 60001"},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": 500.5}`, err: "whole milliseconds"},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": "500"}`, err: "whole milliseconds"},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval": 500}`, err: "whole milliseconds"},
		{typ: "SET_REPORTING_INTERVAL", params: `{"interval_ms": 500} {}`, err: "whole milliseconds"},
		{typ: "SET_REPORTING_INTERVAL", params: `{}`, err: "needs params.interval_ms"},
		{typ: "SET_REPORTING_INTERVAL", err: "needs params.interval_ms"},
		{typ: "SELF_DESTRUCT", err: `type "SELF_DESTRUCT"`},
		{typ: "return_to_base", err: "want RETURN_TO_BASE or SET_REPORTING_INTERVAL"},
	} {
		got, p, err := Parse(tc.typ, json.RawMessage(tc.params))
		if tc.err != "" {
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("Parse(%s, %s) = %v, want %q", tc.typ, tc.params, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want || (tc.interval == nil) != (p.IntervalMS == nil) ||
			(tc.interval != nil && *tc.interval != *p.IntervalMS) {
			t.Errorf("Parse(%s, %s) = %s, %+v, %v", tc.typ, tc.params, got, p, err)
		}
	}
}

func TestValidKey(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"":                                     false,
		"6f1c1f5e-0000-4000-8000-000000000001": true,
		"a":                                    true,
		strings.Repeat("k", 128):               true,
		strings.Repeat("k", 129):               false,
		"has space":                            false,
		"tab\there":                            false,
		"del\x7f":                              false,
		"ünïcode":                              false,
	} {
		if ValidKey(key) != want {
			t.Errorf("ValidKey(%q) = %v", key, !want)
		}
	}
}

func TestStateOf(t *testing.T) {
	t.Parallel()
	local := time.FixedZone("x", 3600)
	at := time.Date(2026, 12, 9, 11, 0, 0, 0, local)
	n := 5000
	c := Command{ID: "id", DroneID: "drn-0001", Type: SetReportingInterval, Params: Params{IntervalMS: &n}, Status: StatusPending,
		CreatedAt: at, ExpiresAt: at.Add(30 * time.Second)}
	raw, err := json.Marshal(StateOf(&c))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"command_id":"id","drone_id":"drn-0001","type":"SET_REPORTING_INTERVAL","params":{"interval_ms":5000},` +
		`"status":"PENDING","created_at":"2026-12-09T10:00:00Z","expires_at":"2026-12-09T10:00:30Z",` +
		`"delivered_at":null,"finished_at":null,"detail":null,"idempotency_key":null,"late_result":null}`
	if string(raw) != want {
		t.Fatalf("pending:\n got %s\nwant %s", raw, want)
	}

	c.Type, c.Params, c.Status = ReturnToBase, Params{}, StatusFailed
	c.DeliveredAt, c.FinishedAt, c.Detail, c.IdempotencyKey = at.Add(time.Second), at.Add(2*time.Second), "battery below 5%", "k1"
	c.LateResult = &LateResult{State: "completed", ReceivedAt: time.Date(2026, 12, 9, 10, 0, 31, 0, time.UTC)}
	s := StateOf(&c)
	s.Kind = KindCommand
	raw, _ = json.Marshal(s)
	want = `{"kind":"command","command_id":"id","drone_id":"drn-0001","type":"RETURN_TO_BASE","params":{},` +
		`"status":"FAILED","created_at":"2026-12-09T10:00:00Z","expires_at":"2026-12-09T10:00:30Z",` +
		`"delivered_at":"2026-12-09T10:00:01Z","finished_at":"2026-12-09T10:00:02Z","detail":"battery below 5%","idempotency_key":"k1",` +
		`"late_result":{"state":"completed","received_at":"2026-12-09T10:00:31Z"}}`
	if string(raw) != want {
		t.Fatalf("failed:\n got %s\nwant %s", raw, want)
	}
	if d, _, _ := s.FilterFields(); d != "drn-0001" {
		t.Fatalf("FilterFields drone = %q", d)
	}
}

// Every report on a command in every state: applied when the move is
// allowed, a repeat when it asks for what already happened, late when the
// command ended otherwise.
func TestJudge(t *testing.T) {
	t.Parallel()
	want := map[Status]map[Status]Outcome{
		StatusPending:   {StatusDelivered: Applied, StatusCompleted: Applied, StatusFailed: Applied},
		StatusDelivered: {StatusDelivered: Repeat, StatusCompleted: Applied, StatusFailed: Applied},
		StatusCompleted: {StatusDelivered: Repeat, StatusCompleted: Repeat, StatusFailed: Late},
		StatusFailed:    {StatusDelivered: Repeat, StatusCompleted: Late, StatusFailed: Repeat},
		StatusTimedOut:  {StatusDelivered: Late, StatusCompleted: Late, StatusFailed: Late},
	}
	for current, byReport := range want {
		for to, outcome := range byReport {
			if got := Judge(current, to); got != outcome {
				t.Errorf("Judge(%s, %s) = %s; want %s", current, to, got, outcome)
			}
		}
	}
}
