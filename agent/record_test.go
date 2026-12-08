package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"pgregory.net/rapid"

	"drone-telemetry/internal/contract"
)

// buildRecordWriter compiles testdata/write_record.c against kernel_log.h.
func buildRecordWriter(t *testing.T) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no C compiler in CI: the decoder must be checked against the real header")
		}
		t.Skip("no C compiler; the decoder is still covered by the Go-encoded tests")
	}
	bin := filepath.Join(t.TempDir(), "write_record")
	out, err := exec.CommandContext(t.Context(), cc, "-std=c11", "-Wall", "-Werror", "-I../kernel", //nolint:gosec // G204: fixed arguments.
		"-o", bin, "testdata/write_record.c").CombinedOutput()
	if err != nil {
		t.Fatalf("compile write_record.c: %v\n%s", err, out)
	}
	return bin
}

func TestDecodeRecordWrittenByC(t *testing.T) {
	writer := buildRecordWriter(t)
	ts := time.Date(2026, 12, 7, 10, 41, 3, 120_456_789, time.UTC)

	tests := []struct {
		name  string
		args  []string
		check func(t *testing.T, r record)
	}{
		{
			name: "all fields",
			args: []string{strconv.FormatInt(ts.UnixNano(), 10), "3", "-17", "4021", "dma timeout"},
			check: func(t *testing.T, r record) {
				want := record{Timestamp: ts, Level: contract.LevelError, ErrorCode: -17, FlowID: 4021, Message: "dma timeout"}
				if r != want {
					t.Fatalf("got %+v\nwant %+v", r, want)
				}
			},
		},
		{
			name: "zero values and CRITICAL",
			args: []string{"0", "4", "0", "0", ""},
			check: func(t *testing.T, r record) {
				if r.Level != contract.LevelCritical || r.Message != "" || !r.Timestamp.Equal(time.Unix(0, 0)) {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name: "unknown level",
			args: []string{"0", "9", "0", "0", "odd"},
			check: func(t *testing.T, r record) {
				if r.Level != contract.LevelUnknown {
					t.Fatalf("level = %q, want UNKNOWN", r.Level)
				}
			},
		},
		{
			name: "message fills the array with no NUL",
			args: []string{"0", "1", "0", "4294967295", "--fill"},
			check: func(t *testing.T, r record) {
				if r.Message != strings.Repeat("x", messageLen) || r.FlowID != 4294967295 {
					t.Fatalf("message length %d, flow %d", len(r.Message), r.FlowID)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := exec.CommandContext(t.Context(), writer, tt.args...).Output() //nolint:gosec // G204: test binary built above.
			if err != nil {
				t.Fatalf("write_record: %v", err)
			}
			if len(out) != RecordSize {
				t.Fatalf("C wrote %d bytes, want %d: header and decoder disagree on the size", len(out), RecordSize)
			}
			tt.check(t, decode(out))
		})
	}
}

// record is a decoded event as a comparable value.
type record struct {
	Timestamp time.Time
	Level     string
	ErrorCode int32
	FlowID    uint32
	Message   string
}

func toRecord(e *Event) record {
	return record{e.Timestamp, e.Level, e.ErrorCode, e.FlowID, string(e.Message())}
}

// decode decodes one record with the decoder, as the agent does.
func decode(b []byte) record {
	e, err := NewDecoder(bytes.NewReader(b), nil).Next()
	if err != nil {
		panic(err)
	}
	defer e.Release()
	return toRecord(e)
}

func TestDecoderReplacesInvalidUTF8(t *testing.T) {
	b := encodeRecord(time.Unix(0, 0), 1, 0, 0, "ok \xff\xfe end")
	if got := decode(b).Message; got != "ok \uFFFD end" {
		t.Fatalf("message = %q", got)
	}
}

func TestDecoderLevels(t *testing.T) {
	for id, want := range []string{"DEBUG", "INFO", "WARN", "ERROR", "CRITICAL", "UNKNOWN"} {
		if got := decode(encodeRecord(time.Unix(0, 0), uint8(id), 0, 0, "")).Level; got != want { //nolint:gosec // G115: small test index.
			t.Errorf("level %d = %s, want %s", id, got, want)
		}
	}
}

func TestDecoderCountsUnknownLevels(t *testing.T) {
	var stream []byte
	for _, level := range []uint8{1, 5, 3, 255, 4, 200} {
		stream = append(stream, encodeRecord(time.Unix(0, 0), level, 0, 0, "x")...)
	}
	d := NewDecoder(bytes.NewReader(stream), nil)
	for range 6 {
		e, err := d.Next()
		if err != nil {
			t.Fatal(err)
		}
		e.Release()
	}
	if got := d.UnknownLevels(); got != 3 {
		t.Fatalf("unknown levels = %d, want 3", got)
	}
}

func TestDecoderEndOfStream(t *testing.T) {
	rec := encodeRecord(time.Unix(0, 0), 1, 0, 0, "x")
	readErr := errors.New("socket broke")
	tests := []struct {
		name    string
		r       io.Reader
		records int
		want    error
	}{
		{"empty stream", bytes.NewReader(nil), 0, io.EOF},
		{"whole records", bytes.NewReader(append(slices.Clone(rec), rec...)), 2, io.EOF},
		{"cut inside the first record", bytes.NewReader(rec[:RecordSize-1]), 0, ErrPartialRecord},
		{"cut inside the second record", bytes.NewReader(append(slices.Clone(rec), rec[:1]...)), 1, ErrPartialRecord},
		{"read error", iotest.ErrReader(readErr), 0, readErr},
		{"one byte at a time", iotest.OneByteReader(bytes.NewReader(rec)), 1, io.EOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewDecoder(tt.r, nil)
			for i := range tt.records {
				e, err := d.Next()
				if err != nil {
					t.Fatalf("record %d: %v", i, err)
				}
				if string(e.Message()) != "x" {
					t.Fatalf("record %d message %q", i, e.Message())
				}
				e.Release()
			}
			if e, err := d.Next(); !errors.Is(err, tt.want) || e != nil {
				t.Fatalf("Next = %v, %v; want nil, %v", e, err, tt.want)
			}
		})
	}
}

func TestReusedEventsCarryNothingOver(t *testing.T) {
	long := encodeRecord(time.Unix(5, 0), 4, -1, 9, strings.Repeat("\xff\x41", messageLen/2))
	short := encodeRecord(time.Unix(0, 0), 7, 0, 0, "")
	d := NewDecoder(bytes.NewReader(append(slices.Clone(long), short...)), nil)
	e, err := d.Next()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(e.Message()); n != 2*messageLen {
		t.Fatalf("worst-case message is %d bytes, want %d", n, 2*messageLen)
	}
	e.Release()
	e, err = d.Next()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Release()
	if got := toRecord(e); got != (record{time.Unix(0, 0).UTC(), contract.LevelUnknown, 0, 0, ""}) {
		t.Fatalf("second event = %+v", got)
	}
}

// The cleaned message is what strings.ToValidUTF8 makes of the bytes before
// the first NUL, for any bytes at all.
func TestCleanMessageMatchesToValidUTF8(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Bias towards bytes that make interesting UTF-8: ASCII, NUL, leads and continuations.
		msg := rapid.SliceOfN(rapid.SampledFrom([]byte{0, 'a', 0x80, 0xBF, 0xC2, 0xC3, 0xE0, 0xE2, 0xED, 0xEF, 0xF0, 0xF4, 0xF5, 0xFF, 0xA0, 0x9F}), 0, messageLen).Draw(t, "msg")
		raw := msg
		if i := bytes.IndexByte(raw, 0); i >= 0 {
			raw = raw[:i]
		}
		want := strings.ToValidUTF8(string(raw), "\uFFFD")
		var dst [maxMessageBytes]byte
		if got := string(dst[:cleanMessage(dst[:], msg)]); got != want {
			t.Fatalf("cleanMessage(%q) = %q, want %q", msg, got, want)
		}
	})
}

