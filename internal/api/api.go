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
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"drone-telemetry/internal/alerts"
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

// Fleet is what the shards know of the drones and their open alerts.
type Fleet interface {
	Summary() shard.FleetSummary
	View(droneID string) (*fleet.DroneView, bool)
	Views() []*fleet.DroneView // in drone ID order
	// OpenAlerts returns every open alert, from the shards' snapshots,
	// without waiting on a worker.
	OpenAlerts() []alerts.Alert
	// Acknowledge acknowledges an open alert through its drone's worker
	// (see shard.Shards.Acknowledge).
	Acknowledge(ctx context.Context, droneID, alertID string) (alerts.Alert, error)
	// RecentlyResolved reports whether alertID is a drone's last resolved
	// alert of its rule, whose row may not be written yet.
	RecentlyResolved(alertID string) bool
}

// ResolvedAlerts returns a page of resolved alerts from the database.
type ResolvedAlerts func(ctx context.Context, q store.AlertPage) ([]alerts.Alert, error)

// AlertStatus returns an alert's stored status, and false if there is no
// such alert.
type AlertStatus func(ctx context.Context, id string) (alerts.Status, bool, error)

// AreaSearch returns the drones whose latest position is inside a box.
type AreaSearch func(ctx context.Context, b store.Box) ([]string, error)

// LogSearch returns stored log lines for the live log view's backfill.
type LogSearch func(ctx context.Context, q store.LogQuery) ([]store.StoredLog, error)

// DefaultLogLimit is how many lines GET /api/logs returns without a limit:
// what the live log view backfills after a filter change.
const DefaultLogLimit = 200

// DefaultLogLimitMax is the largest limit GET /api/logs takes (API_LOG_LIMIT_MAX).
const DefaultLogLimitMax = 1000

// Config configures the API.
type Config struct {
	Fleet Fleet
	Area  AreaSearch
	Logs  LogSearch
	// Resolved and Status ask the database about alerts no longer open.
	Resolved ResolvedAlerts
	Status   AlertStatus
	// Rules are the loaded alert rules, served at /api/alert-rules.
	Rules []alerts.Rule
	// Commands creates commands and reads them back.
	Commands CommandService
	// History reads a drone's bucketed telemetry for charts.
	History HistorySearch
	// RawRetention is how far back raw telemetry goes (TELEMETRY_RETENTION):
	// a history range starting before the hour it reaches back to reads the
	// per-minute rollup. Default 6 h.
	RawRetention time.Duration
	// Now is the server's clock. Default time.Now.
	Now func() time.Time
	// LogLimitMax is the largest limit GET /api/logs takes. Default 1000.
	LogLimitMax int
	// PageSize is how many drones a list page holds, and the most commands
	// one drone's command list returns. Default 100.
	PageSize int
	// DBTimeout bounds a database query a request makes, and an
	// acknowledgement's wait for its drone's shard worker (API_DB_TIMEOUT):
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
	if cfg.LogLimitMax <= 0 {
		cfg.LogLimitMax = DefaultLogLimitMax
	}
	if cfg.RawRetention <= 0 {
		cfg.RawRetention = DefaultRawRetention
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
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
	mux.HandleFunc("GET /api/logs", a.logs)
	mux.HandleFunc("GET /api/alert-rules", a.alertRules)
	mux.HandleFunc("GET /api/alerts", a.alerts)
	mux.HandleFunc("POST /api/alerts/{id}/ack", a.acknowledge)
	mux.HandleFunc("POST /api/drones/{id}/commands", a.sendCommand)
	mux.HandleFunc("GET /api/drones/{id}/commands", a.droneCommands)
	mux.HandleFunc("GET /api/drones/{id}/telemetry", a.telemetryHistory)
	mux.HandleFunc("GET /api/commands/{id}", a.command)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// A path a route serves with another method wants that method.
		var allow []string
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			other := r.Clone(r.Context())
			other.Method = m
			if _, pattern := mux.Handler(other); pattern != "/api/" {
				allow = append(allow, m)
			}
		}
		if len(allow) > 0 {
			w.Header().Set("Allow", strings.Join(allow, ", "))
			problem(w, http.StatusMethodNotAllowed, "method-not-allowed", "Method not allowed", r.Method+" "+r.URL.Path+": use "+strings.Join(allow, " or "))
			return
		}
		problem(w, http.StatusNotFound, "not-found", "Not found", "no such endpoint: "+r.Method+" "+r.URL.Path)
	})
	return CORS(a.cfg.AllowedOrigins, mux)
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

