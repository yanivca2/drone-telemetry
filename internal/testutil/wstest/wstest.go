// Package wstest is a WebSocket client for tests of the server's live streams.
// A background reader queues every message, so a test can wait for the next
// one, or check that none arrives, without the timeout closing the connection.
//
// Because it always reads, it also always answers the server's pings. A test
// of the "close after missed pongs" rule needs a raw connection that stops reading.
package wstest

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// DefaultTimeout bounds Dial and each Read.
const DefaultTimeout = 5 * time.Second

// Conn is a test client connection. Its methods fail the test on error.
type Conn struct {
	t         testing.TB
	conn      *websocket.Conn
	messages  chan message
	cancel    context.CancelFunc
	closeOnce sync.Once
	// Timeout bounds each Read; it starts as DefaultTimeout.
	Timeout time.Duration
}

type message struct {
	data []byte
	err  error
}

// Dial connects to url (ws:// or wss://) and closes the connection when the test ends.
func Dial(t testing.TB, url string) *Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), DefaultTimeout)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, url, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("wstest: dial %s: %v", url, err)
	}

	readCtx, stop := context.WithCancel(context.Background())
	c := &Conn{t: t, conn: conn, messages: make(chan message, 1024), cancel: stop, Timeout: DefaultTimeout}
	go c.readLoop(readCtx)
	t.Cleanup(func() { c.Close(websocket.StatusNormalClosure, "test done") })
	return c
}

func (c *Conn) readLoop(ctx context.Context) {
	defer close(c.messages)
	for {
		_, data, err := c.conn.Read(ctx)
		select {
		case c.messages <- message{data, err}:
		case <-ctx.Done(): // Close was called while the queue was full
			return
		}
		if err != nil {
			return
		}
	}
}

// WriteJSON sends v as a JSON text message.
func (c *Conn) WriteJSON(v any) {
	c.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("wstest: encode message: %v", err)
	}
	ctx, cancel := context.WithTimeout(c.t.Context(), c.Timeout)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageText, data); err != nil {
		c.t.Fatalf("wstest: write: %v", err)
	}
}

// Subscribe asks the server for stream's events as subscription sub; filter
// may be nil. The server applies it asynchronously: wait for it (for example
// with the broker's Subscriptions) before relying on it.
func (c *Conn) Subscribe(sub, stream string, filter any) {
	c.t.Helper()
	m := map[string]any{"type": "subscribe", "sub": sub, "stream": stream}
	if filter != nil {
		m["filter"] = filter
	}
	c.WriteJSON(m)
}

// Read returns the next message, failing the test if none arrives within Timeout
// or the connection closes.
func (c *Conn) Read() []byte {
	c.t.Helper()
	select {
	case m, ok := <-c.messages:
		if !ok {
			c.t.Fatal("wstest: connection already closed")
			return nil
		}
		if m.err != nil {
			c.t.Fatalf("wstest: read: %v", m.err)
		}
		return m.data
	case <-time.After(c.Timeout):
		c.t.Fatalf("wstest: no message within %v", c.Timeout)
		return nil
	}
}

// ReadJSON decodes the next message into v.
func (c *Conn) ReadJSON(v any) {
	c.t.Helper()
	data := c.Read()
	if err := json.Unmarshal(data, v); err != nil {
		c.t.Fatalf("wstest: decode %s: %v", data, err)
	}
}

// ExpectNoMessage fails the test if a message arrives within d, or if the
// connection closes or fails in that time.
func (c *Conn) ExpectNoMessage(d time.Duration) {
	c.t.Helper()
	select {
	case m, ok := <-c.messages:
		switch {
		case !ok:
			c.t.Fatal("wstest: connection already closed")
		case m.err != nil:
			c.t.Fatalf("wstest: connection ended while expecting silence: %v", m.err)
		default:
			c.t.Fatalf("wstest: unexpected message: %s", m.data)
		}
	case <-time.After(d):
	}
}

// ExpectClose waits for the server to close the connection and returns the close status.
func (c *Conn) ExpectClose() websocket.StatusCode {
	c.t.Helper()
	deadline := time.After(c.Timeout)
	for {
		select {
		case m, ok := <-c.messages:
			if !ok {
				c.t.Fatal("wstest: connection already closed")
				return -1
			}
			if m.err == nil {
				continue // skip data still queued before the close
			}
			var ce websocket.CloseError
			if errors.As(m.err, &ce) {
				return ce.Code
			}
			c.t.Fatalf("wstest: connection failed instead of closing: %v", m.err)
			return -1
		case <-deadline:
			c.t.Fatalf("wstest: connection not closed within %v", c.Timeout)
			return -1
		}
	}
}

// Close closes the connection with the given status. Closing twice is
// harmless. Messages still queued are discarded, so a full queue cannot keep
// the reader from receiving the server's close reply.
func (c *Conn) Close(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		go func() {
			for range c.messages { //nolint:revive // discard what is left
			}
		}()
		_ = c.conn.Close(code, reason)
		c.cancel()
	})
}
