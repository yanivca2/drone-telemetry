package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/contract"
)

// NewAgentHandler returns the agents' command routes:
// GET /v1/agents/{drone_id}/commands?wait=25s, the long-poll, and
// POST /v1/agents/{drone_id}/commands/{command_id}/result, a report.
func NewAgentHandler(s *Service, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	h := &agentHandler{s: s, log: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/agents/{id}/commands", h.poll)
	mux.HandleFunc("POST /v1/agents/{id}/commands/{cid}/result", h.result)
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

// maxReportBody bounds a report's body: a few hundred bytes with a reason.
const maxReportBody = 16 << 10

// reportAnswer tells the agent its report is in: whatever the outcome, it
// need not send it again.
type reportAnswer struct {
	V       int     `json:"v"`
	Outcome Outcome `json:"outcome"`
}

// result applies a report the agent posts directly. 200 means the report
// is settled (applied, a repeat, or kept as late); 404 that the drone has
// no such command, and 400 or 413 that the report is malformed, so
// retrying cannot help; 503 asks to try again.
func (h *agentHandler) result(w http.ResponseWriter, r *http.Request) {
	droneID, id := r.PathValue("id"), r.PathValue("cid")
	if !contract.ValidDroneID(droneID) {
		http.Error(w, fmt.Sprintf("drone_id %q is not a drone ID", droneID), http.StatusBadRequest)
		return
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("command_id %q is not a UUID", id), http.StatusBadRequest)
		return
	}
	var body contract.CommandResult
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReportBody))
	dec.DisallowUnknownFields()
	if derr := dec.Decode(&body); derr != nil {
		if errors.As(derr, new(*http.MaxBytesError)) {
			http.Error(w, fmt.Sprintf("body: larger than %d bytes", maxReportBody), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "body: want a command report", http.StatusBadRequest)
		return
	}
	if body.V != contract.Version {
		http.Error(w, fmt.Sprintf("v %d: want %d", body.V, contract.Version), http.StatusBadRequest)
		return
	}
	report := body.CommandReport
	if report.CommandID != "" && report.CommandID != id && report.CommandID != parsed.String() {
		http.Error(w, "command_id in the body differs from the path", http.StatusBadRequest)
		return
	}
	if strings.IndexByte(report.Detail, 0) >= 0 {
		http.Error(w, "detail holds a NUL byte", http.StatusBadRequest)
		return
	}
	report.CommandID = parsed.String()
	ctx, cancel := context.WithTimeout(r.Context(), h.s.cfg.QueryTimeout)
	defer cancel()
	outcome, err := h.s.Report(ctx, droneID, report)
	switch {
	case errors.Is(err, ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, ErrUnknownCommand):
		http.Error(w, fmt.Sprintf("drone %s has no command %s", droneID, id), http.StatusNotFound)
	case err != nil:
		h.log.Warn("commands: report not applied", "drone_id", droneID, "command_id", id, "err", err)
		w.Header().Set("Retry-After", "1")
		http.Error(w, "report not applied; try again", http.StatusServiceUnavailable)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reportAnswer{V: contract.Version, Outcome: outcome})
	}
}
