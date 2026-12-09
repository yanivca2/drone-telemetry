package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
)

// fakeReporter answers each report by its command ID: a listed outcome, or
// the error set for it.
type fakeReporter struct {
	mu       sync.Mutex
	got      []string // drone/command/state, in order
	outcome  map[string]commands.Outcome
	err      map[string]error
	deadline bool // every call had a deadline
}

func (f *fakeReporter) Report(ctx context.Context, droneID string, r contract.CommandReport) (commands.Outcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, droneID+"/"+r.CommandID+"/"+r.State)
	_, has := ctx.Deadline()
	f.deadline = (len(f.got) == 1 || f.deadline) && has
	if err := f.err[r.CommandID]; err != nil {
		return "", err
	}
	return f.outcome[r.CommandID], nil
}

const (
	cmdA = "6f1c1f5e-0000-4000-8000-0000000000a1"
	cmdB = "6f1c1f5e-0000-4000-8000-0000000000a2"
	cmdC = "6f1c1f5e-0000-4000-8000-0000000000a3"
)

func reportJSON(id, state string) string {
	return fmt.Sprintf(`{"command_id":%q,"state":%q,"timestamp":"2026-12-08T12:00:00Z"}`, id, state)
}

func batchWithReports(reports ...string) string {
	return fmt.Sprintf(`{"v":1,"drone_id":"drn-0001","boot_id":%q,"batch_seq":0,`+droneFields+`,"command_reports":[%s],"telemetry":[%s]}`,
		testBoot, strings.Join(reports, ","), frameJSON(1))
}

// A batch's command reports are applied, in order, before the batch is
// taken; one on a command the drone does not have is skipped and counted.
func TestBatchReportsAreAppliedBeforeTheBatchIsTaken(t *testing.T) {
	t.Parallel()
	h, router := newHandler()
	rep := &fakeReporter{outcome: map[string]commands.Outcome{cmdA: commands.Applied, cmdB: commands.Repeat},
		err: map[string]error{cmdC: commands.ErrUnknownCommand}}
	h.Reports, h.ReportTimeout = rep, time.Second
	body := batchWithReports(reportJSON(cmdA, "received"), reportJSON(cmdB, "completed"), reportJSON(cmdC, "failed"),
		`{"command_id":"bad","state":"received","timestamp":"2026-12-08T12:00:00Z"}`)
	if rec := post(h, body); rec.Code != http.StatusAccepted || rec.Body.String() != `{"v":1,"command_reports_applied":3}`+"\n" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := "drn-0001/" + cmdA + "/received,drn-0001/" + cmdB + "/completed,drn-0001/" + cmdC + "/failed"
	if got := strings.Join(rep.got, ","); got != want || !rep.deadline {
		t.Fatalf("applied %s (deadline %v); want %s", got, rep.deadline, want)
	}
	if len(router.sent) != 1 {
		t.Fatalf("routed %v", router.sent)
	}
	st := h.Stats().CommandReports
	if st[string(commands.Applied)] != 1 || st[string(commands.Repeat)] != 1 || st[ReportUnknown] != 1 || st[string(commands.Late)] != 0 {
		t.Fatalf("stats %v", st)
	}
}

// If the database fails midway, the batch is still taken, so the drone's
// live state goes on; the answer says how many reports were applied, and
// the agent sends the rest again.
func TestBatchReportsTheDatabaseCannotApplyStayWithTheAgent(t *testing.T) {
	t.Parallel()
	h, router := newHandler()
	h.Reports = &fakeReporter{outcome: map[string]commands.Outcome{cmdA: commands.Applied},
		err: map[string]error{cmdB: errors.New("conn refused")}}
	rec := post(h, batchWithReports(reportJSON(cmdA, "received"), reportJSON(cmdB, "received"), reportJSON(cmdC, "received")))
	if rec.Code != http.StatusAccepted || len(router.sent) != 1 || rec.Body.String() != `{"v":1,"command_reports_applied":1}`+"\n" {
		t.Fatalf("%d %s, routed %v", rec.Code, rec.Body, router.sent)
	}
	if st := h.Stats(); st.CommandReports[string(commands.Applied)] != 1 || st.Batches[ResultAccepted] != 1 {
		t.Fatalf("stats %+v", st)
	}
}

// A batch turned away (a busy shard) applies none of its reports: they come
// back with it, and are applied and counted once.
func TestATurnedAwayBatchAppliesNoReports(t *testing.T) {
	t.Parallel()
	rep := &fakeReporter{}
	h := &Handler{MaxBody: 4096, MaxDecompressed: 1 << 16, Router: busyRouter{}, Reports: rep, Logger: slog.New(slog.DiscardHandler)}
	if rec := post(h, batchWithReports(reportJSON(cmdA, "received"))); rec.Code != http.StatusTooManyRequests || len(rep.got) != 0 {
		t.Fatalf("%d, applied %v", rec.Code, rep.got)
	}
	if st := h.Stats().CommandReports; st[string(commands.Applied)]+st[string(commands.Repeat)] != 0 {
		t.Fatalf("counted %v", st)
	}
}

type busyRouter struct{}

func (busyRouter) Route(*contract.DecodedBatch) error { return ErrBusy }

// Without a Reporter, or without reports, nothing is applied.
func TestBatchReportsWithoutAReporter(t *testing.T) {
	t.Parallel()
	h, router := newHandler()
	if rec := post(h, batchWithReports(reportJSON(cmdA, "received"))); rec.Code != http.StatusAccepted || len(router.sent) != 1 ||
		rec.Body.String() != `{"v":1,"command_reports_applied":0}`+"\n" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rep := &fakeReporter{}
	h.Reports = rep
	if rec := post(h, batch("drn-0001", nil, []string{frameJSON(2)})); rec.Code != http.StatusAccepted || len(rep.got) != 0 {
		t.Fatalf("%d, applied %v", rec.Code, rep.got)
	}
}
