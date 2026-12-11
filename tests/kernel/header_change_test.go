package kernel_test

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"drone-telemetry/internal/testutil/kerneltest"
)

// A kernel header with a different layout: fields reordered, other integer
// sizes and a shorter message. The level values stay, because the generator
// indexes its tables by them.
const otherHeader = `#ifndef KERNEL_LOG_H
#define KERNEL_LOG_H
#include <stdint.h>
#define KERNEL_LOG_MESSAGE_LEN 64
enum kernel_log_level {
    KERNEL_LOG_DEBUG = 0, KERNEL_LOG_INFO = 1, KERNEL_LOG_WARN = 2,
    KERNEL_LOG_ERROR = 3, KERNEL_LOG_CRITICAL = 4,
};
struct kernel_log {
    uint32_t flow_id;
    int16_t error_code;
    uint8_t log_level;
    uint64_t timestamp;
    char message[KERNEL_LOG_MESSAGE_LEN];
};
#endif
`

// TestChangedHeaderNeedsNoGoChanges is E2.4's promise: in a copy of the
// repository with a different kernel_log.h, regenerating the golden records
// and running `go generate ./agent/kernelabi` is enough for every agent test
// to pass, with no change to Go code.
func TestChangedHeaderNeedsNoGoChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a copy of the repository")
	}
	kerneltest.BuildMockgen(t) // skips without a C compiler
	root := filepath.Dir(kerneltest.KernelDir())
	dir := t.TempDir()
	for _, p := range []string{"go.mod", "go.sum", "agent", "internal", "kernel"} {
		copyTree(t, filepath.Join(root, p), filepath.Join(dir, p))
	}
	// Cache the layout test's result with the original header first. If
	// Go's build cache stopped noticing header edits (cheader includes the
	// header through a symlink for exactly this), the run after the edit
	// would reuse this pass and a stale layout_gen.go would slip through CI.
	run(t, dir, "go", "test", "./agent/kernelabi/cheader")
	if err := os.WriteFile(filepath.Join(dir, "kernel", "kernel_log.h"), []byte(otherHeader), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := output(t, dir, "go", "test", "./agent/kernelabi/cheader"); err == nil || !strings.Contains(out, "is stale") {
		t.Fatalf("the layout test did not notice the changed header (err %v):\n%s", err, out)
	}
	before, err := os.ReadFile(filepath.Join(dir, "agent", "kernelabi", "layout_gen.go"))
	if err != nil {
		t.Fatal(err)
	}

	run(t, dir, "make", "-s", "-C", "kernel", "golden")
	run(t, dir, "go", "generate", "./agent/kernelabi")

	after, err := os.ReadFile(filepath.Join(dir, "agent", "kernelabi", "layout_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(before, after) || !strings.Contains(string(after), "RecordSize = 80") {
		t.Fatalf("layout_gen.go was not regenerated for the new header:\n%s", after)
	}
	// A timeout shorter than this package's own, so a hanging agent test
	// prints its goroutine dump here instead of taking this test down
	// silently with it.
	run(t, dir, "go", "test", "-count=1", "-timeout=5m", "./agent/...")
}

func run(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	if out, err := output(t, dir, name, args...); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

func output(t *testing.T, dir, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...) //nolint:gosec // G204: fixed commands.
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// copyTree copies src to dst, keeping symlinks as symlinks and skipping build output.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir() && d.Name() == "build":
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(target, 0o750)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			data, err := os.ReadFile(path) //nolint:gosec // G304: our own tree.
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, info.Mode().Perm())
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
