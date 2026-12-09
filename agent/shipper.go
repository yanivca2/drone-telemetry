package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"drone-telemetry/internal/contract"
)

// Batch defaults (BATCH_MAX_ITEMS, BATCH_MAX_BYTES, BATCH_MAX_WAIT).
const (
	DefaultBatchMaxItems = 500
	DefaultBatchMaxBytes = 256 << 10
	DefaultBatchMaxWait  = time.Second
)

// wireBatch is a batch as sent: contract.Batch with its items already encoded.
type wireBatch struct {
	V         int               `json:"v"`
	DroneID   string            `json:"drone_id"`
	BootID    string            `json:"boot_id"`
	BatchSeq  int64             `json:"batch_seq"`
	Dropped   map[string]int64  `json:"dropped,omitempty"`
	Logs      []json.RawMessage `json:"logs,omitempty"`
	Telemetry []json.RawMessage `json:"telemetry,omitempty"`
}

// envelopeSize is the most a batch's JSON can take besides its items and the
// commas between them: the largest batch_seq and drop counts, and both arrays.
func envelopeSize(droneID, bootID string) int {
	dropped := map[string]int64{}
	for _, level := range []string{
		contract.LevelDebug, contract.LevelInfo, contract.LevelWarn,
		contract.LevelError, contract.LevelCritical, contract.LevelUnknown,
	} {
		dropped[level] = math.MaxInt64
	}
	data, _ := json.Marshal(wireBatch{ //nolint:errchkjson // strings and integers always encode.
		V: contract.Version, DroneID: droneID, BootID: bootID, BatchSeq: math.MaxInt64, Dropped: dropped,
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
	itemBytes := max(1, a.cfg.BatchMaxBytes-envelopeSize(a.cfg.DroneID, a.bootID))
	timer := a.cfg.Clock.NewTimer(maxWait)
	timer.Stop()
	armed := false
	var batchSeq int64
	var lastFlush time.Time
	for {
		n, size := a.bufs.pending()
		now := a.cfg.Clock.Now()
		due := lastFlush.Add(maxWait)
		if n > 0 && (n >= maxItems || size+n > itemBytes || !now.Before(due)) {
			if armed {
				timer.Stop()
				armed = false
			}
			lastFlush = now
			if !a.flush(ctx, batchSeq, maxItems, itemBytes) {
				return
			}
			batchSeq++
			continue
		}
		if n > 0 && !armed {
			timer.Reset(due.Sub(now))
			armed = true
		}
		if a.onShipperIdle != nil {
			a.onShipperIdle(n)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.bufs.ready:
		case <-timer.C():
			armed = false
		}
	}
}

// flush takes the next batch from the buffers and posts it. It returns false
// if ctx ended during the post.
func (a *Agent) flush(ctx context.Context, batchSeq int64, maxItems, itemBytes int) bool {
	logs, frames, commit := a.bufs.take(maxItems, itemBytes)
	body, err := json.Marshal(wireBatch{
		V: contract.Version, DroneID: a.cfg.DroneID, BootID: a.bootID, BatchSeq: batchSeq,
		Dropped: a.bufs.droppedLogs(), Logs: logs, Telemetry: frames,
	})
	if err == nil {
		err = a.post(ctx, gzipBody(body))
	}
	switch {
	case err == nil:
		a.logsSent.Add(int64(len(logs)))
		a.framesSent.Add(int64(len(frames)))
	case ctx.Err() != nil:
		return false
	default:
		a.log.Warn("ingest failed; batch dropped", "batch_seq", batchSeq, "items", len(logs)+len(frames), "err", err)
	}
	commit()
	return true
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

// post sends a gzipped batch.
func (a *Agent) post(ctx context.Context, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, a.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ingestURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("server answered %s", resp.Status)
	}
	return nil
}
