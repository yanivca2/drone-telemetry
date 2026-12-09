package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/google/uuid"

	"drone-telemetry/internal/commands"
)

// fakeCommands is the command service over a commands.Service with a store
// in memory, so the API's answers come from the real lifecycle rules.
type fakeCommands struct {
	mu   sync.Mutex
	cmds []commands.Command
	err  error // returned by every call when set
	*commands.Service
	lastLimit int
}

func newFakeCommands() *fakeCommands {
	f := &fakeCommands{}
	f.Service = commands.New(commands.Config{Store: (*commandStore)(f), Timeout: 30 * time.Second})
	return f
}

type commandStore fakeCommands

func (s *commandStore) Create(_ context.Context, c commands.Command, timeout time.Duration) (commands.Command, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return commands.Command{}, false, s.err
	}
	if i := slices.IndexFunc(s.cmds, func(x commands.Command) bool {
		return c.IdempotencyKey != "" && x.DroneID == c.DroneID && x.IdempotencyKey == c.IdempotencyKey
	}); i >= 0 {
		return s.cmds[i], false, nil
	}
	c.CreatedAt = time.Now().UTC() // the database's clock sets the times
	c.ExpiresAt = c.CreatedAt.Add(timeout)
	s.cmds = append(s.cmds, c)
	return c, true, nil
}

func (s *commandStore) Get(_ context.Context, id string) (commands.Command, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.cmds, func(x commands.Command) bool { return x.ID == id })
	if s.err != nil || i < 0 {
		return commands.Command{}, false, s.err
	}
	return s.cmds[i], true, nil
}

func (s *commandStore) Recent(_ context.Context, droneID string, limit int) ([]commands.Command, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastLimit = limit
	var out []commands.Command
	for i := len(s.cmds) - 1; i >= 0 && len(out) < limit; i-- {
		if s.cmds[i].DroneID == droneID {
			out = append(out, s.cmds[i])
		}
	}
	return out, s.err
}

func (s *commandStore) Pending(context.Context, string) ([]commands.Command, error) {
	return nil, nil
}

// The agents' routes are not part of this API.
func (s *commandStore) Move(context.Context, string, string, commands.Status, string) (commands.Command, bool, error) {
	return commands.Command{}, false, nil
}

func (s *commandStore) RecordLate(context.Context, string, string, []byte) (commands.Command, bool, error) {
	return commands.Command{}, false, nil
}

func (s *commandStore) Sweep(context.Context) ([]commands.Command, error) { return nil, nil }

func commandAPI(f *fakeCommands) http.Handler {
	return New(Config{Fleet: testFleet(), Commands: f, PageSize: 100})
}

// send POSTs a command and checks the response against the spec.
func send(t *testing.T, h http.Handler, drone, key, body string) (int, http.Header, []byte) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/drones/"+drone+"/commands", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	route, params, err := router.FindRoute(req)
	if err != nil {
		t.Fatalf("not in the spec: %v", err)
	}
	in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route}
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: rec.Code, Header: rec.Header(),
		Options: &openapi3filter.Options{IncludeResponseStatus: true}}
	out.SetBodyBytes(rec.Body.Bytes())
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		t.Fatalf("response %d %s does not match the spec: %v", rec.Code, rec.Body.Bytes(), err)
	}
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

func decodeCommand(t *testing.T, body []byte) commands.State {
	t.Helper()
	var s commands.State
	if err := json.Unmarshal(body, &s); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return s
}

func TestSendCommand(t *testing.T) {
	t.Parallel()
	f := newFakeCommands()
	h := commandAPI(f)

	code, hdr, body := send(t, h, "drn-0003", "", `{"type": "RETURN_TO_BASE"}`) // drn-0003 is Offline: still accepted
	c := decodeCommand(t, body)
	if code != http.StatusAccepted || c.Status != commands.StatusPending || c.Type != commands.ReturnToBase ||
		c.DroneID != "drn-0003" || hdr.Get("Location") != "/api/commands/"+c.CommandID || c.Kind != "" {
		t.Fatalf("%d %s %v", code, body, hdr)
	}
	if !c.ExpiresAt.Equal(c.CreatedAt.Add(30 * time.Second)) {
		t.Fatalf("expires_at %v, created_at %v: want 30 s later", c.ExpiresAt, c.CreatedAt)
	}

	code, _, body = send(t, h, "drn-0001", "", `{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 5000}}`)
	if c := decodeCommand(t, body); code != http.StatusAccepted || *c.Params.IntervalMS != 5000 {
		t.Fatalf("%d %s", code, body)
	}
}

