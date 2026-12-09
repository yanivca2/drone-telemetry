// Package stream is the WebSocket broker that pushes live data to dashboards
// on GET /ws (central server design, "WebSocket broker").
//
// A client subscribes to the streams it wants, each subscription with its own
// ID and an optional filter, and receives only matching events:
//
//	→ {"type":"subscribe","sub":"s1","stream":"logs","filter":{"drone_id":"drn-0042","severity":["WARN"],"source":"kernel"}}
//	→ {"type":"unsubscribe","sub":"s1"}
//	← {"type":"event","sub":"s1","stream":"logs","seq":18233,"data":{...}}
//	← {"type":"skipped","sub":"s1","stream":"logs","seq":18234,"count":312}
//	← {"type":"resync","sub":"s2","stream":"fleet","seq":18235}
//
// Delivery rules (design, "Protocol"):
//   - seq is assigned by the connection's writer as each message is sent, so
//     it increases by one for everything a client actually receives.
//   - A message dropped because the client's buffer was full uses no seq.
//     Instead it is reported per subscription: drops on logs and telemetry
//     add to a pending skipped count; drops on a state stream (fleet,
//     alerts, commands) set a pending resync.
//   - A skipped marker waits its turn: once the send buffer has drained to
//     half full (checked as the writer takes each message, and when the
//     subscription's next event arrives) it is put at the end of the queue, behind the events queued
//     before the drop and ahead of the subscription's newer events, so the
//     log view's divider sits exactly where the drop happened. A skipped
//     count covers the drops since the subscription's previous marker, so
//     the counts add up to the drops.
//   - A resync jumps the queue: setting one wakes the writer, which sends
//     pending resyncs before any queued event, so a quiet stream never
//     delays one. Older state events still queued arrive after it, and the
//     client's version checks keep them from undoing its reload. A resync is
//     one flag however many drops it covers.
//
// No drop is silent, so a seq gap means an unreported loss, which the client
// treats as a reason to reload over REST.
//
// A client that sends a message the broker cannot use (not JSON, an unknown
// type, stream or severity, a filter the stream does not support, a telemetry
// subscription without a drone, or more than
// MaxSubscriptions subscriptions) is disconnected with status 1008 (policy
// violation) and the reason. The server pings every PingInterval and
// disconnects a client that misses two pongs in a row.
package stream

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"drone-telemetry/internal/contract"
)

// Message types.
const (
	TypeEvent       = "event"
	TypeSkipped     = "skipped"
	TypeResync      = "resync"
	TypeSubscribe   = "subscribe"
	TypeUnsubscribe = "unsubscribe"
)

// Streams.
const (
	StreamFleet     = "fleet"
	StreamAlerts    = "alerts"
	StreamCommands  = "commands"
	StreamLogs      = "logs"
	StreamTelemetry = "telemetry"
)

// stateStreams carry state changes: a client that misses one must reload,
// so their drops are reported with resync rather than skipped.
var stateStreams = map[string]bool{StreamFleet: true, StreamAlerts: true, StreamCommands: true}

// knownStreams are the streams a client may subscribe to.
var knownStreams = map[string]bool{StreamFleet: true, StreamAlerts: true, StreamCommands: true, StreamLogs: true, StreamTelemetry: true}

// Defaults for Config.
const (
	// DefaultPingInterval is how often the server pings each client.
	DefaultPingInterval = 15 * time.Second
	// DefaultMaxSubscriptions bounds one connection's subscriptions; a
	// dashboard tab needs a handful.
	DefaultMaxSubscriptions = 64
	// DefaultWriteTimeout bounds one write to a client; a client that takes
	// longer is disconnected.
	DefaultWriteTimeout = 10 * time.Second
)

// logLevels are the levels a logs subscription may filter on.
var logLevels = map[string]bool{
	contract.LevelDebug: true, contract.LevelInfo: true, contract.LevelWarn: true,
	contract.LevelError: true, contract.LevelCritical: true, contract.LevelUnknown: true,
}

// maxSubIDLen bounds a subscription ID.
const maxSubIDLen = 64

