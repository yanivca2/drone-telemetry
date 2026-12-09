package wstest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// echoServer echoes text messages; "close" makes it close with StatusGoingAway.
func echoServer(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			typ, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if strings.Contains(string(data), "close") {
				_ = conn.Close(websocket.StatusGoingAway, "bye")
				return
			}
			if err := conn.Write(r.Context(), typ, data); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestRoundTripAndQuietPeriod(t *testing.T) {
	c := Dial(t, echoServer(t))

	c.WriteJSON(map[string]int{"seq": 1})
	var got struct{ Seq int }
	c.ReadJSON(&got)
	if got.Seq != 1 {
		t.Fatalf("echo seq = %d, want 1", got.Seq)
	}

	// Waiting for silence does not break the connection.
	c.ExpectNoMessage(50 * time.Millisecond)
	c.WriteJSON(map[string]int{"seq": 2})
	c.ReadJSON(&got)
	if got.Seq != 2 {
		t.Fatalf("echo seq after quiet period = %d, want 2", got.Seq)
	}
}

func TestExpectClose(t *testing.T) {
	c := Dial(t, echoServer(t))
	c.WriteJSON(map[string]string{"cmd": "close"})
	if code := c.ExpectClose(); code != websocket.StatusGoingAway {
		t.Fatalf("close code = %v, want StatusGoingAway", code)
	}
}

// recordingTB captures Fatal instead of stopping the test.
type recordingTB struct {
	testing.TB
	fatal string
}

func (r *recordingTB) Helper()                      {}
func (r *recordingTB) Fatal(args ...any)            { r.fatal = fmt.Sprint(args...) }
func (r *recordingTB) Fatalf(f string, args ...any) { r.fatal = fmt.Sprintf(f, args...) }

func TestExpectNoMessageFailsWhenTheServerCloses(t *testing.T) {
	c := Dial(t, echoServer(t))
	c.WriteJSON(map[string]string{"cmd": "close"})

	rec := &recordingTB{TB: t}
	c.t = rec
	c.ExpectNoMessage(time.Second)
	c.t = t
	if !strings.Contains(rec.fatal, "connection ended") {
		t.Fatalf("ExpectNoMessage on a closed connection reported %q, want a failure", rec.fatal)
	}
}

// floodServer sends n messages as soon as a client connects, while still
// reading (CloseRead) so it answers the client's close.
func floodServer(t *testing.T, n int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ctx := conn.CloseRead(r.Context())
		for i := range n {
			if conn.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"seq":%d}`, i))) != nil {
				return
			}
		}
		<-ctx.Done()
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestCloseStopsTheReaderWhenItsQueueIsFull(t *testing.T) {
	c := Dial(t, floodServer(t, cap(make(chan message, 1024))+10))
	// Wait until the queue is full and the reader is blocked on it.
	deadline := time.Now().Add(5 * time.Second)
	for len(c.messages) < cap(c.messages) {
		if time.Now().After(deadline) {
			t.Fatal("queue never filled")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	c.Close(websocket.StatusNormalClosure, "done")
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Close took %v with a full queue; want the close handshake to finish promptly", took)
	}

	// The reader goroutine exits: the queue it feeds gets closed.
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-c.messages:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("reader goroutine did not exit after Close")
		}
	}
}

func TestSubscribeSendsTheProtocolMessage(t *testing.T) {
	c := Dial(t, echoServer(t))
	c.Subscribe("s1", "logs", map[string]string{"drone_id": "drn-0042"})
	c.Subscribe("s2", "fleet", nil)
	for _, want := range []string{
		`{"filter":{"drone_id":"drn-0042"},"stream":"logs","sub":"s1","type":"subscribe"}`,
		`{"stream":"fleet","sub":"s2","type":"subscribe"}`,
	} {
		if got := string(c.Read()); got != want {
			t.Fatalf("sent %s, want %s", got, want)
		}
	}
}
