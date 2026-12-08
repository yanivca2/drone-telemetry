package testutil

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

var epoch = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func received(ch <-chan time.Time) (time.Time, bool) {
	select {
	case v := <-ch:
		return v, true
	default:
		return time.Time{}, false
	}
}

func TestFakeClockNowAndSince(t *testing.T) {
	c := NewFakeClock(epoch)
	c.Advance(90 * time.Second)
	if got := c.Now(); !got.Equal(epoch.Add(90 * time.Second)) {
		t.Fatalf("Now = %v, want epoch+90s", got)
	}
	if got := c.Since(epoch); got != 90*time.Second {
		t.Fatalf("Since = %v, want 90s", got)
	}
}

func TestFakeTimerFiresOnceAtDeadline(t *testing.T) {
	c := NewFakeClock(epoch)
	timer := c.NewTimer(10 * time.Second)

	c.Advance(9 * time.Second)
	if _, ok := received(timer.C()); ok {
		t.Fatal("timer fired before its deadline")
	}
	c.Advance(5 * time.Second)
	got, ok := received(timer.C())
	if !ok || !got.Equal(epoch.Add(10*time.Second)) {
		t.Fatalf("timer delivered %v, %v; want epoch+10s, true", got, ok)
	}
	if c.Waiters() != 0 {
		t.Fatal("fired timer is still waiting")
	}
	c.Advance(time.Hour)
	if _, ok := received(timer.C()); ok {
		t.Fatal("timer fired twice")
	}
}

func TestFakeAfterAndZeroTimer(t *testing.T) {
	c := NewFakeClock(epoch)
	after := c.After(time.Second)
	c.Advance(time.Second)
	if _, ok := received(after); !ok {
		t.Fatal("After did not fire")
	}
	if _, ok := received(c.NewTimer(0).C()); !ok {
		t.Fatal("a zero-duration timer did not fire immediately")
	}
}

func TestFakeTimerStopAndReset(t *testing.T) {
	c := NewFakeClock(epoch)
	timer := c.NewTimer(time.Second)
	if !timer.Stop() {
		t.Fatal("Stop on an active timer returned false")
	}
	if timer.Stop() {
		t.Fatal("second Stop returned true")
	}
	c.Advance(time.Hour)
	if _, ok := received(timer.C()); ok {
		t.Fatal("stopped timer fired")
	}

	if timer.Reset(time.Minute) {
		t.Fatal("Reset on a stopped timer returned true")
	}
	if !timer.Reset(2 * time.Minute) {
		t.Fatal("Reset on an active timer returned false")
	}
	c.Advance(time.Minute)
	if _, ok := received(timer.C()); ok {
		t.Fatal("timer fired at its old deadline after Reset")
	}
	c.Advance(time.Minute)
	if _, ok := received(timer.C()); !ok {
		t.Fatal("timer did not fire at its new deadline")
	}

	// As with time.Timer since Go 1.23, Stop on a fired but unread timer
	// discards the value and reports the timer as pending, so the idiom
	// `if !t.Stop() { <-t.C() }` never blocks.
	timer.Reset(time.Second)
	c.Advance(time.Second)
	if !timer.Stop() {
		t.Fatal("Stop on a fired, unread timer returned false")
	}
	if _, ok := received(timer.C()); ok {
		t.Fatal("Stop left a stale value in the channel")
	}
	timer.Reset(time.Second)
	c.Advance(time.Second)
	if !timer.Reset(time.Second) {
		t.Fatal("Reset on a fired, unread timer returned false")
	}
	if _, ok := received(timer.C()); ok {
		t.Fatal("Reset left a stale value in the channel")
	}
	timer.Stop()

	// Reset to zero fires at once and leaves nothing waiting.
	timer.Reset(time.Hour)
	timer.Reset(0)
	if _, ok := received(timer.C()); !ok || c.Waiters() != 0 {
		t.Fatalf("Reset(0): fired=%v waiters=%d, want true and 0", ok, c.Waiters())
	}
}