// A repeated Idempotency-Key answers with the first command, as it stands
// now, and creates nothing; the same key on another drone is another command.
func TestSendCommandWithARepeatedIdempotencyKey(t *testing.T) {
	t.Parallel()
	f := newFakeCommands()
	h := commandAPI(f)
	key := uuid.NewString()
	_, _, body := send(t, h, "drn-0001", key, `{"type": "RETURN_TO_BASE"}`)
	first := decodeCommand(t, body)

	f.mu.Lock()
	f.cmds[0].Status = commands.StatusDelivered // moved on since
	f.mu.Unlock()
	// The body of a retry is not looked at again beyond validation.
	code, _, body := send(t, h, "drn-0001", key, `{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 900}}`)
	again := decodeCommand(t, body)
	if code != http.StatusAccepted || again.CommandID != first.CommandID || again.Status != commands.StatusDelivered ||
		again.Type != commands.ReturnToBase {
		t.Fatalf("repeat: %d %s", code, body)
	}
	_, _, body = send(t, h, "drn-0002", key, `{"type": "RETURN_TO_BASE"}`)
	if decodeCommand(t, body).CommandID == first.CommandID {
		t.Fatal("a key is per drone")
	}
	if len(f.cmds) != 2 {
		t.Fatalf("%d commands stored; want 2", len(f.cmds))
	}
}

func TestSendCommandRefusesBadRequests(t *testing.T) {
	t.Parallel()
	f := newFakeCommands()
	h := commandAPI(f)
	for _, tc := range []struct {
		name, drone, key, body string
		code                   int
		detail                 string
	}{
		{"unknown drone", "drn-0999", "", `{"type": "RETURN_TO_BASE"}`, 404, "no drone"},
		{"not JSON", "drn-0001", "", `return home`, 400, "body: want"},
		{"two bodies", "drn-0001", "", `{"type": "RETURN_TO_BASE"} {}`, 400, "body: want"},
		{"unknown field", "drn-0001", "", `{"type": "RETURN_TO_BASE", "priority": 1}`, 400, "body: want"},
		{"too large", "drn-0001", "", `{"type": "RETURN_TO_BASE", "params": {` + strings.Repeat(" ", 5000) + `}}`, 400, "body: want"},
		{"unknown type", "drn-0001", "", `{"type": "LAND"}`, 400, `type \"LAND\"`},
		{"no type", "drn-0001", "", `{}`, 400, `type \"\"`},
		{"interval too short", "drn-0001", "", `{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 199}}`, 400, "want 200 to 60000"},
		{"interval too long", "drn-0001", "", `{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 60001}}`, 400, "want 200 to 60000"},
		{"no interval", "drn-0001", "", `{"type": "SET_REPORTING_INTERVAL"}`, 400, "needs params.interval_ms"},
		{"params on return to base", "drn-0001", "", `{"type": "RETURN_TO_BASE", "params": {"interval_ms": 1000}}`, 400, "takes no params"},
		{"key with a space", "drn-0001", "a key", `{"type": "RETURN_TO_BASE"}`, 400, "Idempotency-Key"},
		{"key too long", "drn-0001", strings.Repeat("k", 129), `{"type": "RETURN_TO_BASE"}`, 400, "Idempotency-Key"},
	} {
		code, _, body := send(t, h, tc.drone, tc.key, tc.body)
		if code != tc.code || !strings.Contains(string(body), tc.detail) {
			t.Errorf("%s: %d %s; want %d with %q", tc.name, code, body, tc.code, tc.detail)
		}
	}
	if len(f.cmds) != 0 {
		t.Fatalf("stored %d commands from bad requests", len(f.cmds))
	}
}

func TestSendCommandWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]struct{ detail, retryAfter string }{
		commands.ErrDroneNotStored: {"only just heard from this drone", "1"},
		errors.New("conn refused"): {"did not answer", ""},
	} {
		f := newFakeCommands()
		f.err = err
		code, hdr, body := send(t, commandAPI(f), "drn-0001", "", `{"type": "RETURN_TO_BASE"}`)
		if code != http.StatusServiceUnavailable || !strings.Contains(string(body), want.detail) || hdr.Get("Retry-After") != want.retryAfter {
			t.Errorf("%v: %d %s, Retry-After %q", err, code, body, hdr.Get("Retry-After"))
		}
	}
}

