// Package stream is the WebSocket broker that pushes live data to dashboards
// on GET /ws.
//
// This is version 0: every published item goes to every client, with no
// subscriptions or filters yet. Messages already use the final protocol's
// shape: {"type":"event","stream":"logs","seq":N,"data":{...}}, where seq
// increases by one per message on each connection.
package stream

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// writeTimeout bounds a single write to a client.
const writeTimeout = 10 * time.Second

// Message is one frame sent to a client.
type Message struct {
	Type   string          `json:"type"`
	Stream string          `json:"stream"`
	Seq    int64           `json:"seq"`
	Data   json.RawMessage `json:"data"`
}

// Config configures a Broker.
type Config struct {
	// ClientBuffer is how many messages may wait for a slow client before
	// newer ones are dropped for that client.
	ClientBuffer int
	// AllowedOrigins are the host patterns browsers may connect from, for
	// example "localhost:3000". Requests from the server's own host are always allowed.
	AllowedOrigins []string
	Logger         *slog.Logger
}

// Broker fans published items out to every connected client.
type Broker struct {
	cfg Config
	log *slog.Logger

	mu      sync.Mutex
	clients map[*client]struct{}
	closed  bool
}

type client struct {
	conn    *websocket.Conn
	send    chan outgoing
	dropped int64 // guarded by Broker.mu
}

type outgoing struct {
	stream string
	data   json.RawMessage
}

// New returns a Broker.
func New(cfg Config) *Broker {
	if cfg.ClientBuffer < 1 {
		cfg.ClientBuffer = 1
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Broker{cfg: cfg, log: cfg.Logger, clients: make(map[*client]struct{})}
}

// Publish sends data to every client on the given stream. It never blocks: a
// client whose buffer is full misses the message.
func (b *Broker) Publish(stream string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		b.log.Error("stream: cannot encode message", "stream", stream, "err", err)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for c := range b.clients {
		select {
		case c.send <- outgoing{stream, raw}:
		default:
			c.dropped++
		}
	}
}

// Clients returns the number of connected clients.
func (b *Broker) Clients() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.clients)
}

// ServeHTTP upgrades the request to a WebSocket and streams messages to it
// until the client goes away or the broker closes.
func (b *Broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: b.cfg.AllowedOrigins})
	if err != nil {
		return // Accept has already written the error response
	}
	c := &client{conn: conn, send: make(chan outgoing, b.cfg.ClientBuffer)}
	if !b.add(c) {
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	defer b.remove(c)

	// The client sends nothing yet; CloseRead handles its close and pings,
	// and cancels ctx when the connection ends.
	ctx := conn.CloseRead(r.Context())
	var seq int64
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-c.send:
			seq++
			frame, _ := json.Marshal(Message{Type: "event", Stream: m.stream, Seq: seq, Data: m.data})
			if err := write(ctx, conn, frame); err != nil {
				return
			}
		}
	}
}

func write(ctx context.Context, conn *websocket.Conn, frame []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, frame)
}

func (b *Broker) add(c *client) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.clients[c] = struct{}{}
	return true
}

func (b *Broker) remove(c *client) {
	b.mu.Lock()
	delete(b.clients, c)
	dropped := c.dropped
	b.mu.Unlock()
	if dropped > 0 {
		b.log.Info("stream: client disconnected after missing messages", "dropped", dropped)
	}
	_ = c.conn.CloseNow()
}

// Close disconnects every client with status 1001 (going away) and refuses
// new ones. A client that does not complete the close handshake before ctx is
// done is disconnected without it, so Close returns by ctx's deadline.
func (b *Broker) Close(ctx context.Context) {
	b.mu.Lock()
	b.closed = true
	clients := make([]*client, 0, len(b.clients))
	for c := range b.clients {
		clients = append(clients, c)
	}
	b.mu.Unlock()

	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Go(func() {
			done := make(chan struct{})
			go func() {
				_ = c.conn.Close(websocket.StatusGoingAway, "server shutting down")
				close(done)
			}()
			select {
			case <-done:
			case <-ctx.Done():
				// Give up on the handshake. Close and CloseNow both wait for
				// the library's own 5 s handshake timeout, so run CloseNow in
				// the background instead of waiting for either.
				go func() { _ = c.conn.CloseNow() }()
			}
		})
	}
	wg.Wait()
}
