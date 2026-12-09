package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
)

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// fakeFleet is the shards' views, in drone ID order, and open alerts;
// ack answers Acknowledge.
type fakeFleet struct {
	views    []*fleet.DroneView
	open     []alerts.Alert
	resolved []string
	ack      func(droneID, alertID string) (alerts.Alert, error)
}

func (f *fakeFleet) RecentlyResolved(id string) bool { return slices.Contains(f.resolved, id) }

func (f *fakeFleet) OpenAlerts() []alerts.Alert { return slices.Clone(f.open) }

func (f *fakeFleet) Acknowledge(_ context.Context, droneID, alertID string) (alerts.Alert, error) {
	return f.ack(droneID, alertID)
}

func (f *fakeFleet) Summary() shard.FleetSummary {
	return shard.FleetSummary{Kind: shard.KindSummary, Total: len(f.views), Online: 1, At: t0}
}

func (f *fakeFleet) View(id string) (*fleet.DroneView, bool) {
	for _, v := range f.views {
		if v.DroneID == id {
			return v, true
		}
	}
	return nil, false
}

func (f *fakeFleet) Views() []*fleet.DroneView { return f.views }

// testFleet has drn-0001 … drn-0250: every third Offline, every fifth never
// heard from since the start (Unknown, no frame), the rest Online.
func testFleet() *fakeFleet {
	f := &fakeFleet{}
	for i := 1; i <= 250; i++ {
		v := &fleet.DroneView{DroneID: fmt.Sprintf("drn-%04d", i), Presence: fleet.Online, LastSeenAt: t0, UpdatedAt: t0.Add(time.Duration(i)), FirmwareVer: "1.2.0"}
		switch {
		case i%5 == 0:
			v.Presence, v.LastSeenAt = fleet.Unknown, time.Time{}
		case i%3 == 0:
			v.Presence = fleet.Offline
		}
		if v.Presence != fleet.Unknown {
			v.Latest = &fleet.Frame{BootID: "6f1c1f5e-0000-4000-8000-000000000001", TelemetryFrame: contract.TelemetryFrame{
				Seq: int64(i), Timestamp: contract.NewTimestamp(t0), Location: contract.Location{Lat: 52.3, Lon: 4.8},
				BatteryPct: 50, SignalDBm: -60, MotorTempC: 40, Status: contract.StatusFlying,
			}}
		}
		f.views = append(f.views, v)
	}
	return f
}

var spec = func() *openapi3.T {
	doc, err := openapi3.NewLoader().LoadFromData(Spec)
	if err != nil {
		panic(err)
	}
	return doc
}()

var router = func() routers.Router {
	r, err := legacy.NewRouter(spec)
	if err != nil {
		panic(err)
	}
	return r
}()

func TestTheSpecIsValid(t *testing.T) {
	if err := spec.Validate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// call serves a GET of target and checks the response against the spec.
func call(t *testing.T, h http.Handler, target string) (int, []byte) {
	t.Helper()
	return callMethod(t, h, http.MethodGet, target)
}

// callMethod serves a request and checks the response against the spec.
func callMethod(t *testing.T, h http.Handler, method, target string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.Bytes()

	route, params, err := router.FindRoute(req)
	if err != nil {
		t.Fatalf("%s: not in the spec: %v", target, err)
	}
	in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route}
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: rec.Code, Header: rec.Header(),
		Options: &openapi3filter.Options{IncludeResponseStatus: true}}
	out.SetBodyBytes(body)
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		t.Fatalf("%s: response %d %s does not match the spec: %v", target, rec.Code, body, err)
	}
	return rec.Code, body
}

func newAPI(f Fleet, area AreaSearch) http.Handler {
	return New(Config{Fleet: f, Area: area, PageSize: 100, AllowedOrigins: []string{"localhost:3000"}})
}

func TestAlertRules(t *testing.T) {
	rules := []alerts.Rule{
		{ID: "low_battery", Metric: "battery_pct", Breach: alerts.Cond{Op: alerts.Less, Value: 20}, Clear: alerts.Cond{Op: alerts.GreaterEqual, Value: 25}, Severity: alerts.SeverityWarn},
		{ID: "weak_signal", Metric: "signal_dbm", Breach: alerts.Cond{Op: alerts.Less, Value: -100}, Clear: alerts.Cond{Op: alerts.GreaterEqual, Value: -95},
			For: 5 * time.Second, Severity: alerts.SeverityWarn},
	}
	status, body := call(t, New(Config{Fleet: testFleet(), Rules: rules}), "/api/alert-rules")
	want := `{"rules":[{"id":"low_battery","metric":"battery_pct","breach":{"op":"<","value":20},"clear":{"op":">=","value":25},"for_ms":0,"severity":"WARN"},` +
		`{"id":"weak_signal","metric":"signal_dbm","breach":{"op":"<","value":-100},"clear":{"op":">=","value":-95},"for_ms":5000,"severity":"WARN"}]}`
	var got, exp any
	if status != http.StatusOK || json.Unmarshal(body, &got) != nil || json.Unmarshal([]byte(want), &exp) != nil || !reflect.DeepEqual(got, exp) {
		t.Fatalf("%d %s", status, body)
	}
	// Without rules the list is empty, not null.
	if status, body := call(t, newAPI(testFleet(), nil), "/api/alert-rules"); status != http.StatusOK || strings.TrimSpace(string(body)) != `{"rules":[]}` {
		t.Fatalf("no rules: %d %s", status, body)
	}
}

