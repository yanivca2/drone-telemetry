package api

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/store"
)

// fakeHistory answers with fixed points and records the last query.
type fakeHistory struct {
	points []store.HistoryPoint
	asked  store.HistoryQuery
	err    error
}

func (f *fakeHistory) search(_ context.Context, q store.HistoryQuery) ([]store.HistoryPoint, error) {
	f.asked = q
	return f.points, f.err
}

func historyAPI(h *fakeHistory) http.Handler {
	return New(Config{Fleet: testFleet(), History: h.search, Now: func() time.Time { return t0 }})
}

type historyBody struct {
	DroneID  string `json:"drone_id"`
	Metric   string
	Source   string
	From, To time.Time
	BucketMS int64 `json:"bucket_ms"`
	Points   []map[string]any
}

func getHistory(t *testing.T, h http.Handler, query string) historyBody {
	t.Helper()
	status, body := call(t, h, "/api/drones/drn-0001/telemetry"+query)
	var got historyBody
	if status != http.StatusOK || json.Unmarshal(body, &got) != nil {
		t.Fatalf("%s: %d %s", query, status, body)
	}
	return got
}

// Without a range the last hour is read raw in 10 s buckets; each point
// carries its minimum and maximum, when known.
func TestHistoryDefaults(t *testing.T) {
	low, high, high2 := float32(39), float32(44), float32(43)
	h := &fakeHistory{points: []store.HistoryPoint{{At: t0.Add(-time.Minute), Avg: 41.5, Min: &low, Max: &high, Samples: 10}, {At: t0.Add(-50 * time.Second), Avg: 42, Max: &high2, Samples: 9}}}
	got := getHistory(t, historyAPI(h), "?metric=motor_temp_c")
	q := h.asked
	if q.DroneID != "drn-0001" || q.Metric != store.MetricTemp || !q.To.Equal(t0) || !q.From.Equal(t0.Add(-time.Hour)) || q.Rollup || q.Bucket != 10*time.Second {
		t.Fatalf("query = %+v", q)
	}
	if got.DroneID != "drn-0001" || got.Metric != "motor_temp_c" || got.Source != "raw" || got.BucketMS != 10000 || !got.From.Equal(t0.Add(-time.Hour)) || !got.To.Equal(t0) ||
		len(got.Points) != 2 || got.Points[0]["avg"] != 41.5 || got.Points[0]["max"] != 44.0 || got.Points[0]["min"] != 39.0 || got.Points[1]["samples"] != 9.0 {
		t.Fatalf("answer = %+v", got)
	}
	// An extreme the rollup did not keep is left out.
	if _, ok := got.Points[1]["min"]; ok || got.Points[1]["max"] != 43.0 {
		t.Fatalf("point without a minimum = %+v", got.Points[1])
	}
	// No points: an empty list, not null.
	h.points = nil
	if status, body := call(t, historyAPI(h), "/api/drones/drn-0001/telemetry?metric=battery_pct"); status != http.StatusOK || !strings.Contains(string(body), `"points":[]`) {
		t.Fatalf("no points: %d %s", status, body)
	}
}

// Ranges up to raw retention, and within it, read raw telemetry; longer or
// older ones read the rollup. The bucket grows with the range.
func TestHistorySource(t *testing.T) {
	for _, tc := range []struct {
		query  string
		rollup bool
		bucket time.Duration
	}{
		{"&from=2026-12-09T09:45:00Z", false, 10 * time.Second},                         // 15 min
		{"&from=2026-12-09T04:00:00Z", false, time.Minute},                              // 6 h: 10 s would be 2,160 points
		{"&from=2026-12-09T03:59:59.999Z", true, time.Minute},                           // before 04:00, the hour 6 h back
		{"&from=2026-12-08T10:00:00Z", true, 5 * time.Minute},                           // 24 h
		{"&from=2026-12-09T02:00:00Z&to=2026-12-09T03:00:00Z", true, time.Minute},       // 1 h, but older than raw retention
		{"&from=2026-12-09T04:30:00Z&to=2026-12-09T10:00:00Z", false, time.Minute},      // within the 04:00 hour, still kept
		{"&from=2026-12-09T09:00:00Z&bucket=30s", false, 30 * time.Second},              // asked
		{"&from=2026-12-08T10:00:00Z&bucket=1h", true, time.Hour},                       // asked
		{"&from=2026-12-09T09:00:00Z&to=2026-12-09T10:30:00Z", false, 15 * time.Second}, // to in the future
	} {
		h := &fakeHistory{}
		got := getHistory(t, historyAPI(h), "?metric=battery_pct"+tc.query)
		wantSource := map[bool]string{false: "raw", true: "rollup"}[tc.rollup]
		if h.asked.Rollup != tc.rollup || h.asked.Bucket != tc.bucket || got.Source != wantSource || got.BucketMS != tc.bucket.Milliseconds() {
			t.Errorf("%s: rollup %v, bucket %v, source %s; want %v, %v", tc.query, h.asked.Rollup, h.asked.Bucket, got.Source, tc.rollup, tc.bucket)
		}
	}
}

