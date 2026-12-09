package main

import (
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
)

// storeSink passes the shards' rows to the database writers, keeping the
// shards free of the store package.
type storeSink struct {
	rows   *store.Writer
	drones *store.DroneWriter
}

func (s storeSink) Telemetry(droneID string, f *fleet.Frame, receivedAt time.Time) {
	s.rows.AddTelemetry(store.TelemetryRow{DroneID: droneID, BootID: f.BootID, ReceivedAt: receivedAt, TelemetryFrame: f.TelemetryFrame})
}

func (s storeSink) Log(droneID, bootID string, l *contract.LogEntry, receivedAt time.Time) {
	s.rows.AddLog(store.LogRow{DroneID: droneID, BootID: bootID, ReceivedAt: receivedAt, LogEntry: *l})
}

func (s storeSink) Drone(r shard.DroneRow) {
	u := store.DroneUpdate{
		DroneID: r.DroneID, Create: r.Create, Home: r.Home, FirmwareVer: r.FirmwareVer, UpdateFirmware: r.FirmwareChanged,
	}
	if r.Latest != nil {
		u.Latest = &store.LatestState{BootID: r.Latest.BootID, TelemetryFrame: r.Latest.TelemetryFrame}
	}
	s.drones.Add(u)
}