func TestSummary(t *testing.T) {
	status, body := call(t, newAPI(testFleet(), nil), "/api/fleet/summary")
	var s shard.FleetSummary
	if status != http.StatusOK || json.Unmarshal(body, &s) != nil || s.Total != 250 || s.Kind != "summary" {
		t.Fatalf("%d %s", status, body)
	}
}

type page struct {
	Drones []struct {
		DroneID    string   `json:"drone_id"`
		Status     string   `json:"status"`
		BatteryPct *float64 `json:"battery_pct"`
		Version    time.Time
	} `json:"drones"`
	NextCursor *string `json:"next_cursor"`
}

func list(t *testing.T, h http.Handler, query string) page {
	t.Helper()
	status, body := call(t, h, "/api/drones"+query)
	var p page
	if status != http.StatusOK || json.Unmarshal(body, &p) != nil {
		t.Fatalf("%s: %d %s", query, status, body)
	}
	return p
}

func ids(p page) []string {
	var out []string
	for _, d := range p.Drones {
		out = append(out, d.DroneID)
	}
	return out
}

// Pages of 100 in drone ID order, each with the cursor to the next, the
// last with none.
func TestDroneListPages(t *testing.T) {
	h := newAPI(testFleet(), nil)
	var all []string
	cursor := ""
	for pages := 0; ; pages++ {
		q := ""
		if cursor != "" {
			q = "?cursor=" + cursor
		}
		p := list(t, h, q)
		all = append(all, ids(p)...)
		if p.NextCursor == nil {
			if pages != 2 || len(p.Drones) != 50 {
				t.Fatalf("last page %d has %d drones", pages, len(p.Drones))
			}
			break
		}
		if len(p.Drones) != 100 {
			t.Fatalf("page %d has %d drones", pages, len(p.Drones))
		}
		cursor = *p.NextCursor
	}
	if len(all) != 250 || !slices.IsSorted(all) || all[0] != "drn-0001" {
		t.Fatalf("listed %d drones: %v…", len(all), all[:3])
	}
	// A drone's state is the same shape as a fleet delta.
	first := list(t, h, "?q=drn-0001").Drones[0]
	if first.Status != "ONLINE" || first.BatteryPct == nil || *first.BatteryPct != 50 || !first.Version.Equal(t0.Add(1)) {
		t.Fatalf("drn-0001 = %+v", first)
	}
	if p := list(t, h, "?q=drn-0005"); p.Drones[0].BatteryPct != nil {
		t.Fatalf("a drone with no frame has a battery: %+v", p.Drones[0])
	}
	// An exactly full last page has no next cursor.
	if p := list(t, New(Config{Fleet: testFleet(), PageSize: 125}), "?cursor="+listKey{id: "drn-0125"}.cursor()); p.NextCursor != nil || len(p.Drones) != 125 {
		t.Fatalf("exact last page: %d drones, cursor %v", len(p.Drones), p.NextCursor)
	}
}

// Each filter, alone and combined.
func TestDroneListFilters(t *testing.T) {
	h := newAPI(testFleet(), nil)
	for query, check := range map[string]func([]string) bool{
		"?status=offline": func(got []string) bool { return len(got) == 34 && got[0] == "drn-0003" }, // multiples of 3, not of 5: 83-16=67… first page
		"?status=OFFLINE,unknown&q=DRN-001": func(got []string) bool {
			return slices.Equal(got, []string{"drn-0010", "drn-0012", "drn-0015", "drn-0018"})
		},
		"?q=0042":            func(got []string) bool { return slices.Equal(got, []string{"drn-0042"}) },
		"?has_alert=true":    func(got []string) bool { return len(got) == 0 },
		"?has_alert=false":   func(got []string) bool { return len(got) == 100 },
		"?q=nothing-like-it": func(got []string) bool { return len(got) == 0 },
	} {
		p := list(t, h, query)
		if query == "?status=offline" {
			// 67 offline drones: a full first page is not needed; check the count over all pages.
			n := len(p.Drones)
			for p.NextCursor != nil {
				p = list(t, h, query+"&cursor="+*p.NextCursor)
				n += len(p.Drones)
			}
			if n != 67 {
				t.Fatalf("%s: %d drones, want 67", query, n)
			}
			continue
		}
		if !check(ids(p)) {
			t.Fatalf("%s: got %v", query, ids(p))
		}
	}
}

