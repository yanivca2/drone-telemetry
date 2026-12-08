package agent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"drone-telemetry/agent/kernelabi"
	"drone-telemetry/internal/contract"
)

// FuzzDecoder feeds arbitrary byte streams to the decoder. Run it with
// `make fuzz` (CI fuzzes for 30 s); plain `go test` runs only the seeds and
// any failing inputs saved in testdata/fuzz.
//
// Besides never panicking, the decoder must agree with an independent reading
// of the same bytes: one event per whole record, each field as the raw bytes
// say (levels outside the enum become UNKNOWN and are counted), padding makes
// no difference, short reads change nothing, and the stream ends with io.EOF
// or ErrPartialRecord as its length says.
func FuzzDecoder(f *testing.F) {
	golden, err := os.ReadFile("../kernel/testdata/records.bin")
	if err != nil {
		f.Fatal(err)
	}
	for off := 0; off+RecordSize <= len(golden); off += RecordSize {
		f.Add(golden[off : off+RecordSize])
	}
	f.Add(golden[:2*RecordSize])
	f.Add(golden[:RecordSize+RecordSize/2]) // a whole record, then half of one
	f.Add(golden[:RecordSize-1])
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		wantEnd := io.EOF
		if len(data)%RecordSize != 0 {
			wantEnd = ErrPartialRecord
		}
		readers := map[string]io.Reader{
			"whole reads":     bytes.NewReader(data),
			"one byte a read": iotest.OneByteReader(bytes.NewReader(data)),
			"EOF with data":   iotest.DataErrReader(bytes.NewReader(data)),
		}
		for name, r := range readers {
			d := NewDecoder(r, nil)
			unknown := int64(0)
			for i := 0; ; i++ {
				e, err := d.Next()
				if err != nil {
					if !errors.Is(err, wantEnd) || e != nil || i != len(data)/RecordSize {
						t.Fatalf("%s: after %d events: %v, %v; want %d events, then %v", name, i, e, err, len(data)/RecordSize, wantEnd)
					}
					break
				}
				raw := data[i*RecordSize : (i+1)*RecordSize]
				want := expected(raw)
				if got := snapshot(e); got != want {
					t.Fatalf("%s: record %d:\n got %+v\nwant %+v", name, i, got, want)
				}
				e.Release()
				if !want.known {
					unknown++
				}
				if got := decodeWithoutPadding(raw); got != want {
					t.Fatalf("record %d decodes differently without its padding:\n got %+v\nwant %+v", i, got, want)
				}
			}
			if d.UnknownLevels() != unknown {
				t.Fatalf("%s: UnknownLevels = %d, want %d", name, d.UnknownLevels(), unknown)
			}
		}
	})
}

// fields is a decoded record as a comparable value.
type fields struct {
	ns        int64
	utc       bool
	level     string
	known     bool
	errorCode int32
	flowID    uint32
	message   string
}

func snapshot(e *Event) fields {
	return fields{
		ns: e.Timestamp.UnixNano(), utc: e.Timestamp.Location() == time.UTC, level: e.Level,
		known: e.Level != contract.LevelUnknown, errorCode: e.ErrorCode, flowID: e.FlowID, message: string(e.Message()),
	}
}

// le reads a little-endian unsigned integer of any size up to 8 bytes,
// independently of the decoder's readUint.
func le(b []byte, off, size int) uint64 {
	var t [8]byte
	copy(t[:], b[off:off+size])
	return binary.LittleEndian.Uint64(t[:])
}

// expected is what the raw record means, worked out without the decoder.
func expected(raw []byte) fields {
	f := fields{utc: true}
	f.ns = int64(le(raw, kernelabi.TimestampOffset, kernelabi.TimestampSize)) //nolint:gosec // G115: the decoder wraps the same way.

	levels := map[uint64]string{
		kernelabi.LevelDebug: contract.LevelDebug, kernelabi.LevelInfo: contract.LevelInfo, kernelabi.LevelWarn: contract.LevelWarn,
		kernelabi.LevelError: contract.LevelError, kernelabi.LevelCritical: contract.LevelCritical,
	}
	f.level, f.known = levels[le(raw, kernelabi.LogLevelOffset, kernelabi.LogLevelSize)]
	if !f.known {
		f.level = contract.LevelUnknown
	}

	code := int64(le(raw, kernelabi.ErrorCodeOffset, kernelabi.ErrorCodeSize)) //nolint:gosec // G115: at most 32 bits (kernelabi checks).
	if bits := 8 * kernelabi.ErrorCodeSize; kernelabi.ErrorCodeSigned && code >= 1<<(bits-1) {
		code -= 1 << bits
	}
	f.errorCode = int32(code)                                                //nolint:gosec // G115: fits, as above.
	f.flowID = uint32(le(raw, kernelabi.FlowIDOffset, kernelabi.FlowIDSize)) //nolint:gosec // G115: at most 32 bits (kernelabi checks).

	msg := raw[kernelabi.MessageOffset : kernelabi.MessageOffset+kernelabi.MessageSize]
	if i := bytes.IndexByte(msg, 0); i >= 0 {
		msg = msg[:i]
	}
	f.message = strings.ToValidUTF8(string(msg), string(utf8.RuneError))
	return f
}

// decodeWithoutPadding decodes a copy of raw with every byte outside the
// layout's fields zeroed.
func decodeWithoutPadding(raw []byte) fields {
	var used [RecordSize]bool
	for _, fl := range [][2]int{
		{kernelabi.TimestampOffset, kernelabi.TimestampSize}, {kernelabi.LogLevelOffset, kernelabi.LogLevelSize},
		{kernelabi.ErrorCodeOffset, kernelabi.ErrorCodeSize}, {kernelabi.FlowIDOffset, kernelabi.FlowIDSize},
		{kernelabi.MessageOffset, kernelabi.MessageSize},
	} {
		for i := fl[0]; i < fl[0]+fl[1]; i++ {
			used[i] = true
		}
	}
	clean := make([]byte, RecordSize)
	for i := range clean {
		if used[i] {
			clean[i] = raw[i]
		}
	}
	var e Event
	decodeInto(clean, &e)
	return snapshot(&e)
}
