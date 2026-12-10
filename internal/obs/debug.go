package obs

import (
	"net/http"
	"net/http/pprof" //nolint:gosec // G108: served on the debug port only, which is not published outside Docker
)

// DefaultPprofAddr is PPROF_ADDR's default: the debug port.
const DefaultPprofAddr = ":6060"

// DebugHandler serves the Go profiler (net/http/pprof) under /debug/pprof/,
// for the debug port (central server design, "Health"). It is a mux of its
// own: nothing of it reaches the public port.
func DebugHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}
