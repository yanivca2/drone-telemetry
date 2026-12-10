package commands

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/testutil"
)

// memStore is a Store in memory, keeping idempotency keys per drone. Like
// the database, it has its own clock (now; the service's clock by
// default), which sets command times and decides deadlines.
type memStore struct {
	mu    sync.Mutex
	now   func() time.Time
	cmds  []Command
	err   error
	looks int // Pending calls

	late, lateState            map[string]string // RecordLate's reports and their states, by command
	moveErr, lateErr, sweepErr error
}

func (m *memStore) clock() time.Time {
	if m.now == nil {
		return t0
	}
	return m.now().UTC()
}

func (m *memStore) Create(_ context.Context, c Command, timeout time.Duration) (Command, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return Command{}, false, m.err
	}
	if c.IdempotencyKey != "" {
		if i := slices.IndexFunc(m.cmds, func(x Command) bool {
			return x.DroneID == c.DroneID && x.IdempotencyKey == c.IdempotencyKey
		}); i >= 0 {
			return m.cmds[i], false, nil
		}
	}
	c.CreatedAt = m.clock()
	c.ExpiresAt = c.CreatedAt.Add(timeout)
	m.cmds = append(m.cmds, c)
	return c, true, nil
}

func (m *memStore) Get(_ context.Context, id string) (Command, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.cmds {
		if c.ID == id {
			return c, true, m.err
		}
	}
	return Command{}, false, m.err
}

func (m *memStore) Recent(_ context.Context, droneID string, limit int) ([]Command, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Command
	for i := len(m.cmds) - 1; i >= 0 && len(out) < limit; i-- {
		if m.cmds[i].DroneID == droneID {
			out = append(out, m.cmds[i])
		}
	}
	return out, m.err
}

