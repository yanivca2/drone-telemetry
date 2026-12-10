package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

var chaosEpoch = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// fakeServer is the transport behind a chaos layer in tests: it records
// what reaches the server, in order, and answers 202 (or fails, if told to).
type fakeServer struct {
	mu   sync.Mutex
	seen []string // "<kind> <body>" of each request that arrived
	fail func(body string) error
	// status, if set, gives the answer's status for a body (default 202).
	status func(body string) int
	// commands makes polls answer with a command, rather than "ok ".
	commands bool
}

// commandAnswer is a poll's answer that brings one command.
const commandAnswer = `{"v":1,"commands":[{"command_id":"c1","type":"RETURN_TO_BASE","params":{},"expires_at":"2026-12-10T12:00:30Z"}]}`

func (s *fakeServer) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	s.mu.Lock()
	s.seen = append(s.seen, kindOf(req).String()+" "+string(body))
	fail, status, commands := s.fail, s.status, s.commands
	s.mu.Unlock()
	if fail != nil {
		if err := fail(string(body)); err != nil {
			return nil, err
		}
	}
	code := http.StatusAccepted
	if status != nil {
		code = status(string(body))
	}
	reply := "ok " + string(body)
	if commands && kindOf(req) == sendPoll {
		reply = commandAnswer
	}
	return &http.Response{
		StatusCode: code,
		Header:     http.Header{"X-Got": {req.Header.Get("Content-Encoding")}},
		Body:       io.NopCloser(strings.NewReader(reply)), Request: req,
	}, nil
}

func (s *fakeServer) arrived() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// sendOnly sends req and returns only its error, closing any answer.
func sendOnly(c *chaosTransport, req *http.Request) error {
	resp, err := c.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

// closeTracker is a request body that records being closed.
type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

// errReader fails every read.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func chaosRequest(ctx context.Context, kind sendKind, body string) *http.Request {
	method, path := http.MethodPost, "/v1/ingest"
	switch kind {
	case sendPoll:
		method, path = http.MethodGet, "/v1/agents/drn-0001/commands"
	case sendReport:
		path = "/v1/agents/drn-0001/commands/c1/result"
	}
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, _ := http.NewRequestWithContext(ctx, method, "http://server"+path, r)
	req.Header.Set("Content-Encoding", "gzip")
	return req
}

// script returns draws that yield vals in turn.
func script(t *testing.T, vals ...float64) func() float64 {
	t.Helper()
	return func() float64 {
		if len(vals) == 0 {
			t.Fatal("chaos drew more numbers than the test scripted")
		}
		v := vals[0]
		vals = vals[1:]
		return v
	}
}

func newTestChaos(t *testing.T, seed uint64) (*chaosTransport, *fakeServer, *testutil.FakeClock) {
	t.Helper()
	srv := &fakeServer{}
	clk := testutil.NewFakeClock(chaosEpoch)
	c := newChaosTransport(srv, clk, seed, "drn-0001")
	c.setOn(true)
	return c, srv, clk
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return string(b)
}

// roundTrip sends req; if the layer decided to delay it (its last event),
// it waits for the delay's timer and moves the fake clock on by the delay.
func roundTrip(t *testing.T, c *chaosTransport, clk *testutil.FakeClock, req *http.Request, last *ChaosEvent) (*http.Response, error) {
	t.Helper()
	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := c.RoundTrip(req) //nolint:bodyclose // the caller reads and closes it
		done <- result{resp, err}
	}()
	if kindOf(req) == sendPoll {
		// The event is recorded before the poll goes, so wait for the poll
		// to be decided: then a delay shows as a timer.
		testutil.Eventually(t, 2*time.Second, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return last.Kind == sendPoll.String()
		})
		c.mu.Lock()
		e := *last
		*last = ChaosEvent{}
		c.mu.Unlock()
		if e.Fault == FaultDelay {
			clk.WaitForWaiters(t, 1, 2*time.Second)
			clk.Advance(e.Delay)
		}
	}
	r := <-done
	return r.resp, r.err
}

