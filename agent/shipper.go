package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/contract"
)

// Batch defaults (BATCH_MAX_ITEMS, BATCH_MAX_BYTES, BATCH_MAX_WAIT).
const (
	DefaultBatchMaxItems = 500
	DefaultBatchMaxBytes = 256 << 10
	DefaultBatchMaxWait  = time.Second
)

// Retry defaults (RETRY_BACKOFF_BASE, RETRY_BACKOFF_MAX).
const (
	DefaultRetryBackoffBase = 250 * time.Millisecond
	DefaultRetryBackoffMax  = 30 * time.Second
)

// wireBatch is a batch as sent: contract.Batch with its items already encoded.
type wireBatch struct {
	V        int               `json:"v"`
	DroneID  string            `json:"drone_id"`
	BootID   string            `json:"boot_id"`
	BatchSeq int64             `json:"batch_seq"`
	Firmware string            `json:"firmware_ver"`
	Home     contract.Location `json:"home_location"`
	Dropped  map[string]int64  `json:"dropped,omitempty"`
	// Reports repeats the command reports the server has not confirmed.
	Reports   []contract.CommandReport `json:"command_reports,omitempty"`
	Logs      []json.RawMessage        `json:"logs,omitempty"`
	Telemetry []json.RawMessage        `json:"telemetry,omitempty"`
}

// envelopeSize is the most a batch's JSON can take besides its items and the
// commas between them: the largest batch_seq and drop counts, and both arrays.
func envelopeSize(droneID, bootID string, home contract.Location) int {
	dropped := map[string]int64{}
	for _, level := range []string{
		contract.LevelDebug, contract.LevelInfo, contract.LevelWarn,
		contract.LevelError, contract.LevelCritical, contract.LevelUnknown,
	} {
		dropped[level] = math.MaxInt64
	}
	data, _ := json.Marshal(wireBatch{ //nolint:errchkjson // strings and integers always encode.
		V: contract.Version, DroneID: droneID, BootID: bootID, BatchSeq: math.MaxInt64,
		Firmware: FirmwareVer, Home: home, Dropped: dropped,
	})
	return len(data) + len(`,"logs":[],"telemetry":[]`)
}

// sendLoop ships the buffers in batches, one request at a time, numbering the
// batches in order. A batch goes out once BatchMaxItems items or BatchMaxBytes
// bytes are waiting, or BatchMaxWait after the previous batch, whichever
// comes first; after a quiet spell the first item goes at once. The taken
// items leave their rings once the post is done.
func (a *Agent) sendLoop(ctx context.Context) {
	maxItems, maxWait := a.cfg.BatchMaxItems, a.cfg.BatchMaxWait
	itemBytes := max(1, a.cfg.BatchMaxBytes-envelopeSize(a.cfg.DroneID, a.bootID, a.home))
	// The flush timer is made the first time it is needed, so an idle shipper
	// holds no timer.
	var timer clock.Timer
	var timerC <-chan time.Time // nil while the timer is not armed
	var batchSeq int64
	var lastFlush time.Time
	for {
		n, size := a.bufs.pending()
		// Command reports waiting are worth a batch of their own, once due.
		waiting := n > 0 || a.outbox.waiting()
		now := a.cfg.Clock.Now()
		due := lastFlush.Add(maxWait)
		if waiting && (n >= maxItems || size+n > itemBytes || !now.Before(due)) {
			if timerC != nil {
				timer.Stop()
				timerC = nil
			}
			lastFlush = now
			if !a.flush(ctx, batchSeq, maxItems, itemBytes) {
				return
			}
			batchSeq++
			continue
		}
		if waiting && timerC == nil {
			if timer == nil {
				timer = a.cfg.Clock.NewTimer(due.Sub(now))
			} else {
				timer.Reset(due.Sub(now))
			}
			timerC = timer.C()
		}
		if a.onShipperIdle != nil {
			a.onShipperIdle(n)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.bufs.ready:
		case <-timerC:
			timerC = nil
		}
	}
}

