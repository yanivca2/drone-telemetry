package commands

import (
	"context"
	"errors"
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
	Clock   clock.Clock
}

// Service runs the command lifecycle: it creates commands and publishes
// every change on the commands stream.
type Service struct {
	cfg   Config
	newID func() string
}

// New returns a command service.
func New(cfg Config) *Service {
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	return &Service{cfg: cfg, newID: newID}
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
	s.publish(&stored)
	return stored, nil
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