func TestFakeTickerTicksAndDropsWhenFull(t *testing.T) {
	c := NewFakeClock(epoch)
	ticker := c.NewTicker(time.Second)

	c.Advance(time.Second)
	if got, ok := received(ticker.C()); !ok || !got.Equal(epoch.Add(time.Second)) {
		t.Fatalf("first tick = %v, %v", got, ok)
	}

	c.Advance(3 * time.Second) // three ticks due, only one fits in the channel
	if got, ok := received(ticker.C()); !ok || !got.Equal(epoch.Add(2*time.Second)) {
		t.Fatalf("tick after a burst = %v, %v; want the first due tick, epoch+2s", got, ok)
	}
	if _, ok := received(ticker.C()); ok {
		t.Fatal("ticker kept more than one tick")
	}

	ticker.Reset(10 * time.Second)
	c.Advance(9 * time.Second)
	if _, ok := received(ticker.C()); ok {
		t.Fatal("ticker kept its old period after Reset")
	}
	c.Advance(time.Second)
	if _, ok := received(ticker.C()); !ok {
		t.Fatal("ticker did not tick at its new period")
	}

	ticker.Stop()
	c.Advance(time.Minute)
	if _, ok := received(ticker.C()); ok || c.Waiters() != 0 {
		t.Fatal("stopped ticker still ticks or waits")
	}
}

func TestFakeTickerRejectsNonPositiveInterval(t *testing.T) {
	c := NewFakeClock(epoch)
	for name, f := range map[string]func(){
		"NewTicker": func() { c.NewTicker(0) },
		"Reset":     func() { c.NewTicker(time.Second).Reset(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()
			f()
		})
	}
}

func TestFakeClockWaitForWaiters(t *testing.T) {
	c := NewFakeClock(epoch)
	go func() { <-c.After(time.Second) }()
	c.WaitForWaiters(t, 1, time.Second)
	c.Advance(time.Second)
}

// Property: however the time is advanced, after every step exactly the timers
// whose deadline has passed have fired, each once and at its own deadline.
func TestFakeClockFiresExactlyTheDueTimers(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c := NewFakeClock(epoch)
		delays := rapid.SliceOfN(rapid.Int64Range(1, 1000), 1, 20).Draw(t, "delays")

		timers := make([]<-chan time.Time, len(delays))
		deadlines := make([]time.Time, len(delays))
		for i, d := range delays {
			deadlines[i] = epoch.Add(time.Duration(d) * time.Millisecond)
			timers[i] = c.NewTimer(time.Duration(d) * time.Millisecond).C()
		}
		fired := make([]bool, len(delays))

		for c.Waiters() > 0 {
			c.Advance(time.Duration(rapid.Int64Range(0, 300).Draw(t, "step")) * time.Millisecond)
			now := c.Now()
			for i, ch := range timers {
				at, ok := received(ch)
				if ok {
					if fired[i] {
						t.Fatalf("timer %d fired twice", i)
					}
					if !at.Equal(deadlines[i]) {
						t.Fatalf("timer %d fired at %v, want %v", i, at, deadlines[i])
					}
					fired[i] = true
				}
				if due := !deadlines[i].After(now); fired[i] != due {
					t.Fatalf("at %v timer %d (deadline %v): fired=%v, want %v", now, i, deadlines[i], fired[i], due)
				}
			}
		}
	})
}

// Matches the real time.Timer, so the fake cannot drift from the semantics it imitates.
func TestRealTimerStopAfterUnreadFire(t *testing.T) {
	timer := time.NewTimer(time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if !timer.Stop() {
		t.Fatal("real Stop on a fired, unread timer returned false; update the fake to match")
	}
}

func TestFakeClockReactionSchedulesFromFiringTime(t *testing.T) {
	c := NewFakeClock(epoch)
	first := c.NewTimer(time.Second)
	second := make(chan time.Time, 1)
	done := make(chan struct{})
	go func() {
		<-first.C()
		// Started in reaction to the first firing, during the same Advance.
		second <- <-c.After(time.Second)
		close(done)
	}()

	// Advance in one-second steps, waiting for the reaction before the next.
	c.Advance(time.Second)
	c.WaitForWaiters(t, 1, time.Second)
	c.Advance(time.Second)
	<-done
	if got := <-second; !got.Equal(epoch.Add(2 * time.Second)) {
		t.Fatalf("reaction timer fired at %v, want epoch+2s", got)
	}
}
