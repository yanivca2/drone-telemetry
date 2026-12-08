package agent

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"drone-telemetry/agent/kernelabi"
	"drone-telemetry/internal/contract"
)

// RecordSize is the size of one struct kernel_log record.
const RecordSize = kernelabi.RecordSize

// messageLen is the size of the message field.
const messageLen = kernelabi.MessageSize

// maxMessageBytes bounds a cleaned message: each run of invalid UTF-8 becomes
// one 3-byte U+FFFD, so at worst (one invalid byte, one valid byte, and so
// on) the text doubles, plus one for an odd length.
const maxMessageBytes = 2*messageLen + 1

// Event is one decoded struct kernel_log. Events come from a pool: whoever
// receives one from Decoder.Next calls Release once done with it, and must
// not use it afterwards.
type Event struct {
	Timestamp time.Time
	// Level is a contract level; UNKNOWN for a value the header doesn't define.
	Level     string
	ErrorCode int32
	FlowID    uint32

	msg      [maxMessageBytes]byte
	msgLen   int
	released bool
}

// Message is the message, cut at its first NUL and with each run of invalid
// UTF-8 replaced by U+FFFD. It shares the event's memory: copy it (for
// example with string()) to keep it past Release.
func (e *Event) Message() []byte {
	if e.released {
		panic("agent: Event used after Release")
	}
	return e.msg[:e.msgLen]
}

var eventPool = sync.Pool{New: func() any { return new(Event) }}

// Release returns the event to the pool. Releasing it twice panics: two
// later Next calls would otherwise share one event.
func (e *Event) Release() {
	if e.released {
		panic("agent: Event released twice")
	}
	e.released = true
	eventPool.Put(e)
}

// ErrPartialRecord means the stream ended in the middle of a record.
var ErrPartialRecord = errors.New("agent: kernel stream ended inside a record")

// Decoder reads struct kernel_log records from a stream, one at a time into
// a reused buffer, so a short read never yields half a record and steady-state
// decoding allocates nothing. It is not safe for concurrent use.
type Decoder struct {
	r       io.Reader
	buf     [RecordSize]byte
	unknown *atomic.Int64
	own     atomic.Int64
}

// NewDecoder returns a decoder reading from r. Records with an unknown level
// are counted into unknown as they are decoded, so a counter shared by
// several decoders stays live; with nil, the decoder keeps its own count.
func NewDecoder(r io.Reader, unknown *atomic.Int64) *Decoder {
	d := &Decoder{r: r, unknown: unknown}
	if unknown == nil {
		d.unknown = &d.own
	}
	return d
}

// Next reads and decodes the next record. At the end of the stream it returns
// io.EOF, or ErrPartialRecord if the stream stopped inside a record; any
// other read error is returned as it is.
func (d *Decoder) Next() (*Event, error) {
	if _, err := io.ReadFull(d.r, d.buf[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, ErrPartialRecord
		}
		return nil, err
	}
	e := eventPool.Get().(*Event) //nolint:errcheck,forcetypeassert // the pool only holds *Event
	e.released = false
	if !decodeInto(d.buf[:], e) {
		d.unknown.Add(1)
	}
	return e, nil
}

// UnknownLevels is the count of records with a level the header doesn't
// define (the shared counter's total, if NewDecoder was given one). Safe to
// call from any goroutine.
func (d *Decoder) UnknownLevels() int64 { return d.unknown.Load() }

// decodeInto decodes one little-endian record from b (at least RecordSize
// bytes) into e, using only the generated layout (package kernelabi), so a
// changed header needs no code change here. Padding is ignored. It reports
// whether the level was known; an unknown one becomes UNKNOWN.
func decodeInto(b []byte, e *Event) bool {
	_ = b[RecordSize-1] // one bounds check for all the reads below

	level, known := levelName(readUint(b[kernelabi.LogLevelOffset:], kernelabi.LogLevelSize))
	e.Level = level
	ns := readUint(b[kernelabi.TimestampOffset:], kernelabi.TimestampSize)
	e.Timestamp = time.Unix(0, int64(ns)).UTC() //nolint:gosec // G115: ns since 1970 fits int64 until 2262.
	code := readUint(b[kernelabi.ErrorCodeOffset:], kernelabi.ErrorCodeSize)
	if kernelabi.ErrorCodeSigned {
		code = signExtend(code, kernelabi.ErrorCodeSize)
	}
	e.ErrorCode = int32(code)                                                     //nolint:gosec // G115: the contract's error_code is 32 bits.
	e.FlowID = uint32(readUint(b[kernelabi.FlowIDOffset:], kernelabi.FlowIDSize)) //nolint:gosec // G115: the contract's flow_id is 32 bits.
	e.msgLen = cleanMessage(e.msg[:], b[kernelabi.MessageOffset:kernelabi.MessageOffset+kernelabi.MessageSize])
	return known
}

// levelName maps a kernel_log_level value to a contract level.
func levelName(v uint64) (string, bool) {
	switch v {
	case kernelabi.LevelDebug:
		return contract.LevelDebug, true
	case kernelabi.LevelInfo:
		return contract.LevelInfo, true
	case kernelabi.LevelWarn:
		return contract.LevelWarn, true
	case kernelabi.LevelError:
		return contract.LevelError, true
	case kernelabi.LevelCritical:
		return contract.LevelCritical, true
	default:
		return contract.LevelUnknown, false
	}
}

// readUint reads a little-endian unsigned integer of size 1, 2, 4 or 8 bytes
// (kernelabi's generator rejects any other size). With constant sizes the
// switch folds away.
func readUint(b []byte, size int) uint64 {
	switch size {
	case 1:
		return uint64(b[0])
	case 2:
		return uint64(binary.LittleEndian.Uint16(b))
	case 4:
		return uint64(binary.LittleEndian.Uint32(b))
	default:
		return binary.LittleEndian.Uint64(b)
	}
}

// signExtend treats the low size bytes of v as a two's-complement number.
func signExtend(v uint64, size int) uint64 {
	shift := uint(64 - 8*size)              //nolint:gosec // G115: size is 1 to 8.
	return uint64(int64(v<<shift) >> shift) //nolint:gosec // G115: reinterpreting bits on purpose.
}

// cleanMessage copies msg into dst, cut at its first NUL, replacing each run
// of invalid UTF-8 with one U+FFFD exactly as strings.ToValidUTF8 does, and
// returns the length written. Only the first messageLen bytes of msg are
// read, which is what keeps the output within maxMessageBytes; dst must hold
// that many.
func cleanMessage(dst, msg []byte) int {
	msg = msg[:min(len(msg), messageLen)]
	for i, c := range msg {
		if c == 0 {
			msg = msg[:i]
			break
		}
	}
	if utf8.Valid(msg) {
		return copy(dst, msg)
	}
	n := 0
	invalid := false
	for len(msg) > 0 {
		r, size := utf8.DecodeRune(msg)
		if r == utf8.RuneError && size == 1 {
			if !invalid {
				n += utf8.EncodeRune(dst[n:], utf8.RuneError)
				invalid = true
			}
		} else {
			n += copy(dst[n:], msg[:size])
			invalid = false
		}
		msg = msg[size:]
	}
	return n
}
