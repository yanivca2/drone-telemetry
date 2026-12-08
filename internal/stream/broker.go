// Package stream is the WebSocket broker that pushes live data to dashboards
// on GET /ws.
//
// This is version 0: every published item goes to every client, with no
// subscriptions or filters yet (one stream stands in for one subscription).
// Messages already use the final protocol's shape:
// {"type":"event","stream":"logs","seq":N,"data":{...}}.
//
// Delivery rules (central server design, "Protocol"):
//   - seq is assigned by the connection's writer as each message is sent, so
//     it increases by one for everything a client actually receives.
//   - A message dropped because the client's buffer was full uses no seq.
//     Instead it is reported: drops on logs and telemetry add to a pending
//     {"type":"skipped","count":N}; drops on a state stream (fleet, alerts,
//     commands) set a pending {"type":"resync"}.
//   - Setting a pending marker wakes the writer, which sends pending markers
//     before any queued event, so a quiet stream never delays one and a
//     marker always precedes the stream's later events. A skipped count
//     covers the drops since the stream's previous marker, so the counts add
//     up to the drops. A resync is one flag however many drops it covers.
//
// No drop is silent, so a seq gap means an unreported loss, which the client
// treats as a reason to reload over REST.
package stream

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// writeTimeout bounds a single write to a client.
const writeTimeout = 10 * time.Second

// Message types.
const (
	TypeEvent   = "event"
	TypeSkipped = "skipped"
	TypeResync  = "resync"
)

// stateStreams carry state changes: a client that misses one must reload,
// so their drops are reported with resync rather than skipped.
var stateStreams = map[string]bool{"fleet": true, "alerts": true, "commands": true}

// Message is one frame sent to a client: an event, a skipped marker that
// stands for Count dropped events of the stream, or a resync marker.
type Message struct {
	Type   string          `json:"type"`
	Stream string          `json:"stream"`
	Seq    int64           `json:"seq"`
	Data   json.RawMessage `json:"data,omitempty"`
	Count  int64           `json:"count,omitempty"`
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
	conn   *websocket.Conn
	send   chan outgoing
	notify chan struct{} // one slot: wakes the writer when a marker is pending

	// Guarded by Broker.mu.
	dropped int64
	skipped map[string]int64 // per stream: drops not yet reported
	resync  map[string]bool  // per state stream: a resync is owed
}

type outgoing struct {
	stream string
	data   json.RawMessage
}

func newClient(conn *websocket.Conn, buffer int) *client {
	return &client{
		conn: conn, send: make(chan outgoing, buffer), notify: make(chan struct{}, 1),
		skipped: make(map[string]int64), resync: make(map[string]bool),
	}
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
		c.enqueue(stream, raw)
	}
}

// enqueue queues an event for the client without blocking. If the buffer is
// full, the drop becomes a pending marker and the writer is woken to send it.
// The caller holds Broker.mu.
func (c *client) enqueue(stream string, data json.RawMessage) {
	select {
	case c.send <- outgoing{stream: stream, data: data}:
	default:
		c.dropped++
		if stateStreams[stream] {
			c.resync[stream] = true
		} else {
			c.skipped[stream]++
		}
		select {
		case c.notify <- struct{}{}:
		default: // already woken
		}
	}
}

// takeMarkers returns the client's pending markers, in a stable order, and
// clears them.
func (b *Broker) takeMarkers(c *client) []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	var markers []Message
	for stream, n := range c.skipped {
		markers = append(markers, Message{Type: TypeSkipped, Stream: stream, Count: n})
	}
	for stream := range c.resync {
		markers = append(markers, Message{Type: TypeResync, Stream: stream})
	}
	clear(c.skipped)
	clear(c.resync)
	slices.SortFunc(markers, func(a, b Message) int {
		return cmp.Or(cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Type, b.Type))
	})
	return markers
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
	c := newClient(conn, b.cfg.ClientBuffer)
	if !b.add(c) {
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	defer b.remove(c)

	// The client sends nothing yet; CloseRead handles its close and pings,
	// and cancels ctx when the connection ends.
	ctx := conn.CloseRead(r.Context())
	b.writeLoop(ctx, c, func(m Message) error { return writeMessage(ctx, conn, m) })
}

// writeLoop sends the client's messages until ctx is done or a write fails.
// Before each event, and whenever it is woken, it first sends any pending
// markers, so a marker always precedes the events published after its drop.
// It numbers every message it sends.
func (b *Broker) writeLoop(ctx context.Context, c *client, write func(Message) error) {
	var seq int64
	send := func(m Message) bool {
		seq++
		m.Seq = seq
		return write(m) == nil
	}
	sendMarkers := func() bool {
		for _, m := range b.takeMarkers(c) {
			if !send(m) {
				return false
			}
		}
		return true
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.notify:
			if !sendMarkers() {
				return
			}
		case m := <-c.send:
			if !sendMarkers() || !send(Message{Type: TypeEvent, Stream: m.stream, Data: m.data}) {
				return
			}
		}
	}
}

func writeMessage(ctx context.Context, conn *websocket.Conn, m Message) error {
	frame, _ := json.Marshal(m)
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
