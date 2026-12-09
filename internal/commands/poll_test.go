package commands

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type pollResult struct {
	cmds []Command
	err  error
	at   time.Time
}

// startPoll runs a long-poll in the background.
func startPoll(ctx context.Context, s *Service, drone string, wait time.Duration) <-chan pollResult {
	out := make(chan pollResult, 1)
	go func() {
		cmds, err := s.Poll(ctx, drone, wait)
		out <- pollResult{cmds, err, time.Now()}
	}()
	return out
}

// waitUntilWaiting waits until n long-polls are waiting on the drone and
// the store has been asked at least looks times: a poll that has looked
// holds its wake-up channel already, so a command created after that
// reaches it only by waking it.
func waitUntilWaiting(t *testing.T, s *Service, st *memStore, drone string, n, looks int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.Waiting(drone) < n || st.lookCount() < looks {
		if time.Now().After(deadline) {
			t.Fatalf("%d polls waiting on %s; want %d", s.Waiting(drone), drone, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func (m *memStore) lookCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.looks
}

func waitFor(t *testing.T, ch <-chan pollResult) pollResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("the long-poll did not return")
		return pollResult{}
	}
}

func ids(cmds []Command) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, c.ID)
	}
	return out
}

// A poll with commands waiting answers at once: the drone's unexpired
// Pending ones, oldest first.
func TestPollReturnsWaitingCommandsAtOnce(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, clk := newService(st, nil)
	expired, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	clk.Advance(31 * time.Second)
	older, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	clk.Advance(time.Second)
	newer, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	delivered, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	st.cmds[3].Status = StatusDelivered
	_, _ = s.Create(t.Context(), "drn-0002", ReturnToBase, Params{}, "")

	got, err := s.Poll(t.Context(), "drn-0001", 25*time.Second)
	if err != nil || len(got) != 2 || got[0].ID != older.ID || got[1].ID != newer.ID {
		t.Fatalf("poll = %v, %v; want [%s %s] (not expired %s or delivered %s)", ids(got), err, older.ID, newer.ID, expired.ID, delivered.ID)
	}
	// Handing them out changed nothing: the next poll gets them again.
	again, _ := s.Poll(t.Context(), "drn-0001", 25*time.Second)
	if len(again) != 2 || st.cmds[1].Status != StatusPending {
		t.Fatalf("second poll = %v", ids(again))
	}
}

// A waiting poll returns within 100 ms of a new command for its drone, and
// only its drone's command wakes it.
func TestAWaitingPollWakesOnANewCommand(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, _ := newService(st, nil)
	first := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	second := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	waitUntilWaiting(t, s, st, "drn-0001", 2, 2)

	_, _ = s.Create(t.Context(), "drn-0002", ReturnToBase, Params{}, "")
	select {
	case r := <-first:
		t.Fatalf("another drone's command woke the poll: %v", ids(r.cmds))
	case <-time.After(50 * time.Millisecond):
	}

	sent := time.Now()
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	for _, ch := range []<-chan pollResult{first, second} {
		r := waitFor(t, ch)
		if r.err != nil || len(r.cmds) != 1 || r.cmds[0].ID != c.ID {
			t.Fatalf("woken poll = %v, %v", ids(r.cmds), r.err)
		}
		if d := r.at.Sub(sent); d > 100*time.Millisecond {
			t.Fatalf("the poll answered %v after the command; want within 100 ms", d)
		}
	}
}

// A woken poll that finds nothing (the command went to Delivered meanwhile)
// goes back to waiting for the rest of its time.
func TestAWokenPollThatFindsNothingWaitsOn(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, clk := newService(st, nil)
	poll := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	waitUntilWaiting(t, s, st, "drn-0001", 1, 1)
	st.mu.Lock()
	st.cmds = append(st.cmds, Command{ID: "gone", DroneID: "drn-0001", Status: StatusDelivered, ExpiresAt: t0.Add(time.Hour)})
	st.mu.Unlock()
	s.wake("drn-0001")
	waitUntilWaiting(t, s, st, "drn-0001", 1, 2) // woken, looked again
	select {
	case r := <-poll:
		t.Fatalf("returned %v after an empty wake-up", ids(r.cmds))
	case <-time.After(50 * time.Millisecond):
	}
	clk.Advance(25 * time.Second)
	if r := waitFor(t, poll); r.err != nil || len(r.cmds) != 0 {
		t.Fatalf("poll = %v, %v; want none", ids(r.cmds), r.err)
	}
}

