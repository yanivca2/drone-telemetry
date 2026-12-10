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
// A subscribe the broker refuses (an unknown stream or severity, a filter
// the stream does not support, telemetry without a drone, or more than
// MaxSubscriptions) is answered with
// {"type":"error","sub":"s1","code":"telemetry_requires_drone_id","message":"…"};
// the connection and its other subscriptions carry on. Only a protocol
// violation (not JSON, an unknown message type, a missing or overlong sub)
// closes the connection, with status 1008 (policy violation) and the reason.
//
// Every PingInterval the server pings the client, disconnecting it after two
// missed pongs, and sends {"type":"heartbeat"}, which a browser (unable to
// see pings) uses to tell a quiet connection from a dead one.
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

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

// Message types.
const (
	TypeEvent       = "event"
	TypeSkipped     = "skipped"
	TypeResync      = "resync"
	TypeHeartbeat   = "heartbeat"
	TypeError       = "error"
	TypeSubscribe   = "subscribe"
	TypeUnsubscribe = "unsubscribe"
)

// Codes of an error message: why a subscribe was refused. The connection
// and its other subscriptions carry on.
const (
	CodeUnknownStream            = "unknown_stream"
	CodeFilterNotSupported       = "filter_not_supported"
	CodeUnknownSeverity          = "unknown_severity"
	CodeTelemetryRequiresDroneID = "telemetry_requires_drone_id"
	CodeTooManySubscriptions     = "too_many_subscriptions"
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
	// DefaultLogRate is the most log lines per second one logs subscription
	// is sent (WS_LOG_RATE); the rest are reported as skipped.
	DefaultLogRate = 200
)

// logLevels are the levels a logs subscription may filter on.
var logLevels = map[string]bool{
	contract.LevelDebug: true, contract.LevelInfo: true, contract.LevelWarn: true,
	contract.LevelError: true, contract.LevelCritical: true, contract.LevelUnknown: true,
}

// maxSubIDLen bounds a subscription ID.
const maxSubIDLen = 64

// Message is one frame sent to a client: an event of subscription Sub, a
// skipped marker that stands for Count dropped events of it, a resync
// marker, an error refusing a subscribe (Code, Text), or a heartbeat.
type Message struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub,omitempty"`
	Stream string          `json:"stream,omitempty"`
	Seq    int64           `json:"seq"`
	Data   json.RawMessage `json:"data,omitempty"`
	Count  int64           `json:"count,omitempty"`
	Code   string          `json:"code,omitempty"`
	Text   string          `json:"message,omitempty"`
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
	// LogRate caps each logs subscription at this many lines in each
	// one-second window (WS_LOG_RATE). Lines over it are counted into its
	// skipped markers. Default 200.
	LogRate int
	// Clock times the log rate cap. Default the real clock.
	Clock  clock.Clock
	Logger *slog.Logger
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

	counts counters
}

// counters are what the broker's clients missed, for Stats.
type counters struct {
	skipped [2]atomic.Int64 // events dropped on StreamLogs, StreamTelemetry
	resyncs atomic.Int64    // resync messages sent
}

// Stats counts what the broker's clients missed.
type Stats struct {
	Clients int
	// Skipped counts the events dropped on the streams that report drops
	// with skipped markers (logs, telemetry), by stream.
	Skipped map[string]int64
	// Resyncs counts the resync messages sent for drops on the state
	// streams.
	Resyncs int64
}

// skippedIndex indexes counters.skipped by stream: StreamLogs or
// StreamTelemetry, the streams that are not state streams.
func skippedIndex(stream string) int {
	if stream == StreamTelemetry {
		return 1
	}
	return 0
}

// Stats returns the broker's counts so far.
func (b *Broker) Stats() Stats {
	return Stats{Clients: b.Clients(), Resyncs: b.counts.resyncs.Load(), Skipped: map[string]int64{
		StreamLogs: b.counts.skipped[0].Load(), StreamTelemetry: b.counts.skipped[1].Load(),
	}}
}

type subscription struct {
	id       string
	stream   string
	filter   Filter
	severity map[string]bool // nil: every level
	client   *client
	active   atomic.Bool // false once unsubscribed: its queued events are not sent
	limit    *rateLimit  // the log rate cap; nil on other streams
}

// rateLimit lets through the first rate lines of each one-second window and
// drops the rest of that window. A fixed window, rather than a steady
// trickle, keeps a storm's drops together: the log view shows one "lines
// skipped" divider per second, not one between every two lines.
type rateLimit struct {
	mu    sync.Mutex
	rate  int
	start time.Time // the current window's start
	sent  int       // lines let through in it
}

func newRateLimit(perSecond int, now time.Time) *rateLimit {
	return &rateLimit{rate: perSecond, start: now}
}

