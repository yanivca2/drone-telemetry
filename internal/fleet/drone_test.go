package fleet

import (
	"maps"
	"slices"
	"testing"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
)

const (
	bootA = "aaaaaaaa-0000-4000-8000-000000000001"
	bootB = "bbbbbbbb-0000-4000-8000-000000000002"
	bootC = "cccccccc-0000-4000-8000-000000000003"
)

var (
	t0         = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	staleAfter = 30 * time.Second
)

// frame is boot's frame seq, taken at t0 plus at.
func frame(boot string, seq int64, at time.Duration) *Frame {
	return &Frame{BootID: boot, TelemetryFrame: contract.TelemetryFrame{Seq: seq, Timestamp: contract.NewTimestamp(t0.Add(at))}}
}

// The "Done when" check: each classification, including a reboot and a late
// frame from an old boot.
func TestClassification(t *testing.T) {
	t.Parallel()
	now := t0.Add(10 * time.Second)
	type step struct {
		name  string
		f     *Frame
		now   time.Time
		want  Class
		after int64 // latest seq afterwards
		boot  string
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"first frame is current", []step{
			{"first", frame(bootA, 0, 9*time.Second), now, Current, 0, bootA},
		}},
		{"in order, then a repeat, then an older one", []step{
			{"seq 0", frame(bootA, 0, 0), now, Current, 0, bootA},
			{"seq 2", frame(bootA, 2, 2*time.Second), now, Current, 2, bootA},
			{"seq 2 again", frame(bootA, 2, 2*time.Second), now, Duplicate, 2, bootA},
			{"seq 1, late", frame(bootA, 1, time.Second), now, HistoryOnly, 2, bootA},
			{"seq 1 again", frame(bootA, 1, time.Second), now, Duplicate, 2, bootA},
		}},
		{"within a boot seq decides, not the clock", []step{
			{"seq 5", frame(bootA, 5, 5*time.Second), now, Current, 5, bootA},
			{"seq 6 with an earlier timestamp", frame(bootA, 6, time.Second), now, Current, 6, bootA},
		}},
		{"stale frames still become latest", []step{
			{"old backlog", frame(bootA, 0, 0), t0.Add(31 * time.Second), CurrentButStale, 0, bootA},
			{"exactly staleAfter is not stale", frame(bootA, 1, time.Second), t0.Add(31 * time.Second), Current, 1, bootA},
		}},
		{"reboot, then a late frame from the old boot", []step{
			{"old boot", frame(bootA, 40, 5*time.Second), now, Current, 40, bootA},
			{"new boot starts at 0", frame(bootB, 0, 6*time.Second), now, Current, 0, bootB},
			// Its timestamp is newer than the new boot's frame, yet the old
			// boot is gone: history only.
			{"late old-boot frame", frame(bootA, 41, 7*time.Second), now, HistoryOnly, 0, bootB},
			{"new boot goes on", frame(bootB, 1, 8*time.Second), now, Current, 1, bootB},
		}},
		{"another boot with the same timestamp is history", []step{
			{"current", frame(bootA, 3, 5*time.Second), now, Current, 3, bootA},
			{"same instant, new boot", frame(bootB, 0, 5*time.Second), now, HistoryOnly, 3, bootA},
		}},
		{"an older unknown boot is history", []step{
			{"current boot", frame(bootB, 3, 5*time.Second), now, Current, 3, bootB},
			{"a boot never seen, older", frame(bootC, 0, 4*time.Second), now, HistoryOnly, 3, bootB},
		}},
		{"two reboots: both earlier boots are old", []step{
			{"A", frame(bootA, 0, time.Second), now, Current, 0, bootA},
			{"B", frame(bootB, 0, 2*time.Second), now, Current, 0, bootB},
			{"C", frame(bootC, 0, 3*time.Second), now, Current, 0, bootC},
			{"late B", frame(bootB, 1, 4*time.Second), now, HistoryOnly, 0, bootC},
			{"late A", frame(bootA, 1, 5*time.Second), now, HistoryOnly, 0, bootC},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := NewDroneState("drn-0001", 16)
			for _, s := range tc.steps {
				if got := d.classify(s.f, s.now, staleAfter); got != s.want {
					t.Fatalf("%s: classify = %v, want %v", s.name, got, s.want)
				}
				if got := d.Observe(s.f, s.now, staleAfter); got != s.want {
					t.Fatalf("%s: Observe = %v, want %v", s.name, got, s.want)
				}
				v := d.View()
				if v.Latest == nil || v.Latest.Seq != s.after || v.Latest.BootID != s.boot {
					t.Fatalf("%s: latest = %+v, want %s/%d", s.name, v.Latest, s.boot, s.after)
				}
			}
		})
	}
}

