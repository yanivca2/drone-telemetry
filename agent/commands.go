package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"drone-telemetry/internal/contract"
)

// Command defaults (COMMAND_POLL_WAIT, COMMAND_DEDUP_IDS, COMMAND_DEDUP_TTL,
// COMMAND_OUTBOX_SIZE).
const (
	DefaultCommandPollWait = 25 * time.Second
	DefaultCommandDedupIDs = 1000
	DefaultCommandDedupTTL = 10 * time.Minute
	// DefaultCommandOutboxSize is COMMAND_OUTBOX_SIZE's default.
	DefaultCommandOutboxSize = 1000
)

// The commands an agent runs, and Set Reporting Interval's range. They are
// the command contract the server checks too, not settings.
const (
	cmdReturnToBase         = "RETURN_TO_BASE"
	cmdSetReportingInterval = "SET_REPORTING_INTERVAL"
	minIntervalMS           = 200
	maxIntervalMS           = 60_000
)

// Actuator carries out the commands that act on the drone itself; in the
// simulator it is the drone model.
type Actuator interface {
	// ReturnToBase switches the drone to RETURNING at now, when the command
	// runs, or says why it cannot.
	ReturnToBase(now time.Time) error
}

// errNoActuator fails a command that needs the drone when the agent has no
// way to reach it.
var errNoActuator = errors.New("no actuator on this drone")

// recentCommands remembers the commands the agent has run, with the reports
// it made, so a command delivered again runs only once: the last Size IDs,
// each for TTL. It is used from the poll loop alone.
type recentCommands struct {
	size  int
	ttl   time.Duration
	order []string // oldest first
	byID  map[string]recentCommand
}

type recentCommand struct {
	at     time.Time
	result contract.CommandReport // the final report
}

func newRecentCommands(size int, ttl time.Duration) *recentCommands {
	return &recentCommands{size: size, ttl: ttl, byID: make(map[string]recentCommand, size)}
}

// get returns the result of command id, if it ran within the TTL.
func (r *recentCommands) get(id string, now time.Time) (contract.CommandReport, bool) {
	r.expire(now)
	c, ok := r.byID[id]
	return c.result, ok
}

// add remembers a command's result, forgetting the oldest beyond Size.
func (r *recentCommands) add(id string, result contract.CommandReport, now time.Time) {
	r.expire(now)
	r.byID[id] = recentCommand{at: now, result: result}
	r.order = append(r.order, id)
	if len(r.order) > r.size {
		delete(r.byID, r.order[0])
		r.order = r.order[1:]
	}
}

// expire forgets commands run more than TTL ago.
func (r *recentCommands) expire(now time.Time) {
	n := 0
	for n < len(r.order) && now.Sub(r.byID[r.order[n]].at) > r.ttl {
		delete(r.byID, r.order[n])
		n++
	}
	r.order = r.order[n:]
}

// commandLoop holds a long-poll open for the drone's commands and runs each
// new one, until ctx is done. A failed poll is retried with backoff. When a
// poll brings only commands already run (their receipt has not reached the
// server yet, so they are still Pending there), the next waits with backoff
// too, so the agent does not spin on them.
func (a *Agent) commandLoop(ctx context.Context) {
	failures, repeats := 0, 0
	for ctx.Err() == nil {
		list, res, err := a.pollCommands(ctx)
		var wait time.Duration
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			if failures == 0 && res.status >= 400 && res.status < 500 {
				// The server refuses the poll itself (a wait it does not
				// allow, say): no command can arrive until that is fixed.
				a.log.Warn("command poll refused; retrying", "err", err)
			} else {
				a.log.Debug("command poll failed; retrying", "err", err, "attempt", failures+1)
			}
			wait, failures = a.backoff(failures), failures+1
			if res.hasRetryAfter {
				wait = min(max(wait, res.retryAfter), a.cfg.RetryBackoffMax)
			}
		default:
			failures = 0
			fresh := false
			for _, c := range list.Commands {
				fresh = a.handleCommand(ctx, c) || fresh
			}
			if len(list.Commands) > 0 && !fresh {
				wait, repeats = a.backoff(repeats), repeats+1
			} else {
				repeats = 0
			}
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-a.cfg.Clock.After(wait):
			}
		}
	}
}