// Message is one frame sent to a client: an event of subscription Sub, a
// skipped marker that stands for Count dropped events of it, or a resync
// marker.
type Message struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub,omitempty"`
	Stream string          `json:"stream"`
	Seq    int64           `json:"seq"`
	Data   json.RawMessage `json:"data,omitempty"`
	Count  int64           `json:"count,omitempty"`
}

// Filter narrows a subscription; empty fields match everything. Severity
// and Source apply to the logs stream only.
type Filter struct {
	DroneID  string   `json:"drone_id,omitempty"`
	Severity []string `json:"severity,omitempty"`
	Source   string   `json:"source,omitempty"`
}

// Filterable is published data that says what filters match it. Data that
// does not implement it reaches only subscriptions without a filter.
type Filterable interface {
	// FilterFields returns the item's drone, and for a log line its level
	// and source ("" where they do not apply).
	FilterFields() (droneID, level, source string)
}

// Config configures a Broker.
type Config struct {
	// ClientBuffer is how many messages may wait for a slow client before
	// newer ones are dropped for that client (WS_CLIENT_BUFFER).
	ClientBuffer int
	// AllowedOrigins are the host patterns browsers may connect from, for
	// example "localhost:3000". Requests from the server's own host are always allowed.
	AllowedOrigins []string
	// PingInterval is how often each client is pinged; a client that misses
	// two pongs in a row is disconnected. Default 15 s.
	PingInterval time.Duration
	// MaxSubscriptions bounds one connection's subscriptions. Default 64.
	MaxSubscriptions int
	// WriteTimeout bounds one write to a client. Default 10 s.
	WriteTimeout time.Duration
	Logger       *slog.Logger
}

// Broker fans published events out to the subscriptions that match them.
type Broker struct {
	cfg Config
	log *slog.Logger

	mu      sync.RWMutex
	clients map[*client]struct{}
	// index finds subscriptions by stream, then drone ID ("" for those that
	// take every drone), so a publish touches only matching subscribers.
	index  map[string]map[string]map[*subscription]struct{}
	closed bool
}

type subscription struct {
	id       string
	stream   string
	filter   Filter
	severity map[string]bool // nil: every level
	client   *client
	active   atomic.Bool // false once unsubscribed: its queued events are not sent
}

// matches reports whether an item with this level and source passes the
// subscription's filter. The drone is matched by the index.
func (s *subscription) matches(level, source string) bool {
	return (s.severity == nil || s.severity[level]) && (s.filter.Source == "" || s.filter.Source == source)
}

type client struct {
	conn   *websocket.Conn
	send   chan outgoing
	notify chan struct{} // one slot: wakes the writer when a resync is pending

	// mu serializes enqueues with the writer's marker handling, so a drop's
	// marker is always in place before any event queued after the drop.
	mu      sync.Mutex
	dropped int64
	skipped map[*subscription]int64 // drops whose skipped marker is not queued yet
	resync  map[*subscription]bool  // a resync is owed

	// subs is touched only by the client's reader goroutine, and by remove
	// once that goroutine has stopped.
	subs map[string]*subscription
}

// outgoing is a queued event, or a skipped marker (count > 0).
type outgoing struct {
	sub   *subscription
	data  json.RawMessage
	count int64
}

func newClient(conn *websocket.Conn, buffer int) *client {
	return &client{
		conn: conn, send: make(chan outgoing, buffer), notify: make(chan struct{}, 1),
		skipped: make(map[*subscription]int64), resync: make(map[*subscription]bool), subs: make(map[string]*subscription),
	}
}

