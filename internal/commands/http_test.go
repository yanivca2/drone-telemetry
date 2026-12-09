package commands

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

func getPoll(t *testing.T, h http.Handler, target string) (int, http.Header, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
	return rec.Code, rec.Header(), rec.Body.String()
}

func TestPollRouteAnswersTheContract(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, _ := newService(st, nil)
	n := 2000
	c, _ := s.Create(t.Context(), "drn-0001", SetReportingInterval, Params{IntervalMS: &n}, "")
	h := NewAgentHandler(s, nil)
	code, hdr, body := getPoll(t, h, "/v1/agents/drn-0001/commands?wait=25s")
	want := `{"v":1,"commands":[{"command_id":"` + c.ID + `","type":"SET_REPORTING_INTERVAL","params":{"interval_ms":2000},` +
		`"expires_at":"2026-12-09T10:00:30.000Z"}]}` + "\n"
	if code != http.StatusOK || hdr.Get("Content-Type") != "application/json" || body != want {
		t.Fatalf("%d %v\n got %s\nwant %s", code, hdr, body, want)
	}
	var list contract.CommandList
	if err := json.Unmarshal([]byte(body), &list); err != nil || list.Commands[0].CommandID != c.ID {
		t.Fatalf("decode: %+v, %v", list, err)
	}
	// wait=0s only looks.
	if code, _, body := getPoll(t, h, "/v1/agents/drn-0002/commands?wait=0s"); code != http.StatusOK || body != `{"v":1,"commands":[]}`+"\n" {
		t.Fatalf("none: %d %s", code, body)
	}
}

func TestPollRouteWaitsTheDefaultWithoutAWait(t *testing.T) {
	t.Parallel()
	s, clk := newService(&memStore{}, nil)
	h := NewAgentHandler(s, nil)
	done := make(chan string, 1)
	go func() { _, _, body := getPoll(t, h, "/v1/agents/drn-0001/commands"); done <- body }()
	clk.WaitForWaiters(t, 1, 5*time.Second)
	clk.Advance(DefaultPollWait - time.Millisecond)
	select {
	case <-done:
		t.Fatal("answered before the default wait")
	case <-time.After(20 * time.Millisecond):
	}
	clk.Advance(time.Millisecond)
	if body := <-done; body != `{"v":1,"commands":[]}`+"\n" {
		t.Fatalf("body %s", body)
	}
}

// Over a real connection, a waiting long-poll answers within 100 ms of a
// command being created for its drone.
func TestPollRouteAnswersWithin100msOfANewCommand(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s := New(Config{Store: st, Clock: clock.Real()})
	srv := httptest.NewServer(NewAgentHandler(s, nil))
	defer srv.Close()
	type answer struct {
		body string
		at   time.Time
	}
	got := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/agents/drn-0001/commands?wait=25s", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- answer{err.Error(), time.Now()}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		got <- answer{string(b), time.Now()}
	}()
	// Once the poll has looked and found nothing, only a wake-up answers it.
	waitUntilWaiting(t, s, st, "drn-0001", 1, 1)
	sent := time.Now()
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	a := <-got
	if !strings.Contains(a.body, c.ID) {
		t.Fatalf("answer %s; want %s", a.body, c.ID)
	}
	if d := a.at.Sub(sent); d > 100*time.Millisecond {
		t.Fatalf("answered %v after the command; want within 100 ms", d)
	}
}

func TestPollRouteRefusesBadRequests(t *testing.T) {
	t.Parallel()
	s, _ := newService(&memStore{}, nil)
	h := NewAgentHandler(s, nil)
	for target, want := range map[string]string{
		"/v1/agents/-drn/commands":               "not a drone ID",
		"/v1/agents/drn-0001/commands?wait=soon": "want a duration from 0s to 1m0s",
		"/v1/agents/drn-0001/commands?wait=-1s":  "want a duration",
		"/v1/agents/drn-0001/commands?wait=61s":  "want a duration",
		"/v1/agents/drn-0001/commands?wait=25":   "want a duration",
	} {
		if code, _, body := getPoll(t, h, target); code != http.StatusBadRequest || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", target, code, body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agents/drn-0001/commands", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
}

func TestPollRouteWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	s, _ := newService(&memStore{err: errors.New("conn refused")}, nil)
	h := NewAgentHandler(s, nil)
	code, hdr, _ := getPoll(t, h, "/v1/agents/drn-0001/commands?wait=1s")
	if code != http.StatusServiceUnavailable || hdr.Get("Retry-After") != "1" {
		t.Fatalf("%d %v", code, hdr)
	}
}

// An agent that hangs up gets no answer written.
func TestPollRouteForAnAgentThatLeft(t *testing.T) {
	t.Parallel()
	s, _ := newService(&memStore{}, nil)
	h := NewAgentHandler(s, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/agents/drn-0001/commands?wait=25s", nil))
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("answered %d %q", rec.Code, rec.Body.String())
	}
}