func TestClassString(t *testing.T) {
	t.Parallel()
	for c, want := range map[Class]string{Duplicate: "duplicate", HistoryOnly: "history", CurrentButStale: "stale", Current: "current"} {
		if c.String() != want {
			t.Errorf("%d.String() = %q, want %q", c, c.String(), want)
		}
	}
}

func TestOldBootsAreBounded(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	for i := range keptOldBoots + 5 {
		boot := string(rune('a'+i)) + bootA[1:]
		d.Observe(frame(boot, 0, time.Duration(i)*time.Second), t0, staleAfter)
	}
	if len(d.oldBoots) != keptOldBoots {
		t.Fatalf("old boots remembered = %d, want %d", len(d.oldBoots), keptOldBoots)
	}
}

// A drone restored after a server restart remembers the boots it had left
// (E11.4): a late frame of one, even stamped after the restored latest frame
// (a skewed clock), stays history; and it keeps at most 16 of them.
func TestRestoredOldBootsStayHistory(t *testing.T) {
	t.Parallel()
	before := NewDroneState("drn-0001", 16)
	before.Observe(frame(bootA, 0, 0), t0, staleAfter)
	before.Observe(frame(bootB, 0, 10*time.Second), t0.Add(10*time.Second), staleAfter)
	if got := before.OldBoots(); !slices.Equal(got, []string{bootA}) {
		t.Fatalf("old boots = %v", got)
	}

	d := RestoreDroneState("drn-0001", 16, Restored{Latest: frame(bootB, 0, 10*time.Second), OldBoots: before.OldBoots()}, t0)
	if c := d.Observe(frame(bootA, 5, 20*time.Second), t0.Add(20*time.Second), staleAfter); c != HistoryOnly {
		t.Fatalf("late frame of a boot left before the restart = %v, want history", c)
	}
	if c := d.Observe(frame(bootC, 0, 30*time.Second), t0.Add(30*time.Second), staleAfter); c != Current {
		t.Fatalf("a new boot = %v, want current", c)
	}
	if got := d.OldBoots(); !slices.Equal(got, []string{bootB, bootA}) {
		t.Fatalf("old boots = %v", got)
	}

	many := make([]string, keptOldBoots+3)
	for i := range many {
		many[i] = string(rune('a'+i)) + bootA[1:]
	}
	if got := RestoreDroneState("drn-0001", 16, Restored{OldBoots: many}, t0).OldBoots(); len(got) != keptOldBoots || got[0] != many[0] {
		t.Fatalf("restored %d old boots (first %s), want the newest %d", len(got), got[0], keptOldBoots)
	}
}

func TestDedupRemembersTheLastKeys(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 3)
	for seq := range int64(4) {
		if !d.AcceptLog(bootA, seq) {
			t.Fatalf("log %d refused", seq)
		}
	}
	// Remembered now: 1, 2, 3. Seeing 1 again makes it the most recent.
	if d.AcceptLog(bootA, 3) || d.AcceptLog(bootA, 1) {
		t.Fatal("a recent log accepted twice")
	}
	// Seq 0 fell out of the last 3 keys: no longer recognized here (the
	// database's unique key still catches it). It pushes out 2, the least
	// recently seen, not 1.
	if !d.AcceptLog(bootA, 0) {
		t.Fatal("the oldest key is still remembered")
	}
	if d.AcceptLog(bootA, 1) || !d.AcceptLog(bootA, 2) {
		t.Fatal("the LRU forgot a recently seen key instead of the least recent")
	}
	if !d.AcceptLog(bootB, 3) {
		t.Fatal("the same seq in another boot is a different log")
	}
	// Frames and logs have separate keys.
	if d.Observe(frame(bootA, 3, 0), t0, staleAfter) == Duplicate {
		t.Fatal("a frame took a log's key")
	}
}

func TestAcceptBatchSkipsAnExactRepeat(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	at := t0
	for _, step := range []struct {
		boot string
		seq  int64
		want bool
	}{
		{bootA, 7, true}, {bootA, 7, false}, {bootA, 8, true},
		{bootA, 7, true}, // only the last batch is remembered; item dedup catches the rest
		{bootB, 7, true}, {bootB, 7, false},
	} {
		at = at.Add(time.Second)
		if got := d.AcceptBatch(step.boot, step.seq, at); got != step.want {
			t.Fatalf("AcceptBatch(%s, %d) = %v, want %v", step.boot[:1], step.seq, got, step.want)
		}
		if !d.View().LastSeenAt.Equal(at) {
			t.Fatal("a batch, even a repeat, does not update LastSeenAt")
		}
	}
}

func dropsOf(d *DroneState) (string, map[string]int64) {
	v := d.View()
	if v.Dropped == nil {
		return "", nil
	}
	return v.Dropped.BootID, v.Dropped.Levels
}