// The area search: the drones the database finds inside the box, with the
// other filters applied on top.
func TestDroneListAreaSearch(t *testing.T) {
	var asked store.Box
	area := func(_ context.Context, b store.Box) ([]string, error) {
		asked = b
		return []string{"drn-0001", "drn-0003", "drn-0004", "drn-9999"}, nil
	}
	h := newAPI(testFleet(), area)
	if got := ids(list(t, h, "?bbox=4.8,52.0,5.2,52.5")); !slices.Equal(got, []string{"drn-0001", "drn-0003", "drn-0004"}) {
		t.Fatalf("in the area: %v", got)
	}
	if asked != (store.Box{MinLon: 4.8, MinLat: 52.0, MaxLon: 5.2, MaxLat: 52.5}) {
		t.Fatalf("asked for %+v", asked)
	}
	if got := ids(list(t, h, "?bbox=4.8,52.0,5.2,52.5&status=online")); !slices.Equal(got, []string{"drn-0001", "drn-0004"}) {
		t.Fatalf("online in the area: %v", got)
	}

	down := newAPI(testFleet(), func(context.Context, store.Box) ([]string, error) { return nil, errors.New("connection refused") })
	if status, body := call(t, down, "/api/drones?bbox=4.8,52.0,5.2,52.5"); status != http.StatusServiceUnavailable ||
		!strings.Contains(string(body), "urn:drone-telemetry:problem:unavailable") {
		t.Fatalf("database down: %d %s", status, body)
	}
}

// Bad parameters are 400 problems that say what is wrong.
func TestDroneListRefusesBadParameters(t *testing.T) {
	h := newAPI(testFleet(), func(context.Context, store.Box) ([]string, error) { return nil, nil })
	for query, detail := range map[string]string{
		"?status=flying":                `status "flying"`,
		"?q=" + strings.Repeat("x", 65): "q: at most 64",
		"?has_alert=maybe":              `has_alert "maybe"`,
		"?cursor=!!!":                   "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("-bad")):          "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("0.0.-bad")):      "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("3.0.drn-0001")):  "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("-1.0.drn-0001")): "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("0.-1.drn-0001")): "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("x.0.drn-0001")):  "cursor",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("0.x.drn-0001")):  "cursor",
		"?bbox=1,2,3":      "bbox: want",
		"?bbox=1,2,x,4":    `"x" is not a number`,
		"?bbox=-181,0,0,0": "-180 to 180",
		"?bbox=0,-91,0,0":  "-180 to 180",
		"?bbox=0,0,181,0":  "-180 to 180",
		"?bbox=0,0,0,91":   "-180 to 180",
		"?bbox=5,0,4,1":    "minimums",
		"?bbox=0,5,1,4":    "minimums",
		"?bbox=NaN,0,1,1":  `"NaN" is not a number`,
		"?bbox=0,0,Inf,1":  `"Inf" is not a number`,
	} {
		status, body := call(t, h, "/api/drones"+query)
		var p problemBody
		if status != http.StatusBadRequest || json.Unmarshal(body, &p) != nil || p.Type != "urn:drone-telemetry:problem:invalid-parameter" ||
			p.Status != 400 || !strings.Contains(p.Detail, detail) {
			t.Errorf("%s: %d %s, want 400 saying %q", query, status, body, detail)
		}
	}
}

// openAlert is an open alert of drone id under rule, at severity sev.
func openAlert(id, rule, sev string, status alerts.Status) alerts.Alert {
	return alerts.Alert{ID: "6f1c1f5e-0000-4000-8000-0000000000aa", DroneID: id, Rule: rule, Severity: sev, Status: status,
		OpenedAt: t0, LastBreachAt: t0, FirstValue: 86, LastValue: 90, PeakValue: 91, BreachCount: 3}
}

// withAlerts gives drones of testFleet open alerts: a WARN to drn-0200,
// two WARNs to drn-0100, a CRITICAL to drn-0150 and drn-0050.
func withAlerts() *fakeFleet {
	f := testFleet()
	set := func(id string, as ...alerts.Alert) {
		v, _ := f.View(id)
		v.Alerts = as
	}
	set("drn-0200", openAlert("drn-0200", "low_battery", alerts.SeverityWarn, alerts.StatusActive))
	set("drn-0100", openAlert("drn-0100", "low_battery", alerts.SeverityWarn, alerts.StatusActive),
		openAlert("drn-0100", "weak_signal", alerts.SeverityWarn, alerts.StatusAcknowledged))
	set("drn-0150", openAlert("drn-0150", "motor_overheat", alerts.SeverityCritical, alerts.StatusActive))
	set("drn-0050", openAlert("drn-0050", "motor_overheat", alerts.SeverityCritical, alerts.StatusAcknowledged))
	return f
}

