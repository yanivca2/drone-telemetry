package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

// The flaky scenario's network faults (edge layer design, "Scenarios"). Like
// the anomalous scenario's episodes, they define the scenario rather than
// tune the system, so they are constants, not settings.
const (
	// chaosDropPct of all sends (batches, command polls and command reports)
	// never leave the drone.
	chaosDropPct = 20
	// chaosDupPct of batches are sent twice; chaosHoldPct are held back and
	// sent after the next batch, out of order.
	chaosDupPct  = 10
	chaosHoldPct = 15
	// chaosPollDelayMax bounds the random delay (0 to this) added to each
	// command collection: a long-poll answer that brings commands reaches
	// the agent late, though never past the agent's own deadline for the
	// poll (less chaosPollDeadlineMargin), so it is late, not lost.
	chaosPollDelayMax       = 40 * time.Second
	chaosPollDeadlineMargin = 100 * time.Millisecond
	// Every chaosSilenceEvery (start to start, random between the two
	// bounds) the network goes silent for chaosSilenceFor: every send fails.
	chaosSilenceEveryMin = 3 * time.Minute
	chaosSilenceEveryMax = 6 * time.Minute
	chaosSilenceForMin   = 20 * time.Second
	chaosSilenceForMax   = 40 * time.Second
)

// chaosStream keeps the chaos layer's randomness apart from the drone's
// other seeded streams; each kind of send, and the silences, add their own
// offset, so the faults one kind sees never depend on how the agent's
// goroutines interleave.
const chaosStream = 0x6368616f73 // "chaos"

// Errors the chaos layer returns in place of a send.
var (
	errChaosDropped = errors.New("chaos: send dropped")
	errChaosSilent  = errors.New("chaos: network silent")
)

// sendKind is what a request to the server is, as the chaos layer sees it.
type sendKind int

const (
	sendBatch  sendKind = iota // POST /v1/ingest
	sendPoll                   // GET /v1/agents/{id}/commands, the long-poll
	sendReport                 // POST /v1/agents/{id}/commands/{cid}/result
	sendKinds
)

func (k sendKind) String() string { return [...]string{"batch", "poll", "report"}[k] }

func kindOf(req *http.Request) sendKind {
	switch {
	case req.Method == http.MethodGet:
		return sendPoll
	case strings.HasSuffix(req.URL.Path, "/v1/ingest"):
		return sendBatch
	default:
		return sendReport
	}
}

// Chaos faults, as ChaosEvent records them.
const (
	FaultDrop      = "drop"      // the send failed without reaching the server
	FaultSilent    = "silent"    // the send failed: the network was silent
	FaultDuplicate = "duplicate" // the batch went twice
	FaultHold      = "hold"      // the batch was held back; the agent saw a 202
	FaultRelease   = "release"   // a held batch was sent, after a later batch was taken
	FaultDelay     = "delay"     // the poll's answer reached the agent Delay late
	FaultPass      = "pass"      // the send went as it was
)

// ChaosEvent is one decision of the chaos layer: what it did to one send.
type ChaosEvent struct {
	Kind  string // batch, poll or report
	Fault string // one of Fault*
	Delay time.Duration
}

// ChaosCounters count what a drone's chaos layer did, over the fleet's life.
type ChaosCounters struct {
	Dropped    int64 `json:"dropped"`    // sends dropped, silences excluded
	Duplicated int64 `json:"duplicated"` // batches sent twice
	Held       int64 `json:"held"`       // batches held back, then sent out of order
	Delayed    int64 `json:"delayed"`    // command collections handed over late
	Silences   int64 `json:"silences"`   // silent spells that refused a send
	Silenced   int64 `json:"silenced"`   // sends refused while silent
}

// heldBatch is a batch the chaos layer holds back: a copy of its request,
// without a body, and the body.
type heldBatch struct {
	req  *http.Request
	body []byte
}

// chaosTransport is the flaky scenario's network: an http.RoundTripper
// around the drone's real transport. While off, it passes every request
// through untouched; on, it drops, duplicates, reorders and delays them as
// the design describes, and goes silent now and then. Every random choice
// comes from streams seeded by SIM_SEED and the drone ID, one per kind of
// send, so a run with the same seed and the same sends meets the same faults.
type chaosTransport struct {
	base  http.RoundTripper
	clock clock.Clock
	on    atomic.Bool

	mu sync.Mutex
	// draw returns a number in [0, 1) from each kind's stream; silenceDraw,
	// from the silences' stream.
	draw        [sendKinds]func() float64
	silenceDraw func() float64
	// The current or next silence: [silenceStart, silenceEnd).
	silenceStart, silenceEnd time.Time
	countedSilence           time.Time // the start of the last silence counted
	held                     *heldBatch
	counters                 ChaosCounters
	// onEvent, if set (in tests), is called with each decision, under mu.
	onEvent func(ChaosEvent)
}

