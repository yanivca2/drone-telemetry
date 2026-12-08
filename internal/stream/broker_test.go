package stream

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/wstest"
)

func newTestBroker(t *testing.T, buffer int) (*Broker, string) {
	b := New(Config{ClientBuffer: buffer, Logger: slog.New(slog.DiscardHandler)})
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	return b, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestEveryClientGetsEveryMessageWithItsOwnSeq(t *testing.T) {
	b, url := newTestBroker(t, 16)
	first := wstest.Dial(t, url)
	// Dial returns before the broker registers the client; publish only after.
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })
	b.Publish("logs", map[string]int{"n": 1})
	var m Message
	first.ReadJSON(&m)

	second := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 2 })
	b.Publish("telemetry", map[string]int{"n": 2})

	first.ReadJSON(&m)
	if m.Seq != 2 || m.Stream != "telemetry" || string(m.Data) != `{"n":2}` {
		t.Fatalf("first client's second message = %+v", m)
	}
	second.ReadJSON(&m)
	if m.Seq != 1 || m.Type != "event" {
		t.Fatalf("second client's first message = %+v; seq counts per connection", m)
	}
}

func TestASlowClientMissesMessagesWithoutBlockingPublish(t *testing.T) {
	b, url := newTestBroker(t, 1)
	slow := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })

	done := make(chan struct{})
	go func() {
		for i := range 10_000 {
			b.Publish("logs", i)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked on a slow client")
	}
	// The client still works: once its buffer has room again, new messages
	// reach it, with a higher seq.
	var a, c Message
	slow.ReadJSON(&a)
	testutil.Eventually(t, 5*time.Second, func() bool { return queued(b) == 0 })
	b.Publish("logs", "after")
	for c.Seq == 0 || string(c.Data) != `"after"` {
		slow.ReadJSON(&c)
	}
	if c.Seq <= a.Seq {
		t.Fatalf("seq went from %d to %d", a.Seq, c.Seq)
	}
}

// queued returns how many messages wait in the clients' buffers.
func queued(b *Broker) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for c := range b.clients {
		n += len(c.send)
	}
	return n
}

func TestPublishSkipsDataThatCannotBeEncoded(t *testing.T) {
	b, url := newTestBroker(t, 4)
	ws := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })
	b.Publish("logs", make(chan int))
	ws.ExpectNoMessage(100 * time.Millisecond)
}

func TestOriginsOutsideTheAllowListAreRefused(t *testing.T) {
	b := New(Config{ClientBuffer: 1, AllowedOrigins: []string{"localhost:3000"}})
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http")

	for origin, wantOK := range map[string]bool{"http://localhost:3000": true, "http://evil.example": false} {
		conn, resp, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if (err == nil) != wantOK {
			t.Errorf("origin %s: err = %v, want allowed=%v", origin, err, wantOK)
		}
		if conn != nil {
			_ = conn.CloseNow()
		}
	}
}

func TestCloseDisconnectsClientsAndRefusesNewOnes(t *testing.T) {
	b, url := newTestBroker(t, 4)
	ws := wstest.Dial(t, url)
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })

	b.Close(t.Context())
	if code := ws.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("close code = %v, want 1001", code)
	}
	late := wstest.Dial(t, url)
	if code := late.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("late client close code = %v, want 1001", code)
	}
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 0 })
}

// A client that never answers the close handshake cannot hold up Close past its deadline.
func TestCloseReturnsByTheDeadline(t *testing.T) {
	b, url := newTestBroker(t, 4)
	conn, resp, err := websocket.Dial(t.Context(), url, nil) // never reads, so never answers the close
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	testutil.Eventually(t, 2*time.Second, func() bool { return b.Clients() == 1 })

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	b.Close(ctx)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Close took %v; want it bounded by the 200ms deadline", took)
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	b := New(Config{})
	if b.cfg.ClientBuffer != 1 || b.log == nil {
		t.Fatalf("defaults not applied: %+v", b.cfg)
	}
}
