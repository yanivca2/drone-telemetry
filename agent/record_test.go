package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
		check func(t *testing.T, r Record)
	}{
		{
			name: "all fields",
			args: []string{strconv.FormatInt(ts.UnixNano(), 10), "3", "-17", "4021", "dma timeout"},
			check: func(t *testing.T, r Record) {
				want := Record{Timestamp: ts, Level: contract.LevelError, ErrorCode: -17, FlowID: 4021, Message: "dma timeout"}
				if r != want {
					t.Fatalf("got %+v\nwant %+v", r, want)
				}
			},
		},
		{
			name: "zero values and CRITICAL",
			args: []string{"0", "4", "0", "0", ""},
			check: func(t *testing.T, r Record) {
				if r.Level != contract.LevelCritical || r.Message != "" || !r.Timestamp.Equal(time.Unix(0, 0)) {
					t.Fatalf("got %+v", r)
				}
			},
		},
		{
			name: "unknown level",
			args: []string{"0", "9", "0", "0", "odd"},
			check: func(t *testing.T, r Record) {
				if r.Level != contract.LevelUnknown {
					t.Fatalf("level = %q, want UNKNOWN", r.Level)
				}
			},
		},
		{
			name: "message fills the array with no NUL",
			args: []string{"0", "1", "0", "4294967295", "--fill"},
			check: func(t *testing.T, r Record) {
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
			tt.check(t, DecodeRecord(out))
		})
	}
}

func TestDecodeRecordReplacesInvalidUTF8(t *testing.T) {
	b := encodeRecord(time.Unix(0, 0), 1, 0, 0, "ok \xff\xfe end")
	if got := DecodeRecord(b).Message; got != "ok � end" {
		t.Fatalf("message = %q", got)
	}
}

func TestDecodeRecordLevels(t *testing.T) {
	for id, want := range []string{"DEBUG", "INFO", "WARN", "ERROR", "CRITICAL", "UNKNOWN"} {
		if got := DecodeRecord(encodeRecord(time.Unix(0, 0), uint8(id), 0, 0, "")).Level; got != want {
			t.Errorf("level %d = %s, want %s", id, got, want)
		}
	}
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
func TestDecodeRecordMatchesGolden(t *testing.T) {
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
	if len(bin)%RecordSize != 0 || len(bin)/RecordSize != len(want) || len(want) == 0 {
		t.Fatalf("%d bytes of records for %d JSON entries", len(bin), len(want))
	}
	for i, w := range want {
		r := DecodeRecord(bin[i*RecordSize:])
		got := goldenRecord{contract.NewTimestamp(r.Timestamp), r.Timestamp.UnixNano(), r.Level, r.ErrorCode, r.FlowID, r.Message}
		if !got.Timestamp.Equal(w.Timestamp.Time) || got.TimestampNS != w.TimestampNS || got.Level != w.Level || got.ErrorCode != w.ErrorCode ||
			got.FlowID != w.FlowID || got.Message != w.Message {
			t.Fatalf("record %d:\n got %+v\nwant %+v", i, got, w)
		}
	}
}
