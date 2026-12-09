package testutil

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSyncBufferConcurrentWriteAndRead(t *testing.T) {
	var buf SyncBuffer
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 100 {
			_, _ = fmt.Fprintf(&buf, "%d,", i)
		}
	}()
	for range 100 {
		_ = buf.String()
	}
	wg.Wait()
	if got := len(buf.String()); got != 290 {
		t.Fatalf("buffer holds %d bytes, want 290", got)
	}
}

// recordingTB captures Fatalf instead of stopping the test.
type recordingTB struct {
	testing.TB
	failed bool
}

func (r *recordingTB) Helper()               {}
func (r *recordingTB) Fatalf(string, ...any) { r.failed = true }

func TestEventually(t *testing.T) {
	calls := 0
	tb := &recordingTB{}
	Eventually(tb, time.Second, func() bool { calls++; return calls == 3 })
	if tb.failed || calls != 3 {
		t.Fatalf("met condition: failed=%v calls=%d, want false and 3", tb.failed, calls)
	}

	tb = &recordingTB{}
	Eventually(tb, 20*time.Millisecond, func() bool { return false })
	if !tb.failed {
		t.Fatal("Eventually did not fail when the condition never held")
	}
}

func TestRunAsHelperProcessReturnsWithoutEnv(t *testing.T) {
	t.Setenv(helperEnv, "")
	ran := false
	RunAsHelperProcess(func() { ran = true })
	if ran {
		t.Fatal("main ran outside a helper process")
	}
}

func TestReadBodyDecompressesGzip(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("zipped"))
	_ = zw.Close()
	for _, tc := range []struct {
		encoding, body, want string
		fails                bool
	}{
		{"gzip", buf.String(), "zipped", false},
		{"", "plain", "plain", false},
		{"gzip", "not gzip", "", true},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body))
		req.Header.Set("Content-Encoding", tc.encoding)
		got, err := ReadBody(req)
		if (err != nil) != tc.fails || string(got) != tc.want {
			t.Errorf("%q body: %q, %v", tc.encoding, got, err)
		}
	}
}
