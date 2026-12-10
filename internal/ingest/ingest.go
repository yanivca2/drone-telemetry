// Package ingest serves POST /v1/ingest, where drone agents send batches
// (central server design, "Ingestion API"): it limits and decompresses the
// body, validates the batch and hands it to a Router without waiting.
package ingest

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/shard"
)

// Router takes validated batches. Route must not wait: when the batch's
// queue is full it returns ErrBusy at once.
type Router interface {
	Route(b *contract.DecodedBatch) error
}

// Reporter applies command reports (commands.Service).
type Reporter interface {
	Report(ctx context.Context, droneID string, r contract.CommandReport) (commands.Outcome, error)
}

// ErrBusy is Route's answer when the batch's queue is full; the agent is told
// to come back (429). It is the shards' own error.
var ErrBusy = shard.ErrBusy

// Batch results, as counted by Handler.Stats.
const (
	ResultAccepted    = "accepted"    // 202
	ResultInvalid     = "invalid"     // 400 (unreadable body, bad gzip or invalid envelope) or 415 (unknown encoding)
	ResultTooLarge    = "too_large"   // 413
	ResultBusy        = "busy"        // 429: the shard inbox is full
	ResultUnavailable = "unavailable" // 503: shutting down, or database writes backed up
)

// Stats counts the handler's batches by result, and the items dropped from
// batches otherwise accepted: as invalid, or for a timestamp outside what
// the server takes (clock skew), by reason.
type Stats struct {
	Batches      map[string]int64
	InvalidItems int64
	// InvalidByKind splits InvalidItems by kind: ItemLog, ItemTelemetry,
	// ItemCommandReport or ItemDropCount.
	InvalidByKind    map[string]int64
	ClockSkewedItems map[string]int64 // by SkewFuture or SkewTooOld
	// CommandReports counts the command reports batches carried, by
	// outcome (applied, repeat, late), and "unknown" for those on a
	// command their drone does not have.
	CommandReports map[string]int64
}

// Item kinds, as Stats.InvalidByKind counts them.
const (
	ItemLog           = "log"
	ItemTelemetry     = "telemetry"
	ItemCommandReport = "command_report"
	ItemDropCount     = "drop_count" // an entry of a batch's dropped counts
)

// itemOrder indexes Handler.invalid.
var itemOrder = [...]string{ItemLog, ItemTelemetry, ItemCommandReport, ItemDropCount}

// ReportUnknown counts, in Stats.CommandReports, a report on a command its
// drone does not have.
const ReportUnknown = "unknown"

// Clock skew reasons, as counted by Handler.Stats.
const (
	SkewFuture = "future"  // more than ClockSkewMax ahead of the server's clock
	SkewTooOld = "too_old" // older than MaxAge
)

// Handler serves POST /v1/ingest.
type Handler struct {
	// MaxBody is the largest request body accepted, in bytes, as sent (that
	// is, compressed when gzipped).
	MaxBody int64
	// MaxDecompressed is the largest a gzipped body may decompress to;
	// decompression stops there, so a gzip bomb cannot exhaust memory.
	MaxDecompressed int64
	// ReadTimeout bounds reading the request body, so a client that trickles
	// a body cannot hold the handler open. Zero means no limit.
	ReadTimeout time.Duration
	Router      Router
	// WritesBackedUp reports whether the database writer's buffers are full;
	// while they are, batches get 503. Nil means never.
	WritesBackedUp func() bool
	// ClockSkewMax (CLOCK_SKEW_MAX) and MaxAge (TELEMETRY_RETENTION) bound
	// log and frame timestamps by the server's clock: more than ClockSkewMax
	// ahead of it, or more than MaxAge behind, and the item is dropped and
	// counted. Zero leaves that side unchecked.
	ClockSkewMax time.Duration
	MaxAge       time.Duration
	// Reports applies the command reports a batch carries, with the same
	// guarded updates as their direct posts, before the batch is taken: a
	// 202 tells the agent they are in. ReportTimeout (API_DB_TIMEOUT)
	// bounds that; if the database cannot apply them, the batch gets 503
	// and comes back. Nil leaves reports unapplied.
	Reports       Reporter
	ReportTimeout time.Duration
	Clock         clock.Clock // defaults to the real clock
	Logger        *slog.Logger

	draining   atomic.Bool
	batches    [len(resultOrder)]atomic.Int64 // by result, in resultOrder
	invalid    [len(itemOrder)]atomic.Int64   // by kind, in itemOrder
	skewFuture atomic.Int64
	skewTooOld atomic.Int64
	reports    [len(reportOrder)]atomic.Int64 // by outcome, in reportOrder
}

// reportOrder indexes Handler.reports.
var reportOrder = [...]string{string(commands.Applied), string(commands.Repeat), string(commands.Late), ReportUnknown}