// goldenRecord is one line of kernel/testdata/records.json: the values the C
// generator put into a record, which the decoder must recover.
type goldenRecord struct {
	Timestamp   contract.Timestamp `json:"timestamp"`
	TimestampNS int64              `json:"timestamp_ns"`
	Level       string             `json:"level"`
	ErrorCode   int32              `json:"error_code"`
	FlowID      uint32             `json:"flow_id"`
	Message     string             `json:"message"`
}

// TestDecodeRecordMatchesGolden decodes records written by the real generator
// (make -C kernel golden), including its hand-built edge records, and checks
// every field against the JSON the generator wrote from its own values.
func TestDecoderMatchesGolden(t *testing.T) {
	bin, err := os.ReadFile("../kernel/testdata/records.bin")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../kernel/testdata/records.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []goldenRecord
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) == 0 {
		t.Fatal("no golden records")
	}
	// Through the decoder, as from the socket: framing and the clean end are checked too.
	d := NewDecoder(bytes.NewReader(bin), nil)
	unknown := int64(0)
	for i, w := range want {
		e, err := d.Next()
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		got := goldenRecord{contract.NewTimestamp(e.Timestamp), e.Timestamp.UnixNano(), e.Level, e.ErrorCode, e.FlowID, string(e.Message())}
		e.Release()
		if !got.Timestamp.Equal(w.Timestamp.Time) || got.TimestampNS != w.TimestampNS || got.Level != w.Level ||
			got.ErrorCode != w.ErrorCode || got.FlowID != w.FlowID || got.Message != w.Message {
			t.Fatalf("record %d:\n got %+v\nwant %+v", i, got, w)
		}
		if w.Level == contract.LevelUnknown {
			unknown++
		}
	}
	if _, err := d.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("after the last record: %v, want io.EOF", err)
	}
	if d.UnknownLevels() != unknown || unknown == 0 {
		t.Fatalf("unknown levels = %d, want %d (and some)", d.UnknownLevels(), unknown)
	}
}

