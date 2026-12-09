package kernelgen

import (
	"context"
	"io"
	"sync"
	"time"

	"drone-telemetry/agent/kernelabi"
	"drone-telemetry/internal/clock"
)

// maxLag is how far a stream may fall behind before it skips ahead instead
// of catching up in a burst, as in mockgen (MAX_LAG_NS).
const maxLag = time.Second

// Source runs a Generator in real time and serves its records as a stream,
// the way mockgen serves its socket: records go out at the generator's
// intervals, timestamped with the wall clock. It keeps one generator for its
// whole life, so a reopened stream continues the same sequence, starting
// with the record the previous stream could not deliver.
type Source struct {
	clock clock.Clock
	start time.Time // the zero of the generator's monotonic scale
	wake  chan struct{}

	openMu   sync.Mutex
	stopPrev func() // stops the current stream and waits for it

	mu      sync.Mutex
	gen     *Generator
	pending []byte // a record generated but not delivered, sent first on the next stream
}

// NewSource returns a source of records from seed at rate events per second.
func NewSource(seed uint64, rate float64, clk clock.Clock) *Source {
	return &Source{clock: clk, start: clk.Now(), wake: make(chan struct{}, 1), gen: New(seed, rate)}
}

func (s *Source) mono(t time.Time) time.Duration { return t.Sub(s.start) }

// SetMode switches the generator's mode now (see Generator.SetMode). The new
// mode takes effect at once, not after the current interval.
func (s *Source) SetMode(m Mode) {
	s.mu.Lock()
	s.gen.SetMode(m, s.mono(s.clock.Now()))
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Open starts a stream of records, which flow until the reader is closed or
// ctx is done. It is a KernelSource for the agent. Opening a stream ends the
// previous one, as a new connection to mockgen's socket would.
func (s *Source) Open(ctx context.Context) (io.ReadCloser, error) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if s.stopPrev != nil {
		s.stopPrev()
	}
	ctx, cancel := context.WithCancel(ctx)
	r, w := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.serve(ctx, w)
	}()
	s.stopPrev = func() {
		cancel()
		<-done
	}
	return stream{r, cancel}, nil
}

// stream is the reader of one stream; closing it ends the stream at once,
// even while it waits for its next record.
type stream struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (st stream) Close() error {
	st.cancel()
	return st.PipeReader.Close()
}

func (s *Source) serve(ctx context.Context, w *io.PipeWriter) {
	defer func() { _ = w.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = w.Close() })
	defer stop()
	s.mu.Lock()
	rec := s.pending
	s.pending = nil
	s.mu.Unlock()
	if rec != nil {
		if _, err := w.Write(rec); err != nil {
			s.keep(rec)
			return
		}
	} else {
		rec = make([]byte, kernelabi.RecordSize)
	}
	next := s.clock.Now()
	timer := s.clock.NewTimer(0)
	defer timer.Stop()
	for {
		if wait := next.Sub(s.clock.Now()); wait > 0 {
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
				next = s.clock.Now()
			case <-timer.C():
			}
		}
		now := s.clock.Now()
		s.mu.Lock()
		s.gen.Next(s.mono(now), now, rec)
		interval := s.gen.Interval(s.mono(now))
		s.mu.Unlock()
		if _, err := w.Write(rec); err != nil {
			s.keep(rec) // the reader was closed, or ctx is done
			return
		}
		next = next.Add(interval)
		if now.After(next.Add(maxLag)) {
			next = now
		}
	}
}

// keep saves an undelivered record for the next stream.
func (s *Source) keep(rec []byte) {
	s.mu.Lock()
	s.pending = rec
	s.mu.Unlock()
}
