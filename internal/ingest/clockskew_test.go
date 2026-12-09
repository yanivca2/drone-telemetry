package ingest

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/testutil"
)

func logAt(seq int, ts string) string {
	return fmt.Sprintf(`{"seq":%d,"source":"kernel","level":"INFO","timestamp":%q,"message":"m%d"}`, seq, ts, seq)
}

func frameAt(seq int, ts string) string {
	return fmt.Sprintf(`{"seq":%d,"timestamp":%q,"location":{"lat":1,"lon":2},"battery_pct":50,"signal_dbm":-70,"motor_temp_c":30,"status":"FLYING"}`, seq, ts)
}

// Logs and frames more than CLOCK_SKEW_MAX ahead of the server's clock, or
// older than TELEMETRY_RETENTION, are dropped and counted as clock skew; the
// rest of the batch is accepted. The bounds themselves are kept.
func TestItemsOutsideTheServersClockWindowAreDropped(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	r := &recordingRouter{}
	h := &Handler{MaxBody: 1 << 16, MaxDecompressed: 1 << 16, Router: r, Logger: slog.New(slog.DiscardHandler),
		ClockSkewMax: 5 * time.Minute, MaxAge: 6 * time.Hour, Clock: testutil.NewFakeClock(now)}
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }

	body := batch("drn-0001", []string{
		logAt(0, at(0)),
		logAt(1, at(5*time.Minute)),                    // as far ahead as allowed
		logAt(2, at(5*time.Minute+time.Millisecond)),   // too far ahead
		logAt(3, "1970-01-01T00:00:05Z"),               // a reset clock
		`{"seq":4,"timestamp":"1970-01-01T00:00:05Z"}`, // invalid first: counted as invalid only
	}, []string{
		frameAt(0, at(-6*time.Hour)),                  // the oldest kept
		frameAt(1, at(-6*time.Hour-time.Millisecond)), // older than retention
		frameAt(2, at(0)),
	})
	if rec := post(h, body); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if want := "logs:m0 logs:m1 telemetry:drn-0001/0 telemetry:drn-0001/2"; strings.Join(r.sent, " ") != want {
		t.Fatalf("routed %v, want %s", r.sent, want)
	}
	b := r.last
	if b.ClockAhead.Count != 1 || !b.ClockAhead.Example.Equal(now.Add(5*time.Minute+time.Millisecond)) ||
		b.ClockTooOld.Count != 2 || !b.ClockTooOld.Example.Equal(time.Unix(5, 0)) || b.ClockSkewed() != 3 || b.InvalidItems != 1 {
		t.Fatalf("batch counts: ahead %+v, too old %+v, %d invalid", b.ClockAhead, b.ClockTooOld, b.InvalidItems)
	}
	if st := h.Stats(); st.ClockSkewedItems[SkewFuture] != 1 || st.ClockSkewedItems[SkewTooOld] != 2 || st.InvalidItems != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

// With no bounds set, any timestamp passes.
func TestAnOpenClockWindowTakesAnyTimestamp(t *testing.T) {
	var w timeWindow
	for _, ts := range []time.Time{time.Unix(0, 0), time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if w.ahead(ts) || w.tooOld(ts) {
			t.Errorf("open window refused %v", ts)
		}
	}
	h, _ := newHandler()
	if w := h.window(); !w.from.IsZero() || !w.to.IsZero() {
		t.Fatalf("window with no bounds set = %+v", w)
	}
}
