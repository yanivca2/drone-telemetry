package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/clock"
)

// Event retention defaults (data layer design, "Volume and retention").
const (
	DefaultEventRetention = 30 * 24 * time.Hour // EVENT_RETENTION
	DefaultEventInterval  = 24 * time.Hour      // EVENT_RETENTION_INTERVAL: a daily job
)

// EventRetention deletes alerts and commands older than Retention, once at
// start and then every Interval. Only events that are over go: a Resolved
// alert by when it resolved, a finished command by when it finished. An
// open alert stays however old it is, and so would a command that somehow
// never finished.
type EventRetention struct {
	Pool      *pgxpool.Pool
	Retention time.Duration // EVENT_RETENTION
	Interval  time.Duration // EVENT_RETENTION_INTERVAL
	Clock     clock.Clock
	Logger    *slog.Logger
}

// Pass deletes the events that ended before now minus Retention and
// returns how many alerts and commands it deleted.
func (e *EventRetention) Pass(ctx context.Context, now time.Time) (alerts, commands int64, err error) {
	cutoff := now.Add(-e.Retention)
	tag, err := e.Pool.Exec(ctx, `DELETE FROM alerts WHERE status = 'RESOLVED' AND resolved_at < $1`, cutoff)
	if err != nil {
		return 0, 0, fmt.Errorf("store: delete old alerts: %w", err)
	}
	alerts = tag.RowsAffected()
	tag, err = e.Pool.Exec(ctx, `DELETE FROM commands
		WHERE status IN ('COMPLETED', 'FAILED', 'TIMED_OUT') AND finished_at < $1`, cutoff)
	if err != nil {
		return alerts, 0, fmt.Errorf("store: delete old commands: %w", err)
	}
	return alerts, tag.RowsAffected(), nil
}

// Run does a pass at once and then one every Interval, until ctx ends. A
// failed pass is logged; the next one tries again.
func (e *EventRetention) Run(ctx context.Context) {
	ticker := e.Clock.NewTicker(e.Interval)
	defer ticker.Stop()
	for {
		alerts, commands, err := e.Pass(ctx, e.Clock.Now())
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			e.Logger.Error("store: event retention failed; retrying at the next pass", "alerts_deleted", alerts, "err", err)
		case alerts+commands > 0:
			e.Logger.Info("store: old events deleted", "alerts", alerts, "commands", commands)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
		}
	}
}