// The list is sorted by worst severity, then most open alerts, then drone
// ID, across pages; has_alert keeps drones with or without open alerts.
func TestDroneListAlertOrder(t *testing.T) {
	h := New(Config{Fleet: withAlerts(), PageSize: 3})
	p := list(t, h, "")
	if got := ids(p); !slices.Equal(got, []string{"drn-0050", "drn-0150", "drn-0100"}) || p.NextCursor == nil {
		t.Fatalf("first page: %v", got)
	}
	p = list(t, h, "?cursor="+*p.NextCursor)
	if got := ids(p); !slices.Equal(got, []string{"drn-0200", "drn-0001", "drn-0002"}) {
		t.Fatalf("second page: %v", got)
	}
	if got := ids(list(t, h, "?has_alert=true")); !slices.Equal(got, []string{"drn-0050", "drn-0150", "drn-0100"}) {
		t.Fatalf("has_alert: %v", got)
	}
	status, body := call(t, h, "/api/drones?q=drn-0100")
	var d struct {
		Drones []struct {
			OpenAlerts    int    `json:"open_alerts"`
			WorstSeverity string `json:"worst_severity"`
		} `json:"drones"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &d) != nil || d.Drones[0].OpenAlerts != 2 || d.Drones[0].WorstSeverity != "WARN" {
		t.Fatalf("drn-0100: %d %s", status, body)
	}
	if strings.Contains(string(call2(t, h, "/api/drones?q=drn-0001")), "worst_severity") {
		t.Fatal("a drone with no open alert has a worst severity")
	}
}

func call2(t *testing.T, h http.Handler, target string) []byte {
	t.Helper()
	_, body := call(t, h, target)
	return body
}

// The cursor is a position, not a drone: the drone a page ended with
// changing severity before the next page neither skips nor repeats a drone.
// Another drone crossing the position is listed twice (it got better) or
// missed (it got worse); the dashboard de-duplicates, and the fleet stream
// brings it the missed one.
func TestDroneListCursorIsAPosition(t *testing.T) {
	f := withAlerts()
	h := New(Config{Fleet: f, PageSize: 3})
	first := list(t, h, "")
	last, _ := f.View("drn-0100") // the first page's last drone
	for _, change := range []struct {
		name   string
		alerts []alerts.Alert
	}{
		{"gets better", nil},
		{"gets worse", []alerts.Alert{openAlert("drn-0100", "motor_overheat", alerts.SeverityCritical, alerts.StatusActive)}},
	} {
		saved := last.Alerts
		last.Alerts = change.alerts
		got := append(ids(first), ids(list(t, h, "?cursor="+*first.NextCursor))...)
		want := []string{"drn-0050", "drn-0150", "drn-0100", "drn-0200", "drn-0001", "drn-0002"}
		if !slices.Equal(got, want) {
			t.Errorf("the cursor drone %s: listed %v, want %v", change.name, got, want)
		}
		last.Alerts = saved
	}
	// Other drones crossing the position: drn-0001, listed on page 1,
	// recovers and is listed again; drn-0002, not listed yet, turns critical
	// and is missed.
	f = withAlerts()
	one, _ := f.View("drn-0001")
	one.Alerts = []alerts.Alert{openAlert("drn-0001", "motor_overheat", alerts.SeverityCritical, alerts.StatusActive)}
	h = New(Config{Fleet: f, PageSize: 3})
	first = list(t, h, "")
	one.Alerts = nil
	two, _ := f.View("drn-0002")
	two.Alerts = []alerts.Alert{openAlert("drn-0002", "motor_overheat", alerts.SeverityCritical, alerts.StatusActive)}
	got := append(ids(first), ids(list(t, h, "?cursor="+*first.NextCursor))...)
	if want := []string{"drn-0001", "drn-0050", "drn-0150", "drn-0100", "drn-0200", "drn-0001"}; !slices.Equal(got, want) {
		t.Fatalf("drones crossing the cursor: listed %v, want %v", got, want)
	}
}

func TestOneDrone(t *testing.T) {
	h := newAPI(testFleet(), nil)
	status, body := call(t, h, "/api/drones/drn-0001")
	var d struct {
		Drone struct {
			DroneID string `json:"drone_id"`
		}
		FirmwareVer string `json:"firmware_ver"`
		Latest      *struct {
			BootID string `json:"boot_id"`
			Seq    int64
		}
		Alerts []shard.AlertState
	}
	if status != http.StatusOK || json.Unmarshal(body, &d) != nil || d.Drone.DroneID != "drn-0001" || d.FirmwareVer != "1.2.0" || d.Latest == nil ||
		d.Latest.Seq != 1 || d.Latest.BootID == "" || d.Alerts == nil || len(d.Alerts) != 0 {
		t.Fatalf("%d %s", status, body)
	}
	// Its open alerts, in full.
	_, body = call(t, New(Config{Fleet: withAlerts()}), "/api/drones/drn-0100")
	if json.Unmarshal(body, &d) != nil || len(d.Alerts) != 2 || d.Alerts[1].Rule != "weak_signal" || d.Alerts[1].Status != alerts.StatusAcknowledged ||
		d.Alerts[1].PeakValue != 91 || d.Alerts[1].AcknowledgedAt != nil || d.Alerts[1].Version != nil {
		t.Fatalf("alerts: %s", body)
	}
	if status, body = call(t, h, "/api/drones/drn-0005"); status != http.StatusOK || !strings.Contains(string(body), `"latest":null`) {
		t.Fatalf("a drone with no frame: %d %s", status, body)
	}
	status, body = call(t, h, "/api/drones/drn-9999")
	if status != http.StatusNotFound || !strings.Contains(string(body), "urn:drone-telemetry:problem:drone-not-found") {
		t.Fatalf("unknown drone: %d %s", status, body)
	}
}

func TestSpecIsServed(t *testing.T) {
	rec := httptest.NewRecorder()
	newAPI(testFleet(), nil).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || !bytes.Equal(rec.Body.Bytes(), Spec) {
		t.Fatalf("%d %s", rec.Code, rec.Header())
	}
}

func TestUnknownEndpointsAndMethodsAreProblems(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		status       int
		kind, allow  string
	}{
		{http.MethodGet, "/api/nothing", http.StatusNotFound, "not-found", ""},
		{http.MethodPost, "/api/nothing", http.StatusNotFound, "not-found", ""},
		{http.MethodPost, "/api/drones", http.StatusMethodNotAllowed, "method-not-allowed", "GET"},
		{http.MethodDelete, "/api/drones/drn-0001", http.StatusMethodNotAllowed, "method-not-allowed", "GET"},
		{http.MethodGet, "/api/alerts/6f1c1f5e-0000-4000-8000-0000000000aa/ack", http.StatusMethodNotAllowed, "method-not-allowed", "POST"},
		{http.MethodPost, "/api/alerts", http.StatusMethodNotAllowed, "method-not-allowed", "GET"},
	} {
		rec := httptest.NewRecorder()
		newAPI(testFleet(), nil).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
		if rec.Code != tc.status || rec.Header().Get("Content-Type") != "application/problem+json" ||
			rec.Header().Get("Allow") != tc.allow || !strings.Contains(rec.Body.String(), "problem:"+tc.kind) {
			t.Errorf("%s %s: %d %v %s", tc.method, tc.path, rec.Code, rec.Header(), rec.Body)
		}
	}
}

// q is at most 64 characters, not bytes.
func TestQueryLengthCountsCharacters(t *testing.T) {
	h := newAPI(testFleet(), nil)
	if p := list(t, h, "?q="+strings.Repeat("é", 64)); len(p.Drones) != 0 {
		t.Fatalf("got %v", ids(p))
	}
	if status, _ := call(t, h, "/api/drones?q="+strings.Repeat("é", 65)); status != http.StatusBadRequest {
		t.Fatalf("65 characters: %d", status)
	}
}

// An area search that takes longer than DBTimeout gives a 503 problem.
func TestAreaSearchHasATimeLimit(t *testing.T) {
	slow := func(ctx context.Context, _ store.Box) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	h := New(Config{Fleet: testFleet(), Area: slow, DBTimeout: 20 * time.Millisecond})
	if status, _ := call(t, h, "/api/drones?bbox=0,0,1,1"); status != http.StatusServiceUnavailable {
		t.Fatalf("status %d", status)
	}
}

// The dashboard's origin may call the API from the browser; others get no
// CORS headers.
func TestCORS(t *testing.T) {
	h := newAPI(testFleet(), nil)
	for origin, allowed := range map[string]bool{"http://localhost:3000": true, "http://LOCALHOST:3000": true, "http://evil.example": false, "%zz": false, "": false} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/fleet/summary", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); (got != "" && got == origin) != allowed || rec.Code != http.StatusOK ||
			rec.Header().Get("Vary") != "Origin" {
			t.Errorf("%s: allow-origin %q, status %d", origin, got, rec.Code)
		}
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/api/drones", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key") ||
		len(rec.Header().Values("Vary")) != 3 {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	body, _ := io.ReadAll(rec.Body)
	if len(body) != 0 {
		t.Fatalf("preflight body %s", body)
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	h := New(Config{Fleet: testFleet()})
	p := list(t, h, "")
	if len(p.Drones) != DefaultPageSize {
		t.Fatalf("default page: %d", len(p.Drones))
	}
}

// fakeLogs serves lines from a fixed list and records the last query.
type fakeLogs struct {
	lines []store.StoredLog
	asked store.LogQuery
	err   error
}

func (f *fakeLogs) search(_ context.Context, q store.LogQuery) ([]store.StoredLog, error) {
	f.asked = q
	if f.err != nil {
		return nil, f.err
	}
	return f.lines[:min(q.Limit, len(f.lines))], nil
}

func storedLines(n int) []store.StoredLog {
	out := make([]store.StoredLog, n)
	for i := range out {
		at := t0.Add(-time.Duration(i) * time.Second).Add(500 * time.Microsecond)
		out[i] = store.StoredLog{DroneID: "drn-0001", BootID: "6f1c1f5e-0000-4000-8000-000000000001", At: at, LogEntry: contract.LogEntry{
			Seq: int64(n - i), Source: contract.SourceKernel, Level: contract.LevelWarn,
			Timestamp: contract.NewTimestamp(t0.Add(-time.Duration(i) * time.Second)), Message: fmt.Sprintf("line %d", i),
			Location: &contract.Location{Lat: 52.3, Lon: 4.8}, FirmwareVer: "1.0",
		}}
	}
	return out
}

func TestLogBackfillPassesTheFiltersOn(t *testing.T) {
	logs := &fakeLogs{lines: storedLines(3)}
	h := New(Config{Fleet: testFleet(), Logs: logs.search})
	status, body := call(t, h, "/api/logs?drone_id=drn-0001&severity=warn,CRITICAL&source=kernel&limit=50")
	var page struct {
		Lines []struct {
			DroneID string `json:"drone_id"`
			Message string
			Level   string
		}
		NextBefore *string `json:"next_before"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &page) != nil || len(page.Lines) != 3 || page.Lines[0].Message != "line 0" ||
		page.Lines[0].Level != "WARN" || page.NextBefore != nil {
		t.Fatalf("%d %s", status, body)
	}
	if q := logs.asked; q.DroneID != "drn-0001" || !slices.Equal(q.Levels, []string{"WARN", "CRITICAL"}) || q.Source != "kernel" || q.Limit != 50 || q.Before != nil {
		t.Fatalf("query = %+v", q)
	}
	call(t, h, "/api/logs")
	if logs.asked.Limit != DefaultLogLimit {
		t.Fatalf("default limit = %d", logs.asked.Limit)
	}
}