// runChaosScript sends batches, polls and reports through a chaos layer
// seeded with seed, a second of fake time apart for 20 minutes, and returns
// its decisions and what reached the server, in order.
func runChaosScript(t *testing.T, seed uint64) (events []ChaosEvent, arrived []string, counters ChaosCounters) {
	t.Helper()
	c, srv, clk := newTestChaos(t, seed)
	srv.commands = true
	var last ChaosEvent
	c.onEvent = func(e ChaosEvent) {
		events = append(events, e)
		last = e
	}
	for i := range 1200 {
		kind := sendKind(i % 3)
		body := ""
		if kind != sendPoll {
			body = fmt.Sprintf("%s-%d", kind, i)
		}
		resp, err := roundTrip(t, c, clk, chaosRequest(t.Context(), kind, body), &last)
		if err == nil {
			readAll(t, resp)
		}
		clk.Advance(time.Second)
	}
	return events, srv.arrived(), c.Counters()
}

// With a fixed SIM_SEED, the flaky scenario meets the same faults in the
// same order (edge layer design, "Chaos replay"); another seed meets others.
func TestChaosReplaysTheSameFaultsForTheSameSeed(t *testing.T) {
	events1, arrived1, counters1 := runChaosScript(t, 42)
	events2, arrived2, counters2 := runChaosScript(t, 42)
	if !slices.Equal(events1, events2) || !slices.Equal(arrived1, arrived2) || counters1 != counters2 {
		t.Fatalf("seed 42 ran differently twice:\n%v\n%v", counters1, counters2)
	}
	// Every kind of fault happened, so the replay covers them all.
	c := counters1
	if c.Dropped == 0 || c.Duplicated == 0 || c.Held == 0 || c.Delayed == 0 || c.Silences < 3 || c.Silenced == 0 {
		t.Fatalf("some fault never happened in 20 minutes: %+v", c)
	}
	if events3, _, _ := runChaosScript(t, 43); slices.Equal(events1, events3) {
		t.Fatal("seeds 42 and 43 gave the same faults")
	}
}

