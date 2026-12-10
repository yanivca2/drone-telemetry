package kernelgen

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"drone-telemetry/agent/kernelabi"
	"drone-telemetry/internal/clock"
)

// readRecords reads n records from r.
func readRecords(t *testing.T, r io.Reader, n int) [][]byte {
	t.Helper()
	out := make([][]byte, n)
	for i := range out {
		out[i] = make([]byte, kernelabi.RecordSize)
		if _, err := io.ReadFull(r, out[i]); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	return out
}

// withoutTime returns rec with its timestamp zeroed.
func withoutTime(rec []byte) []byte {
	c := bytes.Clone(rec)
	clear(c[kernelabi.TimestampOffset : kernelabi.TimestampOffset+kernelabi.TimestampSize])
	return c
}

func TestSourceStreamsTheGeneratorsRecordsInRealTime(t *testing.T) {
	const rate = 200.0
	src := NewSource(9, rate, clock.Real())
	ref := New(9, rate)
	r, _ := src.Open(t.Context())
	defer func() { _ = r.Close() }()

	start := time.Now()
	got := readRecords(t, r, 40)
	elapsed := time.Since(start)
	// 40 records at 200/s take about 195 ms (the first goes out at once).
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("40 records took %v, want about 195ms", elapsed)
	}
	want := make([]byte, kernelabi.RecordSize)
	for i, rec := range got {
		ref.Next(0, time.Unix(0, 0), want)
		if !bytes.Equal(withoutTime(rec), withoutTime(want)) {
			t.Fatalf("record %d = %x, want %x", i, rec, want)
		}
	}
	last := got[len(got)-1]
	var ns int64
	for i := range kernelabi.TimestampSize {
		ns |= int64(last[kernelabi.TimestampOffset+i]) << (8 * i)
	}
	if at := time.Unix(0, ns); at.Before(start) || at.After(time.Now()) {
		t.Fatalf("last record stamped %v, not between %v and now", at, start)
	}
}

func TestSourceReopenedContinuesTheSequence(t *testing.T) {
	src := NewSource(3, 1000, clock.Real())
	ref := New(3, 1000)
	want := make([]byte, kernelabi.RecordSize)
	for range 2 {
		r, _ := src.Open(t.Context())
		rec := readRecords(t, r, 5)
		_ = r.Close()
		for i := range rec {
			ref.Next(0, time.Unix(0, 0), want)
			if !bytes.Equal(withoutTime(rec[i]), withoutTime(want)) {
				t.Fatalf("record %d differs after reopening", i)
			}
		}
	}
}

func TestSourceStreamEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r, _ := NewSource(1, 0.01, clock.Real()).Open(ctx) // one record, then a long wait
	readRecords(t, r, 1)
	cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.Read(make([]byte, kernelabi.RecordSize))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("read after cancel = %v, want EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stream did not end with its context")
	}
}

func TestSourceStormTakesEffectAtOnce(t *testing.T) {
	src := NewSource(5, 0.01, clock.Real()) // normally one record every ~100 s
	r, _ := src.Open(t.Context())
	defer func() { _ = r.Close() }()
	readRecords(t, r, 1)
	src.SetMode(ModeStorm) // 0.5/s: still slow, but due at once after the switch
	src.SetMode(ModeStorm) // a second switch before the first is seen is harmless
	done := make(chan struct{})
	go func() {
		readRecords(t, r, 1)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the mode switch did not wake the stream")
	}
}

// The test above only sometimes sends the second switch before the stream has
// taken the first, so this one covers a full wake channel without a stream.
func TestSourceSetModeTwiceBeforeTheStreamLooksKeepsOneWake(t *testing.T) {
	src := NewSource(1, 1, clock.Real()) // not opened: nothing drains wake
	src.SetMode(ModeStorm)
	src.SetMode(ModeStorm)
	if len(src.wake) != 1 {
		t.Fatalf("wake holds %d signals, want 1", len(src.wake))
	}
}

func TestSourceSkipsAheadInsteadOfBurstingAfterAStall(t *testing.T) {
	const rate = 100.0
	r, _ := NewSource(2, rate, clock.Real()).Open(t.Context())
	defer func() { _ = r.Close() }()
	readRecords(t, r, 1)
	time.Sleep(1200 * time.Millisecond) // the reader stalls: the stream falls more than maxLag behind
	readRecords(t, r, 1)                // the record that was waiting
	start := time.Now()
	readRecords(t, r, 20)
	// Caught up in a burst, 20 records would arrive at once; skipping ahead
	// keeps the rate (about 200 ms for 20).
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("20 records after a stall took %v: a burst", elapsed)
	}
}

func TestSourceDeliversARecordItsLastStreamCouldNot(t *testing.T) {
	// At this rate a record is always due, so the stream never waits between
	// records: once record 1 is read it is generating or writing record 2.
	src := NewSource(4, 1e9, clock.Real())
	ref := New(4, 1e9)
	want := make([]byte, kernelabi.RecordSize)

	r, _ := src.Open(t.Context())
	readRecords(t, r, 1)
	_ = r.Close()
	// Wait until the stream has generated record 2 and failed to deliver it.
	deadline := time.Now().Add(2 * time.Second)
	for {
		src.mu.Lock()
		kept := src.pending != nil
		src.mu.Unlock()
		if kept {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the undelivered record was not kept")
		}
		time.Sleep(time.Millisecond)
	}

	// A stream closed before reading anything keeps it too.
	r, _ = src.Open(t.Context())
	_ = r.Close()

	r, _ = src.Open(t.Context())
	defer func() { _ = r.Close() }()
	got := readRecords(t, r, 2)
	for i := range 3 {
		ref.Next(0, time.Unix(0, 0), want)
		if i > 0 && !bytes.Equal(withoutTime(got[i-1]), withoutTime(want)) {
			t.Fatalf("record %d after reopening differs: lost or repeated", i+1)
		}
	}
}
