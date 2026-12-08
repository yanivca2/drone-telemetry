package obs

import (
	"bytes"
	"strings"
	"testing"
)

func TestNewLoggerFiltersByLevel(t *testing.T) {
	var buf bytes.Buffer
	l, err := NewLogger(&buf, "svc", "warn")
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hidden")
	l.Warn("shown")
	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, `"service":"svc"`) || !strings.Contains(out, "shown") {
		t.Fatalf("output = %s", out)
	}
}

func TestNewLoggerDefaultsToInfoAndRejectsUnknownLevels(t *testing.T) {
	var buf bytes.Buffer
	l, err := NewLogger(&buf, "svc", "")
	if err != nil {
		t.Fatal(err)
	}
	l.Debug("hidden")
	l.Info("shown")
	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, "shown") {
		t.Fatalf("output = %s", out)
	}
	for _, bad := range []string{"loud", "info+2", "warn-1"} {
		if _, err := NewLogger(&buf, "svc", bad); err == nil {
			t.Fatalf("level %q accepted", bad)
		}
	}
	for _, ok := range []string{"debug", "error"} {
		if _, err := NewLogger(&buf, "svc", ok); err != nil {
			t.Fatalf("level %q rejected: %v", ok, err)
		}
	}
	if _, err := NewLogger(&buf, "svc", "DEBUG"); err != nil {
		t.Fatalf("upper-case level rejected: %v", err)
	}
}