// alertRules lists the rules the alert engine uses, so the Drone Inspector's
// threshold lines always match it.
func (a *api) alertRules(w http.ResponseWriter, _ *http.Request) {
	rules := a.cfg.Rules
	if rules == nil {
		rules = []alerts.Rule{}
	}
	writeJSON(w, struct {
		Rules []alerts.Rule `json:"rules"`
	}{rules})
}

// alertPage is a page of the alert feed.
type alertPage struct {
	Alerts     []shard.AlertState `json:"alerts"`
	NextCursor *string            `json:"next_cursor"`
}

// alerts lists alerts by status (default active and acknowledged). Open
// alerts come from the shards' snapshots, all of them in one answer, most
// severe then newest first, so the feed always agrees with the summary's
// counts. Resolved alerts come from the database a page at a time, newest
// opened first, after the open ones; a cursor continues them.
func (a *api) alerts(w http.ResponseWriter, r *http.Request) {
	want := map[alerts.Status]bool{alerts.StatusActive: true, alerts.StatusAcknowledged: true}
	if raw := r.URL.Query().Get("status"); raw != "" {
		want = map[alerts.Status]bool{}
		for part := range strings.SplitSeq(raw, ",") {
			st := alerts.Status(strings.ToUpper(strings.TrimSpace(part)))
			if st != alerts.StatusActive && st != alerts.StatusAcknowledged && st != alerts.StatusResolved {
				badParam(w, fmt.Sprintf("status %q: want active, acknowledged or resolved", part))
				return
			}
			want[st] = true
		}
	}
	var after *store.AlertPage
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		c, err := parseAlertCursor(raw)
		if err != nil || !want[alerts.StatusResolved] {
			badParam(w, "cursor: not one this API gave out")
			return
		}
		after = &c
	}

	page := alertPage{Alerts: []shard.AlertState{}}
	if after == nil {
		open := slices.DeleteFunc(a.cfg.Fleet.OpenAlerts(), func(x alerts.Alert) bool { return !want[x.Status] })
		slices.SortFunc(open, func(x, y alerts.Alert) int {
			if c := alerts.SeverityRank(y.Severity) - alerts.SeverityRank(x.Severity); c != 0 {
				return c
			}
			if c := y.OpenedAt.Compare(x.OpenedAt); c != 0 {
				return c
			}
			return strings.Compare(x.ID, y.ID)
		})
		for i := range open {
			page.Alerts = append(page.Alerts, shard.AlertStateOf(&open[i]))
		}
	}
	if want[alerts.StatusResolved] {
		q := store.AlertPage{Limit: a.cfg.PageSize}
		if after != nil {
			q = *after
			q.Limit = a.cfg.PageSize
		}
		ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
		defer cancel()
		resolved, err := a.cfg.Resolved(ctx, q)
		if err != nil {
			a.cfg.Logger.Warn("api: resolved alerts unavailable", "err", err)
			problem(w, http.StatusServiceUnavailable, "unavailable", "Resolved alerts unavailable", "the database did not answer; try again")
			return
		}
		for i := range resolved {
			page.Alerts = append(page.Alerts, shard.AlertStateOf(&resolved[i]))
		}
		if len(resolved) == a.cfg.PageSize {
			last := resolved[len(resolved)-1]
			next := base64.RawURLEncoding.EncodeToString([]byte(last.OpenedAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID))
			page.NextCursor = &next
		}
	}
	writeJSON(w, page)
}

func parseAlertCursor(raw string) (store.AlertPage, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return store.AlertPage{}, err
	}
	at, id, ok := strings.Cut(string(b), "|")
	t, err := time.Parse(time.RFC3339Nano, at)
	if _, uerr := uuid.Parse(id); !ok || err != nil || uerr != nil {
		return store.AlertPage{}, errors.New("bad cursor")
	}
	return store.AlertPage{After: t, AfterID: id}, nil
}