// resultOrder lists the results in the order of their statuses in resultIndex.
var resultOrder = [...]string{ResultAccepted, ResultInvalid, ResultTooLarge, ResultBusy, ResultUnavailable}

func resultIndex(status int) int {
	switch status {
	case http.StatusAccepted:
		return 0
	case http.StatusBadRequest, http.StatusUnsupportedMediaType:
		return 1
	case http.StatusRequestEntityTooLarge:
		return 2
	case http.StatusTooManyRequests:
		return 3
	default: // http.StatusServiceUnavailable
		return 4
	}
}

// Drain makes the handler answer every batch from now on with 503, so agents
// keep their data and resend it to the server that comes next.
func (h *Handler) Drain() { h.draining.Store(true) }

// Stats returns the handler's counts so far.
func (h *Handler) Stats() Stats {
	st := Stats{Batches: make(map[string]int64, len(resultOrder)), InvalidByKind: make(map[string]int64, len(itemOrder)),
		ClockSkewedItems: map[string]int64{SkewFuture: h.skewFuture.Load(), SkewTooOld: h.skewTooOld.Load()}}
	for i, k := range itemOrder {
		st.InvalidByKind[k] = h.invalid[i].Load()
		st.InvalidItems += st.InvalidByKind[k]
	}
	for i, r := range resultOrder {
		st.Batches[r] = h.batches[i].Load()
	}
	st.CommandReports = make(map[string]int64, len(reportOrder))
	for i, o := range reportOrder {
		st.CommandReports[o] = h.reports[i].Load()
	}
	return st
}

// answer refuses a batch with status and msg, and counts it under its
// result. An accepted batch is answered in ServeHTTP.
func (h *Handler) answer(w http.ResponseWriter, status int, msg string) {
	h.batches[resultIndex(status)].Add(1)
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	http.Error(w, msg, status)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.ReadTimeout > 0 {
		// Set here rather than as http.Server.ReadTimeout, which would also
		// cut off the long-lived WebSocket connections. Set before any
		// answer, since net/http drains an unread body after one.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.ReadTimeout))
	}
	// Answers that do not depend on the body come first, so a server under
	// pressure does not read, inflate and decode batches it will turn away.
	if h.draining.Load() {
		h.answer(w, http.StatusServiceUnavailable, "shutting down")
		return
	}
	if h.WritesBackedUp != nil && h.WritesBackedUp() {
		h.answer(w, http.StatusServiceUnavailable, "database writes backed up")
		return
	}
	// Content codings are case-insensitive; x-gzip is an old name for gzip.
	encoding := r.Header.Get("Content-Encoding")
	gzipped := strings.EqualFold(encoding, "gzip") || strings.EqualFold(encoding, "x-gzip")
	if !gzipped && encoding != "" && !strings.EqualFold(encoding, "identity") {
		h.answer(w, http.StatusUnsupportedMediaType, "unsupported Content-Encoding "+encoding+"; send gzip or plain JSON")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			h.answer(w, http.StatusRequestEntityTooLarge, "body too large")
			return
		}
		h.answer(w, http.StatusBadRequest, "cannot read body")
		return
	}
	if gzipped {
		buf := inflateBuffers.Get().(*[]byte) //nolint:forcetypeassert // the pool holds only these
		defer putInflateBuffer(buf)
		var status int
		if *buf, status, err = h.gunzip((*buf)[:0], body); err != nil {
			h.logger().Warn("ingest: gzipped body rejected", "err", err)
			h.answer(w, status, err.Error())
			return
		}
		body = *buf // DecodeBatch copies what it keeps, so buf can be reused
	}
	batch, err := contract.DecodeBatch(body)
	if err == nil {
		err = validateEnvelope(&batch)
	}
	if err != nil {
		h.logger().Warn("ingest: batch rejected", "err", err)
		h.answer(w, http.StatusBadRequest, err.Error())
		return
	}
	validateItems(&batch, h.window())
	if err := h.Router.Route(&batch); errors.Is(err, ErrBusy) {
		h.answer(w, http.StatusTooManyRequests, "busy")
		return
	} else if err != nil {
		// Shards closing during shutdown is expected; anything else is not.
		if !errors.Is(err, shard.ErrClosed) {
			h.logger().Error("ingest: batch not routed", "drone_id", batch.DroneID, "err", err)
		}
		h.answer(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	// Counted once accepted: a batch turned away comes back unchanged.
	if batch.InvalidItems > 0 {
		logs, frames, reports := batch.InvalidLogs, batch.InvalidFrames, batch.InvalidReports
		for i, n := range [...]int{logs, frames, reports, batch.InvalidItems - logs - frames - reports} {
			h.invalid[i].Add(int64(n))
		}
		h.logger().Warn("ingest: invalid items dropped", "drone_id", batch.DroneID,
			"count", batch.InvalidItems, "errors", errors.Join(batch.ItemErrors...))
	}
	// The shard worker reports skew as a CRITICAL log of the drone's, at
	// most hourly, so a stuck clock is not logged per batch here.
	h.skewFuture.Add(int64(batch.ClockAhead.Count))
	h.skewTooOld.Add(int64(batch.ClockTooOld.Count))
	// Command reports after the items are taken: a database that cannot
	// apply them must not hold up the drone's live state (high-level
	// design, "Failure modes"). The answer says how many were applied; the
	// agent sends the rest again.
	applied := h.applyReports(r.Context(), &batch)
	h.logger().Debug("ingest: batch accepted", "drone_id", batch.DroneID, "batch_seq", batch.BatchSeq,
		"logs", len(batch.Logs), "telemetry", len(batch.Telemetry), "command_reports_applied", applied)
	h.batches[resultIndex(http.StatusAccepted)].Add(1)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(contract.IngestAnswer{V: contract.Version, CommandReportsApplied: applied})
}

// applyReports applies the batch's command reports in order and returns how
// many are settled: applied, or skipped because their command is unknown
// (no retry can change that). The first other failure stops it; that report
// and the rest come again in a later batch.
func (h *Handler) applyReports(ctx context.Context, b *contract.DecodedBatch) int {
	if h.Reports == nil || len(b.CommandReports) == 0 {
		return 0
	}
	if h.ReportTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.ReportTimeout)
		defer cancel()
	}
	for i, r := range b.CommandReports {
		outcome, err := h.Reports.Report(ctx, b.DroneID, r)
		switch {
		case errors.Is(err, commands.ErrUnknownCommand), errors.Is(err, commands.ErrInvalid):
			// Validation drops reports the service would call invalid.
			outcome = ReportUnknown
		case err != nil:
			h.logger().Warn("ingest: command reports not applied; the agent sends them again", "drone_id", b.DroneID,
				"applied", i, "left", len(b.CommandReports)-i, "err", err)
			return i
		}
		h.reports[slices.Index(reportOrder[:], string(outcome))].Add(1)
	}
	return len(b.CommandReports)
}

