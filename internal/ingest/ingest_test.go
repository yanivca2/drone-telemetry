package ingest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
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
	return &Handler{MaxBody: 4096, MaxDecompressed: 1 << 16, Router: &LiveRouter{Store: NewStore(), Publisher: p},
		Logger: slog.New(slog.DiscardHandler)}, p
}

// storeOf returns the Store of a handler made by newHandler.
func storeOf(h *Handler) *Store { return h.Router.(*LiveRouter).Store } //nolint:forcetypeassert // test

// uuid turns a short label into a UUID, so tests can name boots.
func uuid(label string) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012s", hex.EncodeToString([]byte(label)))
}

var testBoot = uuid("b")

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
	return fmt.Sprintf(`{"v":1,"drone_id":%q,"boot_id":%q,"batch_seq":0,"logs":[%s],"telemetry":[%s]}`,
		drone, testBoot, strings.Join(logs, ","), strings.Join(frames, ","))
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
	logs := storeOf(h).RecentLogs()
	if len(logs) != 2 || logs[0].Message != "a" || logs[1].DroneID != "drn-0001" || logs[1].BootID != testBoot {
		t.Fatalf("stored logs = %+v", logs)
	}
	if f, ok := storeOf(h).LatestFrame("drn-0001"); !ok || f.Seq != 1 {
		t.Fatalf("latest frame = %+v, %v", f, ok)
	}
	if _, ok := storeOf(h).LatestFrame("drn-9999"); ok {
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
		{"unsupported version", `{"v":2,"drone_id":"d","boot_id":"` + testBoot + `","batch_seq":0}`, http.StatusBadRequest},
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

func gzipped(t *testing.T, body string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func postEncoded(h http.Handler, encoding, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/ingest", strings.NewReader(body))
	req.Header.Set("Content-Encoding", encoding)
	h.ServeHTTP(rec, req)
	return rec
}

func TestGzippedBatchesAreAccepted(t *testing.T) {
	h, p := newHandler()
	for i := range 3 { // the later ones reuse a pooled reader
		body := gzipped(t, batch("drn-0001", []string{logJSON(i, fmt.Sprint("gz", i))}, nil))
		if rec := postEncoded(h, "gzip", body); rec.Code != http.StatusAccepted {
			t.Fatalf("batch %d: status %d: %s", i, rec.Code, rec.Body)
		}
	}
	if rec := postEncoded(h, "identity", batch("drn-0001", []string{logJSON(3, "plain")}, nil)); rec.Code != http.StatusAccepted {
		t.Fatalf("identity: status %d", rec.Code)
	}
	for _, encoding := range []string{"GZIP", "x-gzip"} { // codings are case-insensitive
		if rec := postEncoded(h, encoding, gzipped(t, batch("drn-0001", []string{logJSON(4, encoding)}, nil))); rec.Code != http.StatusAccepted {
			t.Fatalf("%s: status %d", encoding, rec.Code)
		}
	}
	if want := "logs:gz0 logs:gz1 logs:gz2 logs:plain logs:GZIP logs:x-gzip"; strings.Join(p.sent, " ") != want {
		t.Fatalf("published %v, want %s", p.sent, want)
	}
}

func TestBadGzipRequestsAreRejected(t *testing.T) {
	h, p := newHandler()
	whole := gzipped(t, batch("drn-0001", []string{logJSON(0, "x")}, nil))
	// More than MaxDecompressed (64 KB) of JSON, though small when gzipped.
	inflated := gzipped(t, batch("d", []string{logJSON(0, strings.Repeat("x", 1<<17))}, nil))
	tests := []struct {
		name, encoding, body string
		want                 int
	}{
		{"not gzip", "gzip", "plain text", http.StatusBadRequest},
		{"not gzip, pooled reader", "gzip", "plain text", http.StatusBadRequest},
		{"truncated", "gzip", whole[:len(whole)-6], http.StatusBadRequest},
		{"decompresses too large", "gzip", inflated, http.StatusRequestEntityTooLarge},
		{"unknown encoding", "br", "x", http.StatusUnsupportedMediaType},
	}
	// Leave a reader in the pool, so the second case resets a pooled one.
	if rec := postEncoded(h, "gzip", whole); rec.Code != http.StatusAccepted {
		t.Fatalf("valid gzip: %d", rec.Code)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rec := postEncoded(h, tt.encoding, tt.body); rec.Code != tt.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
	if len(p.sent) != 1 {
		t.Fatalf("published %v; only the valid batch should be", p.sent)
	}
}

// A gzip bomb (256 MB of zeros in a few hundred KB) is rejected once 16 MB
// are decompressed, and handling it allocates a bounded amount of memory.
func TestGzipBombIsRejectedWithoutMemoryGrowth(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 256 MB bomb")
	}
	const limit = 16 << 20
	// A gzip stream may hold several members, read back to back: 16 copies of
	// one member of 16 MB of zeros make 256 MB.
	member := gzipped(t, string(make([]byte, 16<<20)))
	var buf bytes.Buffer
	for range 16 {
		buf.WriteString(member)
	}
	h := &Handler{MaxBody: 1 << 20, MaxDecompressed: limit, Router: &LiveRouter{Store: NewStore(), Publisher: &recordingPublisher{}}, Logger: slog.New(slog.DiscardHandler)}
	if buf.Len() > int(h.MaxBody) {
		t.Fatalf("bomb is %d bytes; it must pass the compressed limit to test decompression", buf.Len())
	}
	bomb := buf.String()

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	rec := postEncoded(h, "gzip", bomb)
	runtime.ReadMemStats(&after)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
	// Reading up to the 16 MB limit allocates about twice that as the buffer
	// grows; decompressing the whole bomb would take 256 MB.
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 3*limit {
		t.Fatalf("allocated %d MB handling the bomb; want at most %d MB", allocated>>20, 3*limit>>20)
	}
}

// A gzipped body of exactly MaxDecompressed bytes is accepted; one byte more is not.
func TestDecompressedLimitIsInclusive(t *testing.T) {
	h, _ := newHandler()
	h.MaxBody = 1 << 20
	sized := func(n int) string {
		base := batch("d", []string{logJSON(0, "")}, nil)
		return batch("d", []string{logJSON(0, strings.Repeat("x", n-len(base)))}, nil)
	}
	if body := sized(int(h.MaxDecompressed)); len(body) != int(h.MaxDecompressed) {
		t.Fatalf("built %d bytes", len(body))
	}
	if rec := postEncoded(h, "gzip", gzipped(t, sized(int(h.MaxDecompressed)))); rec.Code != http.StatusAccepted {
		t.Fatalf("at the limit: status %d: %s", rec.Code, rec.Body)
	}
	if rec := postEncoded(h, "gzip", gzipped(t, sized(int(h.MaxDecompressed)+1))); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("one byte over: status %d", rec.Code)
	}
}

// Only buffers of a normal size go back to the pool, so a bomb's 16 MB buffer
// is not kept for good.
func TestLargeInflateBuffersAreNotPooled(t *testing.T) {
	small, large := make([]byte, 0, maxPooledInflateBuffer), make([]byte, 0, maxPooledInflateBuffer+1)
	if !putInflateBuffer(&small) || putInflateBuffer(&large) {
		t.Fatal("pooling should keep buffers up to the threshold only")
	}
}

// droppedBatch is a batch of drn-0001 with the given boot, batch_seq and drop totals.
func droppedBatch(boot string, seq int, dropped string) string {
	return fmt.Sprintf(`{"v":1,"drone_id":"drn-0001","boot_id":%q,"batch_seq":%d,"dropped":%s,"logs":[%s]}`,
		uuid(boot), seq, dropped, logJSON(seq, "x"))
}

func expectDropped(t *testing.T, s *Store, boot string, want map[string]int64) {
	t.Helper()
	got, ok := s.Dropped("drn-0001")
	if !ok || got.BootID != uuid(boot) || !maps.Equal(got.Levels, want) {
		t.Fatalf("dropped = %+v, %v; want boot %s with %v", got, ok, boot, want)
	}
}

// The drop counts are totals: the same batch twice, or an older batch after
// a newer one, changes nothing; each level keeps its highest value.
func TestDropCountsAreTotalsNotSums(t *testing.T) {
	h, _ := newHandler()
	if _, ok := storeOf(h).Dropped("drn-0001"); ok {
		t.Fatal("drop counts before any batch")
	}
	for range 2 { // the same batch twice
		if rec := post(h, droppedBatch("b1", 0, `{"DEBUG":10,"INFO":2}`)); rec.Code != http.StatusAccepted {
			t.Fatalf("status %d", rec.Code)
		}
	}
	expectDropped(t, storeOf(h), "b1", map[string]int64{"DEBUG": 10, "INFO": 2})
	post(h, droppedBatch("b1", 2, `{"DEBUG":25,"INFO":2,"WARN":1}`))
	post(h, droppedBatch("b1", 1, `{"DEBUG":18,"INFO":2}`)) // late: lower totals
	expectDropped(t, storeOf(h), "b1", map[string]int64{"DEBUG": 25, "INFO": 2, "WARN": 1})
}

// A new boot_id starts the counts again from zero; a late batch of the
// previous boot does not touch them.
func TestDropCountsStartAgainAfterAReboot(t *testing.T) {
	h, _ := newHandler()
	post(h, droppedBatch("b1", 0, `{"DEBUG":40}`))
	post(h, `{"v":1,"drone_id":"drn-0001","boot_id":"`+uuid("b2")+`","batch_seq":0}`) // nothing dropped yet
	expectDropped(t, storeOf(h), "b2", map[string]int64{})
	post(h, droppedBatch("b2", 1, `{"DEBUG":3}`))
	expectDropped(t, storeOf(h), "b2", map[string]int64{"DEBUG": 3})
	post(h, droppedBatch("b1", 1, `{"DEBUG":45}`)) // late, from before the reboot
	expectDropped(t, storeOf(h), "b2", map[string]int64{"DEBUG": 3})
	// Only the current and the previous boot are kept; a late batch of a boot
	// let go since is recognized as old and changes nothing.
	post(h, droppedBatch("b3", 0, `{"INFO":1}`))
	expectDropped(t, storeOf(h), "b3", map[string]int64{"INFO": 1})
	if n := len(storeOf(h).drops["drn-0001"].boots); n != keptBoots {
		t.Fatalf("%d boots kept, want %d", n, keptBoots)
	}
	post(h, droppedBatch("b1", 2, `{"DEBUG":50}`))
	expectDropped(t, storeOf(h), "b3", map[string]int64{"INFO": 1})
	// Boot IDs are remembered up to a bound.
	for i := range seenBoots + 4 {
		post(h, droppedBatch(fmt.Sprint("n", i), 0, `{}`))
	}
	if n := len(storeOf(h).drops["drn-0001"].seen); n != seenBoots {
		t.Fatalf("%d boot IDs remembered, want %d", n, seenBoots)
	}
}
