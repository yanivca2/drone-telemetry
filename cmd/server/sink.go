package main

import (
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/store"
)

// storeSink passes the shards' rows to the database writer, keeping the
// shards free of the store package.
type storeSink struct{ w *store.Writer }

func (s storeSink) Telemetry(droneID string, f *fleet.Frame, receivedAt time.Time) {
	s.w.AddTelemetry(store.TelemetryRow{DroneID: droneID, BootID: f.BootID, ReceivedAt: receivedAt, TelemetryFrame: f.TelemetryFrame})
}

func (s storeSink) Log(droneID, bootID string, l *contract.LogEntry, receivedAt time.Time) {
	s.w.AddLog(store.LogRow{DroneID: droneID, BootID: bootID, ReceivedAt: receivedAt, LogEntry: *l})
}
