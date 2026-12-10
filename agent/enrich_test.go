package agent

import (
	"sync"
	"testing"

	"pgregory.net/rapid"

	"drone-telemetry/internal/contract"
)

// nextSeqs returns the seq the next log and the next frame will get.
func (e *enricher) nextSeqs() (logSeq, frameSeq int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.logSeq, e.frameSeq
}

// Any mix of logs, frames and moves numbers each stream from 0 without gaps,
// in the order items are handed on, and every log carries the latest location.
// A log the buffers refuse leaves no gap.
func TestEnricherNumbersEachStreamSeparately(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var (
			e      enricher
			logs   []contract.LogEntry
			frames []contract.TelemetryFrame
			loc    contract.Location
		)
		refused := 0
		putLog := func(l contract.LogEntry) bool {
			if rapid.Bool().Draw(t, "refuse") {
				refused++
				return false
			}
			logs = append(logs, l)
			return true
		}
		putFrame := func(f contract.TelemetryFrame) { frames = append(frames, f) }
		ops := rapid.SliceOf(rapid.IntRange(0, 2)).Draw(t, "ops")
		for i, op := range ops {
			switch op {
			case 0:
				source := rapid.SampledFrom([]string{contract.SourceKernel, contract.SourceAgent}).Draw(t, "source")
				before := refused
				e.log(contract.LogEntry{Source: source, Level: contract.LevelInfo, Message: "m"}, putLog)
				if refused > before {
					continue // a refused log uses no seq; checked below
				}
				l := logs[len(logs)-1]
				if l.Source != source || l.Location == nil || *l.Location != loc || l.FirmwareVer != FirmwareVer {
					t.Fatalf("op %d: log %+v not enriched with source %s, location %+v", i, l, source, loc)
				}
			case 1:
				f := contract.TelemetryFrame{Location: contract.Location{Lat: float64(i)}, Status: contract.StatusIdle}
				e.frame(f, putFrame)
				if got := frames[len(frames)-1]; got.Location != f.Location || got.Status != f.Status {
					t.Fatalf("op %d: frame %+v changed beyond its seq", i, got)
				}
			case 2:
				loc = contract.Location{Lat: float64(i), Lon: -float64(i)}
				e.setLocation(loc)
			}
		}
		for i, l := range logs {
			if l.Seq != int64(i) {
				t.Fatalf("log %d has seq %d", i, l.Seq)
			}
		}
		for i, f := range frames {
			if f.Seq != int64(i) {
				t.Fatalf("frame %d has seq %d", i, f.Seq)
			}
		}
		if nl, nf := e.nextSeqs(); nl != int64(len(logs)) || nf != int64(len(frames)) {
			t.Fatalf("next seqs %d, %d after %d logs and %d frames", nl, nf, len(logs), len(frames))
		}
	})
}

// Two log producers and a frame producer at once still hand each stream on
// in seq order, so a buffer never receives seq 6 before seq 5.
func TestEnricherHandsItemsOnInSeqOrderUnderConcurrency(t *testing.T) {
	const perProducer = 2000
	var (
		e      enricher
		logs   []int64 // appended under the enricher's lock
		frames []int64
		wg     sync.WaitGroup
	)
	for _, source := range []string{contract.SourceKernel, contract.SourceAgent} {
		wg.Go(func() {
			for range perProducer {
				e.log(contract.LogEntry{Source: source}, func(l contract.LogEntry) bool { logs = append(logs, l.Seq); return true })
			}
		})
	}
	wg.Go(func() {
		for i := range perProducer {
			e.setLocation(contract.Location{Lat: float64(i)})
			e.frame(contract.TelemetryFrame{}, func(f contract.TelemetryFrame) { frames = append(frames, f.Seq) })
		}
	})
	wg.Wait()
	if len(logs) != 2*perProducer || len(frames) != perProducer {
		t.Fatalf("%d logs, %d frames", len(logs), len(frames))
	}
	for i, seq := range logs {
		if seq != int64(i) {
			t.Fatalf("log %d handed on with seq %d", i, seq)
		}
	}
	for i, seq := range frames {
		if seq != int64(i) {
			t.Fatalf("frame %d handed on with seq %d", i, seq)
		}
	}
}
