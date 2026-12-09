package commands

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/clock"
)

// DefaultTimeout is how long a command has to reach a final state
// (COMMAND_TIMEOUT).
const DefaultTimeout = 30 * time.Second

// StreamCommands is the live stream command changes are published on.
const StreamCommands = "commands"

// ErrDroneNotStored is returned when a command's drone has no row in the
// database yet: the server has only just heard from it. Trying again soon
// works.
var ErrDroneNotStored = errors.New("the drone is not stored yet")

// Store keeps commands (the commands table).
type Store interface {
	// Create inserts a Pending command. If the drone already has a command
	// with the same idempotency key, it inserts nothing and returns that
	// one, with created false. A drone without a row gives
	// ErrDroneNotStored.
	Create(ctx context.Context, c Command) (stored Command, created bool, err error)
	// Get returns a command, and false if there is no such command.
	Get(ctx context.Context, id string) (Command, bool, error)
	// Recent returns a drone's newest commands, newest first, at most limit.
	Recent(ctx context.Context, droneID string, limit int) ([]Command, error)
	// Pending returns a drone's Pending commands that expire after now,
	// oldest first.
	Pending(ctx context.Context, droneID string, now time.Time) ([]Command, error)
}

// Publisher sends live changes to dashboards (the WebSocket broker).
type Publisher interface {
	Publish(stream string, data any)
}

// Config configures the service.
type Config struct {
	Store     Store
	Publisher Publisher
	// Timeout is how long a command has to reach a final state. Default 30 s.
	Timeout time.Duration
	// PollWait is how long a long-poll waits when the agent names no wait
	// (COMMAND_POLL_WAIT, default 25 s); MaxPollWait the longest wait it may
	// name (COMMAND_POLL_MAX_WAIT, default 60 s).
	PollWait    time.Duration
	MaxPollWait time.Duration
	// QueryTimeout bounds each database query a long-poll makes
	// (API_DB_TIMEOUT, default 5 s).
	QueryTimeout time.Duration
	Clock        clock.Clock
}

// Defaults of Config's long-poll settings.
const (
	DefaultPollWait     = 25 * time.Second
	DefaultMaxPollWait  = time.Minute
	DefaultQueryTimeout = 5 * time.Second
)

// Service runs the command lifecycle: it creates commands and publishes
// every change on the commands stream.
type Service struct {
	cfg   Config
	newID func() string

	// waiters holds, per drone with long-polls waiting, the channel closed
	// when a command is created for it. An entry lives only while a poll
	// waits, so the map holds at most the drones polling right now.
	mu      sync.Mutex
	waiters map[string]*waiters
	// stopped ends when the service stops: waiting polls answer, and
	// queries in flight are canceled.
	stopped context.Context
	stop    context.CancelFunc
}

// waiters are the long-polls waiting on one drone.
type waiters struct {
	ch chan struct{} // closed, then replaced, on the drone's next new command
	n  int
}

// New returns a command service.
func New(cfg Config) *Service {
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.PollWait <= 0 {
		cfg.PollWait = DefaultPollWait
	}
	if cfg.MaxPollWait <= 0 {
		cfg.MaxPollWait = DefaultMaxPollWait
	}
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = DefaultQueryTimeout
	}
	stopped, stop := context.WithCancel(context.Background())
	return &Service{cfg: cfg, newID: newID, waiters: map[string]*waiters{}, stopped: stopped, stop: stop}
}

// newID returns a time-ordered UUID (v7), so a drone's commands sort by
// creation even when two share a timestamp. It fails only if the system's
// randomness does.
func newID() string { return uuid.Must(uuid.NewV7()).String() }

