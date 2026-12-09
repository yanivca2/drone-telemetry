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
