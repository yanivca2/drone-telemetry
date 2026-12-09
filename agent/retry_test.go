package agent

import (
	"bytes"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
)

// startRetrying runs a shipper whose jitter is always half, so each backoff
// is half its ceiling: 125ms, 250ms, 500ms, ... with the default base.
func startRetrying(t *testing.T, mutate func(*Config)) *shipperRig {
	t.Helper()
	return startShipper(t, func(c *Config) {
		c.Jitter = func() float64 { return 0.5 }
		if mutate != nil {
			mutate(c)
		}
	})
}

// requests returns how many posts the server has seen.
func (r *shipperRig) requests() int { return len(r.server.bodies()) }

// expectResendAfter checks that the next post waits exactly wait on the fake
// clock: none before it, one at it.
func (r *shipperRig) expectResendAfter(t *testing.T, wait time.Duration) {
	t.Helper()
	before := r.requests()
	r.clock.WaitForWaiters(t, 2, 2*time.Second) // the telemetry ticker and the retry timer
	if wait > time.Millisecond {
		r.clock.Advance(wait - time.Millisecond)
		if r.clock.Waiters() != 2 || r.requests() != before {
			t.Fatalf("resent before %v", wait)
		}
	}
	r.clock.Advance(min(wait, time.Millisecond))
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() > before })
}

// Every answer but 2xx and a malformed-batch 4xx leads to a resend of the
// same bytes and batch_seq, after Retry-After or a jittered backoff that
// doubles per attempt; success resets the backoff.
func TestRetriesResendTheSameBatch(t *testing.T) {
	r := startRetrying(t, nil)
	r.server.script(
		reply{status: http.StatusTooManyRequests, retryAfter: "2"},
		reply{status: http.StatusServiceUnavailable},
		reply{status: http.StatusServiceUnavailable, retryAfter: "soon"}, // unreadable: back off instead
		reply{status: http.StatusBadGateway},
		reply{status: http.StatusAccepted},
	)
	r.log(contract.LevelError, "must arrive")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.expectResendAfter(t, 2*time.Second)        // 429: Retry-After
	r.expectResendAfter(t, 250*time.Millisecond) // 503, attempt 2: half of 500ms
	r.expectResendAfter(t, 500*time.Millisecond) // 503, attempt 3: half of 1s
	r.expectResendAfter(t, time.Second)          // 502, attempt 4: half of 2s
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.LogsSent() == 1 })

	bodies, batches := r.server.bodies(), r.server.received()
	for i := range bodies {
		if !bytes.Equal(bodies[i], bodies[0]) || batches[i].BatchSeq != 0 {
			t.Fatalf("attempt %d sent different bytes or batch_seq %d", i+1, batches[i].BatchSeq)
		}
	}
	if n, _ := r.agent.bufs.pending(); n != 0 {
		t.Fatalf("%d items still buffered after the 202", n)
	}

	// The next batch starts from the base again.
	r.server.script(reply{status: http.StatusServiceUnavailable}, reply{status: http.StatusAccepted})
	r.clock.Advance(2 * time.Second) // past BatchMaxWait, so the next log goes at once
	r.log(contract.LevelError, "next")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 6 })
	r.expectResendAfter(t, 125*time.Millisecond)
	if last := r.server.received()[6]; last.BatchSeq != 1 || last.Logs[0].Message != "next" {
		t.Fatalf("last batch = %+v", last)
	}
}

// New items wait in the rings while a batch is retried, and go out after it.
func TestItemsBufferWhileABatchIsRetried(t *testing.T) {
	r := startRetrying(t, func(c *Config) { c.BatchMaxItems = 1 })
	r.server.script(reply{status: http.StatusServiceUnavailable})
	r.log(contract.LevelError, "first")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.log(contract.LevelError, "second")
	r.expectResendAfter(t, 125*time.Millisecond)
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 3 })
	got := r.server.received()
	if got[1].Logs[0].Message != "first" || got[2].Logs[0].Message != "second" || got[2].BatchSeq != 1 {
		t.Fatalf("batches = %+v", got)
	}
}

func TestRetryAfterIsCappedAtTheMaximumBackoff(t *testing.T) {
	r := startRetrying(t, func(c *Config) { c.RetryBackoffMax = 5 * time.Second })
	r.server.script(reply{status: http.StatusServiceUnavailable, retryAfter: "3600"})
	r.log(contract.LevelError, "x")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.expectResendAfter(t, 5*time.Second)
}

