package obs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/internal/testutil"
)

func readyz(t *testing.T, h *Health) (int, healthBody, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	var body healthBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return rec.Code, body, rec.Header()
}

// /readyz is not ready while starting or shutting down; once ready it is
// degraded while a check fails, naming each, and ready again after.
func TestHealthStatus(t *testing.T) {
	var ready, failing, full atomic.Bool
	h := NewHealth(HealthConfig{Ready: ready.Load, Ping: func(context.Context) error { return nil }, Checks: []Check{
		{Reason: "database writes failing", Failed: failing.Load},
		{Reason: "database writes backed up", Failed: full.Load},
	}})
	if code, body, hdr := readyz(t, h); code != http.StatusServiceUnavailable || body.Status != StatusNotReady || body.Reasons != nil ||
		hdr.Get("Content-Type") != "application/json" || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("starting: %d %+v %v", code, body, hdr)
	}
	ready.Store(true)
	if code, body, _ := readyz(t, h); code != http.StatusOK || body.Status != StatusReady || body.Reasons != nil {
		t.Fatalf("ready: %d %+v", code, body)
	}
	failing.Store(true)
	full.Store(true)
	if code, body, _ := readyz(t, h); code != http.StatusServiceUnavailable || body.Status != StatusDegraded ||
		!slices.Equal(body.Reasons, []string{"database writes failing", "database writes backed up"}) {
		t.Fatalf("degraded: %d %+v", code, body)
	}
	failing.Store(false)
	full.Store(false)
	if status, reasons := h.Status(); status != StatusReady || reasons != nil {
		t.Fatalf("recovered: %s %v", status, reasons)
	}
	// Shutting down outranks being degraded.
	failing.Store(true)
	ready.Store(false)
	if status, _ := h.Status(); status != StatusNotReady {
		t.Fatalf("shutting down: %s", status)
	}
}

// Run pings the database every Interval, each ping bounded by it: the
// database not answering degrades the server until it answers again, and
// each change is logged once.
func TestHealthPingsTheDatabase(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	var down atomic.Bool
	pings := make(chan time.Duration, 16) // each ping's time left
	var logs testutil.SyncBuffer
	h := NewHealth(HealthConfig{
		Interval: 3 * time.Second, Ready: func() bool { return true }, Clock: clk,
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		Ping: func(ctx context.Context) error {
			deadline, _ := ctx.Deadline()
			pings <- time.Until(deadline)
			if down.Load() {
				return errors.New("connection refused")
			}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	tick := func() {
		t.Helper()
		clk.WaitForWaiters(t, 1, 2*time.Second)
		clk.Advance(3 * time.Second)
		if left := <-pings; left <= 0 || left > 3*time.Second {
			t.Fatalf("ping with %v left, want up to the interval", left)
		}
	}
	status := func() string {
		s, _ := h.Status()
		return s
	}

	tick()
	testutil.Eventually(t, 2*time.Second, func() bool { return status() == StatusReady })
	down.Store(true)
	tick()
	testutil.Eventually(t, 2*time.Second, func() bool { return status() == StatusDegraded })
	if _, reasons := h.Status(); !slices.Equal(reasons, []string{ReasonDatabaseUnreachable}) {
		t.Fatalf("reasons %v", reasons)
	}
	tick() // still down: logged once
	down.Store(false)
	tick()
	testutil.Eventually(t, 2*time.Second, func() bool { return status() == StatusReady })
	tick()
	cancel()
	<-done
	if out := logs.String(); strings.Count(out, "database unreachable") != 1 || strings.Count(out, "reachable again") != 1 {
		t.Fatalf("logs:\n%s", out)
	}
}

// A ping cut short by Run's own end changes nothing.
func TestHealthStopsMidPing(t *testing.T) {
	clk := testutil.NewFakeClock(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	h := NewHealth(HealthConfig{Ready: func() bool { return true }, Clock: clk, Ping: func(pctx context.Context) error {
		cancel()
		<-pctx.Done()
		return pctx.Err()
	}})
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	clk.WaitForWaiters(t, 1, 2*time.Second)
	clk.Advance(DefaultHealthInterval)
	<-done
	if s, _ := h.Status(); s != StatusReady {
		t.Fatalf("status %s after a ping cut short by shutdown", s)
	}
}

// The defaults: a 2 s interval, the real clock and the default logger.
func TestHealthDefaults(t *testing.T) {
	h := NewHealth(HealthConfig{Ready: func() bool { return true }})
	if h.cfg.Interval != DefaultHealthInterval || h.cfg.Clock == nil || h.cfg.Logger == nil {
		t.Fatalf("%+v", h.cfg)
	}
}
