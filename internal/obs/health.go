package obs

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"drone-telemetry/internal/clock"
)

// Readiness as /readyz reports it.
const (
	// StatusReady: serving, and the database takes what it is sent.
	StatusReady = "ready"
	// StatusDegraded: serving from memory, but the database cannot be
	// reached or its writes are failing or backed up, so stored data (and
	// whatever is read from it) falls behind: "Live data may be delayed".
	StatusDegraded = "degraded"
	// StatusNotReady: still starting, or shutting down.
	StatusNotReady = "not ready"
)

// ReasonDatabaseUnreachable is the degraded reason when the database does
// not answer the health check's ping.
const ReasonDatabaseUnreachable = "database unreachable"

// DefaultHealthInterval is HEALTH_CHECK_INTERVAL's default.
const DefaultHealthInterval = 2 * time.Second

// Check is a condition that degrades the server while it holds.
type Check struct {
	Reason string      // what /readyz names, such as "database writes failing"
	Failed func() bool // reports whether the condition holds now
}

// HealthConfig configures a Health.
type HealthConfig struct {
	// Ping checks the database; it must return by the context's deadline.
	Ping func(ctx context.Context) error
	// Interval is how often the database is pinged; each ping may take as
	// long (HEALTH_CHECK_INTERVAL). Zero means DefaultHealthInterval.
	Interval time.Duration
	// Checks are read on each request, such as the database writer's.
	Checks []Check
	// Ready reports whether the server has started and is not shutting down.
	Ready  func() bool
	Clock  clock.Clock  // default: clock.Real()
	Logger *slog.Logger // default: slog.Default()
}

// Health tracks the server's readiness and serves /readyz.
type Health struct {
	cfg HealthConfig
	// dbDown is set while the last ping failed. It starts false: the server
	// has just used the database to start.
	dbDown atomic.Bool
}

// NewHealth returns a Health; Run pings the database.
func NewHealth(cfg HealthConfig) *Health {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultHealthInterval
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Health{cfg: cfg}
}

// Run pings the database every Interval until ctx is done, and logs when
// it stops or starts answering.
func (h *Health) Run(ctx context.Context) {
	ticker := h.cfg.Clock.NewTicker(h.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
		}
		pingCtx, cancel := context.WithTimeout(ctx, h.cfg.Interval)
		err := h.cfg.Ping(pingCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		switch down := err != nil; {
		case down && !h.dbDown.Swap(true):
			h.cfg.Logger.Warn("health: database unreachable; degraded", "err", err)
		case !down && h.dbDown.Swap(false):
			h.cfg.Logger.Info("health: database reachable again")
		}
	}
}

// Status returns the readiness and, when degraded, why.
func (h *Health) Status() (status string, reasons []string) {
	if !h.cfg.Ready() {
		return StatusNotReady, nil
	}
	if h.dbDown.Load() {
		reasons = append(reasons, ReasonDatabaseUnreachable)
	}
	for _, c := range h.cfg.Checks {
		if c.Failed() {
			reasons = append(reasons, c.Reason)
		}
	}
	if len(reasons) > 0 {
		return StatusDegraded, reasons
	}
	return StatusReady, nil
}

// healthBody is /readyz's answer.
type healthBody struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
}

// ServeHTTP answers /readyz: 200 when ready, 503 when degraded or not ready,
// with {"status": ..., "reasons": [...]}.
func (h *Health) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	status, reasons := h.Status()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if status != StatusReady {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(healthBody{Status: status, Reasons: reasons})
}
