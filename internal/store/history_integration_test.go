//go:build integration

package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// Raw history averages each bucket, carries the metric's alert-side
// extreme, skips frames without the metric and leaves silent buckets out.
func TestReadHistoryFromRawTelemetry(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	frame(t, pool, "drn-a", 1, atSec(10, 0, 1), 80, 40, -60)
	frame(t, pool, "drn-a", 2, atSec(10, 0, 9), 70, 50, -70)
	frame(t, pool, "drn-a", 3, atSec(10, 0, 12), nil, 45, -80) // no battery
	// 10:00:20 to 10:00:40 silent: a gap.
	frame(t, pool, "drn-a", 4, atSec(10, 0, 45), 60, 90, -90)
	frame(t, pool, "drn-a", 5, atSec(10, 1, 0), 50, 30, -50) // at to: excluded
	frame(t, pool, "drn-b", 1, atSec(10, 0, 5), 10, 99, -99) // another drone

	q := HistoryQuery{DroneID: "drn-a", Metric: MetricBattery, From: atSec(10, 0, 0), To: atSec(10, 1, 0), Bucket: 10 * time.Second}
	got, err := ReadHistory(t.Context(), pool, q)
	want := []HistoryPoint{{At: atSec(10, 0, 0), Avg: 75, Peak: 70, Samples: 2}, {At: atSec(10, 0, 40), Avg: 60, Peak: 60, Samples: 1}}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("battery = %v, %v; want %v", got, err, want)
	}
	q.Metric = MetricTemp
	got, err = ReadHistory(t.Context(), pool, q)
	want = []HistoryPoint{{At: atSec(10, 0, 0), Avg: 45, Peak: 50, Samples: 2}, {At: atSec(10, 0, 10), Avg: 45, Peak: 45, Samples: 1}, {At: atSec(10, 0, 40), Avg: 90, Peak: 90, Samples: 1}}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("temperature = %v, %v; want %v", got, err, want)
	}
	// Buckets align to a fixed origin, not to from.
	q = HistoryQuery{DroneID: "drn-a", Metric: MetricSignal, From: atSec(10, 0, 5), To: atSec(10, 1, 0), Bucket: 30 * time.Second}
	got, err = ReadHistory(t.Context(), pool, q)
	want = []HistoryPoint{{At: atSec(10, 0, 0), Avg: -75, Peak: -80, Samples: 2}, {At: atSec(10, 0, 30), Avg: -90, Peak: -90, Samples: 1}}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("signal = %v, %v; want %v", got, err, want)
	}
}

// Rollup history weights each minute's average by its samples, takes the
// extreme of the minutes' extremes, and counts a minute that began before
// from.
func TestReadHistoryFromTheRollup(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	mustExec(t, pool, `INSERT INTO telemetry_1m (drone_id, bucket, battery_avg, battery_min, temp_avg, temp_max, signal_avg, signal_min, samples) VALUES
		('drn-a', '2026-12-09 10:00Z', 80, 70, 40, 50, -60, -70, 60),
		('drn-a', '2026-12-09 10:01Z', 50, 40, 70, 95, -80, -90, 20),
		('drn-a', '2026-12-09 10:02Z', NULL, NULL, NULL, NULL, NULL, NULL, 5),
		('drn-a', '2026-12-09 10:05Z', 30, 25, 30, 31, -50, -55, 60),
		('drn-a', '2026-12-09 10:10Z', 99, 99, 99, 99, -1, -1, 60),
		('drn-b', '2026-12-09 10:00Z', 1, 1, 1, 1, -1, -1, 60)`)
	q := HistoryQuery{DroneID: "drn-a", Metric: MetricBattery, From: atSec(10, 0, 30), To: atSec(10, 10, 0), Bucket: 5 * time.Minute, Rollup: true}
	got, err := ReadHistory(t.Context(), pool, q)
	// 10:00 to 10:05: (80×60 + 50×20) / 80 = 72.5, minimum 40.
	want := []HistoryPoint{{At: atSec(10, 0, 0), Avg: 72.5, Peak: 40, Samples: 80}, {At: atSec(10, 5, 0), Avg: 30, Peak: 25, Samples: 60}}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("battery = %v, %v; want %v", got, err, want)
	}
	q.Metric = MetricTemp
	got, err = ReadHistory(t.Context(), pool, q)
	want = []HistoryPoint{{At: atSec(10, 0, 0), Avg: 47.5, Peak: 95, Samples: 80}, {At: atSec(10, 5, 0), Avg: 30, Peak: 31, Samples: 60}}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("temperature = %v, %v; want %v", got, err, want)
	}
}

func TestReadHistoryErrors(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	q := HistoryQuery{DroneID: "drn-a", Metric: "altitude", From: atSec(10, 0, 0), To: atSec(10, 1, 0), Bucket: time.Second}
	if _, err := ReadHistory(t.Context(), pool, q); err == nil || !strings.Contains(err.Error(), "unknown metric") {
		t.Fatalf("unknown metric: err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	q.Metric = MetricBattery
	if _, err := ReadHistory(ctx, pool, q); err == nil || !strings.Contains(err.Error(), "store: history") {
		t.Fatalf("canceled query: err = %v", err)
	}
}

func samePoints(got, want []HistoryPoint) bool {
	return slices.EqualFunc(got, want, func(a, b HistoryPoint) bool {
		return a.At.Equal(b.At) && a.Avg == b.Avg && a.Peak == b.Peak && a.Samples == b.Samples
	})
}