// newChaosTransport returns a chaos layer, off, around base, seeded from
// SIM_SEED and the drone ID.
func newChaosTransport(base http.RoundTripper, clk clock.Clock, seed uint64, droneID string) *chaosTransport {
	t := &chaosTransport{base: base, clock: clk}
	stream := func(n uint64) func() float64 {
		return rand.New(rand.NewPCG(kernelSeed(seed, droneID), chaosStream+n)).Float64 //nolint:gosec // simulation, not security
	}
	for k := range sendKinds {
		t.draw[k] = stream(uint64(k))
	}
	t.silenceDraw = stream(uint64(sendKinds))
	return t
}

// setOn turns the chaos on or off. Turned on, the first silence comes 3–6
// min later.
func (t *chaosTransport) setOn(on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if on && !t.on.Load() {
		now := t.clock.Now()
		t.silenceStart, t.silenceEnd = now, now
	}
	t.on.Store(on)
}

// Counters returns what the layer has done so far.
func (t *chaosTransport) Counters() ChaosCounters {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.counters
}

// between returns a duration from lo to hi, from draw.
func between(draw func() float64, lo, hi time.Duration) time.Duration {
	return lo + time.Duration(draw()*float64(hi-lo))
}

// silentLocked reports whether the network is silent at now, under mu. The
// silences follow one schedule from when the chaos was turned on, whenever
// sends happen to look at it.
func (t *chaosTransport) silentLocked(now time.Time) bool {
	for !now.Before(t.silenceEnd) {
		t.silenceStart = t.silenceStart.Add(between(t.silenceDraw, chaosSilenceEveryMin, chaosSilenceEveryMax))
		t.silenceEnd = t.silenceStart.Add(between(t.silenceDraw, chaosSilenceForMin, chaosSilenceForMax))
	}
	return !now.Before(t.silenceStart)
}

func (t *chaosTransport) event(e ChaosEvent) {
	if t.onEvent != nil {
		t.onEvent(e)
	}
}

// RoundTrip sends req through the chaos.
func (t *chaosTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	kind := kindOf(req)
	if !t.on.Load() {
		if kind == sendBatch {
			return t.passBatch(req, false)
		}
		return t.base.RoundTrip(req)
	}

	t.mu.Lock()
	fault, delay := FaultPass, time.Duration(0)
	switch u := t.draw[kind](); {
	case t.silentLocked(t.clock.Now()):
		fault = FaultSilent
		t.counters.Silenced++
		if !t.countedSilence.Equal(t.silenceStart) {
			t.countedSilence = t.silenceStart
			t.counters.Silences++
		}
	case u < chaosDropPct/100.0:
		fault = FaultDrop
		t.counters.Dropped++
	case kind == sendBatch && u < (chaosDropPct+chaosDupPct)/100.0:
		fault = FaultDuplicate
		t.counters.Duplicated++
	case kind == sendBatch && u < (chaosDropPct+chaosDupPct+chaosHoldPct)/100.0 && t.held == nil:
		// One batch at most is held; with one held already, this one goes.
		// Counted once held.
		fault = FaultHold
	case kind == sendPoll:
		// Drawn for every poll, so the stream does not depend on what the
		// server answers; counted only if the answer is handed over late.
		if delay = between(t.draw[kind], 0, chaosPollDelayMax); delay > 0 {
			fault = FaultDelay
		}
	}
	t.event(ChaosEvent{Kind: kind.String(), Fault: fault, Delay: delay})
	t.mu.Unlock()

	switch fault {
	case FaultSilent:
		closeBody(req)
		return nil, errChaosSilent
	case FaultDrop:
		closeBody(req)
		return nil, errChaosDropped
	case FaultHold:
		return t.hold(req)
	case FaultDuplicate:
		return t.passBatch(req, true)
	case FaultDelay:
		return t.delayed(req, delay)
	}
	if kind == sendBatch {
		return t.passBatch(req, false)
	}
	return t.base.RoundTrip(req)
}

// closeBody closes a request body the layer will not send, as a
// RoundTripper must.
func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// readBody reads and closes req's body.
func readBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	defer func() { _ = req.Body.Close() }()
	return io.ReadAll(req.Body)
}