// A full page carries next_before, which continues after its last line; a
// plain time works as before too.
func TestLogBackfillPagesWithBefore(t *testing.T) {
	logs := &fakeLogs{lines: storedLines(5)}
	h := New(Config{Fleet: testFleet(), Logs: logs.search})
	_, body := call(t, h, "/api/logs?limit=2")
	var page struct {
		NextBefore *string `json:"next_before"`
	}
	if json.Unmarshal(body, &page) != nil || page.NextBefore == nil {
		t.Fatalf("a full page without next_before: %s", body)
	}
	call(t, h, "/api/logs?limit=2&before="+*page.NextBefore)
	last := logs.lines[1]
	if c := logs.asked.Before; c == nil || !c.Timestamp.Equal(last.At) || c.DroneID != last.DroneID || c.BootID != last.BootID || c.Seq != last.Seq {
		t.Fatalf("cursor = %+v, want the page's last line at full precision", c)
	}
	call(t, h, "/api/logs?before=2026-12-09T09:00:00Z")
	if c := logs.asked.Before; c == nil || !c.Timestamp.Equal(t0.Add(-time.Hour)) || c.DroneID != "" {
		t.Fatalf("time cursor = %+v", c)
	}
}

func TestLogBackfillRefusesBadParameters(t *testing.T) {
	h := New(Config{Fleet: testFleet(), Logs: (&fakeLogs{}).search, LogLimitMax: 100})
	token := func(c string) string { return base64.RawURLEncoding.EncodeToString([]byte(c)) }
	for query, detail := range map[string]string{
		"?drone_id=-bad":         "not a drone ID",
		"?source=radio":          "want kernel, agent or server",
		"?severity=warn,loud":    "want DEBUG, INFO",
		"?limit=0":               "want 1 to 100",
		"?limit=101":             "want 1 to 100",
		"?limit=many":            "want 1 to 100",
		"?before=yesterday":      "before:",
		"?before=" + token("{}"): "before:",
		"?before=" + token(`{"t":"2026-12-09T10:00:00Z","d":"drn-0001","b":"","s":1}`):  "before:",
		"?before=" + token(`{"t":"2026-12-09T10:00:00Z","d":"drn-0001","b":"x","s":1}`): "before:",
	} {
		status, body := call(t, h, "/api/logs"+query)
		if status != http.StatusBadRequest || !strings.Contains(string(body), detail) {
			t.Errorf("%s: %d %s, want 400 saying %q", query, status, body, detail)
		}
	}
}

