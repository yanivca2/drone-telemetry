// Package kernelgen is a Go port of the C mock kernel's event generator
// (kernel/gen.c). For the same seed and rate it produces byte-identical
// struct kernel_log records, laid out by the layout generated from
// kernel_log.h (agent/kernelabi), so drones that run it instead of the C
// generator feed the agent's decoder exactly the same bytes.
//
// Keep it in step with kernel/gen.c: the golden test compares its output with
// the C generator's golden records.
package kernelgen

import (
	"strconv"
	"strings"
	"time"

	"drone-telemetry/agent/kernelabi"
)

// Rates and modes, as in kernel/gen.h.
const (
	DefaultRate       = 1.0 // events per second (KERNEL_LOG_RATE)
	stormRateFactor   = 250
	stormDuration     = 10 * time.Second
	errorRateFactor   = 2
	errorEpisode      = 5 * time.Second
	maxFlowLen        = 8
	timingSeedXor     = 0x6a09e667f3bcc909
	maxEpisodeFlowLen = ^uint32(0)
)

// Mode is the generator's mode.
type Mode int

// Modes, as in kernel/gen.h.
const (
	ModeNormal Mode = iota // the usual mix at the configured rate
	ModeError              // an error episode: ERROR and CRITICAL in one flow, at twice the rate
	ModeStorm              // a log storm: the usual mix at 250 times the rate
)

// rng is splitmix64, as gen_rng in kernel/gen.c.
type rng struct{ state uint64 }

func (r *rng) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// below returns a value in [0, n), with Lemire's multiply-shift.
func (r *rng) below(n uint32) uint32 { return uint32(((r.next() >> 32) * uint64(n)) >> 32) } //nolint:gosec // G115: the result is below n.

// template is one message template: a fixed text with two numbers, in
// [0, aMax] and [0, bMax], between its three parts.
type template struct {
	parts      [3]string
	aMax, bMax uint32
	errorCode  int32 // a Linux errno value (positive); 0 for none
}

// tmpl splits a C format with exactly two %u into a template.
func tmpl(format string, aMax, bMax uint32, errorCode int32) template {
	p := strings.SplitN(format, "%u", 3)
	return template{parts: [3]string{p[0], p[1], p[2]}, aMax: aMax, bMax: bMax, errorCode: errorCode}
}

// Linux errno values, as in kernel/gen.c.
const (
	linuxEIO       = 5
	linuxEAGAIN    = 11
	linuxENOMEM    = 12
	linuxEBUSY     = 16
	linuxENODEV    = 19
	linuxERANGE    = 34
	linuxENODATA   = 61
	linuxEPROTO    = 71
	linuxETIMEDOUT = 110
)

// templates per level, in the order of kernel/gen.c.
var templates = [...][]template{
	kernelabi.LevelDebug: {
		tmpl("imu: sample batch %u read, %u samples", 99999, 512, 0),
		tmpl("sched: task %u woke after %u us", 4095, 100000, 0),
		tmpl("gps: fix update %u, %u satellites in view", 99999, 32, 0),
		tmpl("mmc0: block %u cached, %u bytes", 999999, 65536, 0),
		tmpl("esc%u: throttle command %u acknowledged", 7, 2000, 0),
	},
	kernelabi.LevelInfo: {
		tmpl("motor%u: spin-up complete at %u rpm", 7, 12000, 0),
		tmpl("battery: cell balance ok, pack %u mV, cycle %u", 26000, 2000, 0),
		tmpl("radio: link up on channel %u, rssi -%u dBm", 165, 120, 0),
		tmpl("nav: waypoint %u reached in %u ms", 999, 600000, 0),
		tmpl("cam%u: recording segment %u closed", 3, 99999, 0),
	},
	kernelabi.LevelWarn: {
		tmpl("radio: %u retransmits on channel %u", 500, 165, linuxEAGAIN),
		tmpl("thermal: motor%u at %u C, above soft limit", 7, 120, 0),
		tmpl("power: rail %u sagged to %u mV", 7, 26000, 0),
		tmpl("gps: hdop %u.%u, position degraded", 50, 9, 0),
		tmpl("mem: pool %u at %u percent of capacity", 15, 100, linuxENOMEM),
	},
	kernelabi.LevelError: {
		tmpl("i2c%u: transfer to device %u timed out", 3, 127, linuxETIMEDOUT),
		tmpl("esc%u: lost sync, %u frames dropped", 7, 10000, linuxEPROTO),
		tmpl("mmc%u: write error at block %u", 1, 999999, linuxEIO),
		tmpl("gps: no fix for %u s, %u satellites in view", 3600, 32, linuxENODATA),
		tmpl("spi%u: device %u busy, request dropped", 3, 15, linuxEBUSY),
	},
	kernelabi.LevelCritical: {
		tmpl("motor%u: overcurrent %u mA, output disabled", 7, 99999, linuxEIO),
		tmpl("power: cell %u at %u mV, below cutoff", 5, 4200, linuxERANGE),
		tmpl("watchdog: task %u stalled for %u ms", 4095, 60000, linuxETIMEDOUT),
		tmpl("imu%u: device lost after %u failed reads", 1, 1000, linuxENODEV),
	},
}

// Level mixes in parts per thousand, indexed by level.
var (
	normalWeights = [...]uint32{500, 397, 100, 3, 0} // mostly DEBUG and INFO; CRITICAL only in error episodes
	errorWeights  = [...]uint32{0, 0, 0, 750, 250}   // a failing subsystem
)