// New returns a Broker.
func New(cfg Config) *Broker {
	if cfg.ClientBuffer < 1 {
		cfg.ClientBuffer = 1
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = DefaultPingInterval
	}
	if cfg.MaxSubscriptions <= 0 {
		cfg.MaxSubscriptions = DefaultMaxSubscriptions
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = DefaultWriteTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Broker{cfg: cfg, log: cfg.Logger, clients: make(map[*client]struct{}),
		index: make(map[string]map[string]map[*subscription]struct{})}
}

// Publish sends data to every subscription on stream that matches it. It
// never blocks: a client whose buffer is full misses the message, and is
// told so with a marker. Data is encoded once, and only if someone takes it.
func (b *Broker) Publish(stream string, data any) {
	var droneID, level, source string
	if f, ok := data.(Filterable); ok {
		droneID, level, source = f.FilterFields()
	}
	keys := []string{""}
	if droneID != "" {
		keys = append(keys, droneID)
	}
	b.publishTo(stream, keys, level, source, data)
}

// publishTo sends data to the subscriptions on stream indexed under keys
// (drone IDs, or "" for those taking every drone) that match level and
// source.
func (b *Broker) publishTo(stream string, keys []string, level, source string, data any) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	byDrone := b.index[stream]
	if len(byDrone) == 0 {
		return
	}
	var raw json.RawMessage
	for _, key := range keys {
		for s := range byDrone[key] {
			if !s.matches(level, source) {
				continue
			}
			if raw == nil {
				var err error
				if raw, err = json.Marshal(data); err != nil {
					b.log.Error("stream: cannot encode message", "stream", stream, "err", err)
					return
				}
			}
			s.client.enqueue(s, raw)
		}
	}
}

// drained reports whether the queue has drained to half its size or less,
// the point at which owed skipped markers are queued. Waiting for it, rather
// than taking the first free slot, keeps a client that is overloaded for a
// while from receiving markers only: each marker is followed by up to half a
// buffer of events. The caller holds c.mu.
func (c *client) drained() bool { return len(c.send) <= cap(c.send)/2 }

// enqueue queues an event for the client without blocking. A skipped marker
// the subscription owes goes in first, once the queue has drained (see
// drained); until then the event is dropped too, adding to that marker's
// count. If the buffer is full, the event is dropped and reported (see drop).
func (c *client) enqueue(s *subscription, data json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.skipped[s]; n > 0 {
		if !c.drained() {
			c.drop(s)
			return
		}
		c.send <- outgoing{sub: s, count: n} // room: the queue is at most half full
		delete(c.skipped, s)
	}
	select {
	case c.send <- outgoing{sub: s, data: data}:
	default:
		c.drop(s)
	}
}

// drop records a dropped event of s: a skipped count to queue when there is
// room, or a resync for the writer, woken to send it at once. The caller
// holds c.mu.
func (c *client) drop(s *subscription) {
	c.dropped++
	if !stateStreams[s.stream] {
		c.skipped[s]++
		return
	}
	c.resync[s] = true
	select {
	case c.notify <- struct{}{}:
	default: // already woken
	}
}

// afterTake runs each time the writer has taken a message off the queue:
// once the queue has drained (see drained) it queues the owed skipped
// markers that fit, in subscription order. It returns the pending resyncs of
// active subscriptions, which go out first.
func (c *client) afterTake() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.drained() {
		return c.takeResyncs()
	}
	owed := slices.SortedFunc(maps.Keys(c.skipped), func(a, b *subscription) int { return cmp.Compare(a.id, b.id) })
	for _, s := range owed {
		if !s.active.Load() {
			delete(c.skipped, s)
			continue
		}
		select {
		case c.send <- outgoing{sub: s, count: c.skipped[s]}:
			delete(c.skipped, s)
		default:
			return c.takeResyncs()
		}
	}
	return c.takeResyncs()
}

// takeResyncs returns the pending resyncs of active subscriptions, in a
// stable order, and clears them all. The caller holds c.mu.
func (c *client) takeResyncs() []Message {
	var resyncs []Message
	for s := range c.resync {
		if s.active.Load() {
			resyncs = append(resyncs, Message{Type: TypeResync, Sub: s.id, Stream: s.stream})
		}
	}
	clear(c.resync)
	slices.SortFunc(resyncs, func(a, b Message) int { return cmp.Compare(a.Sub, b.Sub) })
	return resyncs
}