// Of many batches, about 20% are dropped, 10% duplicated and 15% held back
// (a little fewer: one at most is held at a time).
func TestChaosFaultShares(t *testing.T) {
	c, srv, _ := newTestChaos(t, 7)
	const n = 20000
	for i := range n {
		if resp, err := c.RoundTrip(chaosRequest(t.Context(), sendBatch, fmt.Sprint(i))); err == nil {
			readAll(t, resp)
		}
	}
	got := c.Counters()
	pct := func(v int64) float64 { return 100 * float64(v) / n }
	if p := pct(got.Dropped); p < 19 || p > 21 {
		t.Errorf("dropped %.1f%%, want about 20%%", p)
	}
	if p := pct(got.Duplicated); p < 9 || p > 11 {
		t.Errorf("duplicated %.1f%%, want about 10%%", p)
	}
	if p := pct(got.Held); p < 11 || p > 15 {
		t.Errorf("held %.1f%%, want a little under 15%%", p)
	}
	// Every batch that was not dropped reached the server; duplicates twice.
	if arrived := len(srv.arrived()); int64(arrived) != n-got.Dropped+got.Duplicated-boolInt(c.held != nil) {
		t.Errorf("%d arrivals for %+v", arrived, got)
	}
	// Command reports are dropped as often, and only dropped. (Polls draw
	// from the same rule; their delays wait on the clock, so the replay
	// test covers them.)
	before := c.Counters()
	for range n {
		if resp, err := c.RoundTrip(chaosRequest(t.Context(), sendReport, "r")); err == nil {
			readAll(t, resp)
		}
	}
	after := c.Counters()
	if p := pct(after.Dropped - before.Dropped); p < 19 || p > 21 {
		t.Errorf("reports dropped %.1f%%, want about 20%%", p)
	}
	if after.Duplicated != before.Duplicated || after.Held != before.Held {
		t.Errorf("a report was duplicated or held: %+v", after)
	}
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// Turned off, the layer passes every send through untouched.
func TestChaosOffPassesEverythingThrough(t *testing.T) {
	srv := &fakeServer{}
	c := newChaosTransport(srv, testutil.NewFakeClock(chaosEpoch), 42, "drn-0001")
	c.onEvent = func(e ChaosEvent) { t.Errorf("off, yet %+v", e) }
	for i := range 50 {
		resp, err := c.RoundTrip(chaosRequest(t.Context(), sendKind(i%3), fmt.Sprint(i)))
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
	}
	if got := srv.arrived(); len(got) != 50 || got[0] != "batch 0" || got[49] != "poll 49" {
		t.Fatalf("%v", got)
	}
	if c.Counters() != (ChaosCounters{}) {
		t.Fatalf("%+v", c.Counters())
	}
}

// A dropped send never reaches the server; the agent sees a network error,
// and the request body is closed.
func TestChaosDropsASend(t *testing.T) {
	for kind := range sendKinds {
		c, srv, _ := newTestChaos(t, 42)
		c.draw[kind] = script(t, 0.1)
		req := chaosRequest(t.Context(), kind, "x")
		body := &closeTracker{Reader: strings.NewReader("x")}
		req.Body = body
		if err := sendOnly(c, req); !errors.Is(err, errChaosDropped) {
			t.Fatalf("%s: %v", kind, err)
		}
		if len(srv.arrived()) != 0 || !body.closed || c.Counters().Dropped != 1 {
			t.Fatalf("%s: arrived %v, closed %v, %+v", kind, srv.arrived(), body.closed, c.Counters())
		}
	}
	// A poll has no body to close.
	c, _, _ := newTestChaos(t, 42)
	c.draw[sendPoll] = script(t, 0.1)
	req := chaosRequest(t.Context(), sendPoll, "")
	if err := sendOnly(c, req); !errors.Is(err, errChaosDropped) {
		t.Fatal(err)
	}
}

// A duplicated batch reaches the server twice with the same bytes and
// headers; the agent gets the second answer.
func TestChaosDuplicatesABatch(t *testing.T) {
	c, srv, _ := newTestChaos(t, 42)
	c.draw[sendBatch] = script(t, 0.25)
	resp, err := c.RoundTrip(chaosRequest(t.Context(), sendBatch, "b1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, resp); got != "ok b1" || resp.Header.Get("X-Got") != "gzip" {
		t.Fatalf("%q %v", got, resp.Header)
	}
	if got := srv.arrived(); !slices.Equal(got, []string{"batch b1", "batch b1"}) || c.Counters().Duplicated != 1 {
		t.Fatalf("%v %+v", got, c.Counters())
	}
	// If the first copy fails, the second still goes; if the second fails,
	// the agent hears of it.
	srv.seen = nil
	srv.fail = func(string) error { return errors.New("reset") }
	c.draw[sendBatch] = script(t, 0.25)
	if err := sendOnly(c, chaosRequest(t.Context(), sendBatch, "b2")); err == nil {
		t.Fatal("no error")
	}
	if got := srv.arrived(); len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

// A held batch gets a 202 at once, and reaches the server after the next
// batch, with its own headers.
func TestChaosHoldsABatchBackUntilAfterTheNext(t *testing.T) {
	c, srv, _ := newTestChaos(t, 42)
	c.draw[sendBatch] = script(t, 0.35, 0.35, 0.9)
	resp, err := c.RoundTrip(chaosRequest(t.Context(), sendBatch, "b1"))
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%v %v", resp, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var answer contract.IngestAnswer
	if derr := json.NewDecoder(resp.Body).Decode(&answer); derr != nil || answer.V != contract.Version || answer.CommandReportsApplied != 0 {
		t.Fatalf("%+v", answer)
	}
	if len(srv.arrived()) != 0 {
		t.Fatalf("held, yet arrived: %v", srv.arrived())
	}
	// A hold while one is held already: this batch goes, then the held one.
	resp, err = c.RoundTrip(chaosRequest(t.Context(), sendBatch, "b2"))
	if err != nil || readAll(t, resp) != "ok b2" {
		t.Fatalf("%v", err)
	}
	if got := srv.arrived(); !slices.Equal(got, []string{"batch b2", "batch b1"}) || c.Counters().Held != 1 {
		t.Fatalf("%v %+v", got, c.Counters())
	}
	resp, err = c.RoundTrip(chaosRequest(t.Context(), sendBatch, "b3"))
	if err != nil || readAll(t, resp) != "ok b3" || len(srv.arrived()) != 3 {
		t.Fatalf("%v %v", err, srv.arrived())
	}
}

// A batch held when the chaos is turned off still goes, after the next one.
// The agent was told it was taken, so it is never lost: it waits while the
// next batch is not taken, and stays held while its own send fails in a way
// a resend could fix, but goes for good on an answer no resend changes.
func TestChaosNeverLosesAHeldBatch(t *testing.T) {
	c, srv, _ := newTestChaos(t, 42)
	var events []ChaosEvent
	c.onEvent = func(e ChaosEvent) { events = append(events, e) }
	c.draw[sendBatch] = script(t, 0.35)
	if err := sendOnly(c, chaosRequest(t.Context(), sendBatch, "b1")); err != nil {
		t.Fatal(err)
	}
	c.setOn(false)
	send := func(body string) {
		t.Helper()
		if resp, err := c.RoundTrip(chaosRequest(t.Context(), sendBatch, body)); err == nil {
			readAll(t, resp)
		}
	}
	codes := map[string]int{}
	srv.status = func(body string) int {
		if code, ok := codes[body]; ok {
			return code
		}
		return http.StatusAccepted
	}

	// The next batch is not taken: the held one waits.
	srv.fail = func(body string) error {
		if body == "b2" {
			return errors.New("connection refused")
		}
		return nil
	}
	send("b2")
	codes["b3"] = http.StatusServiceUnavailable
	send("b3")
	// The next batch is taken, but the held one is not: it stays held.
	codes["b1"] = http.StatusTooManyRequests
	send("b4")
	srv.fail = func(body string) error {
		if body == "b1" {
			return errors.New("reset")
		}
		return nil
	}
	send("b5")
	// Then it goes.
	srv.fail, codes["b1"] = nil, http.StatusAccepted
	send("b6")
	send("b7")
	want := []string{"batch b2", "batch b3", "batch b4", "batch b1", "batch b5", "batch b1", "batch b6", "batch b1", "batch b7"}
	if got := srv.arrived(); !slices.Equal(got, want) {
		t.Fatalf("arrived %v\nwant    %v", got, want)
	}
	if !slices.Equal(events, []ChaosEvent{{Kind: "batch", Fault: FaultHold}, {Kind: "batch", Fault: FaultRelease}}) {
		t.Fatalf("%v", events)
	}

	// A held batch the server refuses for good (400, 413) is not kept.
	for _, code := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
		c.setOn(true)
		c.draw[sendBatch] = script(t, 0.35, 0.9, 0.9)
		srv.seen = nil
		codes["h"] = code
		send("h")
		send("n1")
		send("n2")
		if got := srv.arrived(); !slices.Equal(got, []string{"batch n1", "batch h", "batch n2"}) {
			t.Fatalf("%d: %v", code, got)
		}
	}
}

// A batch whose body cannot be read fails, held or sent.
func TestChaosBatchBodyReadErrors(t *testing.T) {
	for _, draws := range [][]float64{{0.35}, {0.25}} {
		c, _, _ := newTestChaos(t, 42)
		c.draw[sendBatch] = script(t, draws...)
		req := chaosRequest(t.Context(), sendBatch, "")
		req.Body = io.NopCloser(errReader{})
		if err := sendOnly(c, req); err == nil || !strings.Contains(err.Error(), "read batch") {
			t.Fatalf("%v: %v", draws, err)
		}
		if got := c.Counters(); got.Held != 0 || c.held != nil {
			t.Fatalf("%v: a batch that could not be read counts as held: %+v", draws, got)
		}
	}
}

// A poll's answer that brings commands reaches the agent the drawn delay
// late (0–40 s), but never past the poll's deadline; an agent that gives up
// first gets its context's error, and a failed poll fails. An answer without
// commands is not held up.
func TestChaosDelaysCommandCollection(t *testing.T) {
	c, srv, clk := newTestChaos(t, 42)
	srv.commands = true
	c.draw[sendPoll] = script(t, 0.5, 0.5) // no drop, then a 20 s delay
	done := make(chan string, 1)
	go func() {
		resp, err := c.RoundTrip(chaosRequest(t.Context(), sendPoll, ""))
		if err != nil {
			done <- err.Error()
			return
		}
		done <- readAll(t, resp)
	}()
	clk.WaitForWaiters(t, 1, 2*time.Second)
	if len(srv.arrived()) != 1 {
		t.Fatal("the poll did not reach the server at once")
	}
	clk.Advance(20*time.Second - time.Millisecond)
	if clk.Waiters() != 1 {
		t.Fatal("the delay ended early")
	}
	clk.Advance(time.Millisecond)
	if got := <-done; got != commandAnswer || c.Counters().Delayed != 1 {
		t.Fatalf("%q %+v", got, c.Counters())
	}

	// The poll's deadline caps the delay: with 1 s left, the answer comes
	// within that second, not 20 s later.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	c.draw[sendPoll] = script(t, 0.5, 0.5)
	errs := make(chan error, 1)
	go func() {
		resp, err := c.RoundTrip(chaosRequest(ctx, sendPoll, ""))
		if err == nil {
			_ = resp.Body.Close()
		}
		errs <- err
	}()
	clk.WaitForWaiters(t, 1, 2*time.Second)
	clk.Advance(time.Second - chaosPollDeadlineMargin)
	if err := <-errs; err != nil || c.Counters().Delayed != 2 {
		t.Fatalf("%v %+v", err, c.Counters())
	}
	// With no time left before the deadline, the answer goes at once.
	expired, cancelExpired := context.WithTimeout(t.Context(), chaosPollDeadlineMargin/2)
	defer cancelExpired()
	c.draw[sendPoll] = script(t, 0.5, 0.5)
	if err := sendOnly(c, chaosRequest(expired, sendPoll, "")); err != nil || c.Counters().Delayed != 2 {
		t.Fatalf("%v %+v", err, c.Counters())
	}

	cctx, ccancel := context.WithCancel(t.Context())
	c.draw[sendPoll] = script(t, 0.5, 0.5)
	go func() {
		resp, err := c.RoundTrip(chaosRequest(cctx, sendPoll, ""))
		if err == nil {
			_ = resp.Body.Close()
		}
		errs <- err
	}()
	clk.WaitForWaiters(t, 1, 2*time.Second)
	ccancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	srv.fail = func(string) error { return errors.New("reset") }
	c.draw[sendPoll] = script(t, 0.5, 0.5)
	if err := sendOnly(c, chaosRequest(t.Context(), sendPoll, "")); err == nil {
		t.Fatal("a failed poll succeeded")
	}
	srv.fail = nil
	// A zero delay is no fault: the answer comes at once.
	c.draw[sendPoll] = script(t, 0.5, 0)
	if err := sendOnly(c, chaosRequest(t.Context(), sendPoll, "")); err != nil || c.Counters().Delayed != 3 {
		t.Fatalf("%v %+v", err, c.Counters())
	}
	// An answer without commands is not held up, nor counted.
	srv.commands = false
	c.draw[sendPoll] = script(t, 0.5, 0.5)
	if err := sendOnly(c, chaosRequest(t.Context(), sendPoll, "")); err != nil || c.Counters().Delayed != 3 {
		t.Fatalf("%v %+v", err, c.Counters())
	}
}

// Each kind of send draws from its own stream, so how the agent's shipper,
// poller and reporter happen to interleave does not change the faults any
// one of them meets.
func TestChaosFaultsPerKindDoNotDependOnInterleaving(t *testing.T) {
	perKind := func(order []sendKind) map[string][]ChaosEvent {
		c, _, _ := newTestChaos(t, 42)
		out := map[string][]ChaosEvent{}
		c.onEvent = func(e ChaosEvent) {
			if e.Fault != FaultRelease { // releases follow the batches sent
				out[e.Kind] = append(out[e.Kind], e)
			}
		}
		for i, kind := range order {
			if err := sendOnly(c, chaosRequest(t.Context(), kind, fmt.Sprint(i))); err != nil && !errors.Is(err, errChaosDropped) {
				t.Fatal(err)
			}
		}
		return out
	}
	var grouped, mixed []sendKind
	for _, kind := range []sendKind{sendBatch, sendPoll, sendReport} {
		for range 300 {
			grouped = append(grouped, kind)
		}
	}
	for i := range 900 {
		mixed = append(mixed, sendKind((i*7/3)%3)) // another, uneven order
	}
	a, b := perKind(grouped), perKind(mixed)
	for _, kind := range []string{"batch", "poll", "report"} {
		n := min(len(a[kind]), len(b[kind]))
		if n < 250 || !slices.Equal(a[kind][:n], b[kind][:n]) {
			t.Fatalf("%s: %d events; the orders met different faults", kind, n)
		}
	}
}

// failingBody fails partway through, as a connection cut mid-answer does.
type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failingBody) Close() error             { return nil }

type cutServer struct{}

func (cutServer) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: failingBody{}, Request: req}, nil
}

