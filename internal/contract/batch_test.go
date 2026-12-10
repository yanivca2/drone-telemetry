package contract

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

// The high-level design's example batch decodes into the contract types with
// no unknown fields and encodes back to the same JSON.
func TestExampleBatchRoundTrips(t *testing.T) {
	original, err := os.ReadFile("testdata/example_batch.json")
	if err != nil {
		t.Fatal(err)
	}

	dec := json.NewDecoder(bytes.NewReader(original))
	dec.DisallowUnknownFields()
	var batch Batch
	if err = dec.Decode(&batch); err != nil {
		t.Fatalf("decode example batch: %v", err)
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("encode batch: %v", err)
	}

	var want, got any
	if err := json.Unmarshal(original, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip changed the batch\n got: %s\nwant: %s", encoded, compactJSON(t, original))
	}

	// Spot-check that values landed in the right Go fields.
	if batch.V != Version || batch.DroneID != "drn-0042" || batch.BatchSeq != 913 ||
		batch.FirmwareVer != "1.4.2" || batch.HomeLocation != (Location{Lat: 52.35, Lon: 4.91}) {
		t.Errorf("envelope = %+v", batch)
	}
	log := batch.Logs[0]
	if log.Level != LevelError || log.Source != SourceKernel || log.ErrorCode != 17 || log.FlowID != 4021 ||
		log.Location == nil || *log.Location != (Location{Lat: 52.37, Lon: 4.89}) {
		t.Errorf("log = %+v", log)
	}
	if want := time.Date(2026, 12, 7, 10, 41, 3, 120e6, time.UTC); !log.Timestamp.Equal(want) {
		t.Errorf("log timestamp = %v, want %v", log.Timestamp, want)
	}
	if f := batch.Telemetry[0]; f.Status != StatusFlying || f.BatteryPct != 63.5 || f.SignalDBm != -71 {
		t.Errorf("telemetry = %+v", f)
	}
	if r := batch.CommandReports[0]; r.State != CommandReceived || r.Detail != "" {
		t.Errorf("command report = %+v", r)
	}
}

func TestEmptyListsAreOmitted(t *testing.T) {
	b := Batch{V: Version, DroneID: "drn-0001", BootID: "b", BatchSeq: 1, FirmwareVer: "1.0", HomeLocation: Location{Lat: 1, Lon: 2}}
	got, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"v":1,"drone_id":"drn-0001","boot_id":"b","batch_seq":1,"firmware_ver":"1.0","home_location":{"lat":1,"lon":2}}`; string(got) != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

// A server-written log has no location or firmware and a negative seq.
func TestServerLogOmitsOptionalFields(t *testing.T) {
	l := LogEntry{Seq: ServerSeq, Source: SourceServer, Level: LevelWarn,
		Timestamp: NewTimestamp(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)), Message: "drone restarted"}
	got, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"seq":-1,"source":"server","level":"WARN","timestamp":"2026-12-07T10:00:00.000Z","error_code":0,"flow_id":0,"message":"drone restarted"}`
	if string(got) != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func compactJSON(t *testing.T, data []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// Levels and Sources list every level and source constant, each once, and
// IsLevel and IsSource know exactly those.
func TestLevelsAndSources(t *testing.T) {
	for _, l := range []string{LevelDebug, LevelInfo, LevelWarn, LevelError, LevelCritical, LevelUnknown} {
		if !IsLevel(l) {
			t.Errorf("IsLevel(%q) = false", l)
		}
	}
	if len(Levels) != 6 || IsLevel("debug") || IsLevel("") {
		t.Errorf("Levels = %v; IsLevel accepts a level that is not one", Levels)
	}
	for _, s := range []string{SourceKernel, SourceAgent, SourceServer} {
		if !IsSource(s) {
			t.Errorf("IsSource(%q) = false", s)
		}
	}
	if len(Sources) != 3 || IsSource("Kernel") || IsSource("") {
		t.Errorf("Sources = %v; IsSource accepts a source that is not one", Sources)
	}
}
