// Package kerneltest builds and runs the C mock kernel generator
// (kernel/mockgen) for Go tests.
package kerneltest

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/internal/testutil"
)

// KernelDir is the absolute path of the repository's kernel directory.
func KernelDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "kernel")
}

// BuildMockgen compiles the generator from kernel/*.c into a temporary
// directory and returns the binary's path. Without a C compiler the test is
// skipped, except in CI where it fails.
func BuildMockgen(t testing.TB) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no C compiler in CI")
		}
		t.Skip("no C compiler")
	}
	srcs, err := filepath.Glob(filepath.Join(KernelDir(), "*.c"))
	if err != nil || len(srcs) == 0 {
		t.Fatalf("no kernel sources: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "mockgen")
	args := append([]string{"-std=c11", "-Wall", "-Wextra", "-Wpedantic", "-Werror", "-ffp-contract=off", "-O2", "-o", bin}, srcs...)
	out, err := exec.CommandContext(t.Context(), cc, args...).CombinedOutput() //nolint:gosec // G204: our own sources.
	if err != nil {
		t.Fatalf("compile mockgen: %v\n%s", err, out)
	}
	return bin
}

// ShortDir returns a new directory short enough for Unix socket paths on
// macOS (104 bytes), removed when the test ends.
func ShortDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Record is one decoded kernel record, as a comparable value.
type Record struct {
	Timestamp time.Time
	Level     string
	ErrorCode int32
	FlowID    uint32
	Message   string
}

// Generator is a running mockgen connected to a test socket.
type Generator struct {
	Cmd *exec.Cmd
	// Stdin is the generator's control channel.
	Stdin io.WriteCloser
	// Records delivers every decoded record; it is closed when the
	// connection ends.
	Records <-chan Record
	// Stderr collects what the generator wrote to stderr.
	Stderr *testutil.SyncBuffer
	done   chan error
}

// Start runs bin with args and the socket path last, accepts its connection
// and decodes its records. The process is killed when the test ends if it is
// still running.
func Start(t testing.TB, bin string, args ...string) *Generator {
	t.Helper()
	sock := filepath.Join(ShortDir(t), "k.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	cmd := exec.CommandContext(t.Context(), bin, append(args, sock)...) //nolint:gosec // G204: test binary.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	g := &Generator{Cmd: cmd, Stdin: stdin, Stderr: &testutil.SyncBuffer{}, done: make(chan error, 1)}
	cmd.Stderr = g.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { g.done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if err := <-g.done; err != nil {
			t.Logf("mockgen: %v", err) // usually the kill above
		}
	})

	type accepted struct {
		c   net.Conn
		err error
	}
	acc := make(chan accepted, 1)
	go func() {
		c, err := ln.Accept()
		acc <- accepted{c, err}
	}()
	var conn net.Conn
	select {
	case a := <-acc:
		if a.err != nil {
			t.Fatal(a.err)
		}
		conn = a.c
	case <-time.After(5 * time.Second):
		t.Fatalf("mockgen did not connect; stderr: %s", g.Stderr.String())
	}
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop) // unblocks the reader if nobody drains Records
		_ = conn.Close()
	})

	records := make(chan Record, 100000)
	g.Records = records
	go func() {
		defer close(records)
		d := agent.NewDecoder(bufio.NewReader(conn), nil)
		for {
			e, err := d.Next()
			if err != nil {
				return
			}
			r := Record{e.Timestamp, e.Level, e.ErrorCode, e.FlowID, string(e.Message())}
			e.Release()
			select {
			case records <- r:
			case <-stop:
				return
			}
		}
	}()
	return g
}

// Send writes control characters to the generator's stdin.
func (g *Generator) Send(t testing.TB, s string) {
	t.Helper()
	if _, err := io.WriteString(g.Stdin, s); err != nil {
		t.Fatal(err)
	}
}

// Wait waits up to d for the process to exit and returns its exit code.
func (g *Generator) Wait(t testing.TB, d time.Duration) int {
	t.Helper()
	select {
	case err := <-g.done:
		g.done <- err // keep it for the cleanup
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	case <-time.After(d):
		t.Fatal("mockgen did not exit")
		return -1
	}
}

// Next returns the next record, failing the test after d.
func (g *Generator) Next(t testing.TB, d time.Duration) Record {
	t.Helper()
	select {
	case r, ok := <-g.Records:
		if !ok {
			t.Fatalf("connection closed; stderr: %s", g.Stderr.String())
		}
		return r
	case <-time.After(d):
		t.Fatal("no record in time")
		return Record{}
	}
}
