package seed

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/store"
)

// Handler serves GET /v1/seed: where the seed's history starts and when its
// Warning drones' warning episode began, for the simulator to fast-forward
// its drone models from the same moment. A database that was never seeded
// answers 404.
func Handler(load func(context.Context) (store.SeedInfo, bool, error), logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info, ok, err := load(r.Context())
		// Errors are plain text, as on the other /v1 routes.
		switch {
		case err != nil:
			logger.Error("seed: info not read", "err", err)
			http.Error(w, "seed info unavailable", http.StatusServiceUnavailable)
		case !ok:
			http.Error(w, "not seeded", http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(contract.SeedInfo{
				V: contract.Version, Epoch: contract.NewTimestamp(info.Epoch), WarningAt: contract.NewTimestamp(info.WarningAt),
			})
		}
	})
}
