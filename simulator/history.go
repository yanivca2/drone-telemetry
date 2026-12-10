package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"drone-telemetry/internal/contract"
)

// ErrNotSeeded means the server's database holds no demo seed, so the
// drones start fresh.
var ErrNotSeeded = errors.New("the server holds no seed")

// FetchHistory asks the server where its demo seed's history starts
// (GET /v1/seed), so the drone models can be fast-forwarded from there and
// each drone's live data continues its seeded history. ErrNotSeeded means
// there is none.
func FetchHistory(ctx context.Context, client *http.Client, serverURL string) (History, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL+"/v1/seed", http.NoBody)
	if err != nil {
		return History{}, fmt.Errorf("seed info: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return History{}, fmt.Errorf("seed info: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return History{}, ErrNotSeeded
	default:
		return History{}, fmt.Errorf("seed info: server answered %s", resp.Status)
	}
	var info contract.SeedInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return History{}, fmt.Errorf("seed info: %w", err)
	}
	if info.V != contract.Version {
		return History{}, fmt.Errorf("seed info: version %d, want %d", info.V, contract.Version)
	}
	if info.Epoch.IsZero() || info.WarningAt.Before(info.Epoch.Time) {
		return History{}, fmt.Errorf("seed info: epoch %v, warning at %v: want a warning after the epoch", info.Epoch.Time, info.WarningAt.Time)
	}
	return History{Epoch: info.Epoch.Time, WarningAt: info.WarningAt.Time}, nil
}
