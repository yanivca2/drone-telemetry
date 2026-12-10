package gen

import (
	"fmt"
	"math/rand/v2"
	"time"

	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/simulator/model"
)

// commandKind is the seeded command a drone gets, if any.
type commandKind int

const (
	cmdNone commandKind = iota
	// cmdReturned: a Return to Base, Completed, just as the drone turned
	// home (so RETURNING follows it in the history).
	cmdReturned
	// cmdInterval: a Set Reporting Interval to the interval the history
	// runs at (1 s), Completed.
	cmdInterval
	// cmdCharging: a Return to Base sent while the drone charged, Failed.
	cmdCharging
	// cmdTimedOut: a Return to Base sent to an Offline drone, Timed Out.
	cmdTimedOut
)

// onlineCommands are the commands of Nominal drones; timedOutCount
// Offline drones get one each.
var onlineCommands = []struct {
	kind  commandKind
	count int
}{{cmdReturned, 4}, {cmdInterval, 3}, {cmdCharging, 3}}

const timedOutCount = 2

// historyIntervalMS is the reporting interval of the seeded history.
const historyIntervalMS = 1000

// makeCommand returns the drone's seeded command, placed where its history
// fits it; none if the history has no such moment.
func makeCommand(cfg Config, p plan, h *history, rng *rand.Rand, idGen ids) []commands.Command {
	var created, delivered, finished time.Time
	c := commands.Command{Type: commands.ReturnToBase, Status: commands.StatusCompleted}
	switch p.command {
	case cmdNone:
		return nil
	case cmdReturned:
		var turns []time.Time
		for _, tr := range h.transitions {
			if tr.from == contract.StatusFlying && tr.to == contract.StatusReturning {
				turns = append(turns, tr.at)
			}
		}
		if len(turns) == 0 {
			return nil
		}
		finished = turns[rng.IntN(len(turns))]
		created, delivered = finished.Add(-3*time.Second), finished.Add(-2*time.Second)
	case cmdInterval:
		created = h.frameTime(rng.IntN(p.frames - 1)) // it finishes a second later, by the last frame
		delivered, finished = created.Add(time.Second), created.Add(time.Second)
		c.Type, c.Params.IntervalMS = commands.SetReportingInterval, new(int)
		*c.Params.IntervalMS = historyIntervalMS
	case cmdCharging:
		// A minute into a charge: the drone charges for several more.
		var charging []time.Time
		for _, tr := range h.transitions {
			if at := tr.at.Add(time.Minute); tr.to == contract.StatusCharging && at.Before(h.frameTime(p.frames-1)) {
				charging = append(charging, at)
			}
		}
		if len(charging) == 0 {
			return nil
		}
		created = charging[rng.IntN(len(charging))]
		delivered, finished = created.Add(time.Second), created.Add(time.Second)
		c.Status, c.Detail = commands.StatusFailed, model.ErrCharging.Error()
	case cmdTimedOut:
		// Sent after the drone fell silent; it never answers.
		lastSeen := h.frameTime(p.frames - 1)
		latest := cfg.End.Add(-cfg.CommandTimeout - time.Minute).Sub(lastSeen)
		if latest <= time.Minute {
			return nil
		}
		created = lastSeen.Add(time.Duration(uniform(rng, float64(time.Minute), float64(latest))).Truncate(time.Second))
		finished = created.Add(cfg.CommandTimeout)
		c.Status = commands.StatusTimedOut
	}
	c.ID, c.DroneID = idGen.next(), p.id
	c.CreatedAt, c.ExpiresAt = created, created.Add(cfg.CommandTimeout)
	c.DeliveredAt, c.FinishedAt = delivered, finished
	return []commands.Command{c}
}

// commandLogs returns the agent logs a drone writes for a command, as the
// agent words them.
func commandLogs(c commands.Command) []contract.LogEntry {
	at := contract.NewTimestamp(c.FinishedAt)
	entry := func(level, msg string) contract.LogEntry {
		return contract.LogEntry{Source: contract.SourceAgent, Level: level, Timestamp: at, Message: msg}
	}
	switch c.Status {
	case commands.StatusCompleted:
		var logs []contract.LogEntry
		if c.Type == commands.SetReportingInterval {
			logs = append(logs, entry(contract.LevelInfo, "reporting interval set to "+(time.Duration(*c.Params.IntervalMS)*time.Millisecond).String()))
		}
		return append(logs, entry(contract.LevelInfo, fmt.Sprintf("command %s %s completed", c.Type, c.ID)))
	case commands.StatusFailed:
		return []contract.LogEntry{entry(contract.LevelWarn, fmt.Sprintf("command %s %s failed: %s", c.Type, c.ID, c.Detail))}
	default: // timed out: the drone never heard of it
		return nil
	}
}