func (m *memStore) Pending(_ context.Context, droneID string) ([]Command, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.looks++
	if m.err != nil {
		return nil, m.err
	}
	var out []Command
	for _, c := range m.cmds {
		if c.DroneID == droneID && c.Status == StatusPending && c.ExpiresAt.After(m.clock()) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *memStore) Move(_ context.Context, id, droneID string, to Status, detail string) (Command, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.moveErr != nil {
		return Command{}, false, m.moveErr
	}
	now := m.clock()
	for i := range m.cmds {
		c := &m.cmds[i]
		if c.ID != id || c.DroneID != droneID || !Move(c.Status, to) || !c.ExpiresAt.After(now) {
			continue
		}
		c.Status = to
		if to == StatusDelivered {
			c.DeliveredAt = now
		} else {
			c.FinishedAt, c.Detail = now, detail
		}
		return *c, true, nil
	}
	return Command{}, false, nil
}

func (m *memStore) RecordLate(_ context.Context, id, state string, report []byte) (Command, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lateErr != nil {
		return Command{}, false, m.lateErr
	}
	if m.late == nil {
		m.late, m.lateState = map[string]string{}, map[string]string{}
	}
	if old, ok := m.lateState[id]; ok && (old == state || state == "received") {
		return Command{}, false, nil
	}
	m.late[id], m.lateState[id] = string(report), state
	i := slices.IndexFunc(m.cmds, func(x Command) bool { return x.ID == id })
	var r struct{ Detail string }
	_ = json.Unmarshal(report, &r)
	m.cmds[i].LateResult = &LateResult{State: state, Detail: r.Detail, ReceivedAt: m.clock()}
	return m.cmds[i], true, nil
}

func (m *memStore) Sweep(_ context.Context) ([]Command, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sweepErr != nil {
		return nil, m.sweepErr
	}
	now := m.clock()
	var out []Command
	for i := range m.cmds {
		c := &m.cmds[i]
		if !c.Status.Final() && !c.ExpiresAt.After(now) {
			c.Status, c.FinishedAt = StatusTimedOut, now
			out = append(out, *c)
		}
	}
	return out, nil
}

type published struct {
	stream string
	data   any
}

type recorder struct {
	mu  sync.Mutex
	got []published
}

func (r *recorder) snapshot() []published {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

func (r *recorder) Publish(stream string, data any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, published{stream, data})
}

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func newService(st Store, pub Publisher) (*Service, *testutil.FakeClock) {
	clk := testutil.NewFakeClock(t0)
	if m, ok := st.(*memStore); ok && m.now == nil {
		m.now = clk.Now // the store's clock, kept in step with the service's in tests
	}
	return New(Config{Store: st, Publisher: pub, Timeout: 30 * time.Second, Clock: clk}), clk
}

func TestCreateStoresAPendingCommandAndPublishesIt(t *testing.T) {
	t.Parallel()
	st, pub := &memStore{}, &recorder{}
	s, _ := newService(st, pub)
	n := 500
	c, err := s.Create(t.Context(), "drn-0001", SetReportingInterval, Params{IntervalMS: &n}, "")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := uuid.Parse(c.ID); err != nil || u.Version() != 7 {
		t.Fatalf("ID %q: want a UUIDv7", c.ID)
	}
	if c.Status != StatusPending || c.DroneID != "drn-0001" || !c.CreatedAt.Equal(t0) || !c.ExpiresAt.Equal(t0.Add(30*time.Second)) ||
		*c.Params.IntervalMS != 500 {
		t.Fatalf("created %+v", c)
	}
	if len(pub.got) != 1 || pub.got[0].stream != StreamCommands {
		t.Fatalf("published %+v", pub.got)
	}
	if ev := pub.got[0].data.(State); ev.Kind != KindCommand || ev.CommandID != c.ID || ev.Status != StatusPending {
		t.Fatalf("event %+v", ev)
	}
}

// A repeated Idempotency-Key returns the first command and creates nothing;
// the key is per drone.
func TestCreateWithARepeatedKeyReturnsTheFirstCommand(t *testing.T) {
	t.Parallel()
	st, pub := &memStore{}, &recorder{}
	s, clk := newService(st, pub)
	first, err := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "k1")
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(100 * time.Millisecond)
	again, err := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "k1")
	if err != nil || again.ID != first.ID || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("repeat = %+v, %v; want the first %s", again, err, first.ID)
	}
	other, _ := s.Create(t.Context(), "drn-0002", ReturnToBase, Params{}, "k1")
	if other.ID == first.ID {
		t.Fatal("a key is per drone")
	}
	noKey1, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	noKey2, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	if noKey1.ID == noKey2.ID {
		t.Fatal("two commands without a key are two commands")
	}
	// The repeat is published again, as it stands: its first answer may
	// have been lost before anyone heard of it.
	if len(st.cmds) != 4 || len(pub.got) != 5 || pub.got[1].data.(State).CommandID != first.ID {
		t.Fatalf("stored %d, published %d; want 4 and 5, the repeat second", len(st.cmds), len(pub.got))
	}
	// Only the commands created count (commands_total{state="pending"}).
	if n := s.Stats().Moved[StatusPending]; n != 4 {
		t.Fatalf("created = %d, want 4", n)
	}
}

func TestCreateFailsWithTheStore(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	s, _ := newService(&memStore{err: ErrDroneNotStored}, pub)
	if _, err := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, ""); !errors.Is(err, ErrDroneNotStored) {
		t.Fatalf("err = %v", err)
	}
	if len(pub.got) != 0 {
		t.Fatal("published a command that was not stored")
	}
}

func TestGetAndRecentReadTheStore(t *testing.T) {
	t.Parallel()
	s, clk := newService(&memStore{}, nil) // no publisher: nothing to send to
	var ids []string
	for range 3 {
		c, err := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
		clk.Advance(time.Millisecond)
	}
	if c, ok, err := s.Get(t.Context(), ids[1]); err != nil || !ok || c.ID != ids[1] {
		t.Fatalf("Get = %+v, %v, %v", c, ok, err)
	}
	if _, ok, _ := s.Get(t.Context(), uuid.NewString()); ok {
		t.Fatal("found a command never made")
	}
	recent, err := s.Recent(t.Context(), "drn-0001", 2)
	if err != nil || len(recent) != 2 || recent[0].ID != ids[2] || recent[1].ID != ids[1] {
		t.Fatalf("Recent = %+v, %v", recent, err)
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	t.Parallel()
	s := New(Config{})
	if s.cfg.Timeout != DefaultTimeout || s.cfg.Clock != clock.Real() || s.cfg.PollWait != DefaultPollWait ||
		s.cfg.MaxPollWait != DefaultMaxPollWait || s.cfg.QueryTimeout != DefaultQueryTimeout {
		t.Fatalf("defaults %+v", s.cfg)
	}
}