// allow reports whether a line at now fits its window's cap.
func (l *rateLimit) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.start) >= time.Second {
		l.start, l.sent = now, 0
	}
	if l.sent >= l.rate {
		return false
	}
	l.sent++
	return true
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
	refused []Message               // error messages for refused subscribes, to send at once
	counts  *counters               // the broker's; nil for none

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
	if cfg.LogRate <= 0 {
		cfg.LogRate = DefaultLogRate
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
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
			if s.limit != nil && !s.limit.allow(b.cfg.Clock.Now()) {
				s.client.overRate(s) // reported as skipped, like any drop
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

// overRate records a line of s dropped by the log rate cap.
func (c *client) overRate(s *subscription) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(s)
}

// drop records a dropped event of s: a skipped count to queue when there is
// room, or a resync for the writer, woken to send it at once. The caller
// holds c.mu.
func (c *client) drop(s *subscription) {
	c.dropped++
	if !stateStreams[s.stream] {
		c.skipped[s]++
		if c.counts != nil {
			c.counts.skipped[skippedIndex(s.stream)].Add(1)
		}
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

// takeResyncs returns the pending error messages, then the pending resyncs
// of active subscriptions in a stable order, and clears them all. The
// caller holds c.mu.
func (c *client) takeResyncs() []Message {
	resyncs := c.refused
	c.refused = nil
	errs := len(resyncs)
	for s := range c.resync {
		if s.active.Load() {
			resyncs = append(resyncs, Message{Type: TypeResync, Sub: s.id, Stream: s.stream})
		}
	}
	if c.counts != nil {
		c.counts.resyncs.Add(int64(len(resyncs) - errs))
	}
	clear(c.resync)
	slices.SortFunc(resyncs[errs:], func(a, b Message) int { return cmp.Compare(a.Sub, b.Sub) })
	return resyncs
}

// refuse queues an error message refusing subscribe sub, and wakes the
// writer to send it before any queued event. It reports false, queuing
// nothing, if limit refusals are already waiting: a client sending refused
// subscribes faster than it reads them.
func (c *client) refuse(sub string, r refusal, limit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.refused) >= limit {
		return false
	}
	c.refused = append(c.refused, Message{Type: TypeError, Sub: sub, Code: r.code, Text: r.Error()})
	select {
	case c.notify <- struct{}{}:
	default: // already woken
	}
	return true
}

// resyncsNow returns the pending error messages and resyncs, for a woken writer.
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
	c.counts = &b.counts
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

// refusal is a subscribe the broker refuses: it answers with an error
// message for that subscription and keeps the connection.
type refusal struct{ code, text string }

func (r refusal) Error() string { return r.text }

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
		if err == nil && len(c.subs) >= b.cfg.MaxSubscriptions && c.subs[m.Sub] == nil {
			err = refusal{CodeTooManySubscriptions, fmt.Sprintf("at most %d subscriptions per connection", b.cfg.MaxSubscriptions)}
		}
		if r, ok := errors.AsType[refusal](err); ok {
			// An error for a sub means it is not subscribed: a refused
			// resubscribe ends the subscription it would have replaced. The
			// connection's other subscriptions carry on.
			b.unsubscribe(c, m.Sub)
			if !c.refuse(m.Sub, r, b.cfg.MaxSubscriptions) {
				return policyError("too many refused subscribes waiting to be read")
			}
			return nil
		}
		if err != nil {
			return err
		}
		b.unsubscribe(c, m.Sub) // the same ID again replaces it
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
		return nil, refusal{CodeUnknownStream, fmt.Sprintf("unknown stream %q", clip(m.Stream))}
	case m.Stream != StreamLogs && (len(m.Filter.Severity) > 0 || m.Filter.Source != ""):
		return nil, refusal{CodeFilterNotSupported, fmt.Sprintf("stream %q has no severity or source", m.Stream)}
	case m.Stream == StreamTelemetry && m.Filter.DroneID == "":
		// Every frame of the fleet would swamp one client: one drone only.
		return nil, refusal{CodeTelemetryRequiresDroneID, "stream \"telemetry\" needs filter.drone_id: one drone per subscription"}
	}
	s := &subscription{id: m.Sub, stream: m.Stream, filter: m.Filter, client: c}
	if len(m.Filter.Severity) > 0 {
		s.severity = make(map[string]bool, len(m.Filter.Severity))
		for _, level := range m.Filter.Severity {
			if !logLevels[level] {
				return nil, refusal{CodeUnknownSeverity, fmt.Sprintf("unknown severity %q", clip(level))}
			}
			s.severity[level] = true
		}
	}
	s.active.Store(true)
	return s, nil
}

// clip shortens client text echoed in an error message to at most
// maxSubIDLen bytes, so a refusal costs little whatever the client sent.
func clip(s string) string {
	if len(s) <= maxSubIDLen {
		return s
	}
	return s[:maxSubIDLen] + "…"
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
	if s.stream == StreamLogs {
		s.limit = newRateLimit(b.cfg.LogRate, b.cfg.Clock.Now())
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
	// A heartbeat every PingInterval lets a browser, which cannot see the
	// protocol's pings, tell a quiet connection from a dead one.
	heartbeat := time.NewTicker(b.cfg.PingInterval)
	defer heartbeat.Stop()
	// Lines the log rate cap dropped while the queue was empty have no take
	// to bring their marker out; once a second, whatever is owed goes in.
	markers := b.cfg.Clock.NewTicker(time.Second)
	defer markers.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if !send(Message{Type: TypeHeartbeat}) {
				return
			}
		case <-c.notify:
			if !sendAll(c.resyncsNow()) {
				return
			}
		case <-markers.C():
			if !sendAll(c.afterTake()) {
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