// resyncsNow returns the pending resyncs, for a writer woken by a drop.
func (c *client) resyncsNow() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.takeResyncs()
}

// Clients returns the number of connected clients.
func (b *Broker) Clients() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// Subscriptions returns the number of subscriptions to stream.
func (b *Broker) Subscriptions(stream string) int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	n := 0
	for _, subs := range b.index[stream] {
		n += len(subs)
	}
	return n
}

// ServeHTTP upgrades the request to a WebSocket and serves the client's
// subscriptions until it goes away or the broker closes.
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
	ctx, cancel := context.WithCancel(r.Context())
	var wg sync.WaitGroup
	wg.Go(func() {
		defer cancel()
		b.readLoop(ctx, c)
	})
	wg.Go(func() { b.pingLoop(ctx, c) })
	b.writeLoop(ctx, c, func(m Message) error { return writeMessage(ctx, conn, m, b.cfg.WriteTimeout) })
	cancel()
	_ = conn.CloseNow() // ends a read still waiting; harmless after a close
	wg.Wait()
	b.remove(c)
}

// clientMessage is a message from a client.
type clientMessage struct {
	Type   string `json:"type"`
	Sub    string `json:"sub"`
	Stream string `json:"stream"`
	Filter Filter `json:"filter"`
}

// policyError is a client message the broker refuses; the connection is
// closed with its text as the reason.
type policyError string

func (e policyError) Error() string { return string(e) }

// readLoop handles the client's subscribe and unsubscribe messages until the
// connection ends or the client breaks the protocol.
func (b *Broker) readLoop(ctx context.Context, c *client) {
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			return
		}
		if err = b.handle(c, data); err != nil {
			if _, ok := errors.AsType[policyError](err); ok {
				_ = c.conn.Close(websocket.StatusPolicyViolation, err.Error())
			}
			return
		}
	}
}

// handle applies one client message.
func (b *Broker) handle(c *client, data []byte) error {
	var m clientMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return policyError("message is not valid JSON")
	}
	switch m.Type {
	case TypeSubscribe:
		s, err := b.newSubscription(c, m)
		if err != nil {
			return err
		}
		b.unsubscribe(c, m.Sub) // the same ID again replaces it
		if len(c.subs) >= b.cfg.MaxSubscriptions {
			return policyError(fmt.Sprintf("more than %d subscriptions", b.cfg.MaxSubscriptions))
		}
		return b.subscribe(c, s)
	case TypeUnsubscribe:
		b.unsubscribe(c, m.Sub)
		return nil
	default:
		return policyError(fmt.Sprintf("unknown message type %q", m.Type))
	}
}

// newSubscription checks a subscribe message and makes its subscription.
func (b *Broker) newSubscription(c *client, m clientMessage) (*subscription, error) {
	switch {
	case m.Sub == "" || len(m.Sub) > maxSubIDLen:
		return nil, policyError(fmt.Sprintf("sub must be 1 to %d characters", maxSubIDLen))
	case !knownStreams[m.Stream]:
		return nil, policyError(fmt.Sprintf("unknown stream %q", m.Stream))
	case m.Stream != StreamLogs && (len(m.Filter.Severity) > 0 || m.Filter.Source != ""):
		return nil, policyError(fmt.Sprintf("stream %q has no severity or source", m.Stream))
	case m.Stream == StreamTelemetry && m.Filter.DroneID == "":
		// Every frame of the fleet would swamp one client: one drone only.
		return nil, policyError("stream \"telemetry\" needs filter.drone_id: one drone per subscription")
	}
	s := &subscription{id: m.Sub, stream: m.Stream, filter: m.Filter, client: c}
	if len(m.Filter.Severity) > 0 {
		s.severity = make(map[string]bool, len(m.Filter.Severity))
		for _, level := range m.Filter.Severity {
			if !logLevels[level] {
				return nil, policyError(fmt.Sprintf("unknown severity %q", level))
			}
			s.severity[level] = true
		}
	}
	s.active.Store(true)
	return s, nil
}

