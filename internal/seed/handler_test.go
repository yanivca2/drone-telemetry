package seed

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"drone-telemetry/internal/store"
)

// GET /v1/seed answers the seed's epoch and warning start, 404 without a
// seed, and 503 when the database cannot say.
func TestHandler(t *testing.T) {
	epoch := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		info   store.SeedInfo
		ok     bool
		err    error
		status int
		body   string
		ctype  string
	}{
		{"seeded", store.SeedInfo{Epoch: epoch, WarningAt: epoch.Add(24*time.Hour - 2*time.Minute)}, true, nil, http.StatusOK,
			`{"v":1,"epoch":"2026-12-09T12:00:00.000Z","warning_at":"2026-12-10T11:58:00.000Z"}` + "\n", "application/json"},
		// Errors are plain text, as on the other /v1 routes.
		{"not seeded", store.SeedInfo{}, false, nil, http.StatusNotFound, "not seeded\n", "text/plain; charset=utf-8"},
		{"database down", store.SeedInfo{}, false, errors.New("down"), http.StatusServiceUnavailable, "seed info unavailable\n", "text/plain; charset=utf-8"},
	} {
		h := Handler(func(context.Context) (store.SeedInfo, bool, error) { return tc.info, tc.ok, tc.err }, slog.New(slog.DiscardHandler))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/seed", http.NoBody))
		if rec.Code != tc.status || rec.Body.String() != tc.body || rec.Header().Get("Content-Type") != tc.ctype {
			t.Errorf("%s: %d %q %s", tc.name, rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
		}
	}
}
