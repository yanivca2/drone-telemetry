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
	// Socket is the path of the socket the generator serves.
	Socket string
	done   chan error
	conn   net.Conn
}

// Running reports whether the process has not exited yet.
func (g *Generator) Running() bool {
	select {
	case err := <-g.done:
		g.done <- err // keep it for Wait and the cleanup
		return false
	default:
		return true
	}
}

// Disconnect closes the current connection, as an agent going away would.
func (g *Generator) Disconnect() { _ = g.conn.Close() }

// Start runs bin with args and the socket path last, connects to the socket
// it creates, and decodes its records. The process is killed when the test
// ends if it is still running.
func Start(t testing.TB, bin string, args ...string) *Generator {
	t.Helper()
	g := Run(t, bin, args...)
	g.Connect(t)
	return g
}

// Run starts bin with args and a new socket path last, without connecting.
func Run(t testing.TB, bin string, args ...string) *Generator {
	t.Helper()
	return RunAt(t, bin, filepath.Join(ShortDir(t), "k.sock"), args...)
}

// RunAt starts bin with args and the socket path sock last, without connecting.
func RunAt(t testing.TB, bin, sock string, args ...string) *Generator {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, append(args, sock)...) //nolint:gosec // G204: test binary.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	g := &Generator{Cmd: cmd, Stdin: stdin, Socket: sock, Stderr: &testutil.SyncBuffer{}, done: make(chan error, 1)}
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
	return g
}

// Connect connects to the generator's socket, as the agent does, and starts
// decoding its records into Records. The connection is closed when the test
// ends; close it earlier with Disconnect.
func (g *Generator) Connect(t testing.TB) {
	t.Helper()
	var conn net.Conn
	var dialer net.Dialer
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := dialer.DialContext(t.Context(), "unix", g.Socket)
		if err == nil {
			conn = c
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cannot connect to mockgen: %v; stderr: %s", err, g.Stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	g.conn = conn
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
