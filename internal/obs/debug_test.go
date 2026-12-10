package obs

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The profiler's index and named profiles are served; nothing else is.
func TestDebugHandlerServesThePprofEndpoints(t *testing.T) {
	t.Parallel()
	h := DebugHandler()
	for path, want := range map[string]int{
		"/debug/pprof/":                  http.StatusOK,
		"/debug/pprof/goroutine?debug=1": http.StatusOK,
		"/debug/pprof/cmdline":           http.StatusOK,
		"/debug/pprof/symbol":            http.StatusOK,
		"/debug/pprof/profile?seconds=1": http.StatusOK,
		"/debug/pprof/trace?seconds=0.1": http.StatusOK,
		"/metrics":                       http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
		if path == "/debug/pprof/goroutine?debug=1" && !strings.Contains(rec.Body.String(), "goroutine profile") {
			t.Errorf("%s: %s", path, rec.Body.String())
		}
	}
}
