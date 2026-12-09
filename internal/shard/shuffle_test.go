package shard

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

// deliver routes batches, in order, to fresh shards whose drones remember
// dedupKeys keys per stream, and returns the drone's final view and the rows
// stored.
func deliver(t *rapid.T, batches []*contract.DecodedBatch, dedupKeys int) (*fleet.DroneView, *recorder) {
	rec := &recorder{}
	s := New(Config{Count: 2, Inbox: len(batches), StaleAfter: 30 * time.Second, DedupKeys: dedupKeys, Sink: rec, Publisher: rec,
		Clock: testutil.NewFakeClock(t0.Add(24 * time.Hour))})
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
		for i := range b.Telemetry { // distinct values, so a wrong latest frame shows
			b.Telemetry[i].BatteryPct = float64(b.Telemetry[i].Seq)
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

// The property (central server design, "Testing"): a frame sequence that is
// shuffled, partly duplicated and split across reboots leaves the same drone
// state and the same stored rows as clean, in-order delivery, even when the
// shards' dedup memory is too small to hold every key.
func TestShuffledDeliveryMatchesInOrderDelivery(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// 1 to 4 boots, each starting later than the one before (a reboot
		// keeps the clock going). Earlier boots may send only logs and drop
		// totals; the last sends at least one frame.
		n := rapid.IntRange(1, len(boots)).Draw(t, "boots")
		var clean []*contract.DecodedBatch
		distinct := 0
		for i, boot := range boots[:n] {
			minFrames := 0
			if i == n-1 {
				minFrames = 1
			}
			frames := rapid.IntRange(minFrames, 40).Draw(t, "frames")
			logs := rapid.IntRange(0, 40).Draw(t, "logs")
			distinct = max(distinct, frames, logs)
			clean = append(clean, bootBatches(t, boot, time.Duration(i)*time.Hour, frames, logs, "boot")...)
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
