package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/clock"
)

// Defaults of the rollup's settings (data layer design).
const (
	DefaultRollupInterval  = time.Minute
	DefaultRollupWindow    = 3 * time.Minute
	DefaultRollupRetention = 7 * 24 * time.Hour
)

// Rollup keeps telemetry_1m, the per-minute averages, minimums and maximums
// that charts longer than 6 h read (data layer design, "Write paths"). Each
// pass recomputes the last Window of minutes from raw telemetry, so frames
// that arrived late since the last pass are folded in, then the minutes the
// writer marked in rollup_dirty for frames later than that (see LateAfter),
// and deletes rollups older than Retention. Pass does one pass, Run one
// every Interval.
type Rollup struct {
	Pool *pgxpool.Pool
	// Interval is the time between passes (ROLLUP_INTERVAL).
	Interval time.Duration
	// Window is how far back each pass recomputes (ROLLUP_WINDOW). It must be
	// at least Interval plus a minute, so every minute is recomputed at least
	// once after it ends.
	Window time.Duration
	// Retention is how long rollups are kept (ROLLUP_RETENTION).
	Retention time.Duration
	// MaxCatchUp is the furthest back a pass ever reaches: raw telemetry is
	// gone past it (TELEMETRY_RETENTION).
	MaxCatchUp time.Duration
	// ClockSkewMax is how far ahead of the server's clock a stored frame may
	// be (CLOCK_SKEW_MAX), so how far past the last pass the newest rollup
	// may lie.
	ClockSkewMax time.Duration
	Clock        clock.Clock
	Logger       *slog.Logger

	// since is where the pass after the last successful one would begin if
	// it came on time: a pass after failed ones starts there, so no minute
	// is skipped. Every minute before it ended at least Window - Interval
	// before a successful pass. Zero before the first pass. Only Pass and
	// resume touch it, one call at a time.
	since time.Time
}

// LateAfter is how old a frame may be when it is committed and still be
// folded in by the window of a pass that reads it: Window less Interval
// (every pass that began before the commit set since no later than its own
// start plus Interval less Window). The writer marks older frames' minutes
// in rollup_dirty (WriterConfig.LateAfter). With Window at least Interval
// plus a minute, it is at least a minute.
func (r *Rollup) LateAfter() time.Duration { return r.Window - r.Interval }

// lateChunk is the most marked minutes one pass reads, recomputes and
// unmarks at a time (marksSQL's LIMIT).
const lateChunk = 1000

// catchUpSlice is the most a catch-up recomputes in one statement, so each
// stays short and a pass cut off midway keeps what it finished.
const catchUpSlice = time.Hour

// rollupSQL recomputes every minute bucket from $1 up to $2. It walks the drones
// and reads each one's recent frames through telemetry (drone_id, timestamp),
// so it never scans a whole hourly partition. A new drone's first frames can
// be written just before its drones row (another writer); the next pass,
// whose window still covers them, rolls them up.
const rollupSQL = `
INSERT INTO telemetry_1m (drone_id, bucket, battery_avg, battery_min, battery_max, temp_avg, temp_min, temp_max, signal_avg, signal_min, signal_max, samples)
SELECT d.drone_id, m.bucket, m.battery_avg, m.battery_min, m.battery_max, m.temp_avg, m.temp_min, m.temp_max, m.signal_avg, m.signal_min, m.signal_max, m.samples
  FROM drones d
  CROSS JOIN LATERAL (
    SELECT date_bin('1 minute', t.timestamp, TIMESTAMPTZ '2000-01-01 00:00:00Z') AS bucket,
           avg(t.battery_pct)::real AS battery_avg, min(t.battery_pct) AS battery_min, max(t.battery_pct) AS battery_max,
           avg(t.motor_temp_c)::real AS temp_avg, min(t.motor_temp_c) AS temp_min, max(t.motor_temp_c) AS temp_max,
           avg(t.signal_dbm)::real AS signal_avg, min(t.signal_dbm) AS signal_min, max(t.signal_dbm) AS signal_max,
           count(*)::int AS samples
      FROM telemetry t
     WHERE t.drone_id = d.drone_id AND t.timestamp >= $1 AND t.timestamp < $2
     GROUP BY 1
  ) m
ON CONFLICT (drone_id, bucket) DO UPDATE SET
  battery_avg = EXCLUDED.battery_avg, battery_min = EXCLUDED.battery_min, battery_max = EXCLUDED.battery_max,
  temp_avg = EXCLUDED.temp_avg, temp_min = EXCLUDED.temp_min, temp_max = EXCLUDED.temp_max,
  signal_avg = EXCLUDED.signal_avg, signal_min = EXCLUDED.signal_min, signal_max = EXCLUDED.signal_max,
  samples = EXCLUDED.samples`

