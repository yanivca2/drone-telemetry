package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// recordingTB from testutil_test.go captures Fatalf; this one also captures Errorf.
type goldenTB struct {
	recordingTB
	errored bool
}

func (g *goldenTB) Errorf(string, ...any) { g.errored = true }

func TestGolden(t *testing.T) {
	t.Chdir(t.TempDir())

	// Missing file: fails and says how to create it.
	tb := &goldenTB{}
	Golden(tb, "sample", []byte("hello\n"))
	if !tb.failed {
		t.Fatal("missing golden file did not fail")
	}

	// -update writes the file, after which the same output matches.
	*update = true
	Golden(t, "sample", []byte("hello\n"))
	*update = false
	if b, err := os.ReadFile(filepath.Join("testdata", "sample.golden")); err != nil || string(b) != "hello\n" {
		t.Fatalf("golden file = %q, %v", b, err)
	}
	Golden(t, "sample", []byte("hello\n"))

	// Different output is reported.
	tb = &goldenTB{}
	Golden(tb, "sample", []byte("goodbye\n"))
	if !tb.errored {
		t.Fatal("changed output was not reported")
	}
}
