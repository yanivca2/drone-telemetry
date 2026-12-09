//go:build !race

// The race detector changes allocation, so counts are only meaningful without it.

package ingest

import (
	"testing"

	"drone-telemetry/internal/contract"
)

// Validating valid items allocates nothing, whatever their seq (small
// integers would hide boxing, since Go keeps boxes for 0-255 ready).
func TestValidateItemsDoesNotAllocate(t *testing.T) {
	loc := contract.Location{Lat: 52.37, Lon: 4.89}
	b := contract.DecodedBatch{Batch: contract.Batch{Dropped: map[string]int64{"DEBUG": 1}}}
	for i := range int64(50) {
		b.Logs = append(b.Logs, contract.LogEntry{Seq: 100_000 + i, Source: contract.SourceKernel, Level: contract.LevelWarn, Message: "m", Location: &loc})
		b.Telemetry = append(b.Telemetry, contract.TelemetryFrame{Seq: 100_000 + i, Location: loc, BatteryPct: 50, SignalDBm: -70, Status: contract.StatusFlying})
	}
	b.CommandReports = []contract.CommandReport{{CommandID: testBoot, State: contract.CommandCompleted}}
	allocs := testing.AllocsPerRun(1000, func() {
		validateItems(&b)
	})
	if allocs != 0 || b.InvalidItems != 0 {
		t.Fatalf("%v allocations, %d invalid; want 0 and 0", allocs, b.InvalidItems)
	}
}
