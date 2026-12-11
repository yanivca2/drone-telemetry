package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// commandServer plays the server's command routes for one drone, and takes
// every batch: each poll gets the next queued answer, or an empty list once
// none is left; each report gets the next queued status, or 200.
type commandServer struct {
	mu       sync.Mutex
	answers  []pollAnswer
	statuses []int
	reports  []contract.CommandResult
	polls    int
	frames   int
	// batchReports are the command reports batches carried; while
	// refuseReports is set, every direct report post gets 503.
	batchReports  []contract.CommandReport
	refuseReports bool
	// refuseBatches turns batches away (503), so reports take only the
	// direct route.
	refuseBatches bool
	// batchApplies is the most reports a batch's answer counts as applied.
	batchApplies int
	posts        int      // direct report posts
	waits        []string // each poll's wait parameter
	url          string
}

// pollAnswer is a poll's answer: a status and a body (a command list unless
// raw is set).
type pollAnswer struct {
	status   int
	commands []contract.Command
	raw      string
}

func newCommandServer(t *testing.T) *commandServer {
	s := &commandServer{batchApplies: math.MaxInt}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ingest":
			s.mu.Lock()
			refuse := s.refuseBatches
			s.mu.Unlock()
			if refuse {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			body, _ := testutil.ReadBody(r)
			applied := 0
			if b, err := contract.DecodeBatch(body); err == nil {
				s.mu.Lock()
				s.frames += len(b.Telemetry)
				s.batchReports = append(s.batchReports, b.CommandReports...)
				applied = min(len(b.CommandReports), s.batchApplies)
				s.mu.Unlock()
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(contract.IngestAnswer{V: contract.Version, CommandReportsApplied: applied})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/drn-0001/commands":
			s.mu.Lock()
			s.polls++
			s.waits = append(s.waits, r.URL.Query().Get("wait"))
			ans := pollAnswer{status: http.StatusOK}
			if len(s.answers) > 0 {
				ans, s.answers = s.answers[0], s.answers[1:]
			}
			s.mu.Unlock()
			if ans.status != http.StatusOK {
				if ans.status == http.StatusServiceUnavailable {
					w.Header().Set("Retry-After", "0")
				}
				http.Error(w, "refused", ans.status)
				return
			}
			if ans.raw != "" {
				_, _ = io.WriteString(w, ans.raw)
				return
			}
			if ans.commands == nil {
				// Nothing waiting: hold the poll a little, as the server would.
				select {
				case <-r.Context().Done():
				case <-time.After(20 * time.Millisecond):
				}
			}
			_ = json.NewEncoder(w).Encode(contract.CommandList{V: contract.Version, Commands: ans.commands})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/agents/drn-0001/commands/") && strings.HasSuffix(r.URL.Path, "/result"):
			var rep contract.CommandResult
			_ = json.NewDecoder(r.Body).Decode(&rep)
			s.mu.Lock()
			s.posts++
			status := http.StatusOK
			switch {
			case s.refuseReports:
				status = http.StatusServiceUnavailable
			case len(s.statuses) > 0:
				status, s.statuses = s.statuses[0], s.statuses[1:]
			}
			if status == http.StatusOK || status == http.StatusNotFound {
				s.reports = append(s.reports, rep)
			}
			s.mu.Unlock()
			if status == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "0")
			}
			w.WriteHeader(status)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func (s *commandServer) queue(answers ...pollAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers = append(s.answers, answers...)
}

func (s *commandServer) got() []contract.CommandResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.CommandResult(nil), s.reports...)
}

func (s *commandServer) pollCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.polls
}

// countingActuator counts Return to Base and answers with err.
type countingActuator struct {
	calls atomic.Int32
	err   error
}

func (c *countingActuator) ReturnToBase(time.Time) error {
	c.calls.Add(1)
	return c.err
}

