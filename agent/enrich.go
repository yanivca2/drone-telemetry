package agent

import (
	"sync"

	"drone-telemetry/internal/contract"
)

// enricher numbers and enriches items as they enter the agent's buffers.
//
// Logs and telemetry frames have separate seq counters, each counting from 0
// within one boot of the agent. Every log gets the drone's latest location,
// the firmware version and, from its producer, its source. drone_id and
// boot_id are the same for every item of one agent, so they travel once per
// batch (contract.Batch).
//
// An item is numbered and handed on under one lock, so within a stream the
// order of seq is also the order in which items reach the buffers, even when
// two goroutines (the kernel reader and the model ticker) write logs at once.
// A log the buffers refuse does not use up a seq.
type enricher struct {
	mu       sync.Mutex
	logSeq   int64
	frameSeq int64
	location contract.Location // from the latest reading
}

// setLocation records the drone's position for the logs that follow.
func (e *enricher) setLocation(loc contract.Location) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.location = loc
}

// log numbers l, adds the location and firmware version, and passes it to
// put, which reports whether it stored the log.
func (e *enricher) log(l contract.LogEntry, put func(contract.LogEntry) bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	l.Seq = e.logSeq
	loc := e.location
	l.Location, l.FirmwareVer = &loc, firmwareVer
	if put(l) {
		e.logSeq++
	}
}

// frame numbers f and passes it to put.
func (e *enricher) frame(f contract.TelemetryFrame, put func(contract.TelemetryFrame)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f.Seq = e.frameSeq
	e.frameSeq++
	put(f)
}

// nextSeqs returns the seq the next log and the next frame will get.
func (e *enricher) nextSeqs() (logSeq, frameSeq int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.logSeq, e.frameSeq
}