// A post that times out is retried like a network error.
func TestATimedOutPostIsRetried(t *testing.T) {
	r := startRetrying(t, func(c *Config) { c.RequestTimeout = 50 * time.Millisecond })
	r.server.script(reply{status: http.StatusAccepted, delay: time.Second})
	r.log(contract.LevelError, "slow")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.expectResendAfter(t, 125*time.Millisecond)
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.LogsSent() == 1 })
}

// A malformed-batch 4xx drops the batch: its items are counted as dropped and
// a CRITICAL agent event says so; the drone moves on.
func TestARejectedBatchIsDroppedAndReported(t *testing.T) {
	r := startRetrying(t, func(c *Config) { c.BatchMaxItems = 1 })
	r.server.script(reply{status: http.StatusBadRequest})
	r.log(contract.LevelError, "bad")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 2 })
	report := r.server.received()[1]
	if l := report.Logs[0]; l.Level != contract.LevelCritical || l.Source != contract.SourceAgent ||
		l.Message != "batch 0 rejected by the server (400); 1 items dropped" {
		t.Fatalf("report = %+v", l)
	}
	if report.BatchSeq != 1 || report.Dropped[contract.LevelError] != 1 || len(report.Dropped) != 1 {
		t.Fatalf("report batch %d, dropped %v", report.BatchSeq, report.Dropped)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.LogsSent() == 1 })
	if r.agent.Dropped() != 1 {
		t.Fatalf("dropped %d", r.agent.Dropped())
	}
}

func TestARejectedFrameIsCountedAsDropped(t *testing.T) {
	b := newBuffers(4, 4, 4, 80)
	b.pushFrame(contract.TelemetryFrame{LogsDropped: 37})
	b.pushLog(contract.LogEntry{Level: contract.LevelWarn})
	tk := b.take(10, 1<<20)
	b.settle(tk, false)
	if b.droppedTotal() != 2 || b.droppedLogs()[contract.LevelWarn] != 1 || b.takeDroppedSinceFrame() != 37+1 {
		t.Fatalf("dropped %d, %v", b.droppedTotal(), b.droppedLogs())
	}
}

// Stopping the agent while it waits to retry ends Run at once, with the
// batch still buffered.
func TestStoppingDuringABackoffLeavesTheItemsBuffered(t *testing.T) {
	r := startRetrying(t, nil)
	r.server.script(reply{status: http.StatusServiceUnavailable})
	r.log(contract.LevelError, "x")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.clock.WaitForWaiters(t, 2, 2*time.Second)
	r.stop()
	if n, _ := r.agent.bufs.pending(); n != 1 {
		t.Fatalf("%d items pending; want the batch kept", n)
	}
}

