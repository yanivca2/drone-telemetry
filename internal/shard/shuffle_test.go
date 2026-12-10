package shard

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

// shuffleNow is the shards' clock in the property test: just after the
// last frame, and every frame within shuffleStale of it, so every frame
// that becomes the latest is Current and goes to the alert engine.
var shuffleNow = t0.Add(4 * time.Minute)

const shuffleStale = 10 * time.Minute

// deliver routes batches, in order, to fresh shards with the alert rules
// whose drones remember dedupKeys keys per stream, and returns the drone's
// final view and what was stored, alert changes included.
func deliver(t *rapid.T, batches []*contract.DecodedBatch, dedupKeys int) (*fleet.DroneView, *recorder) {
	rec := &recorder{}
	s := New(Config{Count: 2, Inbox: len(batches), StaleAfter: shuffleStale, DedupKeys: dedupKeys, Sink: rec, Publisher: rec,
		Rules: testRules, NewAlertID: seqIDs(), Clock: testutil.NewFakeClock(shuffleNow)})
	for _, b := range batches {
		if err := s.Route(b); err != nil {
			t.Fatalf("Route: %v", err)
		}
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	v, ok := s.View("drn-0001")
	if !ok {
		t.Fatal("no view")
	}
	return v, rec
}

// bootBatches cuts one boot's frames and logs into batches the way an agent
// sends them: consecutive items, batch_seq rising, drop totals rising.
func bootBatches(t *rapid.T, boot string, start time.Duration, frames, logs int, label string) []*contract.DecodedBatch {
	var out []*contract.DecodedBatch
	var debugDropped int64
	f, l := 0, 0
	for seq := int64(0); f < frames || l < logs; seq++ {
		var fs, ls []item
		for range rapid.IntRange(0, 6).Draw(t, label+"_frames_per_batch") {
			if f < frames {
				fs = append(fs, item{int64(f), start + time.Duration(f)*time.Second})
				f++
			}
		}
		for range rapid.IntRange(0, 6).Draw(t, label+"_logs_per_batch") {
			if l < logs {
				ls = append(ls, item{int64(l), start + time.Duration(l)*time.Second + time.Millisecond})
				l++
			}
		}
		b := batchOf("drn-0001", boot, seq, ls, fs)
		for i := range b.Telemetry {
			f := &b.Telemetry[i]
			// Distinct values, so a wrong latest frame shows; low for the
			// first 20 frames of a boot, safe from the 25th: low_battery
			// opens and resolves.
			f.BatteryPct = float64(f.Seq)
			// Around the motor_overheat and weak_signal thresholds, so
			// alerts open, update, hover in the hysteresis band and resolve.
			f.MotorTempC = rapid.SampledFrom([]float64{70, 83, 90, 95}).Draw(t, label+"_temp")
			f.SignalDBm = rapid.SampledFrom([]float64{-60, -98, -101, -105}).Draw(t, label+"_signal")
		}
		debugDropped += int64(rapid.IntRange(0, 3).Draw(t, label+"_dropped"))
		b.Dropped = map[string]int64{"DEBUG": debugDropped}
		out = append(out, b)
	}
	return out
}

// boots are the boot IDs the property test uses, in boot order.
var boots = []string{
	"aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002",
	"cccccccc-0000-4000-8000-000000000003", "dddddddd-0000-4000-8000-000000000004",
}

// asStored is what the database keeps of rows: each key once, since its
// unique key drops a repeat the shards no longer remember.
func asStored(rows []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(rows)))
}

// cleanBatches draws 1 to 4 boots, each starting a minute after the one
// before (a reboot keeps the clock going). Earlier boots may send only logs
// and drop totals; the last sends at least 26 frames, so low_battery opens
// and resolves. It returns the batches in order and the most frames or
// logs one boot sent.
func cleanBatches(t *rapid.T) (clean []*contract.DecodedBatch, n, distinct int) {
	n = rapid.IntRange(1, len(boots)).Draw(t, "boots")
	for i, boot := range boots[:n] {
		minFrames := 0
		if i == n-1 {
			minFrames = 26
		}
		frames := rapid.IntRange(minFrames, 40).Draw(t, "frames")
		logs := rapid.IntRange(0, 40).Draw(t, "logs")
		distinct = max(distinct, frames, logs)
		clean = append(clean, bootBatches(t, boot, time.Duration(i)*time.Minute, frames, logs, "boot")...)
	}
	return clean, n, distinct
}

// history is the alert changes as "event id rule status first/last/peak/count
// opened last-breach resolved acknowledged", versions left out.
func history(rec *recorder) []string {
	var out []string
	for _, c := range rec.alertChanges() {
		a := c.Alert
		out = append(out, fmt.Sprintf("%s %s %s %s %v/%v/%v/%d %v %v %v %v", c.Event, a.ID, a.Rule, a.Status,
			a.FirstValue, a.LastValue, a.PeakValue, a.BreachCount, a.OpenedAt, a.LastBreachAt, a.ResolvedAt, a.AcknowledgedAt))
	}
	return out
}

