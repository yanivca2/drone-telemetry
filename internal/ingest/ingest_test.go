package ingest

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordingPublisher struct {
	mu   sync.Mutex
	sent []string
}

func (p *recordingPublisher) Publish(stream string, data any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch d := data.(type) {
	case Log:
		p.sent = append(p.sent, stream+":"+d.Message)
	case Frame:
		p.sent = append(p.sent, fmt.Sprintf("%s:%s/%d", stream, d.DroneID, d.Seq))
	}
}

func newHandler() (*Handler, *recordingPublisher) {
	p := &recordingPublisher{}
	return &Handler{MaxBody: 4096, Store: NewStore(), Publisher: p, Logger: slog.New(slog.DiscardHandler)}, p
}

func post(h http.Handler, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/ingest", strings.NewReader(body)))
	return rec
}

func logJSON(seq int, msg string) string {
	return fmt.Sprintf(`{"seq":%d,"source":"kernel","level":"INFO","timestamp":"2026-12-08T12:00:00Z","message":%q}`, seq, msg)
}

func frameJSON(seq int) string {
	return fmt.Sprintf(`{"seq":%d,"timestamp":"2026-12-08T12:00:00Z","location":{"lat":1,"lon":2},"battery_pct":50,"signal_dbm":-70,"motor_temp_c":30,"status":"FLYING"}`, seq)
}

func batch(drone string, logs, frames []string) string {
	return fmt.Sprintf(`{"v":1,"drone_id":%q,"boot_id":"b","batch_seq":0,"logs":[%s],"telemetry":[%s]}`,
		drone, strings.Join(logs, ","), strings.Join(frames, ","))
}

func TestAcceptedItemsAreStoredAndPublishedInOrder(t *testing.T) {
	h, p := newHandler()
	rec := post(h, batch("drn-0001", []string{logJSON(0, "a"), logJSON(1, "b")}, []string{frameJSON(0), frameJSON(1)}))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if want := "logs:a logs:b telemetry:drn-0001/0 telemetry:drn-0001/1"; strings.Join(p.sent, " ") != want {
		t.Fatalf("published %v, want %s", p.sent, want)
	}
	logs := h.Store.RecentLogs()
	if len(logs) != 2 || logs[0].Message != "a" || logs[1].DroneID != "drn-0001" || logs[1].BootID != "b" {
		t.Fatalf("stored logs = %+v", logs)
	}
	if f, ok := h.Store.LatestFrame("drn-0001"); !ok || f.Seq != 1 {
		t.Fatalf("latest frame = %+v, %v", f, ok)
	}
	if _, ok := h.Store.LatestFrame("drn-9999"); ok {
		t.Fatal("frame for an unknown drone")
	}
}

func TestInvalidItemsAreDroppedAndTheRestAccepted(t *testing.T) {
	h, p := newHandler()
	rec := post(h, batch("drn-0001", []string{`{"message":"no seq"}`, logJSON(1, "ok")}, nil))
	if rec.Code != http.StatusAccepted || len(p.sent) != 1 {
		t.Fatalf("status %d, published %v", rec.Code, p.sent)
	}
}

func TestRejectedRequests(t *testing.T) {
	h, _ := newHandler()
	tests := []struct {
		name string
		body string
		want int
	}{
		{"bad envelope", `{"v":1}`, http.StatusBadRequest},
		{"unsupported version", `{"v":2,"drone_id":"d","boot_id":"b","batch_seq":0}`, http.StatusBadRequest},
		{"too large", batch("d", []string{logJSON(0, strings.Repeat("x", 5000))}, nil), http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rec := post(h, tt.body); rec.Code != tt.want {
				t.Fatalf("status %d, want %d", rec.Code, tt.want)
			}
		})
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/ingest", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET = %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, fmt.Errorf("connection reset") }

func TestUnreadableBodyIsABadRequest(t *testing.T) {
	h, _ := newHandler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/ingest", failingBody{}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestStoreKeepsTheLast500Logs(t *testing.T) {
	s := NewStore()
	for i := range recentLogs + 20 {
		s.addLog(Log{DroneID: fmt.Sprint(i)})
	}
	logs := s.RecentLogs()
	if len(logs) != recentLogs || logs[0].DroneID != "20" || logs[recentLogs-1].DroneID != fmt.Sprint(recentLogs+19) {
		t.Fatalf("kept %d logs from %s to %s", len(logs), logs[0].DroneID, logs[len(logs)-1].DroneID)
	}
}

func TestHandlerFallsBackToTheDefaultLogger(t *testing.T) {
	h := &Handler{}
	if h.logger() == nil {
		t.Fatal("nil logger")
	}
}

// A client that sends its body too slowly gets a 400 once the read deadline passes.
func TestSlowBodyIsCutOff(t *testing.T) {
	h, _ := newHandler()
	h.ReadTimeout = 100 * time.Millisecond
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err = fmt.Fprint(conn, "POST /v1/ingest HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n{\"v\":1"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || time.Since(start) > 3*time.Second {
		t.Fatalf("status %d after %v; want 400 soon after the 100ms deadline", resp.StatusCode, time.Since(start))
	}
}
