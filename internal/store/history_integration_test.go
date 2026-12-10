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
	want := []HistoryPoint{pt(atSec(10, 0, 0), 75, 70, 80, 2), pt(atSec(10, 0, 40), 60, 60, 60, 1)}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("battery = %v, %v; want %v", got, err, want)
	}
	q.Metric = MetricTemp
	got, err = ReadHistory(t.Context(), pool, q)
	want = []HistoryPoint{pt(atSec(10, 0, 0), 45, 40, 50, 2), pt(atSec(10, 0, 10), 45, 45, 45, 1), pt(atSec(10, 0, 40), 90, 90, 90, 1)}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("temperature = %v, %v; want %v", got, err, want)
	}
	// Buckets align to a fixed origin, not to from.
	q = HistoryQuery{DroneID: "drn-a", Metric: MetricSignal, From: atSec(10, 0, 5), To: atSec(10, 1, 0), Bucket: 30 * time.Second}
	got, err = ReadHistory(t.Context(), pool, q)
	want = []HistoryPoint{pt(atSec(10, 0, 0), -75, -80, -70, 2), pt(atSec(10, 0, 30), -90, -90, -90, 1)}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("signal = %v, %v; want %v", got, err, want)
	}
}

// Rollup history weights each minute's average by its samples, takes the
// minimum and maximum of the minutes' extremes, and counts a minute that
// began before from. A bucket holding a minute stored before telemetry_1m
// kept both extremes has none for the missing side.
func TestReadHistoryFromTheRollup(t *testing.T) {
	t.Parallel()
	pool := rollupDB(t)
	mustExec(t, pool, `INSERT INTO telemetry_1m (drone_id, bucket, battery_avg, battery_min, battery_max, temp_avg, temp_min, temp_max, signal_avg, signal_min, signal_max, samples) VALUES
		('drn-a', '2026-12-09 10:00Z', 80, 70, 85, 40, 35, 50, -60, -70, -50, 60),
		('drn-a', '2026-12-09 10:01Z', 50, 40, 60, 70, 60, 95, -80, -90, -75, 20),
		('drn-a', '2026-12-09 10:02Z', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 5),
		('drn-a', '2026-12-09 10:05Z', 30, 25, 35, 30, NULL, 31, -50, -55, NULL, 60),
		('drn-a', '2026-12-09 10:10Z', 99, 99, 99, 99, 99, 99, -1, -1, -1, 60),
		('drn-b', '2026-12-09 10:00Z', 1, 1, 1, 1, 1, 1, -1, -1, -1, 60)`)
	q := HistoryQuery{DroneID: "drn-a", Metric: MetricBattery, From: atSec(10, 0, 30), To: atSec(10, 10, 0), Bucket: 5 * time.Minute, Rollup: true}
	got, err := ReadHistory(t.Context(), pool, q)
	// 10:00 to 10:05: (80×60 + 50×20) / 80 = 72.5, minimum 40, maximum 85.
	want := []HistoryPoint{pt(atSec(10, 0, 0), 72.5, 40, 85, 80), pt(atSec(10, 5, 0), 30, 25, 35, 60)}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("battery = %v, %v; want %v", got, err, want)
	}
	q.Metric = MetricTemp
	got, err = ReadHistory(t.Context(), pool, q)
	// 10:05's minute was stored before telemetry_1m kept temp_min or signal_max.
	noMin := pt(atSec(10, 5, 0), 30, 0, 31, 60)
	noMin.Min = nil
	want = []HistoryPoint{pt(atSec(10, 0, 0), 47.5, 35, 95, 80), noMin}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("temperature = %v, %v; want %v", got, err, want)
	}
	q.Metric = MetricSignal
	got, err = ReadHistory(t.Context(), pool, q)
	noMax := pt(atSec(10, 5, 0), -50, -55, 0, 60)
	noMax.Max = nil
	want = []HistoryPoint{pt(atSec(10, 0, 0), -65, -90, -50, 80), noMax}
	if err != nil || !samePoints(got, want) {
		t.Fatalf("signal = %v, %v; want %v", got, err, want)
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

// pt is a history point with both extremes.
func pt(at time.Time, avg, low, high float32, samples int) HistoryPoint {
	return HistoryPoint{At: at, Avg: avg, Min: &low, Max: &high, Samples: samples}
}

func samePoints(got, want []HistoryPoint) bool {
	sameExtreme := func(a, b *float32) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return slices.EqualFunc(got, want, func(a, b HistoryPoint) bool {
		return a.At.Equal(b.At) && a.Avg == b.Avg && sameExtreme(a.Min, b.Min) && sameExtreme(a.Max, b.Max) && a.Samples == b.Samples
	})
}
