// Package api serves the dashboard's REST endpoints (central server design,
// "Dashboard REST API"). Snapshots come from the shards' in-memory views; an
// area search asks the database which drones are inside. Errors are
// application/problem+json (RFC 9457) with a stable type. The OpenAPI spec
// is served at /api/openapi.json, and the handler tests check every
// response against it.
package api

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/fleet"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
)

// Spec is the API's OpenAPI document.
//
//go:embed openapi.json
var Spec []byte

// DefaultPageSize is how many drones a list page holds (API_PAGE_SIZE).
const DefaultPageSize = 100

// DefaultDBTimeout bounds a request's database query (API_DB_TIMEOUT).
const DefaultDBTimeout = 5 * time.Second

// Fleet is what the shards know of the drones.
type Fleet interface {
	Summary() shard.FleetSummary
	View(droneID string) (*fleet.DroneView, bool)
	Views() []*fleet.DroneView // in drone ID order
}

// AreaSearch returns the drones whose latest position is inside a box.
type AreaSearch func(ctx context.Context, b store.Box) ([]string, error)

// Config configures the API.
type Config struct {
	Fleet Fleet
	Area  AreaSearch
	// PageSize is how many drones a list page holds. Default 100.
	PageSize int
	// DBTimeout bounds a database query a request makes (API_DB_TIMEOUT):
	// past it the request gets a 503 problem. Default 5 s.
	DBTimeout time.Duration
	// AllowedOrigins are the browser origins (host patterns such as
	// "localhost:3000") allowed to call the API from another origin.
	AllowedOrigins []string
	Logger         *slog.Logger
}

type api struct{ cfg Config }

// New returns the API's handler for the /api/ routes.
func New(cfg Config) http.Handler {
	if cfg.PageSize <= 0 {
		cfg.PageSize = DefaultPageSize
	}
	if cfg.DBTimeout <= 0 {
		cfg.DBTimeout = DefaultDBTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	a := &api{cfg: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(Spec)
	})
	mux.HandleFunc("GET /api/fleet/summary", a.summary)
	mux.HandleFunc("GET /api/drones", a.drones)
	mux.HandleFunc("GET /api/drones/{id}", a.drone)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// Every route is a GET: a path one of them serves wants another method.
		get := r.Clone(r.Context())
		get.Method = http.MethodGet
		if _, pattern := mux.Handler(get); pattern != "/api/" {
			w.Header().Set("Allow", "GET")
			problem(w, http.StatusMethodNotAllowed, "method-not-allowed", "Method not allowed", r.Method+" "+r.URL.Path+": use GET")
			return
		}
		problem(w, http.StatusNotFound, "not-found", "Not found", "no such endpoint: "+r.Method+" "+r.URL.Path)
	})
	return a.cors(mux)
}

// Problem types: stable, so the dashboard can tell errors apart.
const problemBase = "urn:drone-telemetry:problem:"

type problemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// problem writes an RFC 9457 problem.
func problem(w http.ResponseWriter, status int, kind, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problemBody{Type: problemBase + kind, Title: title, Status: status, Detail: detail})
}

func badParam(w http.ResponseWriter, detail string) {
	problem(w, http.StatusBadRequest, "invalid-parameter", "Invalid parameter", detail)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (a *api) summary(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, a.cfg.Fleet.Summary())
}

// dronePage is a page of the drone list.
type dronePage struct {
	Drones     []shard.DroneDelta `json:"drones"`
	NextCursor *string            `json:"next_cursor"`
}

// listQuery is the drone list's filters, parsed.
type listQuery struct {
	status   map[fleet.Presence]bool // nil: any
	q        string                  // lower case; "": any
	hasAlert *bool
	area     map[string]bool // nil: anywhere
	after    string          // the cursor: list drones after this ID
}