// The drop counts are totals: the same batch twice, or an older batch after
// a newer one, changes nothing; each level keeps its highest value.
func TestDropCountsAreTotalsNotSums(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	if boot, _ := dropsOf(d); boot != "" {
		t.Fatal("drop counts before any batch")
	}
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 10, "INFO": 2}, nil)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 10, "INFO": 2}, nil)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 25, "INFO": 2, "WARN": 1}, nil)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 18, "INFO": 2}, nil)
	if boot, levels := dropsOf(d); boot != bootA || !maps.Equal(levels, map[string]int64{"DEBUG": 25, "INFO": 2, "WARN": 1}) {
		t.Fatalf("drops = %s %v", boot, levels)
	}
}

// grew hears only how much a level's total rose: a repeat or an older total
// adds nothing, so the sum is the drops counted once (agent_logs_dropped_total).
func TestDropCountsReportWhatTheyGrewBy(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	grown := map[string]int64{}
	grew := func(level string, by int64) { grown[level] += by }
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 10, "INFO": 2}, grew)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 10, "INFO": 2}, grew)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 25, "INFO": 2, "WARN": 1}, grew)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 18, "INFO": 2}, grew)
	if !maps.Equal(grown, map[string]int64{"DEBUG": 25, "INFO": 2, "WARN": 1}) {
		t.Fatalf("grew by %v", grown)
	}
}

// A new boot starts its counts from zero; a late batch of a boot the frames
// have left does not touch the current boot's.
func TestDropCountsStartAgainAfterAReboot(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 40}, nil)
	d.Observe(frame(bootA, 0, 0), t0, staleAfter)
	d.NoteDropped(bootB, nil, nil)
	d.Observe(frame(bootB, 0, time.Second), t0, staleAfter) // reboot: A is old
	if boot, levels := dropsOf(d); boot != bootB || len(levels) != 0 {
		t.Fatalf("after reboot: %s %v", boot, levels)
	}
	d.NoteDropped(bootB, map[string]int64{"DEBUG": 3}, nil)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 45}, nil) // late, from before the reboot
	if boot, levels := dropsOf(d); boot != bootB || levels["DEBUG"] != 3 {
		t.Fatalf("late batch of the old boot changed the counts: %s %v", boot, levels)
	}

	// A boot known only from its frames, and left: its late batch adds no entry.
	e := NewDroneState("drn-0002", 16)
	e.Observe(frame(bootA, 0, 0), t0, staleAfter)
	e.NoteDropped(bootB, nil, nil)
	e.Observe(frame(bootB, 0, time.Second), t0, staleAfter)
	e.NoteDropped(bootA, map[string]int64{"DEBUG": 1}, nil)
	if len(e.drops) != 1 {
		t.Fatalf("%d boots' totals kept, want only the current boot's", len(e.drops))
	}
}

// After a restart, the restored boot's first totals were counted before it:
// only what they grow by after that counts. Another boot counts from zero.
func TestDropGrowthAfterARestartCountsFromTheFirstTotals(t *testing.T) {
	t.Parallel()
	d := RestoreDroneState("drn-0001", 16, Restored{Latest: frame(bootA, 5, 0)}, t0)
	grown := map[string]int64{}
	grew := func(level string, by int64) { grown[level] += by }
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 500}, grew)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 520}, grew)
	d.NoteDropped(bootB, map[string]int64{"DEBUG": 3}, grew)
	if !maps.Equal(grown, map[string]int64{"DEBUG": 23}) {
		t.Fatalf("grew by %v, want 20 of the restored boot and 3 of the new one", grown)
	}
}

// Boots arriving newest first, more than are kept: the current boot's
// totals stay, and a boot let go comes back with its newest totals.
func TestDropTotalsSurviveManyBootsInAnyOrder(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	boots := make([]string, keptDropBoots+3)
	for i := range boots {
		boots[i] = string(rune('d'+i)) + bootA[1:]
	}
	newest := boots[len(boots)-1]
	d.NoteDropped(newest, map[string]int64{"DEBUG": 5}, nil)
	d.Observe(frame(newest, 0, time.Hour), t0, staleAfter)
	for i := len(boots) - 2; i >= 0; i-- { // older boots, late, newest first
		d.NoteDropped(boots[i], map[string]int64{"DEBUG": int64(i)}, nil)
		d.Observe(frame(boots[i], 0, time.Duration(i)*time.Minute), t0, staleAfter)
	}
	if len(d.drops) != keptDropBoots {
		t.Fatalf("%d boots kept, want %d", len(d.drops), keptDropBoots)
	}
	if boot, levels := dropsOf(d); boot != newest || levels["DEBUG"] != 5 {
		t.Fatalf("drops = %s %v, want the current boot's 5", boot, levels)
	}
	d.NoteDropped(newest, map[string]int64{"DEBUG": 7}, nil)
	if _, levels := dropsOf(d); levels["DEBUG"] != 7 {
		t.Fatalf("current boot's totals = %v, want 7", levels)
	}

	// Before any frame, the view follows the newest arrival; a boot let go
	// and heard from again starts from its batch's totals.
	e := NewDroneState("drn-0002", 16)
	for i, boot := range boots {
		e.NoteDropped(boot, map[string]int64{"DEBUG": int64(i)}, nil)
	}
	e.NoteDropped(boots[0], map[string]int64{"DEBUG": 9}, nil)
	if boot, levels := dropsOf(e); boot != boots[0] || levels["DEBUG"] != 9 {
		t.Fatalf("drops = %s %v, want %s with 9", boot, levels, boots[0][:1])
	}
}