// The first property (central server design, "Testing"): resent batches
// (retries, the chaos layer's doubles), with the order otherwise kept,
// leave exactly the alert history of clean, in-order delivery, even when
// the shards' dedup memory is too small to hold every key: a repeated frame
// is a duplicate or history, and never moves an alert.
func TestResentDeliveryKeepsTheAlertHistory(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clean, _, _ := cleanBatches(t)
		var resent []*contract.DecodedBatch
		for i, b := range clean {
			resent = append(resent, b)
			// Resend an earlier batch: a retry, or a double.
			if rapid.Bool().Draw(t, "resend") {
				resent = append(resent, clean[rapid.IntRange(0, i).Draw(t, "which")])
			}
		}
		keys := rapid.IntRange(1, 64).Draw(t, "dedup_keys")
		_, wantRows := deliver(t, clean, DefaultDedupKeys)
		_, gotRows := deliver(t, resent, keys)
		want := history(wantRows)
		if !slices.ContainsFunc(want, func(h string) bool { return strings.HasPrefix(h, "opened ") }) ||
			!slices.ContainsFunc(want, func(h string) bool { return strings.HasPrefix(h, "resolved ") }) {
			t.Fatalf("the in-order history has no opened or no resolved alert: %v", want)
		}
		if got := history(gotRows); !slices.Equal(got, want) {
			t.Fatalf("alert history =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		// Each boot after the first is marked once (E11.2), however often
		// the server sees it.
		_, wantLogs, _ := wantRows.snapshot()
		_, gotLogs, _ := gotRows.snapshot()
		if got, want := markers(gotLogs), markers(wantLogs); !slices.Equal(got, want) {
			t.Fatalf("restart markers = %v, want %v", got, want)
		}
	})
}

// markers returns the restart markers among stored log rows, in order.
func markers(logs []string) []string {
	return slices.DeleteFunc(slices.Clone(logs), func(r string) bool { return !strings.HasSuffix(r, "/-1") })
}

// checkMarkers checks a delivery's restart markers, which depend on the
// order the boots' frames arrived in: no boot is marked twice, only a boot
// that sent frames and took over from an earlier boot is marked, and every
// takeover is (the boot of the current and stale frames streamed changed).
func checkMarkers(t *rapid.T, rec *recorder, framesOf map[string]bool) {
	_, logs, published := rec.snapshot()
	takeovers, latest := 0, ""
	for _, f := range eventsOf[FrameEvent](published) {
		if f.Class == "current" || f.Class == "stale" {
			if latest != "" && f.BootID != latest {
				takeovers++
			}
			latest = f.BootID
		}
	}
	if n := len(markers(logs)); n != takeovers {
		t.Fatalf("%d restart markers %v for %d takeovers", n, markers(logs), takeovers)
	}
	seen := map[string]bool{}
	for _, m := range markers(logs) {
		boot := strings.Split(m, "/")[1]
		if seen[boot] || boot == boots[0][:1] || !framesOf[boot] {
			t.Fatalf("restart markers %v: boot %s marked twice, or without taking over", markers(logs), boot)
		}
		seen[boot] = true
	}
}

// checkAlertInvariants checks what a shuffled delivery's alert history must
// keep, though late frames make it differ from in-order delivery: at most
// one open alert per rule at a time; every change backed by a frame that
// really breached (opened, updated) or cleared (resolved) the rule; and
// alerts moved only forward, frame by frame, never by an older frame.
func checkAlertInvariants(t *rapid.T, rec *recorder, frames map[time.Time]contract.TelemetryFrame) {
	open := map[string]string{} // rule → open alert ID
	var last time.Time
	for _, c := range rec.alertChanges() {
		a := c.Alert
		r := testRules[slices.IndexFunc(testRules, func(r alerts.Rule) bool { return r.ID == a.Rule })]
		at := a.LastBreachAt
		switch c.Event {
		case alerts.Opened:
			if id, ok := open[a.Rule]; ok {
				t.Fatalf("%s opened while %s is open", a.ID, id)
			}
			open[a.Rule] = a.ID
			at = a.OpenedAt
		case alerts.Resolved:
			delete(open, a.Rule)
			at = a.ResolvedAt
		}
		f, ok := frames[at]
		switch {
		case !ok:
			t.Fatalf("%s %s at %v: no such frame", c.Event, a.ID, at)
		case c.Event == alerts.Resolved && !r.Clear.Holds(r.Value(&f)):
			t.Fatalf("%s resolved by a frame that does not clear: %v", a.ID, r.Value(&f))
		case c.Event != alerts.Resolved && (!r.Breach.Holds(r.Value(&f)) || r.Value(&f) != a.LastValue):
			t.Fatalf("%s %s by a frame that does not breach at %v: %v", a.ID, c.Event, a.LastValue, r.Value(&f))
		case at.Before(last):
			t.Fatalf("%s %s by a frame older than the last change's", a.ID, c.Event)
		}
		last = at
	}
}

