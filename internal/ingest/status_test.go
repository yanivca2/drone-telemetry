package ingest

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"drone-telemetry/internal/contract"
)

// routerFunc adapts a function to Router.
type routerFunc func(*contract.DecodedBatch) error

func (f routerFunc) Route(b *contract.DecodedBatch) error { return f(b) }

func envelope(fields string) string {
	return `{"v":1,"drone_id":"drn-0001","boot_id":"` + testBoot + `","batch_seq":0,` + droneFields + fields + `}`
}

// The "Done when" check: each answer of the ingest API, from a table.
func TestIngestStatusCodes(t *testing.T) {
	t.Parallel()
	okBatch := batch("drn-0001", []string{logJSON(0, "a")}, []string{frameJSON(0)})
	tests := []struct {
		name       string
		body       string
		gzip       bool
		encoding   string
		router     error // what Route returns
		backedUp   bool
		draining   bool
		want       int
		result     string
		retryAfter bool
	}{
		{name: "accepted", body: okBatch, want: http.StatusAccepted, result: ResultAccepted},
		{name: "accepted gzipped", body: okBatch, gzip: true, want: http.StatusAccepted, result: ResultAccepted},
		{name: "accepted with no items", body: envelope(""), want: http.StatusAccepted, result: ResultAccepted},
		{name: "not JSON", body: "{", want: http.StatusBadRequest, result: ResultInvalid},
		{name: "missing batch_seq", body: `{"v":1,"drone_id":"drn-0001","boot_id":"` + testBoot + `",` + droneFields + `}`, want: http.StatusBadRequest, result: ResultInvalid},
		{name: "missing firmware_ver", body: strings.Replace(envelope(""), `"firmware_ver":"1.0.0",`, "", 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "firmware_ver with NUL", body: strings.Replace(envelope(""), `"1.0.0"`, `"1.0\u0000"`, 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "missing home_location", body: strings.Replace(envelope(""), `,"home_location":{"lat":52.3,"lon":4.8}`, "", 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "home latitude out of range", body: strings.Replace(envelope(""), `"lat":52.3`, `"lat":-91`, 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "home longitude out of range", body: strings.Replace(envelope(""), `"lon":4.8`, `"lon":180.5`, 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "unsupported version", body: strings.Replace(envelope(""), `"v":1`, `"v":2`, 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "drone_id with a space", body: strings.Replace(envelope(""), "drn-0001", "drn 0001", 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "drone_id starting with a dash", body: strings.Replace(envelope(""), "drn-0001", "-drn", 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "drone_id too long", body: strings.Replace(envelope(""), "drn-0001", strings.Repeat("d", 65), 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "boot_id not a UUID", body: strings.Replace(envelope(""), testBoot, "boot-1", 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "boot_id with a bad hyphen", body: strings.Replace(envelope(""), testBoot, strings.Replace(testBoot, "-", "x", 1), 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "boot_id with a non-hex digit", body: strings.Replace(envelope(""), testBoot, "g"+testBoot[1:], 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "negative batch_seq", body: strings.Replace(envelope(""), `"batch_seq":0`, `"batch_seq":-1`, 1), want: http.StatusBadRequest, result: ResultInvalid},
		{name: "unknown encoding", body: okBatch, encoding: "br", want: http.StatusUnsupportedMediaType, result: ResultInvalid},
		{name: "body too large", body: batch("drn-0001", []string{logJSON(0, strings.Repeat("x", 5000))}, nil), want: http.StatusRequestEntityTooLarge, result: ResultTooLarge},
		{name: "decompresses too large", body: envelope(`,"pad":"` + strings.Repeat("x", 1<<17) + `"`), gzip: true, want: http.StatusRequestEntityTooLarge, result: ResultTooLarge},
		{name: "backed up, even with a malformed body", body: "{", backedUp: true, want: http.StatusServiceUnavailable, result: ResultUnavailable, retryAfter: true},
		{name: "shard inbox full", body: okBatch, router: ErrBusy, want: http.StatusTooManyRequests, result: ResultBusy, retryAfter: true},
		{name: "router failure", body: okBatch, router: errors.New("closed"), want: http.StatusServiceUnavailable, result: ResultUnavailable, retryAfter: true},
		{name: "database writes backed up", body: okBatch, backedUp: true, want: http.StatusServiceUnavailable, result: ResultUnavailable, retryAfter: true},
		{name: "shutting down", body: okBatch, draining: true, want: http.StatusServiceUnavailable, result: ResultUnavailable, retryAfter: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			routed := 0
			h := &Handler{
				MaxBody: 4096, MaxDecompressed: 1 << 16, Logger: slog.New(slog.DiscardHandler),
				Router:         routerFunc(func(*contract.DecodedBatch) error { routed++; return tt.router }),
				WritesBackedUp: func() bool { return tt.backedUp },
			}
			if tt.draining {
				h.Drain()
			}
			var rec *httptest.ResponseRecorder
			switch {
			case tt.gzip:
				rec = postEncoded(h, "gzip", gzipped(t, tt.body))
			case tt.encoding != "":
				rec = postEncoded(h, tt.encoding, tt.body)
			default:
				rec = post(h, tt.body)
			}
			if rec.Code != tt.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
			if got := rec.Header().Get("Retry-After"); (got == "1") != tt.retryAfter {
				t.Errorf("Retry-After = %q, want it set: %v", got, tt.retryAfter)
			}
			if wantRouted := tt.want == http.StatusAccepted || tt.router != nil; (routed == 1) != wantRouted {
				t.Errorf("routed %d times", routed)
			}
			st := h.Stats()
			for result, n := range st.Batches {
				if want := map[bool]int64{true: 1}[result == tt.result]; n != want {
					t.Errorf("batches[%s] = %d, want %d", result, n, want)
				}
			}
		})
	}
}

func TestIngestDropsAndCountsInvalidItems(t *testing.T) {
	t.Parallel()
	frame := func(field, value string) string {
		return strings.Replace(frameJSON(9), fmt.Sprintf(`"%s":`, field), fmt.Sprintf(`"%s":%s,"_old_%s":`, field, value, field), 1)
	}
	logWith := func(field, value string) string {
		return strings.Replace(logJSON(9, "x"), fmt.Sprintf(`"%s":`, field), fmt.Sprintf(`"%s":%s,"_old_%s":`, field, value, field), 1)
	}
	invalid := []struct {
		name string
		log  string
		tel  string
		rep  string
	}{
		{name: "log from the server", log: logWith("source", `"server"`)},
		{name: "log with unknown source", log: logWith("source", `"cloud"`)},
		{name: "log with unknown level", log: logWith("level", `"TRACE"`)},
		{name: "log message with NUL", log: logWith("message", `"a\u0000b"`)},
		{name: "log firmware with NUL", log: strings.Replace(logJSON(9, "x"), `"message"`, `"firmware_ver":"1\u0000","message"`, 1)},
		{name: "log latitude out of range", log: strings.Replace(logJSON(9, "x"), `"message"`, `"location":{"lat":91,"lon":0},"message"`, 1)},
		{name: "battery above 100", tel: frame("battery_pct", "100.5")},
		{name: "battery below 0", tel: frame("battery_pct", "-1")},
		{name: "signal above 0", tel: frame("signal_dbm", "1")},
		{name: "signal below -200", tel: frame("signal_dbm", "-201")},
		{name: "motor temperature too high", tel: frame("motor_temp_c", "301")},
		{name: "motor temperature too low", tel: frame("motor_temp_c", "-101")},
		{name: "unknown status", tel: frame("status", `"HOVERING"`)},
		{name: "negative logs_dropped", tel: strings.Replace(frameJSON(9), `"status"`, `"logs_dropped":-1,"status"`, 1)},
		{name: "longitude out of range", tel: frame("location", `{"lat":0,"lon":-180.5}`)},
		{name: "latitude out of range", tel: frame("location", `{"lat":-90.5,"lon":0}`)},
		{name: "report with bad command_id", rep: `{"command_id":"c1","state":"received","timestamp":"2026-12-08T12:00:00Z"}`},
		{name: "report with unknown state", rep: `{"command_id":"` + testBoot + `","state":"done","timestamp":"2026-12-08T12:00:00Z"}`},
		{name: "report detail with NUL", rep: `{"command_id":"` + testBoot + `","state":"failed","detail":"x\u0000","timestamp":"2026-12-08T12:00:00Z"}`},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got *contract.DecodedBatch
			h := &Handler{MaxBody: 1 << 16, Logger: slog.New(slog.DiscardHandler),
				Router: routerFunc(func(b *contract.DecodedBatch) error { got = b; return nil })}
			logs, frames, reports := []string{logJSON(0, "ok")}, []string{frameJSON(0)}, []string{
				`{"command_id":"` + testBoot + `","state":"completed","timestamp":"2026-12-08T12:00:00Z"}`}
			for item, list := range map[string]*[]string{tt.log: &logs, tt.tel: &frames, tt.rep: &reports} {
				if item != "" {
					*list = append(*list, item)
				}
			}
			body := envelope(fmt.Sprintf(`,"logs":[%s],"telemetry":[%s],"command_reports":[%s]`,
				strings.Join(logs, ","), strings.Join(frames, ","), strings.Join(reports, ",")))
			if rec := post(h, body); rec.Code != http.StatusAccepted {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if len(got.Logs) != 1 || len(got.Telemetry) != 1 || len(got.CommandReports) != 1 || got.InvalidItems != 1 {
				t.Fatalf("routed %d logs, %d frames, %d reports with %d invalid; want the valid one of each and 1 invalid",
					len(got.Logs), len(got.Telemetry), len(got.CommandReports), got.InvalidItems)
			}
			kind := map[bool]string{tt.log != "": ItemLog, tt.tel != "": ItemTelemetry, tt.rep != "": ItemCommandReport}[true]
			if st := h.Stats(); st.InvalidItems != 1 || st.InvalidByKind[kind] != 1 {
				t.Fatalf("invalid items counted = %d (%v), want 1 %s", st.InvalidItems, st.InvalidByKind, kind)
			}
		})
	}
}

func TestIngestKeepsTheFirstItemErrorsOnly(t *testing.T) {
	t.Parallel()
	var got *contract.DecodedBatch
	h := &Handler{MaxBody: 1 << 16, Logger: slog.New(slog.DiscardHandler),
		Router: routerFunc(func(b *contract.DecodedBatch) error { got = b; return nil })}
	var frames []string
	for i := range 15 {
		frames = append(frames, strings.Replace(frameJSON(i), `"battery_pct":50`, `"battery_pct":150`, 1))
	}
	if rec := post(h, envelope(`,"telemetry":[`+strings.Join(frames, ",")+`]`)); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d", rec.Code)
	}
	if got.InvalidItems != 15 || len(got.ItemErrors) != maxItemErrors || !strings.Contains(got.ItemErrors[0].Error(), "telemetry seq 0: battery_pct") {
		t.Fatalf("invalid %d, errors %v", got.InvalidItems, got.ItemErrors)
	}
}

// A batch turned away comes back unchanged: its invalid items are counted
// once, when it is accepted.
func TestIngestCountsInvalidItemsOnceAccepted(t *testing.T) {
	t.Parallel()
	busy := true
	h := &Handler{MaxBody: 1 << 16, Logger: slog.New(slog.DiscardHandler),
		Router: routerFunc(func(*contract.DecodedBatch) error {
			if busy {
				return ErrBusy
			}
			return nil
		})}
	body := envelope(`,"telemetry":[` + strings.Replace(frameJSON(1), `"battery_pct":50`, `"battery_pct":150`, 1) + `]`)
	for range 3 {
		if rec := post(h, body); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
	}
	if n := h.Stats().InvalidItems; n != 0 {
		t.Fatalf("invalid items counted while busy = %d, want 0", n)
	}
	busy = false
	if rec := post(h, body); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202", rec.Code)
	}
	if n := h.Stats().InvalidItems; n != 1 {
		t.Fatalf("invalid items counted = %d, want 1", n)
	}
}

// Drop counts are repeated in every batch of a boot, so a bad entry is
// dropped and counted, never the batch.
func TestIngestDropsBadDropCounts(t *testing.T) {
	t.Parallel()
	var got *contract.DecodedBatch
	h := &Handler{MaxBody: 1 << 16, Logger: slog.New(slog.DiscardHandler),
		Router: routerFunc(func(b *contract.DecodedBatch) error { got = b; return nil })}
	if rec := post(h, envelope(`,"dropped":{"DEBUG":4,"TRACE":1,"INFO":-1}`)); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(got.Dropped) != 1 || got.Dropped["DEBUG"] != 4 || got.InvalidItems != 2 || h.Stats().InvalidByKind[ItemDropCount] != 2 {
		t.Fatalf("dropped = %v with %d invalid; want DEBUG only and 2 invalid", got.Dropped, got.InvalidItems)
	}
}

// Values on the edge of each range are accepted.
func TestIngestAcceptsBoundaryValues(t *testing.T) {
	t.Parallel()
	var got *contract.DecodedBatch
	h := &Handler{MaxBody: 1 << 16, Logger: slog.New(slog.DiscardHandler),
		Router: routerFunc(func(b *contract.DecodedBatch) error { got = b; return nil })}
	var frames []string
	for i, v := range []struct{ battery, signal, temp, lat, lon float64 }{
		{0, 0, -100, 90, 180},
		{100, -200, 300, -90, -180},
	} {
		frames = append(frames, fmt.Sprintf(`{"seq":%d,"timestamp":"2026-12-08T12:00:00Z","location":{"lat":%v,"lon":%v},"battery_pct":%v,"signal_dbm":%v,"motor_temp_c":%v,"status":"CHARGING"}`,
			i, v.lat, v.lon, v.battery, v.signal, v.temp))
	}
	if rec := post(h, envelope(`,"telemetry":[`+strings.Join(frames, ",")+`]`)); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(got.Telemetry) != 2 || got.InvalidItems != 0 {
		t.Fatalf("accepted %d frames, %d invalid: %v", len(got.Telemetry), got.InvalidItems, got.ItemErrors)
	}
}