func TestLogBackfillWithoutTheDatabase(t *testing.T) {
	h := New(Config{Fleet: testFleet(), Logs: (&fakeLogs{err: errors.New("connection refused")}).search})
	if status, body := call(t, h, "/api/logs"); status != http.StatusServiceUnavailable || !strings.Contains(string(body), "problem:unavailable") {
		t.Fatalf("%d %s", status, body)
	}
}

// feedAlert is an alert for the feed tests: id's last two characters name it.
func feedAlert(id, drone, sev string, status alerts.Status, opened time.Duration) alerts.Alert {
	a := openAlert(drone, "motor_overheat", sev, status)
	a.ID, a.OpenedAt = "6f1c1f5e-0000-4000-8000-0000000000"+id, t0.Add(opened)
	if status == alerts.StatusAcknowledged {
		a.AcknowledgedAt = t0.Add(opened + time.Minute)
	}
	if status == alerts.StatusResolved {
		a.ResolvedAt = t0.Add(opened + 2*time.Minute)
	}
	return a
}

// feedIDs returns an alert page's alerts by their short names, and its cursor.
func feedIDs(t *testing.T, h http.Handler, query string) ([]string, *string) {
	t.Helper()
	status, body := call(t, h, "/api/alerts"+query)
	var p struct {
		Alerts     []shard.AlertState `json:"alerts"`
		NextCursor *string            `json:"next_cursor"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &p) != nil {
		t.Fatalf("%s: %d %s", query, status, body)
	}
	var out []string
	for _, a := range p.Alerts {
		out = append(out, a.AlertID[len(a.AlertID)-2:])
	}
	return out, p.NextCursor
}

// The feed: open alerts from the shards, most severe then newest first;
// resolved ones from the database after them, a page at a time.
func TestAlertFeed(t *testing.T) {
	f := testFleet()
	f.open = []alerts.Alert{
		feedAlert("a1", "drn-0001", alerts.SeverityWarn, alerts.StatusActive, time.Minute),
		feedAlert("c1", "drn-0002", alerts.SeverityCritical, alerts.StatusAcknowledged, time.Minute),
		feedAlert("c2", "drn-0003", alerts.SeverityCritical, alerts.StatusActive, 2*time.Minute),
		feedAlert("a2", "drn-0004", alerts.SeverityWarn, alerts.StatusAcknowledged, 3*time.Minute),
		feedAlert("a3", "drn-0005", alerts.SeverityWarn, alerts.StatusActive, 3*time.Minute),
	}
	resolved := []alerts.Alert{
		feedAlert("e3", "drn-0001", alerts.SeverityWarn, alerts.StatusResolved, -time.Hour),
		feedAlert("e2", "drn-0001", alerts.SeverityWarn, alerts.StatusResolved, -2*time.Hour),
		feedAlert("e1", "drn-0001", alerts.SeverityWarn, alerts.StatusResolved, -3*time.Hour),
	}
	var asked []store.AlertPage
	h := New(Config{Fleet: f, PageSize: 2, Resolved: func(_ context.Context, q store.AlertPage) ([]alerts.Alert, error) {
		asked = append(asked, q)
		i := 0
		if !q.After.IsZero() {
			i = slices.IndexFunc(resolved, func(a alerts.Alert) bool { return a.ID == q.AfterID }) + 1
		}
		return resolved[i:min(i+q.Limit, len(resolved))], nil
	}})
	check := func(query string, want []string, more bool) *string {
		t.Helper()
		got, next := feedIDs(t, h, query)
		if !slices.Equal(got, want) || (next != nil) != more {
			t.Fatalf("%s: %v (cursor %v), want %v", query, got, next != nil, want)
		}
		return next
	}
	check("", []string{"c2", "c1", "a2", "a3", "a1"}, false)
	check("?status=ACTIVE", []string{"c2", "a3", "a1"}, false)
	check("?status=acknowledged", []string{"c1", "a2"}, false)
	if len(asked) != 0 {
		t.Fatal("asked the database for open alerts")
	}
	next := check("?status=active,resolved", []string{"c2", "a3", "a1", "e3", "e2"}, true)
	next = check("?status=active,resolved&cursor="+*next, []string{"e1"}, false)
	if next != nil || len(asked) != 2 || asked[1].AfterID != resolved[1].ID || !asked[1].After.Equal(resolved[1].OpenedAt) || asked[1].Limit != 2 {
		t.Fatalf("asked %+v", asked)
	}

	// Bad parameters, and the database down.
	for query, detail := range map[string]string{
		"?status=open":                                                "want active, acknowledged or resolved",
		"?status=resolved&cursor=!!":                                  "cursor",
		"?status=resolved&cursor=" + b64("x"):                         "cursor",
		"?status=resolved&cursor=" + b64("2026-12-09T10:00:00Z|nope"): "cursor",
		"?status=resolved&cursor=" + b64("soon|6f1c1f5e-0000-4000-8000-0000000000aa"): "cursor",
		"?cursor=" + b64("2026-12-09T10:00:00Z|6f1c1f5e-0000-4000-8000-0000000000aa"): "cursor", // no resolved asked for
	} {
		status, body := call(t, h, "/api/alerts"+query)
		if status != http.StatusBadRequest || !strings.Contains(string(body), detail) {
			t.Errorf("%s: %d %s", query, status, body)
		}
	}
	down := New(Config{Fleet: f, Resolved: func(context.Context, store.AlertPage) ([]alerts.Alert, error) { return nil, errors.New("down") }})
	if status, _ := call(t, down, "/api/alerts?status=resolved"); status != http.StatusServiceUnavailable {
		t.Fatalf("database down: %d", status)
	}
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// Acknowledge: 200 with the alert, also when it was acknowledged already;
// 409 once resolved (also when it resolves on its way); 404 if no such
// alert; 503 if the shard or the database does not answer.
func TestAcknowledge(t *testing.T) {
	open := feedAlert("c1", "drn-0002", alerts.SeverityCritical, alerts.StatusActive, time.Minute)
	f := testFleet()
	f.open = []alerts.Alert{open}
	var ackErr error
	f.ack = func(droneID, alertID string) (alerts.Alert, error) {
		if droneID != "drn-0002" || alertID != open.ID {
			t.Fatalf("acknowledge %s %s", droneID, alertID)
		}
		a := open
		a.Status, a.AcknowledgedAt, a.Version = alerts.StatusAcknowledged, t0.Add(time.Hour), t0.Add(time.Hour)
		return a, ackErr
	}
	stored := map[string]alerts.Status{"6f1c1f5e-0000-4000-8000-0000000000e1": alerts.StatusResolved}
	var statusErr error
	h := New(Config{Fleet: f, Status: func(_ context.Context, id string) (alerts.Status, bool, error) {
		st, ok := stored[id]
		return st, ok, statusErr
	}})
	ack := func(id string) (int, string) {
		t.Helper()
		status, body := callMethod(t, h, http.MethodPost, "/api/alerts/"+id+"/ack")
		return status, string(body)
	}

	status, body := ack(open.ID)
	var got shard.AlertState
	if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Status != alerts.StatusAcknowledged || got.AcknowledgedAt == nil {
		t.Fatalf("acknowledge: %d %s", status, body)
	}
	for _, c := range []struct {
		name   string
		id     string
		ackErr error
		stErr  error
		status int
		kind   string
	}{
		{"resolved on its way", open.ID, alerts.ErrNotOpen, nil, http.StatusNotFound, "alert-not-found"},
		{"the shard does not answer", open.ID, context.DeadlineExceeded, nil, http.StatusServiceUnavailable, "unavailable"},
		{"resolved", "6f1c1f5e-0000-4000-8000-0000000000e1", nil, nil, http.StatusConflict, "alert-resolved"},
		{"no such alert", "6f1c1f5e-0000-4000-8000-0000000000ff", nil, nil, http.StatusNotFound, "alert-not-found"},
		{"the database does not answer", "6f1c1f5e-0000-4000-8000-0000000000ff", nil, errors.New("down"), http.StatusServiceUnavailable, "unavailable"},
		{"not a UUID", "drn-0001", nil, nil, http.StatusBadRequest, "invalid-parameter"},
	} {
		ackErr, statusErr = c.ackErr, c.stErr
		if status, body := ack(c.id); status != c.status || !strings.Contains(body, "urn:drone-telemetry:problem:"+c.kind) {
			t.Errorf("%s: %d %s", c.name, status, body)
		}
	}
	// Resolved just now, its row not written yet: the shards know.
	f.resolved = []string{"6f1c1f5e-0000-4000-8000-0000000000ee"}
	if status, body := ack("6f1c1f5e-0000-4000-8000-0000000000ee"); status != http.StatusConflict {
		t.Errorf("resolved, row not written: %d %s", status, body)
	}
	// Resolved on its way, as the database tells.
	ackErr, statusErr = alerts.ErrNotOpen, nil
	stored[open.ID] = alerts.StatusResolved
	if status, body := ack(open.ID); status != http.StatusConflict {
		t.Errorf("resolved on its way: %d %s", status, body)
	}
}
