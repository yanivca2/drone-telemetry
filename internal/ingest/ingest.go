// Package ingest serves POST /v1/ingest, where drone agents send batches.
//
// This is version 0: it accepts plain JSON, keeps recent data in memory and
// publishes every item live. Shards, dedup, gzip and storage come later.
package ingest

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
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

// Store keeps the last 500 log lines and each drone's latest frame in memory.
type Store struct {
	mu     sync.Mutex
	logs   [recentLogs]Log
	next   int // index of the next write in logs
	count  int
	frames map[string]Frame
}

// NewStore returns an empty Store.
func NewStore() *Store { return &Store{frames: make(map[string]Frame)} }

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
	// MaxBody is the largest request body accepted, in bytes.
	MaxBody int64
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

func (h *Handler) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}