// pollCommands asks the server for the drone's Pending commands, waiting up
// to CommandPollWait for one. On failure, res holds the server's status and
// Retry-After, if it answered.
func (a *Agent) pollCommands(ctx context.Context) (contract.CommandList, postResult, error) {
	var list contract.CommandList
	ctx, cancel := context.WithTimeout(ctx, a.cfg.CommandPollWait+a.cfg.RequestTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.pollURL, nil) // New checked the URL
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return list, postResult{err: err}, err
	}
	defer func() { _ = resp.Body.Close() }()
	res := postResult{status: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		res.retryAfter, res.hasRetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), a.cfg.Clock.Now())
		return list, res, fmt.Errorf("server answered %d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), bytes.TrimSpace(msg))
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return list, res, fmt.Errorf("command list: %w", err)
	}
	if list.V != contract.Version {
		return list, res, fmt.Errorf("command list v%d: want v%d", list.V, contract.Version)
	}
	return list, res, nil
}

// handleCommand runs a command once: a command it has run already gets its
// stored result reported again, and nothing else. A command past its
// expires_at is refused (failed: expired); the server decides Timed Out.
// Otherwise the agent reports received, runs it, and reports completed or
// failed. It returns whether the command was new.
func (a *Agent) handleCommand(ctx context.Context, c contract.Command) bool {
	now := a.cfg.Clock.Now()
	if result, ok := a.recent.get(c.CommandID, now); ok {
		a.log.Debug("command delivered again; resending its result", "command_id", c.CommandID)
		a.report(result)
		return false
	}
	var err error
	if !now.Before(c.ExpiresAt.Time) {
		err = errors.New("expired")
	} else {
		a.report(a.newReport(c.CommandID, contract.CommandReceived, ""))
		err = a.run(ctx, c)
	}
	result := a.newReport(c.CommandID, contract.CommandCompleted, "")
	if err != nil {
		result = a.newReport(c.CommandID, contract.CommandFailed, err.Error())
		a.agentLog(contract.LevelWarn, fmt.Sprintf("command %s %s failed: %v", c.Type, c.CommandID, err))
	} else {
		a.agentLog(contract.LevelInfo, fmt.Sprintf("command %s %s completed", c.Type, c.CommandID))
	}
	a.recent.add(c.CommandID, result, a.cfg.Clock.Now())
	a.report(result)
	return true
}

// run carries out a command.
func (a *Agent) run(ctx context.Context, c contract.Command) error {
	switch c.Type {
	case cmdReturnToBase:
		if a.cfg.Actuator == nil {
			return errNoActuator
		}
		return a.cfg.Actuator.ReturnToBase(a.cfg.Clock.Now())
	case cmdSetReportingInterval:
		if c.Params.IntervalMS == nil {
			return errors.New("interval_ms missing")
		}
		ms := *c.Params.IntervalMS
		if ms < minIntervalMS || ms > maxIntervalMS {
			return fmt.Errorf("interval_ms %d outside %d–%d", ms, minIntervalMS, maxIntervalMS)
		}
		// Completed once the telemetry ticker runs at the new interval.
		select {
		case a.intervals <- time.Duration(ms) * time.Millisecond:
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	default:
		return fmt.Errorf("unknown command type %q", c.Type)
	}
}

func (a *Agent) newReport(id, state, detail string) contract.CommandReport {
	return contract.CommandReport{CommandID: id, State: state, Timestamp: contract.NewTimestamp(a.cfg.Clock.Now()), Detail: detail}
}

// outbox holds the reports the server has not confirmed yet, oldest first,
// at most size of them (edge layer design, "Report outbox"). Each is posted
// directly and also rides in every data batch; it leaves once either route
// is confirmed. A report already waiting is not queued twice.
type outbox struct {
	mu      sync.Mutex
	size    int
	pending []contract.CommandReport
	dropped int64
	notify  chan struct{} // one slot: something was queued
	// onPush, if set, is called after a report is queued: it wakes the
	// shipper, so the report rides in a batch even if nothing else waits.
	onPush func()
}

func newOutbox(size int) *outbox { return &outbox{size: size, notify: make(chan struct{}, 1)} }

// waiting reports whether any report is unconfirmed.
func (o *outbox) waiting() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.pending) > 0
}

// sameReport tells whether two reports are the same step of the same
// command.
func sameReport(a, b contract.CommandReport) bool {
	return a.CommandID == b.CommandID && a.State == b.State
}

