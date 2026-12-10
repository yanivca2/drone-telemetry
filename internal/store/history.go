package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Metric is a telemetry metric a chart can show; the names are the alert
// rules' metrics, so the chart can match its threshold lines to a rule.
type Metric string

// The chartable metrics.
const (
	MetricBattery Metric = "battery_pct"
	MetricTemp    Metric = "motor_temp_c"
	MetricSignal  Metric = "signal_dbm"
)

// Metrics lists the chartable metrics.
var Metrics = []Metric{MetricBattery, MetricTemp, MetricSignal}

// historyColumns maps a metric to its columns: in telemetry, then the
// average, minimum and maximum in telemetry_1m.
var historyColumns = map[Metric][4]string{
	MetricBattery: {"battery_pct", "battery_avg", "battery_min", "battery_max"},
	MetricTemp:    {"motor_temp_c", "temp_avg", "temp_min", "temp_max"},
	MetricSignal:  {"signal_dbm", "signal_avg", "signal_min", "signal_max"},
}

// HistoryQuery asks for one drone's metric over [From, To), averaged into
// buckets of Bucket. Rollup reads telemetry_1m (Bucket then a whole number
// of minutes) instead of raw telemetry.
type HistoryQuery struct {
	DroneID  string
	Metric   Metric
	From, To time.Time
	Bucket   time.Duration
	Rollup   bool
}

// HistoryPoint is one bucket: its start, the average, the minimum and
// maximum, and how many frames it averages, so a chart can fold later
// frames into it. Min and Max are nil for rollup minutes stored before
// telemetry_1m kept both extremes (migration 000006).
type HistoryPoint struct {
	At       time.Time
	Avg      float32
	Min, Max *float32
	Samples  int
}

// bucketOrigin aligns buckets, as the rollup aligns minutes.
var bucketOrigin = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// ReadHistory returns q's buckets that hold the metric, oldest first; a
// bucket without it (the drone silent, or offline) is left out, so the
// chart shows a gap. Raw reads go through telemetry (drone_id, timestamp);
// rollup reads through telemetry_1m's primary key, averaging minutes
// weighted by their samples. Samples count frames, not readings of the
// metric; the two agree because ingest refuses a frame missing any metric.
func ReadHistory(ctx context.Context, db *pgxpool.Pool, q HistoryQuery) ([]HistoryPoint, error) {
	cols, ok := historyColumns[q.Metric]
	if !ok {
		return nil, fmt.Errorf("store: history of unknown metric %q", q.Metric)
	}
	var sql string
	if q.Rollup {
		// A minute partly before From still belongs to the range. A bucket
		// with an older minute lacking an extreme has none: a band over
		// part of it would understate it.
		sql = fmt.Sprintf(`SELECT date_bin($4, bucket, $5) AS b,
			(sum(%[1]s * samples) / sum(samples))::real,
			CASE WHEN count(%[2]s) = count(*) THEN min(%[2]s) END, CASE WHEN count(%[3]s) = count(*) THEN max(%[3]s) END,
			sum(samples)::int
			  FROM telemetry_1m
			 WHERE drone_id = $1 AND bucket >= date_bin('1 minute', $2::timestamptz, $5) AND bucket < $3 AND %[1]s IS NOT NULL
			 GROUP BY b ORDER BY b`, cols[1], cols[2], cols[3])
	} else {
		sql = fmt.Sprintf(`SELECT date_bin($4, timestamp, $5) AS b, avg(%[1]s)::real, min(%[1]s), max(%[1]s), count(*)::int
			  FROM telemetry
			 WHERE drone_id = $1 AND timestamp >= $2 AND timestamp < $3 AND %[1]s IS NOT NULL
			 GROUP BY b ORDER BY b`, cols[0])
	}
	// Query errors surface from CollectRows.
	rows, _ := db.Query(ctx, sql, q.DroneID, q.From, q.To, q.Bucket, bucketOrigin)
	points, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (HistoryPoint, error) {
		var p HistoryPoint
		err := row.Scan(&p.At, &p.Avg, &p.Min, &p.Max, &p.Samples)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: history: %w", err)
	}
	return points, nil
}