// flush takes the next batch from the buffers and posts it until the server
// takes it, resending the same bytes with the same batch_seq. It returns
// false if ctx ended first.
//
// The server's answer decides what happens (edge design, "Retries"):
//   - 2xx: the items leave their rings.
//   - 400 (a malformed batch) or 413 (too large): drop the batch, count its
//     items as dropped and log a CRITICAL agent event; resending the same
//     bytes would get the same answer, so the drone would be stuck forever.
//   - anything else (408, 429, any 5xx, another 4xx, a network error or a
//     timeout): wait (Retry-After, if given, can lengthen the wait) and
//     resend.
//
// Backoff is exponential with full jitter, from RetryBackoffBase doubling to
// RetryBackoffMax, so a fleet does not retry in lockstep after an outage.
func (a *Agent) flush(ctx context.Context, batchSeq int64, maxItems, itemBytes int) bool {
	// Unconfirmed command reports ride along, in at most half the items'
	// room, so a backlog of them never pushes a batch past its size.
	reports := a.outbox.forBatch(itemBytes / 2)
	reportBytes := 0
	if len(reports) > 0 {
		raw, _ := json.Marshal(reports) //nolint:errchkjson // plain values
		reportBytes = len(raw) + len(`,"command_reports":`)
	}
	t := a.bufs.take(maxItems, max(1, itemBytes-reportBytes))
	body, _ := json.Marshal(wireBatch{ //nolint:errchkjson // the items are JSON from json.Marshal, so this cannot fail.
		V: contract.Version, DroneID: a.cfg.DroneID, BootID: a.bootID, BatchSeq: batchSeq,
		Firmware: FirmwareVer, Home: a.home, Dropped: a.bufs.droppedLogs(), Reports: reports, Logs: t.logs, Telemetry: t.frames,
	})
	body = gzipBody(body)
	items := len(t.logs) + len(t.frames)
	for attempt := 0; ; attempt++ {
		res := a.post(ctx, body)
		switch {
		case ctx.Err() != nil:
			return false
		case res.err == nil && res.status/100 == 2:
			if attempt > 0 {
				a.log.Info("ingest recovered", "batch_seq", batchSeq, "attempts", attempt+1)
			}
			a.logsSent.Add(int64(len(t.logs)))
			a.framesSent.Add(int64(len(t.frames)))
			a.bufs.settle(t, true)
			// The server applied the first reportsApplied reports; the rest
			// ride again in a later batch.
			a.outbox.confirm(reports[:min(max(res.reportsApplied, 0), len(reports))]...)
			return true
		case res.err == nil && (res.status == http.StatusBadRequest || res.status == http.StatusRequestEntityTooLarge):
			a.log.Error("ingest rejected the batch; dropped", "batch_seq", batchSeq, "status", res.status, "items", items)
			a.bufs.settle(t, false)
			a.agentLog(contract.LevelCritical, fmt.Sprintf("batch %d rejected by the server (%d); %d items dropped", batchSeq, res.status, items))
			return true
		}
		// Retry-After raises the wait but never lowers it below the jittered
		// backoff, so "Retry-After: 0" from a proxy cannot make a fleet retry
		// in a tight loop; either way the wait stops at RetryBackoffMax.
		wait := a.backoff(attempt)
		if res.hasRetryAfter {
			wait = min(max(wait, res.retryAfter), a.cfg.RetryBackoffMax)
		}
		level := slog.LevelDebug
		if attempt == 0 {
			level = slog.LevelWarn
		}
		a.log.Log(ctx, level, "ingest failed; retrying", "batch_seq", batchSeq, "attempt", attempt+1, "wait", wait,
			"status", res.status, "err", res.err)
		timer := a.cfg.Clock.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C():
		}
	}
}

// backoff returns the wait before retry number attempt+1: a random duration
// up to RetryBackoffBase × 2^attempt, capped at RetryBackoffMax (full jitter).
func (a *Agent) backoff(attempt int) time.Duration {
	ceiling, base := a.cfg.RetryBackoffMax, a.cfg.RetryBackoffBase
	if attempt < 63 && base <= ceiling>>attempt { // base << attempt fits under the maximum, without overflow
		ceiling = base << attempt
	}
	a.jitterMu.Lock()
	defer a.jitterMu.Unlock()
	return time.Duration(a.cfg.Jitter() * float64(ceiling))
}

// gzipWriters reuses gzip writers, which are costly to create, across batches.
var gzipWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed) //nolint:errcheck // BestSpeed is a valid level.
	return zw
}}

// gzipBody compresses a batch's JSON at BestSpeed.
func gzipBody(body []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(body) / 4)                // JSON logs typically shrink 5–10×
	zw := gzipWriters.Get().(*gzip.Writer) //nolint:forcetypeassert // the pool holds only these
	defer gzipWriters.Put(zw)
	zw.Reset(&buf)
	// Writing to a bytes.Buffer cannot fail, so neither can these.
	_, _ = zw.Write(body)
	_ = zw.Close()
	return buf.Bytes()
}

// postResult is the outcome of one post: an error, or the server's status
// and its Retry-After, if it sent a readable one.
type postResult struct {
	err           error
	status        int
	retryAfter    time.Duration
	hasRetryAfter bool
	// reportsApplied is, for a batch the server took, how many of its
	// command reports it applied (its answer's command_reports_applied).
	reportsApplied int
}

func (r postResult) String() string {
	if r.err != nil {
		return r.err.Error()
	}
	return fmt.Sprintf("server answered %d %s", r.status, http.StatusText(r.status))
}

// post sends a gzipped batch.
func (a *Agent) post(ctx context.Context, body []byte) postResult {
	ctx, cancel := context.WithTimeout(ctx, a.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ingestURL, bytes.NewReader(body))
	if err != nil {
		return postResult{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return postResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	res := postResult{status: resp.StatusCode}
	if resp.StatusCode/100 == 2 {
		// An answer without the count (or unreadable) applied none: the
		// reports stay in the outbox.
		var answer contract.IngestAnswer
		if json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&answer) == nil {
			res.reportsApplied = answer.CommandReportsApplied
		}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	res.retryAfter, res.hasRetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), a.cfg.Clock.Now())
	return res
}

// parseRetryAfter reads a Retry-After header: delay seconds or an HTTP date.
// ok is false when the header is absent or unreadable.
func parseRetryAfter(v string, now time.Time) (d time.Duration, ok bool) {
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil && secs >= 0 {
		return time.Duration(min(secs, math.MaxInt64/int64(time.Second))) * time.Second, true
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(at.Sub(now), 0), true
	}
	return 0, false
}