func (o *outbox) push(r contract.CommandReport) {
	o.mu.Lock()
	if !slices.ContainsFunc(o.pending, func(p contract.CommandReport) bool { return sameReport(p, r) }) {
		o.pending = append(o.pending, r)
		if len(o.pending) > o.size {
			o.pending = slices.Delete(o.pending, o.evictee(), o.evictee()+1)
			o.dropped++
		}
	}
	o.mu.Unlock()
	select {
	case o.notify <- struct{}{}:
	default:
	}
	if o.onPush != nil {
		o.onPush()
	}
}

// evictee is the report that gives way when the outbox is full: the oldest
// receipt whose command's result is also waiting (the result says more:
// the server takes it from Pending too), else the oldest report. The
// caller holds mu.
func (o *outbox) evictee() int {
	for i, r := range o.pending {
		if r.State == contract.CommandReceived && slices.ContainsFunc(o.pending[i+1:], func(p contract.CommandReport) bool {
			return p.CommandID == r.CommandID
		}) {
			return i
		}
	}
	return 0
}

// head returns the oldest report waiting, if any.
func (o *outbox) head() (contract.CommandReport, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.pending) == 0 {
		return contract.CommandReport{}, false
	}
	return o.pending[0], true
}

// confirm takes reports out: the server has them.
func (o *outbox) confirm(done ...contract.CommandReport) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pending = slices.DeleteFunc(o.pending, func(p contract.CommandReport) bool {
		return slices.ContainsFunc(done, func(d contract.CommandReport) bool { return sameReport(p, d) })
	})
}

// forBatch returns the oldest reports waiting whose JSON fits in budget
// bytes, to ride in a batch; they stay in the outbox until confirmed.
func (o *outbox) forBatch(budget int) []contract.CommandReport {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []contract.CommandReport
	for _, r := range o.pending {
		raw, _ := json.Marshal(r) //nolint:errchkjson // plain values
		if budget -= len(raw) + 1; budget < 0 {
			break
		}
		out = append(out, r)
	}
	return out
}

// droppedCount returns how many reports the outbox has let go
// unconfirmed, because it was full.
func (o *outbox) droppedCount() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.dropped
}

// report puts a report in the outbox, for the reporter to post and the
// shipper to repeat in batches.
func (a *Agent) report(r contract.CommandReport) { a.outbox.push(r) }

// reportLoop posts the outbox's reports directly, oldest first, each until
// the server settles it: 200 (applied, a repeat, or late), or 400, 404 and
// 413, which no retry can change. Anything else is retried with backoff;
// meanwhile a batch that carried the report may confirm it. It runs until
// ctx is done.
func (a *Agent) reportLoop(ctx context.Context) {
	attempt := 0
	for {
		r, ok := a.outbox.head()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-a.outbox.notify:
				continue
			}
		}
		res := a.postReport(ctx, r)
		switch {
		case res.err == nil && res.status == http.StatusOK:
			a.outbox.confirm(r)
			attempt = 0
			continue
		case res.err == nil && (res.status == http.StatusBadRequest || res.status == http.StatusNotFound ||
			res.status == http.StatusRequestEntityTooLarge):
			a.log.Warn("command report refused; dropping it", "command_id", r.CommandID, "state", r.State, "status", res.status)
			a.outbox.confirm(r)
			attempt = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		wait := a.backoff(attempt)
		if res.hasRetryAfter {
			wait = min(max(wait, res.retryAfter), a.cfg.RetryBackoffMax)
		}
		attempt++
		a.log.Debug("command report not taken; retrying", "command_id", r.CommandID, "result", res.String(), "wait", wait)
		select {
		case <-ctx.Done():
			return
		case <-a.cfg.Clock.After(wait):
		}
	}
}

// postReport posts one report directly to the server.
func (a *Agent) postReport(ctx context.Context, r contract.CommandReport) postResult {
	body, _ := json.Marshal(contract.CommandResult{V: contract.Version, CommandReport: r}) //nolint:errchkjson // plain values
	ctx, cancel := context.WithTimeout(ctx, a.cfg.RequestTimeout)
	defer cancel()
	target := a.commandsURL + "/" + url.PathEscape(r.CommandID) + "/result"
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body)) // New checked the URL
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return postResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	res := postResult{status: resp.StatusCode}
	res.retryAfter, res.hasRetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), a.cfg.Clock.Now())
	return res
}
