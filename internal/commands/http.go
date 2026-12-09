package commands

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"drone-telemetry/internal/contract"
)

// NewAgentHandler returns the agents' command routes:
// GET /v1/agents/{drone_id}/commands?wait=25s, the long-poll.
func NewAgentHandler(s *Service, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	h := &agentHandler{s: s, log: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/agents/{id}/commands", h.poll)
	return mux
}

type agentHandler struct {
	s   *Service
	log *slog.Logger
}

// poll answers with the drone's unexpired Pending commands, oldest first,
// as soon as there are any, or an empty list once the wait is over. A drone
// the server has not heard from yet simply has none.
func (h *agentHandler) poll(w http.ResponseWriter, r *http.Request) {
	droneID := r.PathValue("id")
	if !contract.ValidDroneID(droneID) {
		http.Error(w, fmt.Sprintf("drone_id %q is not a drone ID", droneID), http.StatusBadRequest)
		return
	}
	wait, longest := h.s.cfg.PollWait, h.s.cfg.MaxPollWait
	if raw := r.URL.Query().Get("wait"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 || d > longest {
			http.Error(w, fmt.Sprintf("wait %q: want a duration from 0s to %v", raw, longest), http.StatusBadRequest)
			return
		}
		wait = d
	}
	pending, err := h.s.Poll(r.Context(), droneID, wait)
	if err != nil {
		if r.Context().Err() == nil {
			h.log.Warn("commands: long-poll failed", "drone_id", droneID, "err", err)
			w.Header().Set("Retry-After", "1")
			http.Error(w, "commands unavailable; try again", http.StatusServiceUnavailable)
		}
		return // the agent went away: nobody to answer
	}
	list := contract.CommandList{V: contract.Version, Commands: make([]contract.Command, 0, len(pending))}
	for _, c := range pending {
		list.Commands = append(list.Commands, contract.Command{
			CommandID: c.ID, Type: string(c.Type), Params: c.Params, ExpiresAt: contract.NewTimestamp(c.ExpiresAt),
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}