// acknowledge acknowledges an open alert through its drone's shard worker:
// 200 with the alert, also when it was acknowledged already; 409 if it is
// resolved; 404 if there is no such alert.
func (a *api) acknowledge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		badParam(w, fmt.Sprintf("alert ID %q: want a UUID", id))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
	defer cancel()
	open := a.cfg.Fleet.OpenAlerts()
	if i := slices.IndexFunc(open, func(x alerts.Alert) bool { return x.ID == id }); i >= 0 {
		acked, err := a.cfg.Fleet.Acknowledge(ctx, open[i].DroneID, id)
		switch {
		case err == nil:
			writeJSON(w, shard.AlertStateOf(&acked))
			return
		case !errors.Is(err, alerts.ErrNotOpen):
			a.cfg.Logger.Warn("api: acknowledge failed", "alert_id", id, "err", err)
			problem(w, http.StatusServiceUnavailable, "unavailable", "Acknowledge unavailable", "the server is busy or stopping; try again")
			return
		}
		// Resolved meanwhile: as below.
	}
	// Not open: the shards hold every open alert, so it resolved, or never
	// was. One that resolved just now may not have its row yet.
	if a.cfg.Fleet.RecentlyResolved(id) {
		problem(w, http.StatusConflict, "alert-resolved", "Alert resolved", fmt.Sprintf("alert %s is resolved: there is nothing to acknowledge", id))
		return
	}
	_, found, err := a.cfg.Status(ctx, id)
	switch {
	case err != nil:
		a.cfg.Logger.Warn("api: alert status unavailable", "alert_id", id, "err", err)
		problem(w, http.StatusServiceUnavailable, "unavailable", "Alert status unavailable", "the database did not answer; try again")
	case !found:
		problem(w, http.StatusNotFound, "alert-not-found", "Alert not found", fmt.Sprintf("no alert %s", id))
	default:
		problem(w, http.StatusConflict, "alert-resolved", "Alert resolved", fmt.Sprintf("alert %s is resolved: there is nothing to acknowledge", id))
	}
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
	after    *listKey        // the cursor: list drones after this position
}

// listKey is a drone's place in the list: worst open-alert severity first,
// then most open alerts, then drone ID.
type listKey struct {
	rank, open int
	id         string
}

func keyOf(v *fleet.DroneView) listKey {
	return listKey{rank: alerts.SeverityRank(v.WorstSeverity()), open: v.OpenAlerts(), id: v.DroneID}
}

// compare orders keys as the list does.
func (k listKey) compare(o listKey) int {
	switch {
	case k.rank != o.rank:
		return o.rank - k.rank
	case k.open != o.open:
		return o.open - k.open
	default:
		return strings.Compare(k.id, o.id)
	}
}

// cursor encodes the key as a next_cursor: a position in the list, not a
// drone, so the drone it was taken from changing does not move it.
func (k listKey) cursor() string {
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d.%d.%s", k.rank, k.open, k.id))
}

func parseCursor(raw string) (*listKey, error) {
	bad := errors.New("cursor: not one this API gave out")
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, bad
	}
	parts := strings.SplitN(string(b), ".", 3)
	if len(parts) != 3 {
		return nil, bad
	}
	rank, err1 := strconv.Atoi(parts[0])
	open, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || rank < 0 || rank > 2 || open < 0 || !contract.ValidDroneID(parts[2]) {
		return nil, bad
	}
	return &listKey{rank: rank, open: open, id: parts[2]}, nil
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

	// Sorted as the Fleet Dashboard shows them: by worst open-alert severity,
	// then most open alerts, then drone ID. Each view is read once, so its
	// key and its listed state agree.
	type keyed struct {
		key listKey
		v   *fleet.DroneView
	}
	var kept []keyed
	for _, v := range a.cfg.Fleet.Views() {
		k := keyOf(v)
		if (lq.after == nil || k.compare(*lq.after) > 0) && lq.keeps(v) {
			kept = append(kept, keyed{k, v})
		}
	}
	slices.SortFunc(kept, func(x, y keyed) int { return x.key.compare(y.key) })
	page := dronePage{Drones: []shard.DroneDelta{}}
	for i, kv := range kept {
		if i == a.cfg.PageSize {
			next := kept[i-1].key.cursor()
			page.NextCursor = &next
			break
		}
		page.Drones = append(page.Drones, shard.DeltaOf(kv.v))
	}
	writeJSON(w, page)
}

// keeps reports whether v passes the filters other than the cursor.
func (lq *listQuery) keeps(v *fleet.DroneView) bool {
	return (lq.status == nil || lq.status[v.Presence]) &&
		(lq.q == "" || strings.Contains(strings.ToLower(v.DroneID), lq.q)) &&
		(lq.hasAlert == nil || *lq.hasAlert == (v.OpenAlerts() > 0)) &&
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
		after, err := parseCursor(raw)
		if err != nil {
			return lq, err
		}
		lq.after = after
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
	Drone       shard.DroneDelta   `json:"drone"`
	FirmwareVer string             `json:"firmware_ver"`
	Latest      *latestFrame       `json:"latest"`
	Alerts      []shard.AlertState `json:"alerts"`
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
	d := droneDetail{Drone: shard.DeltaOf(v), FirmwareVer: v.FirmwareVer, Alerts: []shard.AlertState{}}
	for i := range v.Alerts {
		d.Alerts = append(d.Alerts, shard.AlertStateOf(&v.Alerts[i]))
	}
	if v.Latest != nil {
		d.Latest = &latestFrame{BootID: v.Latest.BootID, TelemetryFrame: v.Latest.TelemetryFrame}
	}
	writeJSON(w, d)
}

