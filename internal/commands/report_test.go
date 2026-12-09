package commands

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"drone-telemetry/internal/contract"
)

func report(id, state, detail string) contract.CommandReport {
	return contract.CommandReport{CommandID: id, State: state, Timestamp: contract.NewTimestamp(t0), Detail: detail}
}

// A command's life through reports: receipt moves it to Delivered, the
// result finishes it; each move is published once, with the server's time.
func TestReportsMoveACommand(t *testing.T) {
	t.Parallel()
	st, pub := &memStore{}, &recorder{}
	s, clk := newService(st, pub)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")

	clk.Advance(time.Second)
	if out, err := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandReceived, "")); err != nil || out != Applied {
		t.Fatalf("received = %s, %v", out, err)
	}
	if out, _ := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandReceived, "")); out != Repeat {
		t.Fatalf("received again = %s", out)
	}
	clk.Advance(time.Second)
	if out, err := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandCompleted, "")); err != nil || out != Applied {
		t.Fatalf("completed = %s, %v", out, err)
	}
	got, _, _ := s.Get(t.Context(), c.ID)
	if got.Status != StatusCompleted || !got.DeliveredAt.Equal(t0.Add(time.Second)) || !got.FinishedAt.Equal(t0.Add(2*time.Second)) {
		t.Fatalf("command %+v", got)
	}
	// Repeats by either route change nothing; each publishes the command as
	// it stands, in case the first copy's move went unpublished.
	for _, state := range []string{contract.CommandCompleted, contract.CommandReceived} {
		if out, _ := s.Report(t.Context(), "drn-0001", report(c.ID, state, "")); out != Repeat {
			t.Fatalf("%s after completed = %s", state, out)
		}
	}
	var statuses []Status
	for _, p := range pub.got {
		statuses = append(statuses, p.data.(State).Status)
	}
	want := []Status{StatusPending, StatusDelivered, StatusDelivered, StatusCompleted, StatusCompleted, StatusCompleted}
	if !slices.Equal(statuses, want) {
		t.Fatalf("published %v; want %v", statuses, want)
	}
	if stats := s.Stats(); stats.Moved[StatusDelivered] != 1 || stats.Moved[StatusCompleted] != 1 || stats.Repeats != 3 || stats.LateResults != 0 {
		t.Fatalf("stats %+v", stats)
	}
}

// A result may come without a receipt (it was lost): Pending finishes
// straight away, with the agent's reason.
func TestAResultWithoutAReceipt(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, _ := newService(st, nil)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	if out, err := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandFailed, "already charging")); err != nil || out != Applied {
		t.Fatalf("failed = %s, %v", out, err)
	}
	if got, _, _ := s.Get(t.Context(), c.ID); got.Status != StatusFailed || got.Detail != "already charging" || !got.DeliveredAt.IsZero() {
		t.Fatalf("command %+v", got)
	}
}

