//go:build !race

// The race detector changes allocation, so counts are only meaningful without it.

package ingest

import (
	"testing"
	"time"

	"drone-telemetry/internal/contract"
)

// Validating valid items allocates nothing, whatever their seq (small
// integers would hide boxing, since Go keeps boxes for 0-255 ready).
func TestValidateItemsDoesNotAllocate(t *testing.T) {
	loc := contract.Location{Lat: 52.37, Lon: 4.89}
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	ts := contract.NewTimestamp(now)
	b := contract.DecodedBatch{Batch: contract.Batch{Dropped: map[string]int64{"DEBUG": 1}}}
	for i := range int64(50) {
		b.Logs = append(b.Logs, contract.LogEntry{Seq: 100_000 + i, Source: contract.SourceKernel, Level: contract.LevelWarn, Timestamp: ts, Message: "m", Location: &loc})
		b.Telemetry = append(b.Telemetry, contract.TelemetryFrame{Seq: 100_000 + i, Timestamp: ts, Location: loc, BatteryPct: 50, SignalDBm: -70, Status: contract.StatusFlying})
	}
	b.CommandReports = []contract.CommandReport{{CommandID: testBoot, State: contract.CommandCompleted}}
	allocs := testing.AllocsPerRun(1000, func() {
		validateItems(&b, timeWindow{from: now.Add(-time.Hour), to: now.Add(time.Minute)})
	})
	if allocs != 0 || b.InvalidItems != 0 || b.ClockSkewed() != 0 {
		t.Fatalf("%v allocations, %d invalid; want 0 and 0", allocs, b.InvalidItems)
	}
	// Dropping items for clock skew allocates nothing either.
	skewed := func() contract.DecodedBatch {
		c := b
		c.Logs, c.Telemetry = append([]contract.LogEntry(nil), b.Logs...), append([]contract.TelemetryFrame(nil), b.Telemetry...)
		return c
	}
	batches := make([]contract.DecodedBatch, 1001)
	for i := range batches {
		batches[i] = skewed()
	}
	i := 0
	allocs = testing.AllocsPerRun(1000, func() {
		validateItems(&batches[i], timeWindow{to: now.Add(-time.Hour)}) // every item is ahead
		i++
	})
	if allocs != 0 || batches[0].ClockAhead.Count != 100 {
		t.Fatalf("skewed: %v allocations, %d skewed; want 0 and 100", allocs, batches[0].ClockAhead.Count)
	}
}