func TestHistoryBucket(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		span, asked time.Duration
		rollup      bool
		want        time.Duration
	}{
		{15 * time.Minute, 0, false, 10 * time.Second},
		{time.Hour, 0, false, 10 * time.Second},
		{6 * time.Hour, 0, false, time.Minute},
		{day, 0, true, 5 * time.Minute},
		{7 * day, 0, true, 30 * time.Minute},
		{10 * time.Minute, 1500 * time.Millisecond, false, 2 * time.Second}, // whole seconds
		{time.Minute, time.Millisecond, false, time.Second},
		{day, 90 * time.Second, true, 5 * time.Minute}, // asked too fine for the range
		{2 * day, 7 * time.Minute, true, 7 * time.Minute},
		{2 * day, 90 * time.Second, true, 10 * time.Minute},    // needs 6 min (2 days / 499): the next round step
		{10 * time.Minute, time.Hour, false, 10 * time.Minute}, // longer than the range: one bucket
		{10 * time.Second, 0, true, time.Minute},               // rollup buckets are whole minutes
		{366 * day, 0, true, day},
		{600 * day, 0, true, 2 * day}, // past the last step: whole days
	} {
		if got := historyBucket(tc.span, tc.asked, tc.rollup); got != tc.want {
			t.Errorf("historyBucket(%v, %v, %v) = %v, want %v", tc.span, tc.asked, tc.rollup, got, tc.want)
		}
	}
}

// The "Done when" cap: whatever the range, its alignment and the bucket
// asked, the buckets a range touches never exceed 500.
func TestHistoryNeverExceeds500Points(t *testing.T) {
	origin := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		span := time.Duration(r.Int64N(int64(maxHistoryRange))) + time.Millisecond
		from := t0.Add(-time.Duration(r.Int64N(int64(30 * 24 * time.Hour))))
		to := from.Add(span)
		var asked time.Duration
		if r.IntN(2) == 0 {
			asked = time.Duration(r.Int64N(int64(time.Hour))) + 1
		}
		b := historyBucket(span, asked, r.IntN(2) == 0)
		first := from.Sub(origin) / b
		last := (to.Sub(origin) - 1) / b
		if n := last - first + 1; n > MaxHistoryPoints {
			t.Fatalf("span %v from %v, asked %v: bucket %v touches %d buckets", span, from, asked, b, n)
		}
	}
}

func TestHistoryRefusesBadParameters(t *testing.T) {
	h := historyAPI(&fakeHistory{})
	for query, detail := range map[string]string{
		"":                                   "metric",
		"?metric=altitude":                   "want one of battery_pct, motor_temp_c, signal_dbm",
		"?metric=battery_pct&from=yesterday": "from",
		"?metric=battery_pct&to=soon":        "to",
		"?metric=battery_pct&from=2026-12-09T10:00:00Z": "want it before to",
		"?metric=battery_pct&from=2025-12-01T00:00:00Z": "at most 366 days",
		"?metric=battery_pct&bucket=often":              "bucket",
		"?metric=battery_pct&bucket=-5s":                "bucket",
	} {
		status, body := call(t, h, "/api/drones/drn-0001/telemetry"+query)
		if status != http.StatusBadRequest || !strings.Contains(string(body), detail) {
			t.Errorf("%q: %d %s, want 400 saying %q", query, status, body, detail)
		}
	}
	if status, body := call(t, h, "/api/drones/drn-9999/telemetry?metric=battery_pct"); status != http.StatusNotFound || !strings.Contains(string(body), "drone-not-found") {
		t.Fatalf("unknown drone: %d %s", status, body)
	}
}

func TestHistoryWithoutTheDatabase(t *testing.T) {
	h := historyAPI(&fakeHistory{err: errors.New("connection refused")})
	if status, body := call(t, h, "/api/drones/drn-0001/telemetry?metric=battery_pct"); status != http.StatusServiceUnavailable || !strings.Contains(string(body), "problem:unavailable") {
		t.Fatalf("%d %s", status, body)
	}
}

// New fills in raw retention and the clock when they are not given.
func TestHistoryConfigDefaults(t *testing.T) {
	h := &fakeHistory{}
	handler := New(Config{Fleet: testFleet(), History: h.search})
	call(t, handler, "/api/drones/drn-0001/telemetry?metric=battery_pct&from=2026-12-09T09:00:00Z&to=2026-12-09T09:30:00Z")
	// 2026-12-09 is long past by the real clock, beyond 6 h of raw telemetry.
	if !h.asked.Rollup {
		t.Fatal("an old range read raw telemetry with the default retention and clock")
	}
}

// A "last 6 h" range computed a moment before the server reads it, or by a
// browser whose clock lags, starts just over 6 h back: still raw, as its
// hour's partition is kept.
func TestHistorySixHoursSentAMomentEarlyReadsRaw(t *testing.T) {
	h := &fakeHistory{}
	now := t0.Add(20 * time.Minute)
	handler := New(Config{Fleet: testFleet(), History: h.search, Now: func() time.Time { return now }})
	call(t, handler, "/api/drones/drn-0001/telemetry?metric=battery_pct&from=2026-12-09T04:19:59.900Z&to=2026-12-09T10:19:59.900Z")
	if h.asked.Rollup {
		t.Fatal("a 6 h range 100 ms early read the rollup")
	}
}