// hold keeps a batch back, to send after the next one, and tells the agent
// the server took it: the agent ships one batch at a time, so only an answer
// lets the next batch overtake this one. The layer lives as long as the
// fleet, so a batch held when its drone is killed goes after the revived
// drone's first batch; one held when the drone is never revived, or the fleet
// stops, is lost, like anything else a dying drone had not sent.
func (t *chaosTransport) hold(req *http.Request) (*http.Response, error) {
	body, err := readBody(req)
	if err != nil {
		return nil, fmt.Errorf("chaos: read batch: %w", err)
	}
	held := &heldBatch{req: req.Clone(context.WithoutCancel(req.Context())), body: body} // sent later, under a later batch's context
	held.req.Body = nil
	t.mu.Lock()
	t.held = held
	t.counters.Held++
	t.mu.Unlock()
	answer := fmt.Appendf(nil, `{"v":%d,"command_reports_applied":0}`, contract.Version)
	return &http.Response{
		Status: "202 Accepted", StatusCode: http.StatusAccepted,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(answer)),
		ContentLength: int64(len(answer)),
		Request:       req,
	}, nil
}

// passBatch sends a batch, twice if dup, then the batch held back, if any.
// The answer the agent gets is the last send's of this batch.
func (t *chaosTransport) passBatch(req *http.Request, dup bool) (*http.Response, error) {
	t.mu.Lock()
	held := t.held
	t.held = nil
	t.mu.Unlock()
	if held == nil && !dup {
		return t.base.RoundTrip(req)
	}
	body, err := readBody(req)
	if err != nil {
		return nil, fmt.Errorf("chaos: read batch: %w", err)
	}
	ctx := req.Context()
	// send sends a copy of like, with body, under ctx.
	send := func(ctx context.Context, like *http.Request, body []byte) (*http.Response, error) {
		r := like.Clone(ctx)
		r.Body, r.ContentLength, r.GetBody = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
		resp, rerr := t.base.RoundTrip(r)
		if rerr != nil {
			return nil, rerr
		}
		// Read the answer now: the held batch goes before it is returned.
		answer, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(answer))
		return resp, rerr
	}
	if dup {
		if first, ferr := send(ctx, req, body); ferr == nil {
			_ = first.Body.Close()
		}
	}
	resp, err := send(ctx, req, body)
	// The agent was told the held batch was taken, so the layer reorders it
	// but never loses it: it goes once a later batch is taken, and stays
	// held while the server cannot take it either.
	if held != nil && taken(resp, err) {
		hresp, herr := send(ctx, held.req, held.body)
		if herr == nil {
			_ = hresp.Body.Close()
		}
		if retryable(hresp, herr) {
			t.keep(held)
		} else {
			t.mu.Lock()
			t.event(ChaosEvent{Kind: sendBatch.String(), Fault: FaultRelease})
			t.mu.Unlock()
		}
	} else if held != nil {
		t.keep(held)
	}
	if err != nil {
		return nil, err
	}
	resp.Request = req
	return resp, nil
}

// keep holds b again, unless another batch is held by now.
func (t *chaosTransport) keep(b *heldBatch) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.held == nil {
		t.held = b
	}
}

// taken reports whether the server took a batch (2xx).
func taken(resp *http.Response, err error) bool { return err == nil && resp.StatusCode/100 == 2 }

// retryable reports whether a batch's send failed in a way the agent's
// shipper would resend: anything but a 2xx, 400 (malformed) or 413 (too
// large).
func retryable(resp *http.Response, err error) bool {
	if err != nil {
		return true
	}
	s := resp.StatusCode
	return s/100 != 2 && s != http.StatusBadRequest && s != http.StatusRequestEntityTooLarge
}

// delayed sends a command poll and, if its answer brings commands, hands it
// to the agent delay later: the commands are collected late. The delay stops
// short of the poll's deadline, so the agent gets the answer rather than
// giving up on it; an answer without commands goes at once, as delaying it
// would only delay the next poll.
func (t *chaosTransport) delayed(req *http.Request, delay time.Duration) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(answer))
	var list contract.CommandList
	if json.Unmarshal(answer, &list) != nil || len(list.Commands) == 0 {
		return resp, nil
	}
	if deadline, ok := req.Context().Deadline(); ok {
		// Context deadlines run on the wall clock.
		delay = min(delay, time.Until(deadline)-chaosPollDeadlineMargin)
	}
	if delay <= 0 {
		return resp, nil
	}
	t.mu.Lock()
	t.counters.Delayed++
	t.mu.Unlock()
	timer := t.clock.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C():
		return resp, nil
	}
}