// subscribe adds s to the index, unless the broker is closing.
func (b *Broker) subscribe(c *client, s *subscription) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errors.New("stream: closed")
	}
	byDrone := b.index[s.stream]
	if byDrone == nil {
		byDrone = make(map[string]map[*subscription]struct{})
		b.index[s.stream] = byDrone
	}
	subs := byDrone[s.filter.DroneID]
	if subs == nil {
		subs = make(map[*subscription]struct{})
		byDrone[s.filter.DroneID] = subs
	}
	subs[s] = struct{}{}
	c.subs[s.id] = s
	return nil
}

// unsubscribe ends the client's subscription id, if it has one: it leaves
// the index, and its queued events and pending markers are never sent.
func (b *Broker) unsubscribe(c *client, id string) {
	s := c.subs[id]
	if s == nil {
		return
	}
	delete(c.subs, id)
	s.active.Store(false)
	b.mu.Lock()
	b.unindex(s)
	b.mu.Unlock()
	c.mu.Lock()
	delete(c.skipped, s)
	delete(c.resync, s)
	c.mu.Unlock()
}

// unindex removes s from the index. The caller holds b.mu.
func (b *Broker) unindex(s *subscription) {
	byDrone := b.index[s.stream]
	delete(byDrone[s.filter.DroneID], s)
	if len(byDrone[s.filter.DroneID]) == 0 {
		delete(byDrone, s.filter.DroneID)
	}
	if len(byDrone) == 0 {
		delete(b.index, s.stream)
	}
}

// pingLoop pings the client every PingInterval, each ping waiting at most
// that long for its pong, and disconnects it after two misses in a row.
func (b *Broker) pingLoop(ctx context.Context, c *client) {
	ticker := time.NewTicker(b.cfg.PingInterval)
	defer ticker.Stop()
	missed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pingCtx, cancel := context.WithTimeout(ctx, b.cfg.PingInterval)
		err := c.conn.Ping(pingCtx)
		cancel()
		if err == nil {
			missed = 0
			continue
		}
		// A ping cut short because the connection is ending is no miss;
		// the next turn of the loop sees ctx done.
		if missed++; missed >= 2 && ctx.Err() == nil {
			b.log.Info("stream: client missed two pongs, disconnecting")
			_ = c.conn.CloseNow()
			return
		}
	}
}

// writeLoop sends the client's messages until ctx is done or a write fails.
// Each time it takes a message off the queue it first queues the skipped
// markers that now fit and sends pending resyncs; woken by a drop on a state
// stream it sends the resync at once. Messages of a subscription that has
// ended are not sent. It numbers every message it sends.
func (b *Broker) writeLoop(ctx context.Context, c *client, write func(Message) error) {
	var seq int64
	send := func(m Message) bool {
		seq++
		m.Seq = seq
		return write(m) == nil
	}
	sendAll := func(ms []Message) bool {
		for _, m := range ms {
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
			if !sendAll(c.resyncsNow()) {
				return
			}
		case m := <-c.send:
			if !sendAll(c.afterTake()) {
				return
			}
			if !m.sub.active.Load() {
				continue
			}
			msg := Message{Type: TypeEvent, Sub: m.sub.id, Stream: m.sub.stream, Data: m.data}
			if m.count > 0 {
				msg = Message{Type: TypeSkipped, Sub: m.sub.id, Stream: m.sub.stream, Count: m.count}
			}
			if !send(msg) {
				return
			}
		}
	}
}

func writeMessage(ctx context.Context, conn *websocket.Conn, m Message, timeout time.Duration) error {
	frame, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(ctx, timeout)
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

// remove forgets a client whose goroutines have stopped, with its
// subscriptions.
func (b *Broker) remove(c *client) {
	b.mu.Lock()
	delete(b.clients, c)
	for _, s := range c.subs {
		s.active.Store(false)
		b.unindex(s)
	}
	b.mu.Unlock()
	c.mu.Lock()
	dropped := c.dropped
	c.mu.Unlock()
	if dropped > 0 {
		b.log.Info("stream: client disconnected after missing messages", "dropped", dropped)
	}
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