// Generator makes kernel records. It is not safe for concurrent use.
//
// Times are on a monotonic scale chosen by the caller (the C generator uses
// CLOCK_MONOTONIC); only differences matter.
type Generator struct {
	rng       rng // record content: levels, templates, values, flows
	timing    rng // intervals, kept apart so content never depends on them
	rate      float64
	mode      Mode
	modeUntil time.Duration
	flowID    uint32 // never 0
	flowLeft  uint32
}

// New returns a generator for seed, at rate events per second in normal mode.
func New(seed uint64, rate float64) *Generator {
	g := &Generator{rng: rng{seed}, timing: rng{seed ^ timingSeedXor}, rate: rate}
	g.flowID = uint32(g.rng.next()) //nolint:gosec // G115: a seeded start, truncated as in C.
	return g
}

func (g *Generator) newFlow(n uint32) {
	g.flowID++
	if g.flowID == 0 {
		g.flowID = 1
	}
	g.flowLeft = n
}

// modeAt returns the mode at now; an episode or storm that has run its
// course ends here.
func (g *Generator) modeAt(now time.Duration) Mode {
	if g.mode != ModeNormal && now >= g.modeUntil {
		g.mode = ModeNormal
		g.flowLeft = 0 // the episode's flow ends with it
	}
	return g.mode
}

// SetMode switches mode at now, as mockgen's control characters do: Normal
// ends any episode or storm, Error starts a 5 s error episode in one flow,
// and Storm starts a 10 s log storm. The latest call wins.
func (g *Generator) SetMode(m Mode, now time.Duration) {
	switch m {
	case ModeNormal:
		g.modeUntil = now
		g.modeAt(now)
	case ModeError:
		g.mode, g.modeUntil = ModeError, now+errorEpisode
		g.newFlow(maxEpisodeFlowLen) // one failing operation: the whole episode shares a flow
	case ModeStorm:
		if g.mode == ModeError {
			g.flowLeft = 0
		}
		g.mode, g.modeUntil = ModeStorm, now+stormDuration
	}
}

func (g *Generator) pickLevel(m Mode) int {
	w := normalWeights
	if m == ModeError {
		w = errorWeights
	}
	x := g.rng.below(1000)
	level := 0
	for x >= w[level] {
		x -= w[level]
		level++
	}
	return level
}

// Next writes the next record into rec, which must be RecordSize bytes:
// wall is its timestamp, now decides the mode. Padding and unused message
// bytes are zeroed.
func (g *Generator) Next(now time.Duration, wall time.Time, rec []byte) {
	mode := g.modeAt(now)
	if g.flowLeft == 0 {
		g.newFlow(1 + g.rng.below(maxFlowLen))
	}
	g.flowLeft--

	level := g.pickLevel(mode)
	ts := templates[level]
	t := &ts[g.rng.below(uint32(len(ts)))] //nolint:gosec // G115: a handful of templates.
	a := g.rng.below(t.aMax + 1)
	b := g.rng.below(t.bMax + 1)

	rec = rec[:kernelabi.RecordSize]
	clear(rec)
	putUint(rec[kernelabi.TimestampOffset:], kernelabi.TimestampSize, uint64(wall.UnixNano())) //nolint:gosec // G115: times after 1970.
	putUint(rec[kernelabi.LogLevelOffset:], kernelabi.LogLevelSize, uint64(level))             //nolint:gosec // G115: a small level.
	putUint(rec[kernelabi.ErrorCodeOffset:], kernelabi.ErrorCodeSize, uint64(t.errorCode))     //nolint:gosec // G115: positive errno.
	putUint(rec[kernelabi.FlowIDOffset:], kernelabi.FlowIDSize, uint64(g.flowID))

	// As snprintf into char message[MessageSize]: at most MessageSize-1
	// bytes, then NUL (already zero).
	var buf [kernelabi.MessageSize * 2]byte
	msg := append(buf[:0], t.parts[0]...)
	msg = strconv.AppendUint(msg, uint64(a), 10)
	msg = append(msg, t.parts[1]...)
	msg = strconv.AppendUint(msg, uint64(b), 10)
	msg = append(msg, t.parts[2]...)
	copy(rec[kernelabi.MessageOffset:kernelabi.MessageOffset+kernelabi.MessageSize-1], msg)
}

// Interval returns the delay before the next record at now: uniform in
// [0.5, 1.5) of the mode's mean interval.
func (g *Generator) Interval(now time.Duration) time.Duration {
	rate := g.rate
	switch g.modeAt(now) {
	case ModeError:
		rate *= errorRateFactor
	case ModeStorm:
		rate *= stormRateFactor
	case ModeNormal:
	}
	meanNs := 1e9 / rate
	u := float64(g.timing.next()>>11) / 9007199254740992.0 // 53 random bits: uniform in [0, 1)
	return time.Duration(uint64(meanNs * (0.5 + u)))       //nolint:gosec // G115: as the C cast; far below 2^63 ns.
}

// putUint writes the low size bytes of v little-endian, as the record is laid out.
func putUint(b []byte, size int, v uint64) {
	for i := range size {
		b[i] = byte(v >> (8 * i)) //nolint:gosec // G115: taking the low byte is the point.
	}
}
