package testutil

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"drone-telemetry/internal/clock"
)

// FakeClock is a clock.Clock whose time moves only when the test calls Advance.
// Timers and tickers fire during Advance, in time order. Like real tickers,
// a ticker whose single-slot channel is full drops the tick.
//
// Advance does not wait for the code under test to react to a tick, so a
// single Advance across several ticker periods delivers between one tick and
// all of them, depending on scheduling. For deterministic tests, advance one
// deadline at a time and wait for the code to react (for example with
// WaitForWaiters, or by reading its output) before advancing again.
type FakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []*fakeWaiter
}

var _ clock.Clock = (*FakeClock)(nil)

// NewFakeClock returns a FakeClock that starts at start.
func NewFakeClock(start time.Time) *FakeClock {
	return &FakeClock{now: start}
}

// Now returns the fake current time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Since returns the fake time elapsed since t.
func (c *FakeClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

// After returns a channel that receives the fake time once d has passed.
func (c *FakeClock) After(d time.Duration) <-chan time.Time { return c.NewTimer(d).C() }

// NewTimer returns a timer that fires once d has passed.
func (c *FakeClock) NewTimer(d time.Duration) clock.Timer {
	w := &fakeWaiter{clock: c, ch: make(chan time.Time, 1)}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.schedule(w, d)
	return fakeTimer{w}
}

// NewTicker returns a ticker that fires every d. Like time.NewTicker, it panics if d <= 0.
func (c *FakeClock) NewTicker(d time.Duration) clock.Ticker {
	if d <= 0 {
		panic("testutil: non-positive interval for NewTicker")
	}
	w := &fakeWaiter{clock: c, ch: make(chan time.Time, 1), period: d}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.schedule(w, d)
	return fakeTicker{w}
}

// Advance moves the clock forward by d, firing every timer and ticker that
// falls due on the way, in time order. The clock is unlocked between firings,
// so code that reacts to a firing by starting a timer schedules it from the
// time of that firing, as it would in real time.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		w := c.nextDue(target)
		if w == nil {
			if target.After(c.now) {
				c.now = target
			}
			c.mu.Unlock()
			return
		}
		c.now = w.when
		select {
		case w.ch <- c.now:
		default: // A full channel drops the tick, as with time.Ticker.
		}
		if w.period > 0 {
			w.when = w.when.Add(w.period)
		} else {
			c.remove(w)
		}
		c.mu.Unlock()
		runtime.Gosched() // let a waiting receiver run before the next firing
	}
}

// Waiters returns how many timers and tickers are waiting to fire. A timer
// from After that the code no longer waits on still counts until it fires.
func (c *FakeClock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

// WaitForWaiters blocks until at least n timers or tickers are waiting, so a
// test can Advance only after the code under test has started waiting.
func (c *FakeClock) WaitForWaiters(t testing.TB, n int, timeout time.Duration) {
	t.Helper()
	Eventually(t, timeout, func() bool { return c.Waiters() >= n })
}

// schedule (re)arms w to fire d from now. The caller holds c.mu.
func (c *FakeClock) schedule(w *fakeWaiter, d time.Duration) {
	w.when = c.now.Add(d)
	if d <= 0 && w.period == 0 {
		c.remove(w)
		select {
		case w.ch <- c.now: // Fires immediately, like time.NewTimer(0).
		default:
		}
		return
	}
	if !c.contains(w) {
		c.waiters = append(c.waiters, w)
	}
}

// nextDue returns the earliest waiter due at or before target, or nil. The caller holds c.mu.
func (c *FakeClock) nextDue(target time.Time) *fakeWaiter {
	var next *fakeWaiter
	for _, w := range c.waiters {
		if !w.when.After(target) && (next == nil || w.when.Before(next.when)) {
			next = w
		}
	}
	return next
}

// remove drops w from the waiters and reports whether it was there. The caller holds c.mu.
func (c *FakeClock) remove(w *fakeWaiter) bool {
	for i, x := range c.waiters {
		if x == w {
			c.waiters = append(c.waiters[:i], c.waiters[i+1:]...)
			return true
		}
	}
	return false
}

func (c *FakeClock) contains(w *fakeWaiter) bool {
	for _, x := range c.waiters {
		if x == w {
			return true
		}
	}
	return false
}

type fakeWaiter struct {
	clock  *FakeClock
	when   time.Time
	period time.Duration // zero for one-shot timers
	ch     chan time.Time
}

// stop disarms w and empties its channel, matching time.Timer since Go 1.23:
// it reports true if the timer was pending, which includes having fired with
// the value still unread.
func (w *fakeWaiter) stop() bool {
	w.clock.mu.Lock()
	defer w.clock.mu.Unlock()
	drained := w.drain()
	removed := w.clock.remove(w)
	return drained || removed
}

// reset re-arms w to fire d from now, with the same return value as stop.
func (w *fakeWaiter) reset(d time.Duration) bool {
	w.clock.mu.Lock()
	defer w.clock.mu.Unlock()
	drained := w.drain()
	wasActive := w.clock.contains(w)
	if w.period > 0 {
		w.period = d
	}
	w.clock.schedule(w, d)
	return drained || wasActive
}

// drain empties w's channel and reports whether it held a value. The caller holds the clock's lock.
func (w *fakeWaiter) drain() bool {
	select {
	case <-w.ch:
		return true
	default:
		return false
	}
}

type fakeTimer struct{ w *fakeWaiter }

func (t fakeTimer) C() <-chan time.Time        { return t.w.ch }
func (t fakeTimer) Stop() bool                 { return t.w.stop() }
func (t fakeTimer) Reset(d time.Duration) bool { return t.w.reset(d) }

type fakeTicker struct{ w *fakeWaiter }

func (t fakeTicker) C() <-chan time.Time { return t.w.ch }
func (t fakeTicker) Stop()               { t.w.stop() }
func (t fakeTicker) Reset(d time.Duration) {
	if d <= 0 {
		panic("testutil: non-positive interval for Ticker.Reset")
	}
	t.w.reset(d)
}