// CORS lets the browser origins whose host matches one of the allowed
// patterns (as the WebSocket's origin check does) call next, and answers
// their preflight requests. The server's /readyz uses it too, for the
// dashboard's health banner.
func CORS(allowedOrigins []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every answer depends on the Origin, so a cache must not serve one
		// origin's answer to another.
		h := w.Header()
		h.Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" && allowed(allowedOrigins, origin) {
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

// allowed reports whether origin's host matches one of the patterns.
func allowed(patterns []string, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	for _, pattern := range patterns {
		if ok, _ := path.Match(strings.ToLower(pattern), strings.ToLower(u.Host)); ok {
			return true
		}
	}
	return false
}

// logLine is a stored log line as GET /api/logs returns it: the shape of a
// logs stream event, without late.
type logLine struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.LogEntry
}

type logPage struct {
	Lines []logLine `json:"lines"`
	// NextBefore continues after the page's last line; nil when the page
	// was not full, so there is nothing older.
	NextBefore *string `json:"next_before"`
}

// logCursor is the before token: a line's place in the backfill order.
type logCursor struct {
	T time.Time `json:"t"`
	D string    `json:"d"`
	B string    `json:"b"`
	S int64     `json:"s"`
}

var logSources = map[string]bool{contract.SourceKernel: true, contract.SourceAgent: true, contract.SourceServer: true}

var logLevelNames = map[string]bool{
	contract.LevelDebug: true, contract.LevelInfo: true, contract.LevelWarn: true,
	contract.LevelError: true, contract.LevelCritical: true, contract.LevelUnknown: true,
}

// logs serves stored lines (INFO and up) newest first, for the live log
// view's backfill.
func (a *api) logs(w http.ResponseWriter, r *http.Request) {
	q, err := a.parseLogQuery(r.URL.Query())
	if err != nil {
		badParam(w, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.DBTimeout)
	defer cancel()
	stored, err := a.cfg.Logs(ctx, q)
	if err != nil {
		a.cfg.Logger.Warn("api: log backfill failed", "err", err)
		problem(w, http.StatusServiceUnavailable, "unavailable", "Logs unavailable", "the database did not answer; try again")
		return
	}
	page := logPage{Lines: make([]logLine, 0, len(stored))}
	for _, l := range stored {
		page.Lines = append(page.Lines, logLine{DroneID: l.DroneID, BootID: l.BootID, LogEntry: l.LogEntry})
	}
	if n := len(stored); n > 0 && n == q.Limit {
		last := stored[n-1]
		raw, _ := json.Marshal(logCursor{T: last.At, D: last.DroneID, B: last.BootID, S: last.Seq}) //nolint:errchkjson // plain values
		next := base64.RawURLEncoding.EncodeToString(raw)
		page.NextBefore = &next
	}
	writeJSON(w, page)
}

func (a *api) parseLogQuery(v url.Values) (store.LogQuery, error) {
	q := store.LogQuery{DroneID: v.Get("drone_id"), Source: v.Get("source"), Limit: DefaultLogLimit}
	if q.DroneID != "" && !contract.ValidDroneID(q.DroneID) {
		return q, fmt.Errorf("drone_id %q is not a drone ID", q.DroneID)
	}
	if q.Source != "" && !logSources[q.Source] {
		return q, fmt.Errorf("source %q: want kernel, agent or server", q.Source)
	}
	if raw := v.Get("severity"); raw != "" {
		for part := range strings.SplitSeq(raw, ",") {
			level := strings.ToUpper(strings.TrimSpace(part))
			if !logLevelNames[level] {
				return q, fmt.Errorf("severity %q: want DEBUG, INFO, WARN, ERROR, CRITICAL or UNKNOWN", part)
			}
			q.Levels = append(q.Levels, level)
		}
	}
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > a.cfg.LogLimitMax {
			return q, fmt.Errorf("limit %q: want 1 to %d", raw, a.cfg.LogLimitMax)
		}
		q.Limit = n
	}
	if raw := v.Get("before"); raw != "" {
		c, err := parseBefore(raw)
		if err != nil {
			return q, err
		}
		q.Before = c
	}
	return q, nil
}

// parseBefore reads a next_before token, or a plain RFC 3339 time.
func parseBefore(raw string) (*store.LogCursor, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return &store.LogCursor{Timestamp: t}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	var c logCursor
	if err != nil || json.Unmarshal(data, &c) != nil || c.T.IsZero() || !contract.ValidDroneID(c.D) || uuid.Validate(c.B) != nil {
		return nil, errors.New("before: want a next_before this API gave out, or an RFC 3339 time")
	}
	return &store.LogCursor{Timestamp: c.T, DroneID: c.D, BootID: c.B, Seq: c.S}, nil
}
