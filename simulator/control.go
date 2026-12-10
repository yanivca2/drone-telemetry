package simulator

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
)

// ControlHandler serves the simulator's control API for f:
//
//	GET  /control/drones              every drone's state and counters
//	POST /control/drones/{id}/kill    stop a drone (its traffic stops)
//	POST /control/drones/{id}/revive  restart a killed drone, with a new boot_id
//	POST /control/drones/{id}/burst   start a 10 s log storm on its kernel
//	POST /control/drones/{id}/scenario  {"scenario": "anomalous"}: switch its scenario
//	POST /control/fleet/mix           {"nominal": 70, "anomalous": 20, "flaky": 10}: reassign the fleet
//
// Kill, revive, burst and scenario answer with the drone's new state; an
// unknown drone is 404, a drone in the wrong state 409, a stopped fleet 503,
// and an unknown scenario or a body that is not one 400. The mix answers
// with how many drones run each scenario, or 400 for a mix that is not one
// (shares in percent, scenarios left out count 0, adding up to 100). Errors
// are {"error": "..."}.
func ControlHandler(f *Fleet) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /control/drones", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Drones []DroneInfo `json:"drones"`
		}{f.Drones()})
	})
	mux.HandleFunc("POST /control/drones/{id}/kill", func(w http.ResponseWriter, r *http.Request) {
		info, err := f.Kill(r.PathValue("id"))
		answer(w, info, err)
	})
	mux.HandleFunc("POST /control/drones/{id}/revive", func(w http.ResponseWriter, r *http.Request) {
		// The revived drone runs under the fleet's context, not the request's.
		info, err := f.Revive(r.PathValue("id")) //nolint:contextcheck // it must outlive the request
		answer(w, info, err)
	})
	mux.HandleFunc("POST /control/drones/{id}/burst", func(w http.ResponseWriter, r *http.Request) {
		info, err := f.Burst(r.PathValue("id"))
		answer(w, info, err)
	})
	mux.HandleFunc("POST /control/drones/{id}/scenario", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Scenario string `json:"scenario"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{`want {"scenario": "nominal" | "anomalous" | "flaky"}`})
			return
		}
		info, err := f.SetScenario(r.PathValue("id"), body.Scenario)
		answer(w, info, err)
	})
	mux.HandleFunc("POST /control/fleet/mix", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]int
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{`want {"nominal": 85, "anomalous": 10, "flaky": 5}: whole percent adding up to 100`})
			return
		}
		var mix []Share
		for _, name := range slices.Sorted(maps.Keys(body)) {
			mix = append(mix, Share{name, body[name]})
		}
		counts, err := f.SetMix(mix)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, counts)
	})
	return mux
}

func answer(w http.ResponseWriter, info DroneInfo, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, info)
	case errors.Is(err, ErrUnknownDrone):
		writeJSON(w, http.StatusNotFound, errorBody{err.Error()})
	case errors.Is(err, ErrDroneState):
		writeJSON(w, http.StatusConflict, errorBody{err.Error()})
	case errors.Is(err, ErrUnknownScenario):
		writeJSON(w, http.StatusBadRequest, errorBody{err.Error()})
	default:
		writeJSON(w, http.StatusServiceUnavailable, errorBody{err.Error()})
	}
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client may have gone; nothing to do then
}