// A result after Timed Out changes nothing: the command stays Timed Out,
// and the report is kept as late, counted and published (with the command
// as it stands) once.
func TestALateResultAfterTimedOutChangesNothing(t *testing.T) {
	t.Parallel()
	st, pub := &memStore{}, &recorder{}
	s, clk := newService(st, pub)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	clk.Advance(30 * time.Second)
	if n := s.Sweep(t.Context()); n != 1 {
		t.Fatalf("swept %d; want 1", n)
	}
	published := len(pub.got)

	out, err := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandCompleted, ""))
	if err != nil || out != Late {
		t.Fatalf("completed after timeout = %s, %v", out, err)
	}
	got, _, _ := s.Get(t.Context(), c.ID)
	if got.Status != StatusTimedOut || !got.FinishedAt.Equal(t0.Add(30*time.Second)) || len(pub.got) != published+1 {
		t.Fatalf("command %+v, %d published after the late result", got, len(pub.got)-published)
	}
	if ev := pub.got[published].data.(State); ev.Status != StatusTimedOut || ev.LateResult == nil || ev.LateResult.State != contract.CommandCompleted {
		t.Fatalf("published %+v", ev)
	}
	published++
	var kept contract.CommandReport
	if err := json.Unmarshal([]byte(st.late[c.ID]), &kept); err != nil || kept.State != contract.CommandCompleted {
		t.Fatalf("late_result %q", st.late[c.ID])
	}
	// Copies of it (a retry, the batch route), and a receipt arriving after
	// it, are late too, but kept and counted once: the result stays kept.
	for _, state := range []string{contract.CommandCompleted, contract.CommandReceived} {
		if out, _ := s.Report(t.Context(), "drn-0001", report(c.ID, state, "")); out != Late {
			t.Fatalf("%s after timeout = %s", state, out)
		}
	}
	if st.lateState[c.ID] != contract.CommandCompleted {
		t.Fatalf("late_result is now %s", st.lateState[c.ID])
	}
	if stats := s.Stats(); stats.LateResults != 1 || stats.Moved[StatusTimedOut] != 1 || len(pub.got) != published {
		t.Fatalf("stats %+v, %d published", stats, len(pub.got)-published)
	}
	// A failure after that is another late result, and replaces it.
	if out, _ := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandFailed, "expired")); out != Late ||
		st.lateState[c.ID] != contract.CommandFailed || s.Stats().LateResults != 2 {
		t.Fatalf("failed after the late completed = %s, kept %s", out, st.lateState[c.ID])
	}
	// Published with its reason.
	if ev := pub.got[len(pub.got)-1].data.(State); ev.LateResult == nil || ev.LateResult.State != contract.CommandFailed || ev.LateResult.Detail != "expired" {
		t.Fatalf("published %+v", ev.LateResult)
	}
}

func TestReportRefusals(t *testing.T) {
	t.Parallel()
	s, _ := newService(&memStore{}, nil)
	c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	if _, err := s.Report(t.Context(), "drn-0001", report(c.ID, "timed_out", "")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown state: %v", err)
	}
	if _, err := s.Report(t.Context(), "drn-0001", report(uuid.NewString(), contract.CommandReceived, "")); !errors.Is(err, ErrUnknownCommand) {
		t.Fatalf("unknown command: %v", err)
	}
	// Another drone's command is not this drone's to report on.
	if _, err := s.Report(t.Context(), "drn-0002", report(c.ID, contract.CommandCompleted, "")); !errors.Is(err, ErrUnknownCommand) {
		t.Fatalf("another drone's command: %v", err)
	}
	if got, _, _ := s.Get(t.Context(), c.ID); got.Status != StatusPending {
		t.Fatalf("status %s after refused reports", got.Status)
	}
}

