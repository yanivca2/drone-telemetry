package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/store"
)

// HistorySearch returns a drone's bucketed telemetry history.
type HistorySearch func(ctx context.Context, q store.HistoryQuery) ([]store.HistoryPoint, error)

// DefaultRawRetention is how far back raw telemetry goes
// (TELEMETRY_RETENTION): longer or older ranges read the rollup.
const DefaultRawRetention = 6 * time.Hour

// MaxHistoryPoints is the most points one history answer holds (central
// server design, "Dashboard REST API").
const MaxHistoryPoints = 500

// defaultHistoryRange is the range a history request without from covers.
const defaultHistoryRange = time.Hour

// maxHistoryRange is the longest range one request may cover: well past
// any retention, and short enough that bucket arithmetic never overflows.
const maxHistoryRange = 366 * 24 * time.Hour

// Default bucket sizes per source: raw ranges in 10 s buckets (data layer
// design, "Read paths"); the rollup's own minutes.
const (
	defaultRawBucket    = 10 * time.Second
	defaultRollupBucket = time.Minute
)

// bucketSteps are the bucket sizes a range too long for the asked bucket
// moves up to, so chart ticks stay round.
var bucketSteps = []time.Duration{
	time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// historyBucket returns the bucket for a range of span: asked (or the
// source's default), at least a minute and whole minutes for the rollup,
// whole seconds otherwise, and raised to the next round step when the range
// would need more than MaxHistoryPoints buckets. Buckets are aligned to a
// fixed origin, so a range can touch one more bucket than span/bucket:
// hence span/(MaxHistoryPoints-1).
func historyBucket(span, asked time.Duration, rollup bool) time.Duration {
	unit, b := time.Second, defaultRawBucket
	if rollup {
		unit, b = time.Minute, defaultRollupBucket
	}
	if asked > 0 {
		// A bucket longer than the range is one point.
		b = max(min(asked, span), unit)
	}
	b = roundUp(b, unit)
	least := roundUp(ceilDiv(span, MaxHistoryPoints-1), unit)
	if b >= least {
		return b
	}
	if i := slices.IndexFunc(bucketSteps, func(s time.Duration) bool { return s >= least }); i >= 0 {
		return bucketSteps[i]
	}
	return roundUp(least, 24*time.Hour)
}

func ceilDiv(d time.Duration, n int64) time.Duration {
	q := d / time.Duration(n)
	if d%time.Duration(n) != 0 {
		q++
	}
	return q
}

func roundUp(d, unit time.Duration) time.Duration { return ceilDiv(d, int64(unit)) * unit }

// historyPoint is one bucket on the wire: min for battery and signal, max
// for temperature (store.Metric.Peak).
type historyPoint struct {
	T       contract.Timestamp `json:"t"`
	Avg     float32            `json:"avg"`
	Min     *float32           `json:"min,omitempty"`
	Max     *float32           `json:"max,omitempty"`
	Samples int                `json:"samples"`
}

// historyAnswer is a drone's bucketed history of one metric.
type historyAnswer struct {
	DroneID  string             `json:"drone_id"`
	Metric   store.Metric       `json:"metric"`
	Source   string             `json:"source"`
	From     contract.Timestamp `json:"from"`
	To       contract.Timestamp `json:"to"`
	BucketMS int64              `json:"bucket_ms"`
	Points   []historyPoint     `json:"points"`
}

// telemetryHistory answers a chart: one metric of one drone over [from, to),
// averaged into buckets server-side, at most MaxHistoryPoints of them. A
// range that starts within raw retention (to the hour; see parseHistory)
// reads raw telemetry; any other reads the per-minute rollup.
func (a *api) telemetryHistory(w http.ResponseWriter, r *http.Request) {
	droneID := r.PathValue("id")
	if _, ok := a.cfg.Fleet.View(droneID); !ok {
		problem(w, http.StatusNotFound, "drone-not-found", "Drone not found", fmt.Sprintf("no drone %q has reported", droneID))
		return
	}
	q, err := a.parseHistory(r)
	if err != nil {
		badParam(w, err.Error())
		return
	}
	q.DroneID = droneID
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
	defer cancel()
	points, err := a.cfg.History(ctx, q)
	if err != nil {
		a.cfg.Logger.Warn("api: telemetry history unavailable", "drone_id", droneID, "err", err)
		problem(w, http.StatusServiceUnavailable, "unavailable", "History unavailable", "the database did not answer; try again")
		return
	}
	answer := historyAnswer{
		DroneID: droneID, Metric: q.Metric, Source: "raw", From: contract.NewTimestamp(q.From), To: contract.NewTimestamp(q.To),
		BucketMS: q.Bucket.Milliseconds(), Points: make([]historyPoint, 0, len(points)),
	}
	if q.Rollup {
		answer.Source = "rollup"
	}
	for _, p := range points {
		hp := historyPoint{T: contract.NewTimestamp(p.At), Avg: p.Avg, Samples: p.Samples}
		if q.Metric.Peak() == "max" {
			hp.Max = &p.Peak
		} else {
			hp.Min = &p.Peak
		}
		answer.Points = append(answer.Points, hp)
	}
	writeJSON(w, answer)
}

// parseHistory reads metric, from, to and bucket, and picks the source and
// bucket size.
func (a *api) parseHistory(r *http.Request) (store.HistoryQuery, error) {
	query := r.URL.Query()
	var q store.HistoryQuery
	q.Metric = store.Metric(query.Get("metric"))
	if !slices.Contains(store.Metrics, q.Metric) {
		names := make([]string, len(store.Metrics))
		for i, m := range store.Metrics {
			names[i] = string(m)
		}
		return q, fmt.Errorf("metric %q: want one of %s", query.Get("metric"), strings.Join(names, ", "))
	}
	now := a.cfg.Now()
	q.To = now
	if raw := query.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, fmt.Errorf("to %q: want an RFC 3339 time", raw)
		}
		q.To = t
	}
	q.From = q.To.Add(-defaultHistoryRange)
	if raw := query.Get("from"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, fmt.Errorf("from %q: want an RFC 3339 time", raw)
		}
		q.From = t
	}
	if !q.From.Before(q.To) {
		return q, fmt.Errorf("from %s: want it before to (%s)", q.From.Format(time.RFC3339Nano), q.To.Format(time.RFC3339Nano))
	}
	if q.To.Sub(q.From) > maxHistoryRange {
		return q, fmt.Errorf("from %s: want at most 366 days before to", q.From.Format(time.RFC3339Nano))
	}
	var asked time.Duration
	if raw := query.Get("bucket"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return q, fmt.Errorf("bucket %q: want a positive duration such as 10s or 5m", raw)
		}
		asked = d
	}
	// Raw telemetry is kept in hourly partitions, and upkeep drops one only
	// once its whole hour is past retention: rows from the start of the hour
	// holding now - RawRetention are all still there. Reading raw from there
	// on, a "last 6 h" range sent a moment before the server reads it, or
	// from a browser whose clock is a little behind, still reads raw.
	span := q.To.Sub(q.From)
	q.Rollup = q.From.Before(now.Add(-a.cfg.RawRetention).Truncate(time.Hour))
	q.Bucket = historyBucket(span, asked, q.Rollup)
	return q, nil
}