// runCommandAgent runs an agent with commands on against s until the test
// ends.
func runCommandAgent(t *testing.T, s *commandServer, edit func(*Config)) *Agent {
	t.Helper()
	cfg := Config{DroneID: "drn-0001", ServerURL: s.url, TelemetryInterval: time.Hour, RequestTimeout: time.Second,
		KernelSource: func(context.Context) (io.ReadCloser, error) { return nil, errors.New("no kernel") },
		Sensors:      idleSensors, Logger: slog.New(slog.DiscardHandler), Commands: true, CommandPollWait: time.Second,
		RetryBackoffBase: time.Millisecond, RetryBackoffMax: 5 * time.Millisecond, Jitter: func() float64 { return 0.5 }}
	if edit != nil {
		edit(&cfg)
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return a
}

func rtb(id string) contract.Command {
	return contract.Command{CommandID: id, Type: cmdReturnToBase, ExpiresAt: contract.NewTimestamp(time.Now().Add(time.Minute))}
}

func states(reports []contract.CommandResult) []string {
	out := make([]string, 0, len(reports))
	for _, r := range reports {
		out = append(out, r.State)
	}
	return out
}

// The same command delivered three times runs once, and its result is
// reported three times, identically.
func TestACommandDeliveredThreeTimesRunsOnce(t *testing.T) {
	s := newCommandServer(t)
	s.refuseBatches = true // the direct route alone
	cmd := rtb("6f1c1f5e-0000-4000-8000-000000000001")
	act := &countingActuator{}
	a := runCommandAgent(t, s, func(c *Config) { c.Actuator = act })
	// Each delivery comes once the previous result has reached the server
	// and the agent has confirmed it, as a lost hand-out would be
	// redelivered. The server records a report before it answers, so the
	// outbox can still hold the result for a moment after the server has
	// it; a redelivery in that moment finds the same report pending and
	// posts nothing new, which is correct for the agent but not what this
	// test measures.
	for want := 2; want <= 4; want++ {
		testutil.Eventually(t, 5*time.Second, func() bool { return !a.outbox.waiting() })
		s.queue(pollAnswer{status: 200, commands: []contract.Command{cmd}})
		testutil.Eventually(t, 5*time.Second, func() bool { return len(s.got()) == want })
	}
	got := s.got()
	if act.calls.Load() != 1 {
		t.Fatalf("ran %d times; want once", act.calls.Load())
	}
	if st := strings.Join(states(got), ","); st != "received,completed,completed,completed" {
		t.Fatalf("reports %s", st)
	}
	for _, r := range got {
		if r.V != contract.Version || r.CommandID != cmd.CommandID {
			t.Fatalf("report %+v", r)
		}
	}
	if got[1] != got[2] || got[2] != got[3] {
		t.Fatalf("the result differs between deliveries: %+v", got[1:])
	}
}

// A command past its expires_at is refused: failed (expired), never run,
// and no receipt.
func TestAnExpiredCommandIsRefused(t *testing.T) {
	s := newCommandServer(t)
	s.refuseBatches = true // the direct route alone
	cmd := rtb("6f1c1f5e-0000-4000-8000-000000000002")
	cmd.ExpiresAt = contract.NewTimestamp(time.Now().Add(-time.Second))
	s.queue(pollAnswer{status: 200, commands: []contract.Command{cmd}})
	act := &countingActuator{}
	runCommandAgent(t, s, func(c *Config) { c.Actuator = act })
	testutil.Eventually(t, 5*time.Second, func() bool { return len(s.got()) == 1 })
	if r := s.got()[0]; r.State != contract.CommandFailed || r.Detail != "expired" || act.calls.Load() != 0 {
		t.Fatalf("report %+v, ran %d times", r, act.calls.Load())
	}
}

// Set Reporting Interval completes once telemetry runs at the new interval.
func TestSetReportingIntervalChangesTheTicker(t *testing.T) {
	s := newCommandServer(t)
	ms := 200
	s.queue(pollAnswer{status: 200, commands: []contract.Command{{CommandID: "6f1c1f5e-0000-4000-8000-000000000003",
		Type: cmdSetReportingInterval, Params: contract.CommandParams{IntervalMS: &ms}, ExpiresAt: contract.NewTimestamp(time.Now().Add(time.Minute))}}})
	runCommandAgent(t, s, nil) // telemetry every hour until told otherwise
	// Completed, by either route.
	testutil.Eventually(t, 5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, r := range s.reports {
			if r.State == contract.CommandCompleted {
				return true
			}
		}
		for _, r := range s.batchReports {
			if r.State == contract.CommandCompleted {
				return true
			}
		}
		return false
	})
	testutil.Eventually(t, 5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.frames >= 3
	})
}

