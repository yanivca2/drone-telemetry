package clock

import (
	"testing"
	"time"
)

func TestRealClock(t *testing.T) {
	c := Real()
	start := c.Now()
	if c.Since(start) < 0 {
		t.Fatal("Since went backwards")
	}

	<-c.After(time.Millisecond)

	timer := c.NewTimer(time.Hour)
	if !timer.Reset(time.Millisecond) {
		t.Fatal("Reset on an active timer reported it inactive")
	}
	<-timer.C()
	if timer.Stop() {
		t.Fatal("Stop on a fired timer reported it active")
	}

	ticker := c.NewTicker(time.Hour)
	ticker.Reset(time.Millisecond)
	<-ticker.C()
	ticker.Stop()
}