// The default limit never exceeds API_PAGE_SIZE.
func TestDroneCommandsDefaultLimitFollowsThePageSize(t *testing.T) {
	t.Parallel()
	f := newFakeCommands()
	h := New(Config{Fleet: testFleet(), Commands: f, PageSize: 10})
	if code, _ := call(t, h, "/api/drones/drn-0001/commands"); code != http.StatusOK || f.lastLimit != 10 {
		t.Fatalf("%d, limit %d; want 10", code, f.lastLimit)
	}
}

func TestGetCommand(t *testing.T) {
	t.Parallel()
	f := newFakeCommands()
	h := commandAPI(f)
	_, _, body := send(t, h, "drn-0001", "", `{"type": "RETURN_TO_BASE"}`)
	sent := decodeCommand(t, body)

	code, body := call(t, h, "/api/commands/"+sent.CommandID)
	if got := decodeCommand(t, body); code != http.StatusOK || got.CommandID != sent.CommandID || got.Status != commands.StatusPending {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, h, "/api/commands/"+uuid.NewString()); code != http.StatusNotFound || !strings.Contains(string(body), "command-not-found") {
		t.Fatalf("unknown: %d %s", code, body)
	}
	if code, body := call(t, h, "/api/commands/not-a-uuid"); code != http.StatusBadRequest || !strings.Contains(string(body), "want a UUID") {
		t.Fatalf("bad ID: %d %s", code, body)
	}
	f.err = errors.New("conn refused")
	if code, _ := call(t, h, "/api/commands/"+sent.CommandID); code != http.StatusServiceUnavailable {
		t.Fatalf("without the database: %d", code)
	}
}

func TestDroneCommands(t *testing.T) {
	t.Parallel()
	f := newFakeCommands()
	h := commandAPI(f)
	var sent []string
	for range 25 {
		_, _, body := send(t, h, "drn-0001", "", `{"type": "RETURN_TO_BASE"}`)
		sent = append(sent, decodeCommand(t, body).CommandID)
	}
	send(t, h, "drn-0002", "", `{"type": "RETURN_TO_BASE"}`)

	list := func(query string) (int, []string) {
		t.Helper()
		code, body := call(t, h, "/api/drones/drn-0001/commands"+query)
		var l struct {
			Commands []commands.State `json:"commands"`
		}
		_ = json.Unmarshal(body, &l)
		var ids []string
		for _, c := range l.Commands {
			ids = append(ids, c.CommandID)
		}
		return code, ids
	}
	newest := slices.Clone(sent)
	slices.Reverse(newest)
	if code, ids := list(""); code != 200 || !slices.Equal(ids, newest[:20]) || f.lastLimit != DefaultCommandLimit {
		t.Fatalf("default: %d %v", code, ids)
	}
	if code, ids := list("?limit=3"); code != 200 || !slices.Equal(ids, newest[:3]) {
		t.Fatalf("limit=3: %d %v", code, ids)
	}
	if code, ids := list("?limit=100"); code != 200 || len(ids) != 25 {
		t.Fatalf("limit=100: %d %d", code, len(ids))
	}
	code, body := call(t, h, "/api/drones/drn-0004/commands")
	if code != 200 || string(body) != "{\"commands\":[]}\n" {
		t.Fatalf("none sent: %d %s", code, body)
	}
	for _, q := range []string{"?limit=0", "?limit=101", "?limit=x"} {
		if code, body := call(t, h, "/api/drones/drn-0001/commands"+q); code != 400 || !strings.Contains(string(body), "want 1 to 100") {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	if code, _ := call(t, h, "/api/drones/drn-0999/commands"); code != http.StatusNotFound {
		t.Fatalf("unknown drone: %d", code)
	}
	f.err = errors.New("conn refused")
	if code, _ := call(t, h, "/api/drones/drn-0001/commands"); code != http.StatusServiceUnavailable {
		t.Fatalf("without the database: %d", code)
	}
}

// The command routes answer other methods with 405 naming the allowed ones.
func TestCommandRoutesMethods(t *testing.T) {
	t.Parallel()
	h := commandAPI(newFakeCommands())
	for target, allow := range map[string]string{
		"/api/drones/drn-0001/commands":                   "GET, POST",
		fmt.Sprintf("/api/commands/%s", uuid.NewString()): "GET",
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, target, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != allow {
			t.Errorf("DELETE %s: %d, Allow %q", target, rec.Code, rec.Header().Get("Allow"))
		}
	}
}