func TestBackoffIsFullJitterUpToTheMaximum(t *testing.T) {
	a := &Agent{cfg: Config{RetryBackoffBase: 250 * time.Millisecond, RetryBackoffMax: 30 * time.Second}}
	for _, tc := range []struct {
		jitter  float64
		attempt int
		want    time.Duration
	}{
		{0, 0, 0},
		{0.5, 0, 125 * time.Millisecond},
		{0.5, 3, time.Second},
		{0.5, 7, 15 * time.Second},  // 250ms × 128 = 32s, capped at 30s
		{0.5, 70, 15 * time.Second}, // no overflow however many attempts
		{0.999, 63, time.Duration(0.999 * float64(30*time.Second))},
	} {
		a.cfg.Jitter = func() float64 { return tc.jitter }
		if got := a.backoff(tc.attempt); got != tc.want {
			t.Errorf("backoff(%d) with jitter %v = %v, want %v", tc.attempt, tc.jitter, got, tc.want)
		}
	}
	// A base whose doubling would wrap around stays at the maximum for every attempt.
	a.cfg.RetryBackoffBase, a.cfg.RetryBackoffMax = 3*time.Second, 5*time.Minute
	a.cfg.Jitter = func() float64 { return 1 }
	prev := time.Duration(0)
	for attempt := range 80 {
		got := a.backoff(attempt)
		if got < prev || got > 5*time.Minute {
			t.Fatalf("backoff(%d) = %v after %v", attempt, got, prev)
		}
		prev = got
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"":                              -1, // -1: no usable header
		"3":                             3 * time.Second,
		"0":                             0,
		"-1":                            -1,
		"soon":                          -1,
		"99999999999999999":             time.Duration(math.MaxInt64/int64(time.Second)) * time.Second,
		"Wed, 09 Dec 2026 12:00:10 GMT": 10 * time.Second,
		"Wed, 09 Dec 2026 11:00:00 GMT": 0, // in the past: retry now
	} {
		got, ok := parseRetryAfter(in, now)
		if ok != (want >= 0) || (ok && got != want) {
			t.Errorf("parseRetryAfter(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
}

func TestPostResultSaysWhatHappened(t *testing.T) {
	if got := (postResult{status: http.StatusServiceUnavailable}).String(); got != "server answered 503 Service Unavailable" {
		t.Errorf("status: %q", got)
	}
	if got := (postResult{err: errors.New("connection refused")}).String(); got != "connection refused" {
		t.Errorf("error: %q", got)
	}
}

// Retry-After never lowers the wait below the backoff: "0" or a past date
// still backs off, so a fleet cannot retry in a tight loop.
func TestARetryAfterOfZeroStillBacksOff(t *testing.T) {
	r := startRetrying(t, nil)
	r.server.script(reply{status: http.StatusServiceUnavailable, retryAfter: "0"})
	r.log(contract.LevelError, "x")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.expectResendAfter(t, 125*time.Millisecond)
}

// 408 is a timeout, retried like one; 413, like other 4xx, drops the batch.
func TestRequestTimeoutIsRetriedButTooLargeIsDropped(t *testing.T) {
	r := startRetrying(t, func(c *Config) { c.BatchMaxItems = 1 })
	r.server.script(reply{status: http.StatusRequestTimeout}, reply{status: http.StatusAccepted}, reply{status: http.StatusRequestEntityTooLarge})
	r.log(contract.LevelError, "retried")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	r.expectResendAfter(t, 125*time.Millisecond)
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.LogsSent() == 1 })
	r.log(contract.LevelError, "too large")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.Dropped() == 1 })
}

// With the server held and the high ring full and still overwriting, the
// overwrite report survives and is the first log of the next batch.
func TestTheOverwriteReportSurvivesAFullRing(t *testing.T) {
	r := startShipper(t, func(c *Config) { c.RingHigh, c.TelemetryInterval = 3, time.Second })
	r.server.hold()
	r.log(contract.LevelError, "in flight")
	r.server.waitHeld(t)
	for range 10 {
		r.log(contract.LevelError, "overwrites")
	}
	r.clock.Advance(time.Second) // a tick: a frame and the report
	testutil.Eventually(t, 2*time.Second, func() bool {
		return r.agent.Backlog().Levels[contract.LevelCritical].Logged == 1
	})
	for range 10 {
		r.log(contract.LevelError, "more overwrites")
	}
	if c := r.agent.Backlog().Levels[contract.LevelCritical]; c.Dropped != 0 {
		t.Fatalf("the report was dropped: %+v", c)
	}
	r.server.release()
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() >= 2 })
	first := r.server.received()[1].Logs[0]
	if first.Level != contract.LevelCritical || first.Source != contract.SourceAgent ||
		!strings.HasPrefix(first.Message, "high-priority buffer full: ") {
		t.Fatalf("first log of the next batch = %+v", first)
	}
	testutil.Eventually(t, 2*time.Second, func() bool {
		c := r.agent.Backlog().Levels[contract.LevelCritical]
		return c.Sent == c.Logged
	})
}

// Only 400 and 413 drop a batch; every other 4xx, like 408, 429 and 5xx, is
// resent with the same bytes.
func TestOtherClientErrorsAreRetried(t *testing.T) {
	r := startRetrying(t, nil)
	r.server.script(
		reply{status: http.StatusUnauthorized},
		reply{status: http.StatusNotFound},
		reply{status: http.StatusUnprocessableEntity},
		reply{status: http.StatusRequestTimeout},
		reply{status: http.StatusAccepted},
	)
	r.log(contract.LevelError, "kept")
	testutil.Eventually(t, 2*time.Second, func() bool { return r.requests() == 1 })
	for _, wait := range []time.Duration{125, 250, 500, 1000} { // half of 250ms doubling
		r.expectResendAfter(t, wait*time.Millisecond)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return r.agent.LogsSent() == 1 })
	bodies := r.server.bodies()
	for i := range bodies {
		if !bytes.Equal(bodies[i], bodies[0]) {
			t.Fatalf("attempt %d sent different bytes", i+1)
		}
	}
	if r.agent.Dropped() != 0 {
		t.Fatalf("dropped %d", r.agent.Dropped())
	}
}