// loopReader serves the same bytes forever without allocating.
type loopReader struct {
	b   []byte
	off int
}

func (l *loopReader) Read(p []byte) (int, error) {
	n := copy(p, l.b[l.off:])
	l.off = (l.off + n) % len(l.b)
	return n, nil
}

func goldenStream(tb testing.TB) *loopReader {
	tb.Helper()
	bin, err := os.ReadFile("../kernel/testdata/records.bin")
	if err != nil {
		tb.Fatal(err)
	}
	return &loopReader{b: bin}
}

// BenchmarkDecoder decodes the golden records round and round: 0 allocs/op.
func BenchmarkDecoder(b *testing.B) {
	d := NewDecoder(goldenStream(b), nil)
	b.ReportAllocs()
	b.SetBytes(RecordSize)
	for b.Loop() {
		e, err := d.Next()
		if err != nil {
			b.Fatal(err)
		}
		e.Release()
	}
}

func TestDecodersShareALiveUnknownCounter(t *testing.T) {
	var shared atomic.Int64
	odd := encodeRecord(time.Unix(0, 0), 9, 0, 0, "")
	a := NewDecoder(bytes.NewReader(odd), &shared)
	b := NewDecoder(bytes.NewReader(odd), &shared)
	for _, d := range []*Decoder{a, b} {
		e, err := d.Next()
		if err != nil {
			t.Fatal(err)
		}
		e.Release()
	}
	if shared.Load() != 2 || a.UnknownLevels() != 2 {
		t.Fatalf("shared = %d, a = %d; want 2", shared.Load(), a.UnknownLevels())
	}
}

func TestEventMisuseAfterReleasePanics(t *testing.T) {
	expectPanic := func(name string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s did not panic", name)
			}
		}()
		f()
	}
	e, err := NewDecoder(bytes.NewReader(encodeRecord(time.Unix(0, 0), 1, 0, 0, "x")), nil).Next()
	if err != nil {
		t.Fatal(err)
	}
	e.Release()
	expectPanic("Message after Release", func() { _ = e.Message() })
	expectPanic("a second Release", e.Release)
}

func TestCleanMessageReadsAtMostOneMessage(t *testing.T) {
	var dst [maxMessageBytes]byte
	long := bytes.Repeat([]byte{0xFF, 'a'}, messageLen) // twice too long, worst case
	if n := cleanMessage(dst[:], long); n != 2*messageLen {
		t.Fatalf("wrote %d bytes, want %d", n, 2*messageLen)
	}
}

func TestReadUintAndSignExtendAtEverySize(t *testing.T) {
	b := []byte{0xFE, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	for _, tc := range []struct {
		size     int
		unsigned uint64
	}{{1, 0xFE}, {2, 0xFFFE}, {4, 0xFFFFFFFE}, {8, 0xFFFFFFFFFFFFFFFE}} {
		if got := readUint(b, tc.size); got != tc.unsigned {
			t.Errorf("readUint size %d = %#x, want %#x", tc.size, got, tc.unsigned)
		}
		if got := int64(signExtend(tc.unsigned, tc.size)); got != -2 { //nolint:gosec // G115: checking the bits.
			t.Errorf("signExtend size %d = %d, want -2", tc.size, got)
		}
	}
	if got := signExtend(0x7F, 1); got != 0x7F {
		t.Errorf("signExtend(0x7F, 1) = %#x, want 0x7f", got)
	}
}