// Commands the agent cannot run fail with the reason.
func TestCommandsThatFail(t *testing.T) {
	low, high := 199, 60_001
	exp := contract.NewTimestamp(time.Now().Add(time.Minute))
	for name, tc := range map[string]struct {
		cmd    contract.Command
		act    Actuator
		detail string
	}{
		"interval too short": {contract.Command{Type: cmdSetReportingInterval, Params: contract.CommandParams{IntervalMS: &low}}, nil, "interval_ms 199 outside 200–60000"},
		"interval too long":  {contract.Command{Type: cmdSetReportingInterval, Params: contract.CommandParams{IntervalMS: &high}}, nil, "interval_ms 60001 outside 200–60000"},
		"interval missing":   {contract.Command{Type: cmdSetReportingInterval}, nil, "interval_ms missing"},
		"charging":           {contract.Command{Type: cmdReturnToBase}, &countingActuator{err: errors.New("already charging at base")}, "already charging at base"},
		"no actuator":        {contract.Command{Type: cmdReturnToBase}, nil, "no actuator on this drone"},
		"unknown type":       {contract.Command{Type: "LAND"}, nil, `unknown command type "LAND"`},
	} {
		t.Run(name, func(t *testing.T) {
			s := newCommandServer(t)
			s.refuseBatches = true // the direct route alone
			tc.cmd.CommandID, tc.cmd.ExpiresAt = "6f1c1f5e-0000-4000-8000-000000000004", exp
			s.queue(pollAnswer{status: 200, commands: []contract.Command{tc.cmd}})
			runCommandAgent(t, s, func(c *Config) { c.Actuator = tc.act })
			testutil.Eventually(t, 5*time.Second, func() bool { return len(s.got()) == 2 })
			if r := s.got()[1]; r.State != contract.CommandFailed || r.Detail != tc.detail {
				t.Fatalf("result %+v; want failed: %s", r, tc.detail)
			}
		})
	}
}

// A report the server does not take is retried until it does; one it
// refuses for good (404) is dropped, and the next goes on.
func TestReportsAreRetriedOrDropped(t *testing.T) {
	s := newCommandServer(t)
	s.refuseBatches = true // the direct route alone
	s.statuses = []int{http.StatusServiceUnavailable, http.StatusInternalServerError, http.StatusOK, http.StatusNotFound, http.StatusOK}
	s.queue(pollAnswer{status: 200, commands: []contract.Command{rtb("6f1c1f5e-0000-4000-8000-000000000005")}},
		pollAnswer{status: 200, commands: []contract.Command{rtb("6f1c1f5e-0000-4000-8000-000000000006")}})
	runCommandAgent(t, s, func(c *Config) { c.Actuator = &countingActuator{} })
	testutil.Eventually(t, 5*time.Second, func() bool { return len(s.got()) == 4 })
	// received (after two refusals), completed (404, dropped), then the
	// second command's received and completed.
	got := s.got()
	if st := strings.Join(states(got), ","); st != "received,completed,received,completed" || got[2].CommandID != "6f1c1f5e-0000-4000-8000-000000000006" {
		t.Fatalf("reports %s", st)
	}
}

// Failed polls are retried with backoff, and so is a poll bringing only
// commands already run; the poll names the configured wait.
func TestPollsAreRetried(t *testing.T) {
	s := newCommandServer(t)
	s.refuseBatches = true // the direct route alone
	s.queue(pollAnswer{status: http.StatusBadRequest}, pollAnswer{status: http.StatusServiceUnavailable}, pollAnswer{status: 200, raw: "not json"},
		pollAnswer{status: 200, raw: `{"v": 2, "commands": []}`})
	cmd := rtb("6f1c1f5e-0000-4000-8000-000000000007")
	s.queue(pollAnswer{status: 200, commands: []contract.Command{cmd}}, pollAnswer{status: 200, commands: []contract.Command{cmd}})
	runCommandAgent(t, s, func(c *Config) { c.Actuator = &countingActuator{}; c.CommandPollWait = 3 * time.Second })
	testutil.Eventually(t, 5*time.Second, func() bool { return len(s.got()) >= 2 })
	if st := strings.Join(states(s.got()), ","); !strings.HasPrefix(st, "received,completed") {
		t.Fatalf("reports %s", st)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waits[0] != "3s" {
		t.Fatalf("wait %q; want 3s", s.waits[0])
	}
}

// Without Commands the agent never polls.
func TestCommandsAreOff(t *testing.T) {
	s := newCommandServer(t)
	runCommandAgent(t, s, func(c *Config) { c.Commands = false; c.TelemetryInterval = 10 * time.Millisecond })
	testutil.Eventually(t, 5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.frames >= 3
	})
	if n := s.pollCount(); n != 0 {
		t.Fatalf("%d polls with commands off", n)
	}
}