// The second property (central server design, "Testing"): a frame sequence
// that is shuffled, partly duplicated and split across reboots leaves the
// same drone state and the same stored rows as clean, in-order delivery,
// even when the shards' dedup memory is too small to hold every key. Its
// alert history may differ, since a frame that arrives after a newer one
// is history and skips the alert engine, but keeps the invariants.
func TestShuffledDeliveryMatchesInOrderDelivery(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clean, n, distinct := cleanBatches(t)
		frames := map[time.Time]contract.TelemetryFrame{}
		for _, b := range clean {
			for _, f := range b.Telemetry {
				frames[f.Timestamp.Time] = f
			}
		}

		// Resend some batches whole (retries, the chaos layer's doubles),
		// then deliver everything in a random order.
		shuffled := slices.Clone(clean)
		for _, b := range clean {
			if rapid.Bool().Draw(t, "resend") {
				shuffled = append(shuffled, b)
			}
		}
		perm := rapid.Permutation(shuffled).Draw(t, "order")
		// Small enough, at times, to forget keys a repeat still carries.
		keys := rapid.IntRange(1, 64).Draw(t, "dedup_keys")

		want, wantRows := deliver(t, clean, DefaultDedupKeys)
		got, gotRows := deliver(t, perm, keys)
		checkAlertInvariants(t, wantRows, frames)
		checkAlertInvariants(t, gotRows, frames)

		if want.Latest == nil || got.Latest == nil || *got.Latest != *want.Latest {
			t.Fatalf("latest frame = %+v, want %+v", got.Latest, want.Latest)
		}
		if want.Latest.BootID != boots[n-1] {
			t.Fatalf("in-order latest is from boot %s, want the last boot", want.Latest.BootID[:1])
		}
		if got.Dropped == nil || got.Dropped.BootID != want.Dropped.BootID || !maps.Equal(got.Dropped.Levels, want.Dropped.Levels) {
			t.Fatalf("drop totals = %+v, want %+v", got.Dropped, want.Dropped)
		}

		wantFrames, wantLogs, _ := wantRows.snapshot()
		gotFrames, gotLogs, _ := gotRows.snapshot()
		// The server's restart markers depend on which boot's frames came
		// first: checked on their own, and left out of the rows compared.
		framesOf := map[string]bool{}
		for _, b := range clean {
			if len(b.Telemetry) > 0 {
				framesOf[b.BootID[:1]] = true
			}
		}
		checkMarkers(t, wantRows, framesOf)
		checkMarkers(t, gotRows, framesOf)
		wantLogs = slices.DeleteFunc(wantLogs, func(r string) bool { return strings.HasSuffix(r, "/-1") })
		gotLogs = slices.DeleteFunc(gotLogs, func(r string) bool { return strings.HasSuffix(r, "/-1") })
		for name, rows := range map[string][2][]string{"frames": {gotFrames, wantFrames}, "logs": {gotLogs, wantLogs}} {
			if got, want := asStored(rows[0]), asStored(rows[1]); !slices.Equal(got, want) {
				t.Fatalf("stored %s = %v, want %v", name, got, want)
			}
			// A dedup memory that holds every key lets no repeat through.
			if keys >= n*distinct && len(rows[0]) != len(asStored(rows[0])) {
				t.Fatalf("%s repeated with %d keys remembered: %v", name, keys, rows[0])
			}
		}
	})
}

// The trade-off the shuffle property allows: a breach whose frames all
// arrive after a newer frame opens no alert. The frames are history: stored
// and charted, never applied.
func TestABreachSeenOnlyThroughLateFramesOpensNoAlert(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, _ := alertShards(t, rec)
	route(t, s, readings("drn-0001", bootA, 0, 10, reading{at: 10 * time.Second}))
	route(t, s, readings("drn-0001", bootA, 1, 1, reading{at: time.Second, temp: 95}, reading{at: 2 * time.Second, temp: 97}))
	drain(t, s, 2)
	if got := rec.alertChanges(); len(got) != 0 {
		t.Fatalf("late frames opened alerts: %v", alertLog(got))
	}
	frames, _, _ := rec.snapshot()
	if !slices.Equal(frames, []string{"drn-0001/a/10", "drn-0001/a/1", "drn-0001/a/2"}) {
		t.Fatalf("stored frames = %v", frames)
	}
	if v, _ := s.View("drn-0001"); v.Latest.Seq != 10 {
		t.Fatalf("latest = %d", v.Latest.Seq)
	}
}