// Pass recomputes the minutes from the start of the one Window before now
// on, or from where the one after the last successful pass would have begun
// if that is earlier (but never more than MaxCatchUp back), then deletes
// rollups whose minute began more than Retention before now. It returns
// how many buckets it wrote and deleted.
func (r *Rollup) Pass(ctx context.Context, now time.Time) (written, deleted int64, err error) {
	window := now.Add(-r.Window).Truncate(time.Minute)
	from := window
	if !r.since.IsZero() && r.since.Before(from) {
		from = r.since
	}
	if floor := now.Add(-r.MaxCatchUp); from.Before(floor) {
		from = floor
	}
	// Slices start on a whole minute, so no minute is split between two
	// statements; a pass that fails leaves the next one to start here.
	from = from.Truncate(time.Minute)
	r.since = from
	// A catch-up goes an hour at a time, oldest first; each slice done moves
	// since past it. The last slice is open-ended: frames up to
	// CLOCK_SKEW_MAX ahead count too.
	for start := from; ; {
		end := start.Add(catchUpSlice)
		last := !end.Before(window)
		upper := pgtype.Timestamptz{Time: end, Valid: true}
		if last {
			upper = pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
		}
		tag, execErr := r.Pool.Exec(ctx, rollupSQL, start, upper)
		if execErr != nil {
			return written, 0, fmt.Errorf("store: rollup: %w", execErr)
		}
		written += tag.RowsAffected()
		if last {
			break
		}
		r.since, start = end, end
	}
	r.since = now.Add(r.Interval - r.Window).Truncate(time.Minute)
	tag, err := r.Pool.Exec(ctx, `DELETE FROM telemetry_1m WHERE bucket < $1`, now.Add(-r.Retention))
	if err != nil {
		return written, 0, fmt.Errorf("store: rollup retention: %w", err)
	}
	late, err := r.recomputeMarked(ctx)
	return written + late, tag.RowsAffected(), err
}

// markedSQL recomputes the minute buckets $2 of drones $1 (parallel arrays).
// A minute with no frames left, its raw partition dropped, is left as it is.
const markedSQL = `
INSERT INTO telemetry_1m (drone_id, bucket, battery_avg, battery_min, battery_max, temp_avg, temp_min, temp_max, signal_avg, signal_min, signal_max, samples)
SELECT h.drone_id, h.bucket, m.battery_avg, m.battery_min, m.battery_max, m.temp_avg, m.temp_min, m.temp_max, m.signal_avg, m.signal_min, m.signal_max, m.samples
  FROM unnest($1::text[], $2::timestamptz[]) AS h(drone_id, bucket)
  CROSS JOIN LATERAL (
    SELECT avg(t.battery_pct)::real AS battery_avg, min(t.battery_pct) AS battery_min, max(t.battery_pct) AS battery_max,
           avg(t.motor_temp_c)::real AS temp_avg, min(t.motor_temp_c) AS temp_min, max(t.motor_temp_c) AS temp_max,
           avg(t.signal_dbm)::real AS signal_avg, min(t.signal_dbm) AS signal_min, max(t.signal_dbm) AS signal_max,
           count(*)::int AS samples
      FROM telemetry t
     WHERE t.drone_id = h.drone_id AND t.timestamp >= h.bucket AND t.timestamp < h.bucket + INTERVAL '1 minute'
    HAVING count(*) > 0
  ) m
ON CONFLICT (drone_id, bucket) DO UPDATE SET
  battery_avg = EXCLUDED.battery_avg, battery_min = EXCLUDED.battery_min, battery_max = EXCLUDED.battery_max,
  temp_avg = EXCLUDED.temp_avg, temp_min = EXCLUDED.temp_min, temp_max = EXCLUDED.temp_max,
  signal_avg = EXCLUDED.signal_avg, signal_min = EXCLUDED.signal_min, signal_max = EXCLUDED.signal_max,
  samples = EXCLUDED.samples`