func TestReportFailsWithTheStore(t *testing.T) {
	t.Parallel()
	boom := errors.New("conn refused")
	for name, set := range map[string]func(*memStore){
		"move":   func(m *memStore) { m.moveErr = boom },
		"get":    func(m *memStore) { m.err = boom },
		"record": func(m *memStore) { m.lateErr = boom },
	} {
		st := &memStore{}
		s, clk := newService(st, nil)
		c, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
		clk.Advance(time.Minute)
		s.Sweep(t.Context()) // timed out: a result is late
		set(st)
		if _, err := s.Report(t.Context(), "drn-0001", report(c.ID, contract.CommandCompleted, "")); !errors.Is(err, boom) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The sweeper times out open commands once their deadline has come, each
// published once, and stops with its context.
func TestSweeper(t *testing.T) {
	t.Parallel()
	st, pub := &memStore{}, &recorder{}
	s, clk := newService(st, pub)
	first, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	clk.Advance(10 * time.Second)
	second, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	_, _ = s.Report(t.Context(), "drn-0001", report(second.ID, contract.CommandReceived, ""))
	done, _ := s.Create(t.Context(), "drn-0002", ReturnToBase, Params{}, "")
	_, _ = s.Report(t.Context(), "drn-0002", report(done.ID, contract.CommandCompleted, ""))

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { s.RunSweeper(ctx); close(stopped) }()
	clk.WaitForWaiters(t, 1, 5*time.Second)

	status := func(id string) Status { c, _, _ := s.Get(t.Context(), id); return c.Status }
	clk.Advance(19 * time.Second) // t0+29s: nothing due
	clk.Advance(time.Second)      // t0+30s: the first is due
	eventually(t, func() bool { return status(first.ID) == StatusTimedOut })
	if status(second.ID) != StatusDelivered {
		t.Fatal("timed out a command before its deadline")
	}
	clk.Advance(10 * time.Second) // t0+40s: the second (Delivered) is due
	eventually(t, func() bool { return status(second.ID) == StatusTimedOut })
	if status(done.ID) != StatusCompleted {
		t.Fatal("a final command changed")
	}
	timedOut := func() int {
		n := 0
		for _, p := range pub.snapshot() {
			if p.data.(State).Status == StatusTimedOut {
				n++
			}
		}
		return n
	}
	eventually(t, func() bool { return timedOut() == 2 })
	cancel()
	<-stopped
	if timedOut() != 2 {
		t.Fatalf("published %d timeouts; want 2", timedOut())
	}
}

func TestAFailedSweepIsRetried(t *testing.T) {
	t.Parallel()
	st := &memStore{sweepErr: errors.New("conn refused")}
	s, clk := newService(st, nil)
	clk.Advance(time.Minute)
	if n := s.Sweep(t.Context()); n != 0 {
		t.Fatalf("swept %d", n)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if n := s.Sweep(ctx); n != 0 { // stopping: not worth a warning
		t.Fatalf("swept %d", n)
	}
	st.mu.Lock()
	st.sweepErr = nil
	st.mu.Unlock()
	if n := s.Sweep(t.Context()); n != 0 {
		t.Fatalf("swept %d with nothing open", n)
	}
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in 5 s")
		}
		time.Sleep(time.Millisecond)
	}
}

// The deadline decides, not the sweeper: a report just before expires_at
// moves the command; one just after does not, though the sweeper has not
// run yet, and is kept as a late result.
func TestReportsAroundTheDeadline(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	s, clk := newService(st, nil)
	before, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	after, _ := s.Create(t.Context(), "drn-0001", ReturnToBase, Params{}, "")
	clk.Advance(30*time.Second - time.Millisecond)
	if out, _ := s.Report(t.Context(), "drn-0001", report(before.ID, contract.CommandCompleted, "")); out != Applied {
		t.Fatalf("just before the deadline = %s", out)
	}
	clk.Advance(time.Millisecond) // exactly expires_at: too late
	if out, _ := s.Report(t.Context(), "drn-0001", report(after.ID, contract.CommandReceived, "")); out != Late {
		t.Fatalf("at the deadline = %s", out)
	}
	clk.Advance(400 * time.Millisecond)
	if out, _ := s.Report(t.Context(), "drn-0001", report(after.ID, contract.CommandCompleted, "")); out != Late {
		t.Fatalf("just after the deadline = %s", out)
	}
	got, _, _ := s.Get(t.Context(), after.ID)
	if got.Status != StatusPending || got.LateResult == nil || got.LateResult.State != contract.CommandCompleted ||
		!got.LateResult.ReceivedAt.Equal(t0.Add(30*time.Second+400*time.Millisecond)) {
		t.Fatalf("command %+v, late %+v; want still Pending (no sweep yet) with the completion kept", got, got.LateResult)
	}
	if n := s.Sweep(t.Context()); n != 1 {
		t.Fatalf("swept %d", n)
	}
	if got, _, _ := s.Get(t.Context(), before.ID); got.Status != StatusCompleted {
		t.Fatalf("before: %s", got.Status)
	}
	if stats := s.Stats(); stats.LateResults != 2 || stats.Moved[StatusCompleted] != 1 {
		t.Fatalf("stats %+v", stats)
	}
}
