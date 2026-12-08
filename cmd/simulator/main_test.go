package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"drone-telemetry/internal/testutil"
)

func TestMain(m *testing.M) {
	testutil.RunAsHelperProcess(main)
	os.Exit(m.Run())
}

func TestRunLogsReadyAndReturnsWhenCancelled(t *testing.T) {
	var buf testutil.SyncBuffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() { done <- run(ctx, logger) }()

	testutil.Eventually(t, time.Second, func() bool { return strings.Contains(buf.String(), `"msg":"ready"`) })
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return after the context was cancelled")
	}
	if !strings.Contains(buf.String(), `"msg":"shutting down"`) {
		t.Errorf("log does not record the shutdown:\n%s", buf.String())
	}
}

func TestMainExitsCleanlyOnSIGTERM(t *testing.T) {
	out := testutil.RunUntilSIGTERM(t, "TestMainExitsCleanlyOnSIGTERM", `"msg":"ready"`, 5*time.Second)
	for _, want := range []string{`"service":"simulator"`, `"msg":"shutting down"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}
