package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeBatchMatchesPlainDecodingForAValidBatch(t *testing.T) {
	data, err := os.ReadFile("testdata/example_batch.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBatch(data)
	if err != nil {
		t.Fatal(err)
	}
	var want Batch
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if got.InvalidItems != 0 || !reflect.DeepEqual(got.Batch, want) {
		t.Fatalf("DecodeBatch = %+v (invalid %d), want %+v", got.Batch, got.InvalidItems, want)
	}
}

func TestDecodeBatchRejectsABadEnvelope(t *testing.T) {
	const drone = `"firmware_ver":"1.0","home_location":{"lat":1,"lon":2}`
	tests := map[string]string{
		"not JSON":              `{"v":`,
		"not an object":         `[1]`,
		"missing v":             `{"drone_id":"d","boot_id":"b","batch_seq":1,` + drone + `}`,
		"missing drone_id":      `{"v":1,"boot_id":"b","batch_seq":1,` + drone + `}`,
		"empty drone_id":        `{"v":1,"drone_id":"","boot_id":"b","batch_seq":1,` + drone + `}`,
		"missing boot_id":       `{"v":1,"drone_id":"d","batch_seq":1,` + drone + `}`,
		"missing batch_seq":     `{"v":1,"drone_id":"d","boot_id":"b",` + drone + `}`,
		"missing firmware_ver":  `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"home_location":{"lat":1,"lon":2}}`,
		"empty firmware_ver":    `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"","home_location":{"lat":1,"lon":2}}`,
		"missing home_location": `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0"}`,
		"null home_location":    `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":null}`,
		"empty home_location":   `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":{}}`,
		"home_location no lon":  `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":{"lat":52}}`,
		"home_location no lat":  `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":{"lon":4}}`,
		"logs not a list":       `{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,` + drone + `,"logs":{}}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeBatch([]byte(body)); !errors.Is(err, ErrInvalidEnvelope) {
				t.Fatalf("err = %v, want ErrInvalidEnvelope", err)
			}
		})
	}
}

const (
	goodLog    = `{"seq":1,"source":"kernel","level":"INFO","timestamp":"2026-12-07T10:00:00.000Z","message":"ok"}`
	goodFrame  = `{"seq":1,"timestamp":"2026-12-07T10:00:00.000Z","location":{"lat":1,"lon":2},"battery_pct":0,"signal_dbm":-70,"motor_temp_c":20,"status":"IDLE"}`
	goodReport = `{"command_id":"c1","state":"received","timestamp":"2026-12-07T10:00:00.000Z"}`
)

func batchWith(logs, frames, reports []string) []byte {
	return fmt.Appendf(nil, `{"v":1,"drone_id":"drn-0001","boot_id":"b","batch_seq":7,"firmware_ver":"1.0","home_location":{"lat":1,"lon":2},"logs":[%s],"telemetry":[%s],"command_reports":[%s]}`,
		strings.Join(logs, ","), strings.Join(frames, ","), strings.Join(reports, ","))
}

func TestDecodeBatchDropsInvalidItemsAndKeepsTheRest(t *testing.T) {
	tests := []struct {
		name    string
		logs    []string
		frames  []string
		reports []string
		wantErr string
	}{
		{name: "log without seq", logs: []string{`{"source":"kernel","level":"INFO","timestamp":"2026-12-07T10:00:00Z","message":"x"}`}, wantErr: "logs[0]: missing seq"},
		{name: "log with negative seq", logs: []string{`{"seq":-1,"source":"server","level":"WARN","timestamp":"2026-12-07T10:00:00Z","message":"x"}`}, wantErr: "seq -1 is negative"},
		{name: "log with null timestamp", logs: []string{`{"seq":1,"source":"kernel","level":"INFO","timestamp":null,"message":"x"}`}, wantErr: "missing timestamp"},
		{name: "log with bad timestamp", logs: []string{`{"seq":1,"source":"kernel","level":"INFO","timestamp":"soon","message":"x"}`}, wantErr: "timestamp"},
		{name: "log without message", logs: []string{`{"seq":1,"source":"kernel","level":"INFO","timestamp":"2026-12-07T10:00:00Z"}`}, wantErr: "missing message"},
		{name: "log that is not an object", logs: []string{`42`}, wantErr: "logs[0]"},
		{name: "frame without battery", frames: []string{`{"seq":1,"timestamp":"2026-12-07T10:00:00Z","location":{"lat":1,"lon":2},"signal_dbm":-70,"motor_temp_c":20,"status":"IDLE"}`}, wantErr: "telemetry[0]: missing battery_pct"},
		{name: "frame without location", frames: []string{`{"seq":1,"timestamp":"2026-12-07T10:00:00Z","battery_pct":50,"signal_dbm":-70,"motor_temp_c":20,"status":"IDLE"}`}, wantErr: "missing location"},
		{name: "frame with negative seq", frames: []string{`{"seq":-3,"timestamp":"2026-12-07T10:00:00Z","location":{"lat":1,"lon":2},"battery_pct":50,"signal_dbm":-70,"motor_temp_c":20,"status":"IDLE"}`}, wantErr: "seq -3 is negative"},
		{name: "frame with a string battery", frames: []string{`{"seq":1,"timestamp":"2026-12-07T10:00:00Z","location":{"lat":1,"lon":2},"battery_pct":"x","signal_dbm":-70,"motor_temp_c":20,"status":"IDLE"}`}, wantErr: "telemetry[0]"},
		{name: "report without state", reports: []string{`{"command_id":"c1","timestamp":"2026-12-07T10:00:00Z"}`}, wantErr: "command_reports[0]: missing state"},
		{name: "report that is not an object", reports: []string{`"x"`}, wantErr: "command_reports[0]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeBatch(batchWith(
				append(tt.logs, goodLog), append(tt.frames, goodFrame), append(tt.reports, goodReport)))
			if err != nil {
				t.Fatalf("envelope rejected: %v", err)
			}
			if got.InvalidItems != 1 || len(got.ItemErrors) != 1 || !strings.Contains(got.ItemErrors[0].Error(), tt.wantErr) {
				t.Fatalf("invalid=%d errors=%v, want 1 error containing %q", got.InvalidItems, got.ItemErrors, tt.wantErr)
			}
			if byKind := [3]int{got.InvalidLogs, got.InvalidFrames, got.InvalidReports}; byKind != [3]int{len(tt.logs), len(tt.frames), len(tt.reports)} {
				t.Fatalf("invalid logs, frames, reports = %v", byKind)
			}
			if len(got.Logs) != 1 || len(got.Telemetry) != 1 || len(got.CommandReports) != 1 {
				t.Fatalf("kept %d logs, %d frames, %d reports; want the valid one of each",
					len(got.Logs), len(got.Telemetry), len(got.CommandReports))
			}
		})
	}
}

func TestDecodeBatchKeepsOptionalFieldsAndIgnoresUnknownOnes(t *testing.T) {
	got, err := DecodeBatch(batchWith([]string{
		`{"seq":0,"source":"agent","level":"WARN","timestamp":"2026-12-07T10:00:00Z","message":"m","error_code":-5,"flow_id":9,"future":true}`,
	}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	l := got.Logs[0]
	if got.InvalidItems != 0 || l.Seq != 0 || l.ErrorCode != -5 || l.FlowID != 9 || l.Location != nil || l.FirmwareVer != "" {
		t.Fatalf("log = %+v, invalid = %d", l, got.InvalidItems)
	}
}

// The drop counts are optional: a batch carries its agent's totals per
// level, and a frame the logs dropped since the previous frame.
func TestDecodeBatchKeepsDropCounts(t *testing.T) {
	frame := `{"seq":3,"timestamp":"2026-12-07T10:00:00Z","location":{"lat":1,"lon":2},` +
		`"battery_pct":50,"signal_dbm":-70,"motor_temp_c":30,"status":"IDLE"`
	got, err := DecodeBatch([]byte(`{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":{"lat":1,"lon":2},"dropped":{"DEBUG":7,"INFO":1},` +
		`"telemetry":[` + frame + `,"logs_dropped":4},` + frame + `}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Dropped, map[string]int64{"DEBUG": 7, "INFO": 1}) ||
		got.Telemetry[0].LogsDropped != 4 || got.Telemetry[1].LogsDropped != 0 {
		t.Fatalf("dropped = %v, frames = %+v", got.Dropped, got.Telemetry)
	}
	if b, err := DecodeBatch([]byte(`{"v":1,"drone_id":"d","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":{"lat":1,"lon":2}}`)); err != nil || b.Dropped != nil {
		t.Fatalf("batch without drops: %+v, %v", b.Batch, err)
	}
	encoded, encErr := json.Marshal(Batch{Telemetry: []TelemetryFrame{{}}})
	if encErr != nil || strings.Contains(string(encoded), "dropped") {
		t.Fatalf("zero drop counts are encoded: %s, %v", encoded, encErr)
	}
}

func TestDecodeBatchCapsItemErrorsButCountsAll(t *testing.T) {
	bad := make([]string, maxItemErrors+5)
	for i := range bad {
		bad[i] = `{}`
	}
	got, err := DecodeBatch(batchWith(bad, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if got.InvalidItems != len(bad) || len(got.ItemErrors) != maxItemErrors {
		t.Fatalf("invalid=%d errors=%d, want %d and %d", got.InvalidItems, len(got.ItemErrors), len(bad), maxItemErrors)
	}
}
