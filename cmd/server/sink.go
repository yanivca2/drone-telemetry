package main

import (
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/stream"
)

// The shards' live events say what the broker's subscription filters need.
var (
	_ stream.Filterable = shard.LogEvent{}
	_ stream.Filterable = shard.FrameEvent{}
	_ stream.Filterable = shard.DroneDelta{}
	_ stream.Filterable = shard.AlertEvent{}
)

// storeSink passes the shards' rows to the database writers, keeping the
// shards free of the store package.
type storeSink struct {
	rows   *store.Writer
	drones *store.DroneWriter
	alerts *store.AlertWriter
}

func (s storeSink) Alert(c alerts.Change) { s.alerts.Add(c) }

func (s storeSink) Telemetry(droneID string, f *fleet.Frame, receivedAt time.Time) {
	s.rows.AddTelemetry(store.TelemetryRow{DroneID: droneID, BootID: f.BootID, ReceivedAt: receivedAt, TelemetryFrame: f.TelemetryFrame})
}

func (s storeSink) Log(droneID, bootID string, l *contract.LogEntry, receivedAt time.Time) {
	s.rows.AddLog(store.LogRow{DroneID: droneID, BootID: bootID, ReceivedAt: receivedAt, LogEntry: *l})
}

func (s storeSink) Drone(r shard.DroneRow) {
	u := store.DroneUpdate{
		DroneID: r.DroneID, Create: r.Create, Home: r.Home, FirmwareVer: r.FirmwareVer, UpdateFirmware: r.FirmwareChanged,
		Status: string(r.Status), LastSeenAt: r.LastSeenAt,
	}
	if r.Latest != nil {
		u.Latest = &store.LatestState{BootID: r.Latest.BootID, TelemetryFrame: r.Latest.TelemetryFrame, OldBoots: r.OldBoots}
	}
	s.drones.Add(u)
}

// knownDrones turns the drones' stored rows and open alerts into the shards'
// starting state. The drones in offline start Offline; the rest Unknown.
func knownDrones(stored []store.StoredDrone, open map[string][]alerts.Alert, offline map[string]bool) []shard.KnownDrone {
	known := make([]shard.KnownDrone, 0, len(stored))
	for _, d := range stored {
		k := shard.KnownDrone{DroneID: d.DroneID, FirmwareVer: d.FirmwareVer, LastSeenAt: d.LastSeenAt, Offline: offline[d.DroneID], OpenAlerts: open[d.DroneID]}
		if d.Latest != nil {
			k.Latest = &fleet.Frame{BootID: d.Latest.BootID, TelemetryFrame: d.Latest.TelemetryFrame}
			k.OldBoots = d.Latest.OldBoots
		}
		known = append(known, k)
	}
	return known
}