// The recent-ID set keeps the last Size commands, each for TTL.
func TestRecentCommands(t *testing.T) {
	t.Parallel()
	r := newRecentCommands(2, time.Minute)
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	res := func(id string) contract.CommandReport {
		return contract.CommandReport{CommandID: id, State: contract.CommandCompleted}
	}
	r.add("a", res("a"), t0)
	r.add("b", res("b"), t0.Add(10*time.Second))
	if got, ok := r.get("a", t0.Add(20*time.Second)); !ok || got.CommandID != "a" {
		t.Fatal("forgot a too soon")
	}
	r.add("c", res("c"), t0.Add(30*time.Second)) // a falls out: only 2 kept
	if _, ok := r.get("a", t0.Add(30*time.Second)); ok {
		t.Fatal("kept more than Size")
	}
	if _, ok := r.get("b", t0.Add(70*time.Second)); !ok { // exactly TTL old: still kept
		t.Fatal("forgot b at its TTL")
	}
	if _, ok := r.get("b", t0.Add(71*time.Second)); ok {
		t.Fatal("kept b past its TTL")
	}
	if _, ok := r.get("c", t0.Add(71*time.Second)); !ok || len(r.order) != 1 || len(r.byID) != 1 {
		t.Fatalf("order %v", r.order)
	}
}

// newIdleAgent returns an agent against url that is not running, for
// driving its loops by hand.
func newIdleAgent(t *testing.T, url string, clk *testutil.FakeClock) *Agent {
	t.Helper()
	cfg := Config{DroneID: "drn-0001", ServerURL: url, TelemetryInterval: time.Hour, RequestTimeout: time.Second,
		SocketPath: "s", Sensors: idleSensors, Logger: slog.New(slog.DiscardHandler), Commands: true,
		Jitter: func() float64 { return 0.5 }}
	if clk != nil {
		cfg.Clock = clk
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Every loop stops with its context, whatever it is waiting on.
func TestCommandLoopsStopWithTheirContext(t *testing.T) {
	s := newCommandServer(t)
	ms := 1000
	sri := contract.Command{CommandID: "x", Type: cmdSetReportingInterval, Params: contract.CommandParams{IntervalMS: &ms}}

	// Set Reporting Interval while the telemetry loop has stopped.
	a := newIdleAgent(t, s.url, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.run(ctx, sri); !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %v", err)
	}

	// The reporter, idle, and after a post that failed.
	a.reportLoop(ctx) // nothing queued
	a.report(a.newReport("6f1c1f5e-0000-4000-8000-000000000008", contract.CommandReceived, ""))
	a.reportLoop(ctx) // the post fails on the canceled context

	// The poller, waiting out its backoff after a failed poll.
	clk := testutil.NewFakeClock(time.Now())
	a = newIdleAgent(t, s.url, clk)
	s.queue(pollAnswer{status: http.StatusServiceUnavailable})
	ctx, cancel = context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { a.commandLoop(ctx); close(done) }()
	clk.WaitForWaiters(t, 1, 5*time.Second) // the backoff, which never ends on this clock
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the poller did not stop")
	}
	if n := clk.Waiters(); n != 0 {
		t.Fatalf("the poller left %d timers waiting", n)
	}

	// The reporter, waiting out its backoff after a refused post.
	clk = testutil.NewFakeClock(time.Now())
	a = newIdleAgent(t, s.url, clk)
	s.mu.Lock()
	s.statuses = []int{http.StatusServiceUnavailable}
	s.mu.Unlock()
	a.report(a.newReport("6f1c1f5e-0000-4000-8000-000000000009", contract.CommandReceived, ""))
	ctx, cancel = context.WithCancel(t.Context())
	done = make(chan struct{})
	go func() { a.reportLoop(ctx); close(done) }()
	clk.WaitForWaiters(t, 1, 5*time.Second)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reporter did not stop")
	}
	if n := clk.Waiters(); n != 0 {
		t.Fatalf("the reporter left %d timers waiting", n)
	}
}