func TestPollAnswersNoneAfterTheWait(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, clk := newService(st, nil)
	poll := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	waitUntilWaiting(t, s, st, "drn-0001", 1, 1)
	clk.Advance(24 * time.Second)
	select {
	case <-poll:
		t.Fatal("returned before its wait")
	case <-time.After(20 * time.Millisecond):
	}
	clk.Advance(time.Second)
	if r := waitFor(t, poll); r.err != nil || r.cmds != nil {
		t.Fatalf("poll = %v, %v", ids(r.cmds), r.err)
	}
}

// Stop ends waiting polls at once with no commands, and every poll after it.
func TestStopEndsPolls(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, _ := newService(st, nil)
	poll := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	waitUntilWaiting(t, s, st, "drn-0001", 1, 1)
	s.Stop()
	s.Stop() // twice is fine
	if r := waitFor(t, poll); r.err != nil || len(r.cmds) != 0 {
		t.Fatalf("stopped poll = %v, %v", ids(r.cmds), r.err)
	}
	if r := waitFor(t, startPoll(t.Context(), s, "drn-0001", 25*time.Second)); len(r.cmds) != 0 {
		t.Fatal("a poll after Stop waited or found commands")
	}
}

func TestPollEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, _ := newService(st, nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	poll := startPoll(ctx, s, "drn-0001", 25*time.Second)
	waitUntilWaiting(t, s, st, "drn-0001", 1, 1)
	gone := errors.New("agent hung up")
	cancel(gone)
	if r := waitFor(t, poll); !errors.Is(r.err, gone) {
		t.Fatalf("err = %v", r.err)
	}
}

func TestPollFailsWithTheStore(t *testing.T) {
	t.Parallel()
	s, _ := newService(&memStore{err: errors.New("conn refused")}, nil)
	if _, err := s.Poll(t.Context(), "drn-0001", time.Second); err == nil {
		t.Fatal("no error")
	}
}

// A drone has an entry only while polls wait on it: polls that end take it
// away, and a poll that only looks never adds one.
func TestWaitersLeaveNothingBehind(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, clk := newService(st, nil)
	a := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	b := startPoll(t.Context(), s, "drn-0001", 10*time.Second)
	waitUntilWaiting(t, s, st, "drn-0001", 2, 2)
	clk.Advance(10 * time.Second)
	waitFor(t, b)
	if n := s.Waiting("drn-0001"); n != 1 {
		t.Fatalf("%d waiting after one poll ended; want 1", n)
	}
	clk.Advance(15 * time.Second)
	waitFor(t, a)
	for i := range 100 {
		if _, err := s.Poll(t.Context(), fmt.Sprintf("drn-%04d", i), 0); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	left := len(s.waiters)
	s.mu.Unlock()
	if left != 0 || s.Waiting("drn-0001") != 0 {
		t.Fatalf("%d drones still have entries", left)
	}
}

// slowStore answers Pending only when its context ends.
type slowStore struct{ memStore }

func (s *slowStore) Pending(ctx context.Context, _ string, _ time.Time) ([]Command, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// Each query a poll makes ends after the query timeout, and stopping the
// service cancels one in flight: the poll then answers with none.
func TestPollQueriesAreBounded(t *testing.T) {
	t.Parallel()
	s := New(Config{Store: &slowStore{}, QueryTimeout: 20 * time.Millisecond})
	if _, err := s.Poll(t.Context(), "drn-0001", 25*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v; want the query's deadline", err)
	}
	s = New(Config{Store: &slowStore{}, QueryTimeout: time.Hour})
	poll := startPoll(t.Context(), s, "drn-0001", 25*time.Second)
	for s.Waiting("drn-0001") == 0 {
		time.Sleep(time.Millisecond)
	}
	s.Stop()
	if r := waitFor(t, poll); r.err != nil || len(r.cmds) != 0 {
		t.Fatalf("poll stopped mid-query = %v, %v", ids(r.cmds), r.err)
	}
}