// window is the span of item timestamps taken now.
func (h *Handler) window() timeWindow {
	clk := h.Clock
	if clk == nil {
		clk = clock.Real()
	}
	now := clk.Now()
	var w timeWindow
	if h.ClockSkewMax > 0 {
		w.to = now.Add(h.ClockSkewMax)
	}
	if h.MaxAge > 0 {
		w.from = now.Add(-h.MaxAge)
	}
	return w
}

// gzipReaders and inflateBuffers reuse gzip readers and decompression
// buffers across requests.
var (
	gzipReaders    sync.Pool
	inflateBuffers = sync.Pool{New: func() any { return new([]byte) }}
)

// errDecompressedTooLarge reports a body that decompresses past MaxDecompressed.
var errDecompressedTooLarge = errors.New("body decompresses past the limit")

// minInflateBuffer is the smallest decompression buffer allocated, and
// maxPooledInflateBuffer the largest kept for reuse: far more than a normal
// batch needs, so a gzip bomb's buffer is dropped rather than kept for good.
const (
	minInflateBuffer       = 32 << 10
	maxPooledInflateBuffer = 1 << 20
)

// putInflateBuffer returns buf to the pool unless it grew too large, and
// reports whether it did.
func putInflateBuffer(buf *[]byte) bool {
	if cap(*buf) > maxPooledInflateBuffer {
		return false
	}
	inflateBuffers.Put(buf)
	return true
}

// gunzip decompresses body, appending to out, and returns out. It reads at
// most MaxDecompressed bytes; on failure it returns the status to answer with.
// The buffer doubles as it fills but never beyond the limit, so a body that
// reaches the limit allocates about twice the limit in all.
func (h *Handler) gunzip(out, body []byte) ([]byte, int, error) {
	zr, _ := gzipReaders.Get().(*gzip.Reader)
	var err error
	if zr == nil {
		zr, err = gzip.NewReader(bytes.NewReader(body))
	} else {
		err = zr.Reset(bytes.NewReader(body))
	}
	if err != nil {
		return out, http.StatusBadRequest, fmt.Errorf("invalid gzip: %w", err)
	}
	defer gzipReaders.Put(zr)
	limit := int(h.MaxDecompressed) + 1 // reading one byte more tells a body over the limit
	for len(out) < limit {
		if len(out) == cap(out) {
			next := max(2*cap(out), minInflateBuffer)
			if next > limit/2 { // the doubling after this one would pass the limit: go there now
				next = limit
			}
			grown := make([]byte, len(out), next)
			copy(grown, out)
			out = grown
		}
		n, err := zr.Read(out[len(out):cap(out)])
		out = out[:len(out)+n]
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, http.StatusBadRequest, fmt.Errorf("invalid gzip: %w", err)
		}
	}
	if len(out) >= limit {
		return out, http.StatusRequestEntityTooLarge, errDecompressedTooLarge
	}
	return out, 0, nil
}

func (h *Handler) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}
