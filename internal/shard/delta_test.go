package shard

import (
	"fmt"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/testutil"
)

// Each batch publishes the drone's newest state as a fleet delta, versioned
// by its view's UpdatedAt, which only ever increases, even when the clock
// does not move between two batches.
func TestEachBatchPublishesAVersionedDelta(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	clk := testutil.NewFakeClock(t0)
	s := newShards(t, rec, clk, 1, 8)

	route(t, s, batchOf("drn-0001", bootA, 0, nil, nil)) // no frame yet
	b := batchOf("drn-0001", bootA, 1, nil, []item{{0, 0}})
	b.Telemetry[0].BatteryPct, b.Telemetry[0].MotorTempC = 81.5, 40
	route(t, s, b)
	route(t, s, b) // an exact repeat: its last seen time still moves on
	drain(t, s, 3)

	_, _, published := rec.snapshot()
	deltas := eventsOf[DroneDelta](published)
	if len(deltas) != 3 {
		t.Fatalf("deltas = %+v, want one per batch", deltas)
	}
	first, second := deltas[0], deltas[1]
	if first.Kind != KindDrone || first.Status != fleet.Online || first.BatteryPct != nil || first.FlightStatus != "" ||
		first.LastSeenAt == nil || !first.LastSeenAt.Equal(t0) || first.OpenAlerts != 0 {
		t.Fatalf("first delta = %+v", first)
	}
	if second.BatteryPct == nil || *second.BatteryPct != 81.5 || *second.MotorTempC != 40 || second.FlightStatus != contract.StatusFlying {
		t.Fatalf("second delta = %+v", second)
	}
	for i := 1; i < len(deltas); i++ {
		if !deltas[i].Version.After(deltas[i-1].Version) {
			t.Fatalf("version %d (%v) not after %v", i, deltas[i].Version, deltas[i-1].Version)
		}
	}
	if v, _ := s.View("drn-0001"); !v.UpdatedAt.Equal(deltas[2].Version) {
		t.Fatalf("view version %v, last delta %v", v.UpdatedAt, deltas[2].Version)
	}
	if id, level, source := deltas[0].FilterFields(); id != "drn-0001" || level != "" || source != "" {
		t.Fatalf("filter fields = %q %q %q", id, level, source)
	}
}

// The summary counts every drone the shards know, by presence.
func TestSummaryCountsDronesByPresence(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := presenceShards(t, rec,
		KnownDrone{DroneID: "drn-0001", FirmwareVer: "1.0.0"},
		KnownDrone{DroneID: "drn-0002", FirmwareVer: "1.0.0"},
		KnownDrone{DroneID: "drn-0003", FirmwareVer: "1.0.0"},
	)
	if v, _ := s.View("drn-0002"); !v.UpdatedAt.Equal(t0) {
		t.Fatalf("a known drone's first version = %v, want the start", v.UpdatedAt)
	}
	if got := s.Summary(); got != (FleetSummary{Kind: KindSummary, Total: 3, Unknown: 3, At: t0}) {
		t.Fatalf("summary at start = %+v", got)
	}
	advance(clk, 9*time.Second)
	route(t, s, batchOf("drn-0001", bootA, 0, nil, nil))
	route(t, s, batchOf("drn-0004", bootA, 0, nil, nil)) // new
	drain(t, s, 2)
	advance(clk, time.Second) // the silent ones go Offline, 10 s after the start
	testutil.Eventually(t, 5*time.Second, func() bool { return s.Summary().Offline == 2 })
	if got := s.Summary(); got.Total != 4 || got.Online != 2 || got.Offline != 2 || got.Unknown != 0 || !got.At.Equal(clk.Now()) {
		t.Fatalf("summary = %+v", got)
	}
}

func TestViewsListsEveryDroneInOrder(t *testing.T) {
	t.Parallel()
	s, _ := presenceShards(t, &recorder{}, KnownDrone{DroneID: "drn-0003"}, KnownDrone{DroneID: "drn-0001"})
	route(t, s, batchOf("drn-0002", bootA, 0, nil, nil))
	drain(t, s, 1)
	var ids []string
	for _, v := range s.Views() {
		ids = append(ids, v.DroneID)
	}
	if fmt.Sprint(ids) != "[drn-0001 drn-0002 drn-0003]" {
		t.Fatalf("views = %v", ids)
	}
}

// A view carries the firmware of the boot holding the latest frame, from the
// batch that brought it; a known drone starts with its stored firmware.
func TestViewsCarryTheFirmware(t *testing.T) {
	t.Parallel()
	s, _ := presenceShards(t, &recorder{}, KnownDrone{DroneID: "drn-0001", FirmwareVer: "0.9.0"})
	if v, _ := s.View("drn-0001"); v.FirmwareVer != "0.9.0" {
		t.Fatalf("restored firmware = %q", v.FirmwareVer)
	}
	b := batchOf("drn-0001", bootB, 0, nil, []item{{0, 0}})
	b.FirmwareVer = "2.0.0"
	route(t, s, b)
	drain(t, s, 1)
	if v, _ := s.View("drn-0001"); v.FirmwareVer != "2.0.0" {
		t.Fatalf("firmware after the batch = %q", v.FirmwareVer)
	}
}
