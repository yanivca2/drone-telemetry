package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"drone-telemetry/internal/commands"
)

// CommandService creates commands and reads them back (commands.Service).
type CommandService interface {
	Create(ctx context.Context, droneID string, t commands.Type, p commands.Params, key string) (commands.Command, error)
	Get(ctx context.Context, id string) (commands.Command, bool, error)
	Recent(ctx context.Context, droneID string, limit int) ([]commands.Command, error)
}

// DefaultCommandLimit is how many commands GET /api/drones/{id}/commands
// returns without a limit: what the command panel lists.
const DefaultCommandLimit = 20

// maxCommandBody bounds a send-command request's body: the largest valid
// one is a few dozen bytes.
const maxCommandBody = 4 << 10

// commandRequest is a send-command request's body.
type commandRequest struct {
	Type   string          `json:"type"`
	Params json.RawMessage `json:"params"`
}

// sendCommand creates a Pending command for a drone the server knows, and
// answers 202 with it. A repeat of an Idempotency-Key answers with the
// first command instead of sending a second.
func (a *api) sendCommand(w http.ResponseWriter, r *http.Request) {
	droneID := r.PathValue("id")
	if _, ok := a.cfg.Fleet.View(droneID); !ok {
		problem(w, http.StatusNotFound, "drone-not-found", "Drone not found", fmt.Sprintf("no drone %q has reported", droneID))
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" && !commands.ValidKey(key) {
		badParam(w, fmt.Sprintf("Idempotency-Key: want 1 to %d printable ASCII characters", commands.MaxIdempotencyKey))
		return
	}
	var req commandRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCommandBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		badParam(w, `body: want {"type": "RETURN_TO_BASE"} or {"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 5000}}`)
		return
	}
	t, p, err := commands.Parse(req.Type, req.Params)
	if err != nil {
		badParam(w, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
	defer cancel()
	c, err := a.cfg.Commands.Create(ctx, droneID, t, p, key)
	if err != nil {
		a.cfg.Logger.Warn("api: command not created", "drone_id", droneID, "err", err)
		detail := "the database did not answer; try again"
		if errors.Is(err, commands.ErrDroneNotStored) {
			detail = "the server has only just heard from this drone; try again in a moment"
			// Its row is written within a flush interval (DB_FLUSH_INTERVAL).
			w.Header().Set("Retry-After", "1")
		}
		problem(w, http.StatusServiceUnavailable, "unavailable", "Command not sent", detail)
		return
	}
	w.Header().Set("Location", "/api/commands/"+c.ID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(commands.StateOf(&c))
}

// command returns one command as it stands.
func (a *api) command(w http.ResponseWriter, r *http.Request) {
	parsed, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		badParam(w, fmt.Sprintf("command ID %q: want a UUID", r.PathValue("id")))
		return
	}
	// Canonical, whatever form uuid.Parse took (urn:uuid:, braces).
	id := parsed.String()
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
	defer cancel()
	c, found, err := a.cfg.Commands.Get(ctx, id)
	switch {
	case err != nil:
		a.cfg.Logger.Warn("api: command unavailable", "command_id", id, "err", err)
		problem(w, http.StatusServiceUnavailable, "unavailable", "Command unavailable", "the database did not answer; try again")
	case !found:
		problem(w, http.StatusNotFound, "command-not-found", "Command not found", fmt.Sprintf("no command %s", id))
	default:
		writeJSON(w, commands.StateOf(&c))
	}
}

// commandList is a drone's recent commands.
type commandList struct {
	Commands []commands.State `json:"commands"`
}

// droneCommands lists a drone's newest commands, newest first.
func (a *api) droneCommands(w http.ResponseWriter, r *http.Request) {
	droneID := r.PathValue("id")
	if _, ok := a.cfg.Fleet.View(droneID); !ok {
		problem(w, http.StatusNotFound, "drone-not-found", "Drone not found", fmt.Sprintf("no drone %q has reported", droneID))
		return
	}
	limit := min(DefaultCommandLimit, a.cfg.PageSize)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > a.cfg.PageSize {
			badParam(w, fmt.Sprintf("limit %q: want 1 to %d", raw, a.cfg.PageSize))
			return
		}
		limit = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
	defer cancel()
	found, err := a.cfg.Commands.Recent(ctx, droneID, limit)
	if err != nil {
		a.cfg.Logger.Warn("api: commands unavailable", "drone_id", droneID, "err", err)
		problem(w, http.StatusServiceUnavailable, "unavailable", "Commands unavailable", "the database did not answer; try again")
		return
	}
	list := commandList{Commands: make([]commands.State, 0, len(found))}
	for i := range found {
		list.Commands = append(list.Commands, commands.StateOf(&found[i]))
	}
	writeJSON(w, list)
}
