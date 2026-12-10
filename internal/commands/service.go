package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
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

// Store keeps commands (the commands table). The store's clock alone sets
// command times and decides deadlines, so the moves and the sweeper always
// agree on whether one has passed.
type Store interface {
	// Create inserts a Pending command, created now and expiring timeout
	// later. If the drone already has a command with the same idempotency
	// key, it inserts nothing and returns that one, with created false. A
	// drone without a row gives ErrDroneNotStored.
	Create(ctx context.Context, c Command, timeout time.Duration) (stored Command, created bool, err error)
	// Get returns a command, and false if there is no such command.
	Get(ctx context.Context, id string) (Command, bool, error)
	// Recent returns a drone's newest commands, newest first, at most limit.
	Recent(ctx context.Context, droneID string, limit int) ([]Command, error)
	// Pending returns a drone's Pending commands whose deadline has not
	// come, oldest first.
	Pending(ctx context.Context, droneID string) ([]Command, error)
	// Move moves a command of droneID to status to, now, if From(to)
	// allows it from its status and its deadline has not come; moved is
	// false otherwise.
	Move(ctx context.Context, id, droneID string, to Status, detail string) (c Command, moved bool, err error)
	// RecordLate keeps a report that came after its command's deadline or
	// end, unless one of the same state, or a result when this is a
	// receipt, is kept already; kept says whether it was, and c is the
	// command as it then stands.
	RecordLate(ctx context.Context, id, state string, report []byte) (c Command, kept bool, err error)
	// Sweep times out every open command whose deadline has come and
	// returns them.
	Sweep(ctx context.Context) ([]Command, error)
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
	// SweepInterval is how often open commands past their deadline are
	// timed out (COMMAND_SWEEP_INTERVAL, default 1 s).
	SweepInterval time.Duration
	Clock         clock.Clock
	Logger        *slog.Logger
}

// Defaults of Config's long-poll settings.
const (
	DefaultPollWait     = 25 * time.Second
	DefaultMaxPollWait  = time.Minute
	DefaultQueryTimeout = 5 * time.Second
	DefaultSweep        = time.Second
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

	moved   [len(statusOrder)]atomic.Int64 // applied transitions, by status reached
	late    atomic.Int64
	repeats atomic.Int64
}

// statusOrder indexes Service.moved.
var statusOrder = [...]Status{StatusPending, StatusDelivered, StatusCompleted, StatusFailed, StatusTimedOut}

// Stats counts what the service did to commands since it started.
type Stats struct {
	// Moved counts transitions by the status reached, and the commands
	// created (StatusPending); a repeated create is not counted again.
	Moved map[Status]int64
	// LateResults counts reports that came after their command ended
	// (command_late_results_total); Repeats those that repeated what had
	// already happened.
	LateResults int64
	Repeats     int64
}

// Stats returns the service's counts.
func (s *Service) Stats() Stats {
	st := Stats{Moved: map[Status]int64{}, LateResults: s.late.Load(), Repeats: s.repeats.Load()}
	for i, status := range statusOrder {
		st.Moved[status] = s.moved[i].Load()
	}
	return st
}

func (s *Service) count(to Status) {
	s.moved[slices.Index(statusOrder[:], to)].Add(1)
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
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = DefaultSweep
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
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
	c := Command{ID: s.newID(), DroneID: droneID, Type: t, Params: p, Status: StatusPending, IdempotencyKey: key}
	stored, created, err := s.cfg.Store.Create(ctx, c, s.cfg.Timeout)
	if err != nil {
		return Command{}, err
	}
	if created {
		s.count(StatusPending)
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
	pending, err := s.cfg.Store.Pending(ctx, droneID)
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

// ErrUnknownCommand is returned for a report on a command the drone does
// not have.
var ErrUnknownCommand = errors.New("no such command for this drone")

// Report applies an agent's report on one of its drone's commands, with a
// guarded update: received moves Pending to Delivered; completed and failed
// finish a Pending or Delivered command (its receipt may have been lost).
// Only before the command's deadline: a report after it is late, even
// before the sweeper has timed the command out. A move is published on the
// commands stream. A report matching no row changes nothing: a repeat is
// only counted; a late one is kept in late_result, counted and published
// once. The report's own timestamp is the drone's; the command's times are
// the database's.
func (s *Service) Report(ctx context.Context, droneID string, r contract.CommandReport) (Outcome, error) {
	to, ok := ReportStatus(r.State)
	if !ok {
		return "", fmt.Errorf("%w: report state %q: want received, completed or failed", ErrInvalid, r.State)
	}
	c, moved, err := s.cfg.Store.Move(ctx, r.CommandID, droneID, to, r.Detail)
	if err != nil {
		return "", err
	}
	if moved {
		s.count(to)
		s.publish(&c)
		return Applied, nil
	}
	c, found, err := s.cfg.Store.Get(ctx, r.CommandID)
	switch {
	case err != nil:
		return "", err
	case !found || c.DroneID != droneID:
		return "", ErrUnknownCommand
	}
	// It missed: a repeat of what happened, or late (the command ended
	// otherwise, or its deadline came while it was still open, so Judge
	// would have allowed the move).
	if Judge(c.Status, to) == Repeat {
		// Published again as it stands: the first copy's move may have
		// committed with its answer lost, unpublished.
		s.repeats.Add(1)
		s.publish(&c)
		return Repeat, nil
	}
	raw, _ := json.Marshal(r) //nolint:errchkjson // plain values
	stood, kept, err := s.cfg.Store.RecordLate(ctx, r.CommandID, r.State, raw)
	if err != nil {
		return "", err
	}
	if kept { // counted and published once, however many copies arrive
		s.late.Add(1)
		s.cfg.Logger.Info("commands: late result", "drone_id", droneID, "command_id", r.CommandID, "status", c.Status, "report", r.State)
		s.publish(&stood)
	}
	return Late, nil
}

// RunSweeper times out open commands past their deadline every sweep
// interval, publishing each, until ctx ends. A failed sweep is retried on
// the next tick.
func (s *Service) RunSweeper(ctx context.Context) {
	tick := s.cfg.Clock.NewTicker(s.cfg.SweepInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C():
			s.Sweep(ctx)
		}
	}
}

// Sweep times out the open commands past their deadline now, publishes
// them, and returns how many there were. Its query runs to its timeout even
// if ctx ends meanwhile: the commands it times out are returned only once,
// so it must not commit them and then drop the answer.
func (s *Service) Sweep(ctx context.Context) int {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.QueryTimeout)
	defer cancel()
	swept, err := s.cfg.Store.Sweep(qctx)
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Logger.Warn("commands: timeout sweep failed", "err", err)
		}
		return 0
	}
	for i := range swept {
		s.count(StatusTimedOut)
		s.publish(&swept[i])
	}
	return len(swept)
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
