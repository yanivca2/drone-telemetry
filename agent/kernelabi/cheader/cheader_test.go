//go:build cgo

package cheader

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"drone-telemetry/agent/kernelabi"
)

// The generated constants the decoder uses equal the layout of the header,
// read with cgo.
func TestGeneratedLayoutMatchesHeader(t *testing.T) {
	l := Read()
	want := map[string][2]int{
		"Timestamp": {kernelabi.TimestampOffset, kernelabi.TimestampSize},
		"LogLevel":  {kernelabi.LogLevelOffset, kernelabi.LogLevelSize},
		"ErrorCode": {kernelabi.ErrorCodeOffset, kernelabi.ErrorCodeSize},
		"FlowID":    {kernelabi.FlowIDOffset, kernelabi.FlowIDSize},
		"Message":   {kernelabi.MessageOffset, kernelabi.MessageSize},
	}
	if l.RecordSize != kernelabi.RecordSize {
		t.Errorf("RecordSize = %d, header says %d", kernelabi.RecordSize, l.RecordSize)
	}
	if len(l.Fields) != len(want) {
		t.Fatalf("header has %d fields, generated layout %d", len(l.Fields), len(want))
	}
	for _, f := range l.Fields {
		if got := want[f.Name]; got != [2]int{f.Offset, f.Size} {
			t.Errorf("%s: generated offset %d size %d, header %d %d", f.Name, got[0], got[1], f.Offset, f.Size)
		}
	}
	if l.MessageLen != kernelabi.MessageLen || l.ErrorCodeSigned != kernelabi.ErrorCodeSigned {
		t.Errorf("MessageLen %d / signed %v, header %d / %v", kernelabi.MessageLen, kernelabi.ErrorCodeSigned, l.MessageLen, l.ErrorCodeSigned)
	}
	levels := map[string]int{
		"LevelDebug": kernelabi.LevelDebug, "LevelInfo": kernelabi.LevelInfo, "LevelWarn": kernelabi.LevelWarn,
		"LevelError": kernelabi.LevelError, "LevelCritical": kernelabi.LevelCritical,
	}
	for _, lv := range l.Levels {
		if levels[lv.Name] != lv.Value {
			t.Errorf("%s = %d, header %d", lv.Name, levels[lv.Name], lv.Value)
		}
	}
}

// The committed layout_gen.go is what `go generate ./agent/kernelabi` writes
// now, so CI fails when someone changes the header without regenerating.
func TestLayoutFileIsCurrent(t *testing.T) {
	want, err := Render(Read())
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../layout_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("agent/kernelabi/layout_gen.go is stale: run `go generate ./agent/kernelabi` and commit it\n--- want:\n%s", want)
	}
}

func TestCheckRejectsLayoutsTheDecoderCannotRead(t *testing.T) {
	good := Read()
	tests := []struct {
		name   string
		change func(l *Layout)
		want   string
	}{
		{"field past the end", func(l *Layout) { l.Fields[0].Offset = l.RecordSize }, "outside"},
		{"negative offset", func(l *Layout) { l.Fields[1].Offset = -1 }, "outside"},
		{"three-byte integer", func(l *Layout) { l.Fields[2].Size = 3 }, "1, 2, 4 or 8"},
		{"message size mismatch", func(l *Layout) { l.MessageLen++ }, "KERNEL_LOG_MESSAGE_LEN"},
		{"duplicate level", func(l *Layout) { l.Levels[1].Value = l.Levels[0].Value }, "share the value"},
		{"negative level", func(l *Layout) { l.Levels[0].Value = -1 }, "does not fit"},
		{"level too big for the field", func(l *Layout) { l.Levels[4].Value = 256 }, "does not fit"},
		{"32-bit timestamp", func(l *Layout) { setSize(l, "Timestamp", 4) }, "64-bit"},
		{"64-bit error_code", func(l *Layout) { setSize(l, "ErrorCode", 8) }, "int32"},
		{"unsigned 32-bit error_code", func(l *Layout) { setSize(l, "ErrorCode", 4); l.ErrorCodeSigned = false }, "int32"},
		{"64-bit flow_id", func(l *Layout) { setSize(l, "FlowID", 8) }, "uint32"},
		{"signed flow_id", func(l *Layout) { l.FlowIDSigned = true }, "uint32"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := good
			l.Fields = append([]Field(nil), good.Fields...)
			l.Levels = append([]Level(nil), good.Levels...)
			tt.change(&l)
			if err := l.Check(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Check = %v, want an error containing %q", err, tt.want)
			}
			if _, err := Render(l); err == nil {
				t.Fatal("Render accepted a bad layout")
			}
		})
	}
	if err := good.Check(); err != nil {
		t.Fatalf("the real header fails Check: %v", err)
	}

	// Narrower integers fit the contract.
	narrow := good
	narrow.Fields = append([]Field(nil), good.Fields...)
	narrow.ErrorCodeSigned = false
	setSize(&narrow, "ErrorCode", 2)
	setSize(&narrow, "FlowID", 1)
	if err := narrow.Check(); err != nil {
		t.Fatalf("a 16-bit unsigned error_code and 8-bit flow_id fail Check: %v", err)
	}
}

func setSize(l *Layout, name string, size int) {
	for i := range l.Fields {
		if l.Fields[i].Name == name {
			l.Fields[i].Size = size
		}
	}
}