func TestViewSharesNothing(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	if v := d.View(); v.DroneID != "drn-0001" || v.Latest != nil || v.Dropped != nil {
		t.Fatalf("empty view = %+v", v)
	}
	d.Observe(frame(bootA, 1, 0), t0, staleAfter)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 1}, nil)
	v := d.View()
	d.Observe(frame(bootA, 2, time.Second), t0, staleAfter)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 9}, nil)
	if v.Latest.Seq != 1 || v.Dropped.Levels["DEBUG"] != 1 {
		t.Fatalf("view changed with the state: latest %d, drops %v", v.Latest.Seq, v.Dropped.Levels)
	}
}

// The LRU keeps at most n keys and forgets the least recently seen, in any
// order of sightings.
func TestRecentKeysMatchesAReferenceLRU(t *testing.T) {
	t.Parallel()
	const n = 8
	r := newRecentKeys(n)
	var ref []int64 // most recent first
	seed := uint64(1)
	for range 5000 {
		seed = seed*6364136223846793005 + 1442695040888963407
		seq := int64(seed>>33) % 20
		k := Key{bootA, seq}
		i := slices.Index(ref, seq)
		if got := r.see(k); got != (i >= 0) {
			t.Fatalf("see(%d) = %v, reference says %v (ref %v)", seq, got, i >= 0, ref)
		}
		if i >= 0 {
			ref = slices.Delete(ref, i, i+1)
		}
		ref = slices.Insert(ref, 0, seq)
		ref = ref[:min(len(ref), n)]
		if len(r.index) != len(ref) || len(r.nodes) > n {
			t.Fatalf("%d keys remembered in %d nodes, reference has %d", len(r.index), len(r.nodes), len(ref))
		}
	}
}

// Late batches of a boot the frames left never displace the current boot's
// drop totals, whatever order they arrive in.
func TestDropTotalsFollowTheCurrentBoot(t *testing.T) {
	t.Parallel()
	d := NewDroneState("drn-0001", 16)
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 1}, nil)
	d.Observe(frame(bootA, 0, time.Second), t0, staleAfter)
	d.NoteDropped(bootB, map[string]int64{"DEBUG": 2}, nil)
	d.Observe(frame(bootB, 0, 2*time.Second), t0, staleAfter) // reboot: A is old
	d.NoteDropped(bootA, map[string]int64{"DEBUG": 9}, nil)   // late, from A
	if boot, levels := dropsOf(d); boot != bootB || levels["DEBUG"] != 2 {
		t.Fatalf("drops = %s %v, want boot B's", boot, levels)
	}
	// A late batch of a boot never seen, older than B: it becomes the newest
	// by arrival, but the view still follows the frames.
	d.NoteDropped(bootC, map[string]int64{"DEBUG": 5}, nil)
	d.Observe(frame(bootC, 0, 0), t0, staleAfter) // history only
	if boot, _ := dropsOf(d); boot != bootB {
		t.Fatalf("drops follow boot %s, want B", boot[:1])
	}
}

// A view counts its open alerts and names the worst severity among them.
func TestViewAlertCounts(t *testing.T) {
	v := &DroneView{}
	if v.OpenAlerts() != 0 || v.UnacknowledgedAlerts() != 0 || v.WorstSeverity() != "" {
		t.Fatalf("no alerts: %d %d %q", v.OpenAlerts(), v.UnacknowledgedAlerts(), v.WorstSeverity())
	}
	v.Alerts = []alerts.Alert{
		{Severity: alerts.SeverityWarn, Status: alerts.StatusActive},
		{Severity: alerts.SeverityCritical, Status: alerts.StatusAcknowledged},
		{Severity: alerts.SeverityWarn, Status: alerts.StatusAcknowledged},
	}
	if v.OpenAlerts() != 3 || v.UnacknowledgedAlerts() != 1 || v.WorstSeverity() != alerts.SeverityCritical {
		t.Fatalf("three alerts: %d %d %q", v.OpenAlerts(), v.UnacknowledgedAlerts(), v.WorstSeverity())
	}
}