func (a *api) drones(w http.ResponseWriter, r *http.Request) {
	lq, err := parseList(r.URL.Query())
	if err != nil {
		badParam(w, err.Error())
		return
	}
	if raw := r.URL.Query().Get("bbox"); raw != "" {
		box, err := parseBox(raw)
		if err != nil {
			badParam(w, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
		defer cancel()
		ids, err := a.cfg.Area(ctx, box)
		if err != nil {
			a.cfg.Logger.Warn("api: area search failed", "err", err)
			problem(w, http.StatusServiceUnavailable, "unavailable", "Area search unavailable", "the database did not answer; try again")
			return
		}
		lq.area = make(map[string]bool, len(ids))
		for _, id := range ids {
			lq.area[id] = true
		}
	}

	page := dronePage{Drones: []shard.DroneDelta{}}
	for _, v := range a.cfg.Fleet.Views() {
		if v.DroneID <= lq.after || !lq.keeps(v) {
			continue
		}
		if len(page.Drones) == a.cfg.PageSize {
			next := base64.RawURLEncoding.EncodeToString([]byte(page.Drones[len(page.Drones)-1].DroneID))
			page.NextCursor = &next
			break
		}
		page.Drones = append(page.Drones, shard.DeltaOf(v))
	}
	writeJSON(w, page)
}

// keeps reports whether v passes the filters other than the cursor.
func (lq *listQuery) keeps(v *fleet.DroneView) bool {
	open := 0 // open alerts: none until the alert engine
	return (lq.status == nil || lq.status[v.Presence]) &&
		(lq.q == "" || strings.Contains(strings.ToLower(v.DroneID), lq.q)) &&
		(lq.hasAlert == nil || *lq.hasAlert == (open > 0)) &&
		(lq.area == nil || lq.area[v.DroneID])
}

func parseList(q url.Values) (listQuery, error) {
	var lq listQuery
	if raw := q.Get("status"); raw != "" {
		lq.status = map[fleet.Presence]bool{}
		for part := range strings.SplitSeq(raw, ",") {
			p := fleet.Presence(strings.ToUpper(strings.TrimSpace(part)))
			if p != fleet.Online && p != fleet.Offline && p != fleet.Unknown {
				return lq, fmt.Errorf("status %q: want online, offline or unknown", part)
			}
			lq.status[p] = true
		}
	}
	if raw := q.Get("q"); utf8.RuneCountInString(raw) > 64 {
		return lq, errors.New("q: at most 64 characters")
	} else {
		lq.q = strings.ToLower(raw)
	}
	if raw := q.Get("has_alert"); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return lq, fmt.Errorf("has_alert %q: want true or false", raw)
		}
		lq.hasAlert = &b
	}
	if raw := q.Get("cursor"); raw != "" {
		after, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || !contract.ValidDroneID(string(after)) {
			return lq, errors.New("cursor: not one this API gave out")
		}
		lq.after = string(after)
	}
	return lq, nil
}

// parseBox parses "minLon,minLat,maxLon,maxLat".
func parseBox(raw string) (store.Box, error) {
	parts := strings.Split(raw, ",")
	if len(parts) != 4 {
		return store.Box{}, errors.New("bbox: want minLon,minLat,maxLon,maxLat")
	}
	var v [4]float64
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return store.Box{}, fmt.Errorf("bbox: %q is not a number", p)
		}
		v[i] = f
	}
	b := store.Box{MinLon: v[0], MinLat: v[1], MaxLon: v[2], MaxLat: v[3]}
	switch {
	case b.MinLon < -180 || b.MaxLon > 180 || b.MinLat < -90 || b.MaxLat > 90:
		return b, errors.New("bbox: longitudes are -180 to 180, latitudes -90 to 90")
	case b.MinLon > b.MaxLon || b.MinLat > b.MaxLat:
		return b, errors.New("bbox: the minimums must not exceed the maximums")
	}
	return b, nil
}

// droneDetail is one drone's latest state and open alerts.
type droneDetail struct {
	Drone       shard.DroneDelta `json:"drone"`
	FirmwareVer string           `json:"firmware_ver"`
	Latest      *latestFrame     `json:"latest"`
	Alerts      []any            `json:"alerts"`
}

type latestFrame struct {
	BootID string `json:"boot_id"`
	contract.TelemetryFrame
}

func (a *api) drone(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, ok := a.cfg.Fleet.View(id)
	if !ok {
		problem(w, http.StatusNotFound, "drone-not-found", "Drone not found", fmt.Sprintf("no drone %q has reported", id))
		return
	}
	d := droneDetail{Drone: shard.DeltaOf(v), FirmwareVer: v.FirmwareVer, Alerts: []any{}}
	if v.Latest != nil {
		d.Latest = &latestFrame{BootID: v.Latest.BootID, TelemetryFrame: v.Latest.TelemetryFrame}
	}
	writeJSON(w, d)
}

// cors lets the allowed browser origins call the API, and answers their
// preflight requests.
func (a *api) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every answer depends on the Origin, so a cache must not serve one
		// origin's answer to another.
		h := w.Header()
		h.Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" && a.allowed(origin) {
			h.Set("Access-Control-Allow-Origin", origin)
			if r.Method == http.MethodOptions {
				h.Add("Vary", "Access-Control-Request-Method")
				h.Add("Vary", "Access-Control-Request-Headers")
				h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// allowed reports whether origin's host matches one of the allowed
// patterns, as the WebSocket's origin check does.
func (a *api) allowed(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	for _, pattern := range a.cfg.AllowedOrigins {
		if ok, _ := path.Match(strings.ToLower(pattern), strings.ToLower(u.Host)); ok {
			return true
		}
	}
	return false
}