// Create stores a Pending command for droneID that must reach a final state
// within the timeout, and publishes it. key is the request's
// Idempotency-Key ("" for none): a repeat with the same key returns the
// first command, as it stands now, and creates nothing. The repeat is
// published again: a create whose answer was lost (a timeout after the
// insert committed) may never have been, and a state stream takes a
// repeated state harmlessly.
func (s *Service) Create(ctx context.Context, droneID string, t Type, p Params, key string) (Command, error) {
	now := s.cfg.Clock.Now().UTC()
	c := Command{
		ID: s.newID(), DroneID: droneID, Type: t, Params: p, Status: StatusPending, IdempotencyKey: key,
		CreatedAt: now, ExpiresAt: now.Add(s.cfg.Timeout),
	}
	stored, _, err := s.cfg.Store.Create(ctx, c)
	if err != nil {
		return Command{}, err
	}
	s.wake(droneID)
	s.publish(&stored)
	return stored, nil
}

// Poll is an agent's long-poll: it returns the drone's unexpired Pending
// commands, oldest first, as soon as there are any, or none once wait has
// passed or the service is stopping. Handing a command out does not change
// its state: the answer can be lost on the way, so only the agent's
// receipt counts.
func (s *Service) Poll(ctx context.Context, droneID string, wait time.Duration) ([]Command, error) {
	if wait <= 0 { // only look
		return s.pending(ctx, droneID)
	}
	timer := s.cfg.Clock.NewTimer(wait)
	defer timer.Stop()
	s.join(droneID)
	defer s.leave(droneID)
	for {
		// Listen before looking, so a command created in between still
		// wakes this poll.
		woken := s.signal(droneID)
		pending, err := s.pending(ctx, droneID)
		if err != nil || len(pending) > 0 {
			return pending, err
		}
		select {
		case <-woken:
		case <-timer.C():
			return nil, nil
		case <-s.stopped.Done():
			return nil, nil
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

// pending asks the store for the drone's waiting commands, within the
// query timeout; stopping the service cancels the query.
func (s *Service) pending(ctx context.Context, droneID string) ([]Command, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.QueryTimeout)
	defer cancel()
	unlink := context.AfterFunc(s.stopped, cancel) //nolint:contextcheck // ctx stays the parent; Stop only cancels it
	defer unlink()
	pending, err := s.cfg.Store.Pending(ctx, droneID, s.cfg.Clock.Now())
	if err != nil && s.stopped.Err() != nil {
		return nil, nil // canceled by Stop: the agent will ask again
	}
	return pending, err
}

// Stop ends every long-poll, now and later, with no commands: the server is
// shutting down, and the agents will ask again.
func (s *Service) Stop() { s.stop() }

// Waiting returns how many long-polls are waiting on the drone.
func (s *Service) Waiting(droneID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.waiters[droneID]; w != nil {
		return w.n
	}
	return 0
}

// join counts a long-poll as waiting on the drone.
func (s *Service) join(droneID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.waiters[droneID]
	if w == nil {
		w = &waiters{ch: make(chan struct{})}
		s.waiters[droneID] = w
	}
	w.n++
}

// leave ends a long-poll's wait; the drone's entry goes with its last.
func (s *Service) leave(droneID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.waiters[droneID]
	if w.n--; w.n == 0 {
		delete(s.waiters, droneID)
	}
}

// signal returns the channel that closes on the drone's next new command,
// for a long-poll that has joined.
func (s *Service) signal(droneID string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiters[droneID].ch
}

// wake wakes every long-poll waiting on the drone.
func (s *Service) wake(droneID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.waiters[droneID]; w != nil {
		close(w.ch)
		w.ch = make(chan struct{})
	}
}

// Get returns a command, and false if there is no such command.
func (s *Service) Get(ctx context.Context, id string) (Command, bool, error) {
	return s.cfg.Store.Get(ctx, id)
}

// Recent returns a drone's newest commands, newest first, at most limit.
func (s *Service) Recent(ctx context.Context, droneID string, limit int) ([]Command, error) {
	return s.cfg.Store.Recent(ctx, droneID, limit)
}

func (s *Service) publish(c *Command) {
	if s.cfg.Publisher == nil {
		return
	}
	st := StateOf(c)
	st.Kind = KindCommand
	s.cfg.Publisher.Publish(StreamCommands, st)
}
