package gen

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/agent/kernelabi"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/kernelgen"
)

// An Offline drone's last logs are radioWarnings WARN lines about a
// failing radio link, radioWarnEvery apart, the last at its last frame.
const (
	radioWarnings  = 4
	radioWarnEvery = 50 * time.Second
	linuxEAGAIN    = 11 // as the kernel's radio retransmit warning
)

// makeLogs returns the drone's INFO-and-up logs of its last minutes: kernel
// logs from the same generator the simulator's Go kernel runs (with an
// ERROR burst at each breach episode), the agent's logs of status changes
// and commands, and, for an Offline drone, the radio warnings before it
// fell silent. They are numbered by time, and carry where the drone was.
func makeLogs(cfg Config, p plan, h *history, rng *rand.Rand, agentLogs []contract.LogEntry, bootID string) []Log {
	from, to := h.frameTime(h.recentFrom), h.frameTime(p.frames-1)
	entries := kernelLogs(cfg.Seed^hashID(p.id)^kernelStream, cfg.KernelRate, from, to, h.episodes)
	for _, tr := range h.transitions {
		entries = append(entries, contract.LogEntry{
			Source: contract.SourceAgent, Level: contract.LevelInfo, Timestamp: contract.NewTimestamp(tr.at),
			Message: fmt.Sprintf("status changed from %s to %s (battery %.0f%%)", tr.from, tr.to, tr.battery),
		})
	}
	entries = append(entries, agentLogs...)
	if p.role == roleOffline {
		channel, flow := rng.IntN(166), rng.Uint32()|1
		for i := range radioWarnings {
			at := h.frameTime(p.frames - 1).Add(-time.Duration(radioWarnings-1-i) * radioWarnEvery)
			entries = append(entries, contract.LogEntry{
				Source: contract.SourceKernel, Level: contract.LevelWarn, Timestamp: contract.NewTimestamp(at),
				ErrorCode: linuxEAGAIN, FlowID: flow,
				Message: fmt.Sprintf("radio: %d retransmits on channel %d", 40*(i+1)+rng.IntN(20), channel),
			})
		}
	}

	entries = slices.DeleteFunc(entries, func(e contract.LogEntry) bool { return !h.recent(e.Timestamp.Time, p.frames) })
	slices.SortStableFunc(entries, func(a, b contract.LogEntry) int { return a.Timestamp.Compare(b.Timestamp.Time) })
	logs := make([]Log, len(entries))
	for i, e := range entries {
		loc := h.location(e.Timestamp.Time)
		e.Seq, e.Location, e.FirmwareVer = int64(i), &loc, agent.FirmwareVer
		logs[i] = Log{DroneID: p.id, BootID: bootID, LogEntry: e}
	}
	return logs
}

// kernelLogs runs a kernel generator from `from` to `to`, both included,
// and returns its INFO-and-up records, decoded as the agent decodes them.
// Each episode start in that time begins an error episode, as the
// simulator's anomalous drones do.
func kernelLogs(seed uint64, rate float64, from, to time.Time, episodes []time.Time) []contract.LogEntry {
	g := kernelgen.New(seed, rate)
	rec := make([]byte, kernelabi.RecordSize)
	var out []contract.LogEntry
	ep := 0
	for at := time.Duration(0); !from.Add(at).After(to); at += g.Interval(at) {
		for ep < len(episodes) && !episodes[ep].After(from.Add(at)) {
			if !episodes[ep].Before(from) {
				g.SetMode(kernelgen.ModeError, episodes[ep].Sub(from))
			}
			ep++
		}
		g.Next(at, from.Add(at), rec)
		e, _ := agent.NewDecoder(bytes.NewReader(rec), nil).Next() // a whole record in memory
		if e.Level != contract.LevelDebug {
			out = append(out, contract.LogEntry{
				Source: contract.SourceKernel, Level: e.Level, Timestamp: contract.NewTimestamp(e.Timestamp),
				ErrorCode: e.ErrorCode, FlowID: e.FlowID, Message: string(e.Message()),
			})
		}
		e.Release()
	}
	return out
}