func postResult(t *testing.T, h http.Handler, drone, id, body string) (int, http.Header, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agents/"+drone+"/commands/"+id+"/result", strings.NewReader(body))
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), rec.Body.String()
}

// The direct report route: 200 with the outcome for an applied, repeated
// or late report; the command follows.
func TestResultRoute(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, clk := newService(st, nil)
	h := NewAgentHandler(s, nil)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")

	code, hdr, body := postResult(t, h, "drn-0001", c.ID, `{"v": 1, "command_id": "`+c.ID+`", "state": "received", "timestamp": "2026-12-09T10:00:01.000Z"}`)
	if code != http.StatusOK || hdr.Get("Content-Type") != "application/json" || body != `{"v":1,"outcome":"applied"}`+"\n" {
		t.Fatalf("received: %d %s", code, body)
	}
	// The body's command_id may be left out.
	if again, _, out := postResult(t, h, "drn-0001", c.ID, `{"v": 1, "state": "received"}`); again != http.StatusOK || !strings.Contains(out, `"repeat"`) {
		t.Fatalf("received again: %d %s", again, out)
	}
	code, _, body = postResult(t, h, "drn-0001", "urn:uuid:"+c.ID, `{"v": 1, "state": "failed", "detail": "battery below 5%"}`)
	if code != http.StatusOK || !strings.Contains(body, `"applied"`) {
		t.Fatalf("failed: %d %s", code, body)
	}
	if got, _, _ := s.Get(t.Context(), c.ID); got.Status != StatusFailed || got.Detail != "battery below 5%" {
		t.Fatalf("command %+v", got)
	}
	late, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	clk.Advance(time.Minute)
	s.Sweep(t.Context())
	if code, _, body := postResult(t, h, "drn-0001", late.ID, `{"v": 1, "state": "completed"}`); code != http.StatusOK || !strings.Contains(body, `"late"`) {
		t.Fatalf("late: %d %s", code, body)
	}
}

func TestResultRouteRefusals(t *testing.T) {
	t.Parallel()
	s, _ := newService(&memStore{}, nil)
	h := NewAgentHandler(s, nil)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	other := "6f1c1f5e-0000-4000-8000-0000000000ff"
	for _, tc := range []struct {
		name, drone, id, body string
		code                  int
		want                  string
	}{
		{"bad drone", "-x", c.ID, `{"v": 1, "state": "received"}`, 400, "not a drone ID"},
		{"bad command ID", "drn-0001", "c81e", `{"v": 1, "state": "received"}`, 400, "not a UUID"},
		{"not JSON", "drn-0001", c.ID, `received`, 400, "want a command report"},
		{"too large", "drn-0001", c.ID, `{"v": 1, "state": "failed", "detail": "` + strings.Repeat("x", 17<<10) + `"}`, 413, "larger than"},
		{"no version", "drn-0001", c.ID, `{"state": "received"}`, 400, "v 0: want 1"},
		{"another version", "drn-0001", c.ID, `{"v": 2, "state": "received"}`, 400, "v 2: want 1"},
		{"unknown field", "drn-0001", c.ID, `{"v": 1, "state": "received", "extra": true}`, 400, "want a command report"},
		{"IDs differ", "drn-0001", c.ID, `{"v": 1, "command_id": "` + other + `", "state": "received"}`, 400, "differs from the path"},
		{"NUL in detail", "drn-0001", c.ID, `{"v": 1, "state": "failed", "detail": "a\u0000b"}`, 400, "NUL"},
		{"unknown state", "drn-0001", c.ID, `{"v": 1, "state": "done"}`, 400, `report state "done"`},
		{"unknown command", "drn-0001", other, `{"v": 1, "state": "received"}`, 404, "has no command"},
		{"another drone's", "drn-0002", c.ID, `{"v": 1, "state": "received"}`, 404, "has no command"},
	} {
		if code, _, body := postResult(t, h, tc.drone, tc.id, tc.body); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s; want %d %q", tc.name, code, body, tc.code, tc.want)
		}
	}
	if got, _, _ := s.Get(t.Context(), c.ID); got.Status != StatusPending {
		t.Fatalf("status %s after refused reports", got.Status)
	}
}

func TestResultRouteWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, _ := newService(st, nil)
	h := NewAgentHandler(s, nil)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	st.moveErr = errors.New("conn refused")
	if code, hdr, _ := postResult(t, h, "drn-0001", c.ID, `{"v": 1, "state": "received"}`); code != http.StatusServiceUnavailable || hdr.Get("Retry-After") != "1" {
		t.Fatalf("%d %v", code, hdr)
	}
}