// An answer cut short fails the send, delayed or not.
func TestChaosAnswerCutShort(t *testing.T) {
	c := newChaosTransport(cutServer{}, testutil.NewFakeClock(chaosEpoch), 42, "drn-0001")
	c.setOn(true)
	c.draw[sendPoll] = script(t, 0.5, 0.5)
	if err := sendOnly(c, chaosRequest(t.Context(), sendPoll, "")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	c.draw[sendBatch] = script(t, 0.25)
	if err := sendOnly(c, chaosRequest(t.Context(), sendBatch, "b")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}

// Every 3–6 min (start to start) the network goes silent for 20–40 s: every
// send fails, whatever the draws say. The first silence comes 3–6 min after
// the chaos is turned on.
func TestChaosGoesSilentNowAndThen(t *testing.T) {
	c, srv, clk := newTestChaos(t, 42)
	c.draw[sendReport] = func() float64 { return 0.99 } // never dropped
	type spell struct{ start, end time.Duration }
	var spells []spell
	silent := false
	for s := range 30 * 60 {
		at := time.Duration(s) * time.Second
		resp, err := c.RoundTrip(chaosRequest(t.Context(), sendReport, "r"))
		switch {
		case errors.Is(err, errChaosSilent):
			if !silent {
				spells = append(spells, spell{start: at})
			}
			silent = true
		case err != nil:
			t.Fatal(err)
		default:
			readAll(t, resp)
			if silent {
				spells[len(spells)-1].end = at
			}
			silent = false
		}
		clk.Advance(time.Second)
	}
	if len(spells) < 5 || int64(len(spells)) != c.Counters().Silences {
		t.Fatalf("%d silences in 30 min (counted %d)", len(spells), c.Counters().Silences)
	}
	if first := spells[0].start; first < 3*time.Minute || first > 6*time.Minute+time.Second {
		t.Fatalf("first silence at %v", first)
	}
	for i, sp := range spells {
		if d := sp.end - sp.start; sp.end != 0 && (d < 20*time.Second || d > 41*time.Second) {
			t.Errorf("silence %d lasted %v", i, d)
		}
		if i > 0 {
			if gap := sp.start - spells[i-1].start; gap < 3*time.Minute-time.Second || gap > 6*time.Minute+time.Second {
				t.Errorf("silence %d came %v after the one before", i, gap)
			}
		}
	}
	if int64(len(srv.arrived()))+c.Counters().Silenced != 30*60 {
		t.Fatalf("%d arrived, %d silenced", len(srv.arrived()), c.Counters().Silenced)
	}

	// Turned off and on again, the schedule starts over from then.
	c.setOn(false)
	c.setOn(true)
	c.setOn(true) // already on: no restart
	if resp, err := c.RoundTrip(chaosRequest(t.Context(), sendReport, "r")); err != nil {
		t.Fatalf("silent right after being turned on: %v", err)
	} else {
		readAll(t, resp)
	}
}

func TestKindOf(t *testing.T) {
	for kind := range sendKinds {
		if got := kindOf(chaosRequest(t.Context(), kind, "")); got != kind {
			t.Errorf("%s classed as %s", kind, got)
		}
	}
}

// In a fleet, the flaky scenario turns a drone's chaos on and its faults
// show in the control API's counters; batches still get through.
func TestFlakyDroneShipsThroughTheChaos(t *testing.T) {
	collector := newLogCollector(t)
	cfg := fleetConfig(t, collector.url, 2, 0, 10*time.Millisecond)
	cfg.CKernelDrones = new(0)
	cfg.Drone.Agent.BatchMaxWait = 10 * time.Millisecond
	cfg.Drone.Agent.RetryBackoffBase = 5 * time.Millisecond
	cfg.Drone.Agent.RetryBackoffMax = 20 * time.Millisecond
	cfg.Mix = []Share{{ScenarioNominal, 50}, {ScenarioFlaky, 50}}
	f, err := NewFleet(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	flaky, nominal := "", ""
	for _, d := range f.Drones() {
		if d.Scenario == ScenarioFlaky {
			flaky = d.DroneID
		} else {
			nominal = d.DroneID
		}
		if on := f.byID[d.DroneID].chaos.on.Load(); on != (d.Scenario == ScenarioFlaky) {
			t.Fatalf("%s is %s, chaos on = %v", d.DroneID, d.Scenario, on)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	testutil.Eventually(t, 20*time.Second, func() bool {
		c := f.byID[flaky].lockedInfo().Counters.Chaos
		return c.Dropped > 0 && c.Duplicated > 0 && c.Held > 0 && len(collector.batchesFrom(flaky)) > 20
	})
	if c := f.byID[nominal].lockedInfo().Counters.Chaos; c != (ChaosCounters{}) {
		t.Fatalf("nominal drone met chaos: %+v", c)
	}
	// Switched to nominal, the chaos stops.
	if _, err := f.SetScenario(flaky, ScenarioNominal); err != nil {
		t.Fatal(err)
	}
	if f.byID[flaky].chaos.on.Load() {
		t.Fatal("chaos still on")
	}
}

// A batch without a body is held and released like any other.
func TestChaosHoldsABodilessBatch(t *testing.T) {
	c, srv, _ := newTestChaos(t, 42)
	c.draw[sendBatch] = script(t, 0.35, 0.9)
	for range 2 {
		resp, err := c.RoundTrip(chaosRequest(t.Context(), sendBatch, ""))
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
	}
	if got := srv.arrived(); !slices.Equal(got, []string{"batch ", "batch "}) {
		t.Fatalf("%v", got)
	}
}
