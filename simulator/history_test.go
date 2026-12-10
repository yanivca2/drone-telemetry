package simulator

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serveSeed answers GET /v1/seed with status and body.
func serveSeed(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/seed" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The server's seed info becomes the history the drones continue; no seed
// is ErrNotSeeded; anything else is an error.
func TestFetchHistory(t *testing.T) {
	url := serveSeed(t, http.StatusOK, `{"v":1,"epoch":"2026-12-09T12:00:00.000Z","warning_at":"2026-12-10T11:58:00.000Z"}`)
	h, err := FetchHistory(t.Context(), http.DefaultClient, url)
	if err != nil || !h.Epoch.Equal(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)) || !h.WarningAt.Equal(time.Date(2026, 12, 10, 11, 58, 0, 0, time.UTC)) {
		t.Fatalf("history %+v, err %v", h, err)
	}
	if _, err := FetchHistory(t.Context(), http.DefaultClient, serveSeed(t, http.StatusNotFound, `{"error":"not seeded"}`)); !errors.Is(err, ErrNotSeeded) {
		t.Fatalf("not seeded: err %v", err)
	}
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"server error":      {http.StatusServiceUnavailable, `{}`, "503"},
		"not JSON":          {http.StatusOK, `seed`, "invalid character"},
		"no epoch":          {http.StatusOK, `{"v":1}`, "want a warning after the epoch"},
		"another version":   {http.StatusOK, `{"v":2,"epoch":"2026-12-09T12:00:00Z","warning_at":"2026-12-10T11:58:00Z"}`, "version 2, want 1"},
		"warning before it": {http.StatusOK, `{"v":1,"epoch":"2026-12-09T12:00:00Z","warning_at":"2026-12-09T11:00:00Z"}`, "want a warning after the epoch"},
	} {
		if _, err := FetchHistory(t.Context(), http.DefaultClient, serveSeed(t, tc.status, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", name, err, tc.want)
		}
	}
	if _, err := FetchHistory(t.Context(), http.DefaultClient, "http://127.0.0.1:1"); err == nil {
		t.Error("an unreachable server: no error")
	}
	if _, err := FetchHistory(t.Context(), http.DefaultClient, "://bad"); err == nil {
		t.Error("a bad URL: no error")
	}
}