func TestCommandSettingsAreChecked(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*Config){
		"wait": func(c *Config) { c.CommandPollWait = -1 },
		"ids":  func(c *Config) { c.CommandDedupIDs = -1 },
		"ttl":  func(c *Config) { c.CommandDedupTTL = -1 },
	} {
		cfg := Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x", TelemetryInterval: time.Second, RequestTimeout: time.Second, Sensors: idleSensors}
		edit(&cfg)
		if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "command settings") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	a, err := New(Config{DroneID: "d", SocketPath: "s", ServerURL: "http://x/base", TelemetryInterval: time.Second, RequestTimeout: time.Second, Sensors: idleSensors})
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.CommandPollWait != DefaultCommandPollWait || a.cfg.CommandDedupIDs != DefaultCommandDedupIDs || a.cfg.CommandDedupTTL != DefaultCommandDedupTTL ||
		a.pollURL != "http://x/base/v1/agents/d/commands?wait=25s" || a.commandsURL != "http://x/base/v1/agents/d/commands" {
		t.Fatalf("defaults %+v, %s, %s", a.cfg, a.pollURL, a.commandsURL)
	}
}

// With every direct report post refused, the reports still reach the
// server in batches; once a batch carrying them is taken they leave the
// outbox, and the direct posts stop.
func TestReportsRideInBatchesWhenDirectPostsFail(t *testing.T) {
	s := newCommandServer(t)
	s.refuseReports = true
	s.queue(pollAnswer{status: 200, commands: []contract.Command{rtb("6f1c1f5e-0000-4000-8000-00000000000a")}})
	a := runCommandAgent(t, s, func(c *Config) { c.Actuator = &countingActuator{}; c.TelemetryInterval = 20 * time.Millisecond })
	testutil.Eventually(t, 5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		var seen []string
		for _, r := range s.batchReports {
			seen = append(seen, r.State)
		}
		joined := strings.Join(seen, ",")
		return strings.Contains(joined, "received") && strings.Contains(joined, "completed")
	})
	testutil.Eventually(t, 5*time.Second, func() bool { _, waiting := a.outbox.head(); return !waiting })
	s.mu.Lock()
	posts := s.posts
	s.mu.Unlock()
	// With a 1–5 ms backoff, a reporter still holding the report would have
	// posted it a dozen times more by now.
	time.Sleep(100 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.posts > posts+1 { // at most the post already in flight
		t.Fatalf("direct posts went on after the batch route confirmed: %d then %d", posts, s.posts)
	}
	if len(s.reports) != 0 || a.ReportsDropped() != 0 {
		t.Fatalf("a refused post counted as taken, or %d reports dropped", a.ReportsDropped())
	}
}

// The outbox keeps each unconfirmed report once, the newest size of them,
// and lends the oldest to batches within a byte budget.
func TestOutbox(t *testing.T) {
	t.Parallel()
	o := newOutbox(3)
	rep := func(id, state string) contract.CommandReport {
		return contract.CommandReport{CommandID: id, State: state, Timestamp: contract.NewTimestamp(time.Unix(0, 0))}
	}
	o.push(rep("a", "received"))
	o.push(rep("a", "received")) // waiting already: not twice
	o.push(rep("a", "completed"))
	o.push(rep("b", "received"))
	if len(o.pending) != 3 || o.droppedCount() != 0 {
		t.Fatalf("pending %v", o.pending)
	}
	o.push(rep("b", "failed")) // full: the oldest gives way
	if r, _ := o.head(); r.CommandID != "a" || r.State != "completed" || o.droppedCount() != 1 {
		t.Fatalf("head %+v, dropped %d", r, o.droppedCount())
	}
	one, _ := json.Marshal(rep("a", "completed"))
	if got := o.forBatch(2*len(one) + 2); len(got) != 2 || got[1].CommandID != "b" {
		t.Fatalf("forBatch = %+v", got)
	}
	if got := o.forBatch(len(one)); len(got) != 0 {
		t.Fatalf("forBatch past the budget = %+v", got)
	}
	o.confirm(rep("a", "completed"), rep("b", "failed"))
	if len(o.pending) != 1 || o.pending[0].State != "received" {
		t.Fatalf("after confirm %+v", o.pending)
	}
	o.confirm(rep("b", "received"))
	if _, ok := o.head(); ok || o.waiting() {
		t.Fatal("not empty")
	}

	// Full, a receipt whose result also waits gives way before anything
	// older; without one, the oldest does.
	o = newOutbox(3)
	o.push(rep("x", "completed"))
	o.push(rep("y", "received"))
	o.push(rep("y", "failed"))
	o.push(rep("z", "received"))
	if len(o.pending) != 3 || o.pending[0].CommandID != "x" || o.pending[1].State != "failed" || o.pending[2].CommandID != "z" {
		t.Fatalf("after evicting a receipt %+v", o.pending)
	}
	o.push(rep("w", "received"))
	if o.pending[0].CommandID != "y" || o.droppedCount() != 2 {
		t.Fatalf("after evicting the oldest %+v", o.pending)
	}
}