// unmarkSQL deletes the marks $1, $2 whose number is still $3: one marked
// again since it was read keeps its new number, for the next pass. It locks
// them in key order, as the writer does, so the two never deadlock.
const unmarkSQL = `
DELETE FROM rollup_dirty
 WHERE (drone_id, bucket, mark) IN (
   SELECT d.drone_id, d.bucket, d.mark
     FROM rollup_dirty d
     JOIN unnest($1::text[], $2::timestamptz[], $3::bigint[]) AS h(drone_id, bucket, mark)
       ON d.drone_id = h.drone_id AND d.bucket = h.bucket AND d.mark = h.mark
    ORDER BY d.drone_id, d.bucket
      FOR UPDATE OF d)`

// marksSQL reads the next $3 (lateChunk) marks after ($1, $2) in key order.
const marksSQL = `
SELECT drone_id, bucket, mark FROM rollup_dirty
 WHERE (drone_id, bucket) > ($1, $2)
 ORDER BY drone_id, bucket LIMIT $3`

// dirtyMinute is one rollup_dirty row.
type dirtyMinute struct {
	Drone  string
	Bucket time.Time
	Mark   int64
}

// recomputeMarked recomputes the minutes marked in rollup_dirty and deletes
// their marks, lateChunk at a time in key order. Each chunk's statements
// start after its marks were read, so they see every frame whose mark they
// read. It returns how many buckets it wrote; a chunk done stays done on an
// error.
func (r *Rollup) recomputeMarked(ctx context.Context) (int64, error) {
	var written int64
	afterDrone, afterBucket := "", time.Time{}
	for {
		// Query's error comes back through CollectRows too.
		rows, _ := r.Pool.Query(ctx, marksSQL, afterDrone, afterBucket, lateChunk) //nolint:errcheck // see above
		marked, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dirtyMinute])
		if err != nil {
			return written, fmt.Errorf("store: rollup marks: %w", err)
		}
		if len(marked) == 0 {
			return written, nil
		}
		drones := make([]string, len(marked))
		buckets := make([]time.Time, len(marked))
		marks := make([]int64, len(marked))
		for i, m := range marked {
			drones[i], buckets[i], marks[i] = m.Drone, m.Bucket, m.Mark
		}
		tag, err := r.Pool.Exec(ctx, markedSQL, drones, buckets)
		if err != nil {
			return written, fmt.Errorf("store: rollup late minutes: %w", err)
		}
		written += tag.RowsAffected()
		if _, err = r.Pool.Exec(ctx, unmarkSQL, drones, buckets, marks); err != nil {
			return written, fmt.Errorf("store: rollup unmark: %w", err)
		}
		if len(marked) < lateChunk {
			return written, nil
		}
		afterDrone, afterBucket = drones[len(drones)-1], buckets[len(buckets)-1]
	}
}

// Run does a pass at once, then one every Interval until ctx ends. The
// first pass catches up after a restart (see resume). A failed pass is
// logged; the next one starts where it did.
func (r *Rollup) Run(ctx context.Context) {
	ticker := r.Clock.NewTicker(r.Interval)
	defer ticker.Stop()
	if err := r.resume(ctx); err != nil && ctx.Err() == nil {
		r.Logger.Error("store: newest rollup unknown; rolling up only the last window", "err", err)
	}
	for {
		now := r.Clock.Now()
		written, deleted, err := r.Pass(ctx, now)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			r.Logger.Error("store: rollup failed; retrying at the next pass", "err", err)
		default:
			r.Logger.Debug("store: telemetry rolled up", "at", now, "buckets", written, "deleted", deleted)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
		}
	}
}

// resume sets where the first pass starts after a restart, so it covers
// whatever the last pass before it would have left to the next: the newest
// stored rollup's minute (no later than now), less ClockSkewMax, as a drone
// whose clock ran ahead may have put it past the last pass, and less a
// Window, which the next pass would have recomputed. With no rollup at all,
// it starts as far back as raw telemetry goes.
func (r *Rollup) resume(ctx context.Context) error {
	var newest *time.Time
	if err := r.Pool.QueryRow(ctx, `SELECT max(bucket) FROM telemetry_1m`).Scan(&newest); err != nil {
		return fmt.Errorf("store: newest rollup: %w", err)
	}
	now := r.Clock.Now()
	if newest == nil {
		r.since = now.Add(-r.MaxCatchUp)
		return nil
	}
	if newest.After(now) {
		newest = &now
	}
	r.since = newest.Add(-r.ClockSkewMax - r.Window)
	return nil
}
