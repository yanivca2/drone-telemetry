package fleet

import (
	"testing"
	"time"
)

const offlineAfter = 10 * time.Second

func TestANewDroneIsUnknownUntilItsFirstBatch(t *testing.T) {
	d := NewDroneState("drn-0001", 8)
	if got := d.View().Presence; got != Unknown {
		t.Fatalf("presence = %s, want UNKNOWN", got)
	}
	d.AcceptBatch(bootA, 0, t0)
	if got := d.Presence(); got != Online {
		t.Fatalf("presence after a batch = %s, want ONLINE", got)
	}
}

// Silence is counted from the last batch, by the server's receive time: a
// drone goes Offline once offlineAfter has passed, not a moment before, and
// a sweep of an Offline drone changes nothing.
func TestSilenceMakesADroneOffline(t *testing.T) {
	d := NewDroneState("drn-0001", 8)
	d.AcceptBatch(bootA, 0, t0)
	for _, step := range []struct {
		after   time.Duration
		flipped bool
		want    Presence
	}{
		{time.Second, false, Online},
		{offlineAfter - time.Nanosecond, false, Online},
		{offlineAfter, true, Offline},
		{offlineAfter + time.Second, false, Offline},
	} {
		if got := d.Sweep(t0.Add(step.after), offlineAfter); got != step.flipped || d.Presence() != step.want {
			t.Fatalf("Sweep at +%v = %v (presence %s), want %v (%s)", step.after, got, d.Presence(), step.flipped, step.want)
		}
	}
	if v := d.View(); v.Presence != Offline || !v.LastSeenAt.Equal(t0) {
		t.Fatalf("view = %+v, want OFFLINE, last seen at t0", v)
	}
}

// The first batch after a silence brings the drone back, even a repeat of a
// batch accepted before, as a backlog resend can be.
func TestAnyBatchBringsAnOfflineDroneBack(t *testing.T) {
	for _, tc := range []struct {
		name     string
		batchSeq int64
	}{{"new batch", 1}, {"repeated batch", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewDroneState("drn-0001", 8)
			d.AcceptBatch(bootA, 0, t0)
			d.Sweep(t0.Add(time.Minute), offlineAfter)
			back := t0.Add(2 * time.Minute)
			d.AcceptBatch(bootA, tc.batchSeq, back)
			if d.Presence() != Online || !d.View().LastSeenAt.Equal(back) {
				t.Fatalf("after a batch: %+v, want ONLINE, last seen %v", d.View(), back)
			}
			// The silence starts over from the new batch.
			if d.Sweep(back.Add(offlineAfter-time.Second), offlineAfter) {
				t.Fatal("offline again before offlineAfter of new silence")
			}
		})
	}
}

// After a server restart a drone is Unknown with its stored state. It goes
// Offline offlineAfter after the restart, however long ago it was last seen,
// so a restart never makes the fleet look dead at once.
func TestARestoredDroneIsUnknownUntilItReportsOrTimesOut(t *testing.T) {
	latest := frame(bootA, 41, 0)
	start := t0.Add(time.Hour)
	d := RestoreDroneState("drn-0001", 8, Restored{Latest: latest, LastSeenAt: t0}, start)

	v := d.View()
	if v.Presence != Unknown || !v.LastSeenAt.Equal(t0) || v.Latest == nil || v.Latest.Seq != 41 {
		t.Fatalf("restored view = %+v", v)
	}
	if d.Sweep(start.Add(offlineAfter-time.Nanosecond), offlineAfter) {
		t.Fatal("offline before offlineAfter since the restart")
	}
	if !d.Sweep(start.Add(offlineAfter), offlineAfter) || d.Presence() != Offline {
		t.Fatalf("presence = %s, want OFFLINE offlineAfter after the restart", d.Presence())
	}

	// The ordering rules carry on from the stored frame.
	if c := d.classify(frame(bootA, 40, time.Second), t0.Add(time.Second), staleAfter); c != HistoryOnly {
		t.Fatalf("an older frame of the stored boot = %v, want history", c)
	}
	if c := d.classify(frame(bootA, 42, time.Second), t0.Add(time.Second), staleAfter); c != Current {
		t.Fatalf("the next frame of the stored boot = %v, want current", c)
	}
}

func TestARestoredDroneNeverSeenTimesOutFromTheRestart(t *testing.T) {
	d := RestoreDroneState("drn-0001", 8, Restored{}, t0)
	if v := d.View(); v.Latest != nil || !v.LastSeenAt.IsZero() || v.Presence != Unknown {
		t.Fatalf("restored view = %+v", v)
	}
	if d.Sweep(t0.Add(time.Second), offlineAfter) {
		t.Fatal("offline one second after the restart")
	}
	if !d.Sweep(t0.Add(offlineAfter), offlineAfter) {
		t.Fatal("not offline offlineAfter after the restart")
	}
}

// A drone that reported after the restart is judged by its batches alone.
func TestARestoredDroneThatReportsIsJudgedByItsBatches(t *testing.T) {
	d := RestoreDroneState("drn-0001", 8, Restored{LastSeenAt: t0}, t0.Add(time.Hour))
	d.AcceptBatch(bootA, 0, t0.Add(time.Hour+time.Second))
	if d.Sweep(t0.Add(time.Hour+offlineAfter), offlineAfter) {
		t.Fatal("offline less than offlineAfter after its batch")
	}
	if !d.Sweep(t0.Add(time.Hour+time.Second+offlineAfter), offlineAfter) {
		t.Fatal("not offline offlineAfter after its batch")
	}
}

// A drone restored Offline (a seeded Offline drone, on the start that wrote
// the seed) is Offline at once: the sweep has nothing to do, and its first
// batch brings it back Online.
func TestARestoredOfflineDroneStartsOffline(t *testing.T) {
	d := RestoreDroneState("drn-9001", 8, Restored{LastSeenAt: t0, Offline: true}, t0.Add(time.Hour))
	if v := d.View(); v.Presence != Offline || !v.LastSeenAt.Equal(t0) {
		t.Fatalf("restored view = %+v", v)
	}
	if d.Sweep(t0.Add(2*time.Hour), offlineAfter) {
		t.Fatal("the sweep changed an Offline drone")
	}
	d.AcceptBatch(bootA, 0, t0.Add(2*time.Hour))
	if d.Presence() != Online {
		t.Fatalf("presence %v after a batch", d.Presence())
	}
}