// A batch answer may apply only some of its reports (the database failed
// midway): the rest stay and ride again, until all are confirmed.
func TestReportsABatchDidNotApplyRideAgain(t *testing.T) {
	s := newCommandServer(t)
	s.refuseReports = true
	s.batchApplies = 0 // the database is down: batches apply nothing
	s.queue(pollAnswer{status: 200, commands: []contract.Command{rtb("6f1c1f5e-0000-4000-8000-00000000000b")}})
	a := runCommandAgent(t, s, func(c *Config) { c.Actuator = &countingActuator{}; c.TelemetryInterval = 20 * time.Millisecond })
	carried := func(state string) int {
		s.mu.Lock()
		defer s.mu.Unlock()
		n := 0
		for _, r := range s.batchReports {
			if r.State == state {
				n++
			}
		}
		return n
	}
	// Both ride, unapplied, again and again.
	testutil.Eventually(t, 5*time.Second, func() bool { return carried(contract.CommandReceived) >= 2 && carried(contract.CommandCompleted) >= 2 })
	if !a.outbox.waiting() {
		t.Fatal("reports left the outbox unapplied")
	}
	s.mu.Lock()
	s.batchApplies = 1 // back, one report per batch
	s.mu.Unlock()
	testutil.Eventually(t, 5*time.Second, func() bool { return !a.outbox.waiting() })
}

// A drone with nothing else to send still sends its waiting reports, in a
// batch of their own, within BATCH_MAX_WAIT.
func TestWaitingReportsAreABatchOfTheirOwn(t *testing.T) {
	s := newCommandServer(t)
	s.refuseReports = true
	s.queue(pollAnswer{status: 200, commands: []contract.Command{rtb("6f1c1f5e-0000-4000-8000-00000000000c")}})
	a := runCommandAgent(t, s, func(c *Config) {
		c.Actuator = &countingActuator{}
		c.BatchMaxWait = 20 * time.Millisecond // telemetry stays hourly
	})
	testutil.Eventually(t, 5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.batchReports) >= 2 && s.frames == 0
	})
	testutil.Eventually(t, 5*time.Second, func() bool { return !a.outbox.waiting() })
	if len(s.got()) != 0 {
		t.Fatal("a refused direct post counted as taken")
	}
}

// The agent's own range check is defense in depth behind the server's: a
// Set Reporting Interval outside 200–60,000 ms that reaches it anyway fails
// with a reason, and the ticker is left as it was. Nothing receives on the
// ticker's channel here, so a run that tried to change it would block.
func TestAnOutOfRangeIntervalLeavesTheTicker(t *testing.T) {
	t.Parallel()
	a := newIdleAgent(t, "http://127.0.0.1:1", nil)
	for _, ms := range []int{0, 199, 60_001} {
		done := make(chan error, 1)
		go func() {
			done <- a.run(t.Context(), contract.Command{CommandID: "x", Type: cmdSetReportingInterval, Params: contract.CommandParams{IntervalMS: &ms}})
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "outside 200–60000") {
				t.Fatalf("%d ms: err = %v", ms, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%d ms: the run tried to change the ticker", ms)
		}
	}
}
