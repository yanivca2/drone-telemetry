package shard

import (
	"fmt"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

// presenceShards starts one worker on a fake clock at t0 with OFFLINE_AFTER
// 10 s and the 1 s sweep, and waits until its tickers run.
func presenceShards(t *testing.T, rec *recorder, known ...KnownDrone) (*Shards, *testutil.FakeClock) {
	t.Helper()
	clk := testutil.NewFakeClock(t0)
	s := New(Config{Count: 1, Inbox: 16, StaleAfter: 30 * time.Second, RowInterval: time.Hour, OfflineAfter: 10 * time.Second,
		Known: known, Sink: rec, Publisher: rec, Clock: clk})
	t.Cleanup(func() { _ = s.Close(t.Context()) })
	clk.WaitForWaiters(t, 2, 5*time.Second)
	return s, clk
}

// statusRows returns the drone rows that carry a presence flip.
func statusRows(rec *recorder) []string {
	var out []string
	for _, r := range rec.droneRows() {
		if r.Status != "" {
			out = append(out, rowSummary(r))
		}
	}
	return out
}

// flips returns the presence changes the published deltas show, as
// "drone STATUS seen": a drone's first delta, and each one whose status
// differs from that drone's previous delta.
func flips(rec *recorder) []string {
	_, _, published := rec.snapshot()
	var out []string
	last := map[string]fleet.Presence{}
	for _, e := range eventsOf[DroneDelta](published) {
		if prev, ok := last[e.DroneID]; ok && prev == e.Status {
			continue
		}
		last[e.DroneID] = e.Status
		seen := "never"
		if e.LastSeenAt != nil {
			seen = e.LastSeenAt.Format("15:04:05")
		}
		out = append(out, fmt.Sprintf("%s %s %s", e.DroneID, e.Status, seen))
	}
	return out
}

func waitFor(t *testing.T, what string, got func() []string, want ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for fmt.Sprint(got()) != fmt.Sprint(want) {
		if time.Now().After(deadline) {
			t.Fatalf("%s =\n%q\nwant\n%q", what, got(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func presenceOf(t *testing.T, s *Shards, id string) fleet.Presence {
	t.Helper()
	v, ok := s.View(id)
	if !ok {
		t.Fatalf("no view of %s", id)
	}
	return v.Presence
}

// advance moves the clock on one sweep at a time.
func advance(clk *testutil.FakeClock, d time.Duration) {
	for range int(d / time.Second) {
		clk.Advance(time.Second)
	}
}

// The "Done when" checks: Offline after OFFLINE_AFTER of silence by server
// receive time, stored and published once; then Online again from a batch
// that is all backlog.
func TestPresenceOfflineThenOnlineFromBacklog(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := presenceShards(t, rec)

	// The drone's own clock is an hour behind: presence ignores it.
	route(t, s, batchOf("drn-0001", bootA, 0, nil, []item{{0, -time.Hour}}))
	drain(t, s, 1)
	waitFor(t, "flips", func() []string { return flips(rec) }, "drn-0001 ONLINE 10:00:00")
	if got := presenceOf(t, s, "drn-0001"); got != fleet.Online {
		t.Fatalf("presence = %s, want ONLINE", got)
	}

	advance(clk, 9*time.Second) // 10:00:09: 9 s of silence
	if got := statusRows(rec); len(got) != 1 {
		t.Fatalf("status rows after 9 s = %v, want only the first ONLINE", got)
	}
	advance(clk, time.Second) // 10:00:10: OFFLINE_AFTER of silence
	waitFor(t, "status rows", func() []string { return statusRows(rec) },
		"drn-0001 create(52.3,1.0.0) firmware=1.0.0 latest=a/0 status=ONLINE seen=10:00:00",
		"drn-0001 status=OFFLINE seen=10:00:00")
	waitFor(t, "flips", func() []string { return flips(rec) }, "drn-0001 ONLINE 10:00:00", "drn-0001 OFFLINE 10:00:00")
	if got := presenceOf(t, s, "drn-0001"); got != fleet.Offline {
		t.Fatalf("presence = %s, want OFFLINE", got)
	}

	// More sweeps change nothing.
	advance(clk, 5*time.Second)

	// 10:00:15: the drone is back with its backlog. Every frame is stale.
	route(t, s, batchOf("drn-0001", bootA, 1, []item{{0, -50 * time.Second}}, []item{{1, -50 * time.Second}, {2, -45 * time.Second}}))
	drain(t, s, 2)
	waitFor(t, "flips", func() []string { return flips(rec) },
		"drn-0001 ONLINE 10:00:00", "drn-0001 OFFLINE 10:00:00", "drn-0001 ONLINE 10:00:15")
	if got := statusRows(rec); got[len(got)-1] != "drn-0001 status=ONLINE seen=10:00:15" {
		t.Fatalf("status rows = %v, want ONLINE at 10:00:15 last", got)
	}
	if st := s.Stats(); st.Telemetry[ResultStale] != 3 { // the first frame, an hour old, and the backlog
		t.Fatalf("stats = %+v, want the backlog frames stale", st)
	}

	// Batches while Online flip nothing.
	clk.Advance(time.Second)
	route(t, s, batchOf("drn-0001", bootA, 2, nil, []item{{3, 16 * time.Second}}))
	drain(t, s, 3)
	if got := flips(rec); len(got) != 3 {
		t.Fatalf("flips = %v, want no new one while online", got)
	}
}

// A drone that stays Online still has its last receive time stored: with
// each latest-state write, and at shutdown, so a restart finds it fresh.
func TestPresenceLastSeenRidesOnLatestStateWrites(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := presenceShards(t, rec)
	for i := range int64(3) {
		route(t, s, batchOf("drn-0001", bootA, i, nil, []item{{i, time.Duration(i) * time.Second}}))
		drain(t, s, i+1)
		clk.Advance(time.Second)
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := rec.droneRows()
	last := rows[len(rows)-1]
	if last.Latest == nil || last.Latest.Seq != 2 || !last.LastSeenAt.Equal(t0.Add(2*time.Second)) {
		t.Fatalf("last row = %+v, want frame 2 with last seen 10:00:02", last)
	}
}

// A drone resending a batch it already had accepted is reachable too.
func TestPresenceARepeatedBatchBringsADroneBack(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := presenceShards(t, rec)
	b := batchOf("drn-0001", bootA, 0, nil, []item{{0, 0}})
	route(t, s, b)
	drain(t, s, 1)
	advance(clk, 10*time.Second)
	waitFor(t, "flips", func() []string { return flips(rec) }, "drn-0001 ONLINE 10:00:00", "drn-0001 OFFLINE 10:00:00")

	route(t, s, b)
	drain(t, s, 2)
	if st := s.Stats(); st.DuplicateBatches != 1 {
		t.Fatalf("stats = %+v, want the repeat skipped", st)
	}
	waitFor(t, "flips", func() []string { return flips(rec) },
		"drn-0001 ONLINE 10:00:00", "drn-0001 OFFLINE 10:00:00", "drn-0001 ONLINE 10:00:10")
	if got := presenceOf(t, s, "drn-0001"); got != fleet.Online {
		t.Fatalf("presence = %s, want ONLINE", got)
	}
}

// The "Done when" check for a restart: drones from the database start
// UNKNOWN with their stored state. One that reports turns Online; one that
// stays silent turns Offline OFFLINE_AFTER after the start, never at once.
func TestPresenceRestartStartsUnknown(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	stored := &fleet.Frame{BootID: bootA, TelemetryFrame: contract.TelemetryFrame{Seq: 40, Timestamp: contract.NewTimestamp(t0.Add(-time.Hour)), BatteryPct: 61}}
	s, clk := presenceShards(t, rec,
		KnownDrone{DroneID: "drn-0001", FirmwareVer: "1.0.0", LastSeenAt: t0.Add(-time.Hour), Latest: stored},
		KnownDrone{DroneID: "drn-0002", FirmwareVer: "1.0.0"}, // seeded, never seen
	)

	for _, id := range []string{"drn-0001", "drn-0002"} {
		if got := presenceOf(t, s, id); got != fleet.Unknown {
			t.Fatalf("%s presence = %s, want UNKNOWN", id, got)
		}
	}
	if v, _ := s.View("drn-0001"); v.Latest == nil || v.Latest.BatteryPct != 61 || !v.LastSeenAt.Equal(t0.Add(-time.Hour)) {
		t.Fatalf("restored view = %+v", v)
	}
	advance(clk, 9*time.Second)
	if got := statusRows(rec); len(got) != 0 {
		t.Fatalf("status rows 9 s after the start = %v, want none", got)
	}

	// drn-0001 reports at 10:00:09: a late frame of its stored boot is
	// history, the next one current. Its row exists, so it is not created.
	route(t, s, batchOf("drn-0001", bootA, 7, nil, []item{{39, 0}, {41, 8 * time.Second}}))
	drain(t, s, 1)
	advance(clk, time.Second) // 10:00:10
	waitFor(t, "status rows", func() []string { return statusRows(rec) },
		"drn-0001 latest=a/41 status=ONLINE seen=10:00:09",
		"drn-0002 status=OFFLINE")
	waitFor(t, "flips", func() []string { return flips(rec) }, "drn-0001 ONLINE 10:00:09", "drn-0002 OFFLINE never")
	if st := s.Stats(); st.Telemetry[ResultHistory] != 1 || st.Telemetry[ResultCurrent] != 1 {
		t.Fatalf("stats = %+v, want frame 39 history and 41 current", st)
	}
	if got := presenceOf(t, s, "drn-0001"); got != fleet.Online {
		t.Fatalf("drn-0001 presence = %s, want ONLINE", got)
	}
}

// A drone known as Offline (a seeded Offline drone, on the start that wrote
// the seed) is Offline from the start, counted as such, and needs no sweep;
// its first batch brings it back Online.
func TestPresenceKnownOfflineDroneStartsOffline(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := presenceShards(t, rec, KnownDrone{DroneID: "drn-9001", FirmwareVer: "0.1.0", LastSeenAt: t0.Add(-90 * time.Minute), Offline: true})
	if got := presenceOf(t, s, "drn-9001"); got != fleet.Offline {
		t.Fatalf("presence = %s, want OFFLINE", got)
	}
	if sum := s.Summary(); sum.Offline != 1 || sum.Unknown != 0 {
		t.Fatalf("summary = %+v", sum)
	}
	advance(clk, 11*time.Second)
	if got := statusRows(rec); len(got) != 0 {
		t.Fatalf("status rows = %v, want none: it was Offline all along", got)
	}
	route(t, s, batchOf("drn-9001", bootA, 0, nil, []item{{0, 11 * time.Second}}))
	drain(t, s, 1)
	waitFor(t, "status rows", func() []string { return statusRows(rec) }, "drn-9001 firmware=1.0.0 latest=a/0 status=ONLINE seen=10:00:11")
}

// A known drone keeps the boots it had left (E11.4): a late batch of one,
// stamped after the restored latest frame, is stored as history and moves
// nothing; the drone's next write carries the old boots on.
func TestKnownDronesKeepTheBootsTheyLeft(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	latest := &fleet.Frame{BootID: bootB, TelemetryFrame: contract.TelemetryFrame{Seq: 7, Timestamp: contract.NewTimestamp(t0.Add(-time.Second))}}
	s, _ := presenceShards(t, rec, KnownDrone{DroneID: "drn-0001", LastSeenAt: t0.Add(-time.Second), Latest: latest, OldBoots: []string{bootA}})
	late := batchOf("drn-0001", bootA, 9, nil, []item{{50, 0}}) // at t0: after the restored latest
	route(t, s, late)
	drain(t, s, 1)
	v, _ := s.View("drn-0001")
	if v.Latest.BootID != bootB || v.Latest.Seq != 7 {
		t.Fatalf("latest = %s/%d, want the restored frame", v.Latest.BootID[:1], v.Latest.Seq)
	}
	_, _, published := rec.snapshot()
	if frames := eventsOf[FrameEvent](published); len(frames) != 1 || frames[0].Class != "history" {
		t.Fatalf("published frames %+v, want one history frame", frames)
	}
	route(t, s, batchOf("drn-0001", bootB, 10, nil, []item{{8, time.Second}}))
	drain(t, s, 2)
	if err := s.Close(t.Context()); err != nil { // writes what is left
		t.Fatal(err)
	}
	rows := rec.droneRows()
	if last := rows[len(rows)-1]; last.Latest == nil || last.Latest.Seq != 8 || fmt.Sprint(last.OldBoots) != "["+bootA+"]" {
		t.Fatalf("last row = %+v, want boot B's frame 8 with boot A as old", last)
	}
}
