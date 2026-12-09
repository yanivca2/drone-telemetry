// Package ingest serves POST /v1/ingest, where drone agents send batches.
//
// This is version 0: it accepts gzipped or plain JSON, keeps recent data in
// memory and publishes every item live. Shards, dedup and storage come later.
package ingest

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"drone-telemetry/internal/contract"
)

// recentLogs is how many log lines the version 0 store keeps.
const recentLogs = 500

// Log is a log line with the drone it came from, as stored and streamed.
type Log struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.LogEntry
}

// Frame is a telemetry frame with the drone it came from, as stored and streamed.
type Frame struct {
	DroneID string `json:"drone_id"`
	BootID  string `json:"boot_id"`
	contract.TelemetryFrame
}

// Publisher receives every accepted item, for live streaming.
type Publisher interface {
	Publish(stream string, data any)
}

// Stream names used with Publisher.
const (
	StreamLogs      = "logs"
	StreamTelemetry = "telemetry"
)

// Store keeps the last 500 log lines, each drone's latest frame and its
// agent's drop counts in memory.
type Store struct {
	mu     sync.Mutex
	logs   [recentLogs]Log
	next   int // index of the next write in logs
	count  int
	frames map[string]Frame
	drops  map[string]*droneDrops
}

// BootDrops is how many logs, per level, a drone's agent dropped during one
// boot: the highest totals its batches reported.
type BootDrops struct {
	BootID string
	Levels map[string]int64
}

// droneDrops are one drone's drop counts: those of its newest boots, newest
// first, and the IDs of the boots seen before them, so a late batch of a
// boot already let go is recognized as old.
type droneDrops struct {
	boots []BootDrops
	seen  []string // newest first; includes the boots above
}

// keptBoots is how many boots' drop counts the Store keeps per drone: the
// current one and the one before, whose late batches may still arrive.
// seenBoots is how many boot IDs it remembers, to tell old from new.
const (
	keptBoots = 2
	seenBoots = 16
)

// NewStore returns an empty Store.
func NewStore() *Store {
	return &Store{frames: make(map[string]Frame), drops: make(map[string]*droneDrops)}
}

// noteDropped records a batch's drop counts. They are the agent's totals
// since it started, so a repeated or late batch must not add to them: per
// (drone, boot) the Store keeps each level's highest value. A boot not seen
// before is the drone's newest and starts again from zero, even before it
// drops anything; a late batch of a boot already let go changes nothing.
func (s *Store) noteDropped(droneID, bootID string, dropped map[string]int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.drops[droneID]
	if d == nil {
		d = &droneDrops{}
		s.drops[droneID] = d
	}
	i := slices.IndexFunc(d.boots, func(b BootDrops) bool { return b.BootID == bootID })
	if i < 0 {
		if slices.Contains(d.seen, bootID) {
			return // an old boot, whose counts are no longer kept
		}
		d.boots = append([]BootDrops{{BootID: bootID, Levels: map[string]int64{}}}, d.boots...)
		d.boots = d.boots[:min(len(d.boots), keptBoots)]
		d.seen = append([]string{bootID}, d.seen...)
		d.seen = d.seen[:min(len(d.seen), seenBoots)]
		i = 0
	}
	for level, n := range dropped {
		d.boots[i].Levels[level] = max(d.boots[i].Levels[level], n)
	}
}

// Dropped returns the drop counts of a drone's newest boot seen.
func (s *Store) Dropped(droneID string) (BootDrops, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.drops[droneID]
	if d == nil {
		return BootDrops{}, false
	}
	return BootDrops{BootID: d.boots[0].BootID, Levels: maps.Clone(d.boots[0].Levels)}, true
}

func (s *Store) addLog(l Log) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs[s.next] = l
	s.next = (s.next + 1) % recentLogs
	s.count = min(s.count+1, recentLogs)
}

func (s *Store) setFrame(f Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames[f.DroneID] = f
}

// RecentLogs returns the stored log lines, oldest first.
func (s *Store) RecentLogs() []Log {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Log, 0, s.count)
	start := (s.next - s.count + recentLogs) % recentLogs
	for i := range s.count {
		out = append(out, s.logs[(start+i)%recentLogs])
	}
	return out
}

// LatestFrame returns the newest frame received from a drone.
func (s *Store) LatestFrame(droneID string) (Frame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.frames[droneID]
	return f, ok
}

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
	Store       *Store
	Publisher   Publisher
	Logger      *slog.Logger
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.ReadTimeout > 0 {
		// Set here rather than as http.Server.ReadTimeout, which would also
		// cut off the long-lived WebSocket connections.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.ReadTimeout))
	}
	// Content codings are case-insensitive; x-gzip is an old name for gzip.
	encoding := r.Header.Get("Content-Encoding")
	gzipped := strings.EqualFold(encoding, "gzip") || strings.EqualFold(encoding, "x-gzip")
	if !gzipped && encoding != "" && !strings.EqualFold(encoding, "identity") {
		http.Error(w, "unsupported Content-Encoding "+encoding+"; send gzip or plain JSON", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "cannot read body", http.StatusBadRequest)
		return
	}
	if gzipped {
		buf := inflateBuffers.Get().(*[]byte) //nolint:forcetypeassert // the pool holds only these
		defer putInflateBuffer(buf)
		var status int
		if *buf, status, err = h.gunzip((*buf)[:0], body); err != nil {
			h.logger().Warn("ingest: gzipped body rejected", "err", err)
			http.Error(w, err.Error(), status)
			return
		}
		body = *buf // DecodeBatch copies what it keeps, so buf can be reused
	}
	batch, err := contract.DecodeBatch(body)
	if err == nil && batch.V != contract.Version {
		err = errors.New("unsupported version")
	}
	if err != nil {
		h.logger().Warn("ingest: batch rejected", "err", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if batch.InvalidItems > 0 {
		h.logger().Warn("ingest: invalid items dropped", "drone_id", batch.DroneID,
			"count", batch.InvalidItems, "errors", errors.Join(batch.ItemErrors...))
	}

	h.Store.noteDropped(batch.DroneID, batch.BootID, batch.Dropped)
	for _, entry := range batch.Logs {
		l := Log{DroneID: batch.DroneID, BootID: batch.BootID, LogEntry: entry}
		h.Store.addLog(l)
		h.Publisher.Publish(StreamLogs, l)
	}
	for _, frame := range batch.Telemetry {
		f := Frame{DroneID: batch.DroneID, BootID: batch.BootID, TelemetryFrame: frame}
		h.Store.setFrame(f)
		h.Publisher.Publish(StreamTelemetry, f)
	}
	h.logger().Debug("ingest: batch accepted", "drone_id", batch.DroneID, "batch_seq", batch.BatchSeq,
		"logs", len(batch.Logs), "telemetry", len(batch.Telemetry))
	w.WriteHeader(http.StatusAccepted)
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
