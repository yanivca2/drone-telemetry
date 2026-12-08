// Package kernel_test runs the built C mock kernel generator (kernel/mockgen)
// end to end: its records, level mix, control channel and seeding.
package kernel_test

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"drone-telemetry/internal/contract"
	"drone-telemetry/internal/testutil"
	"drone-telemetry/internal/testutil/kerneltest"
)

func isErrorLevel(r kerneltest.Record) bool {
	return r.Level == contract.LevelError || r.Level == contract.LevelCritical
}

// countFor counts the records that arrive within d.
func countFor(g *kerneltest.Generator, d time.Duration) int {
	n := 0
	deadline := time.After(d)
	for {
		select {
		case _, ok := <-g.Records:
			if !ok {
				return n
			}
			n++
		case <-deadline:
			return n
		}
	}
}

func TestMockgen(t *testing.T) {
	bin := kerneltest.BuildMockgen(t)

	t.Run("writes valid records with the level mix", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "500", "--seed", "1")
		levels := map[string]int{}
		var last time.Time
		for range 300 {
			r := g.Next(t, 5*time.Second)
			levels[r.Level]++
			if r.Message == "" || strings.ContainsRune(r.Message, '�') {
				t.Fatalf("bad message %q", r.Message)
			}
			if r.FlowID == 0 {
				t.Fatal("flow_id 0")
			}
			if r.Timestamp.Before(last) || time.Since(r.Timestamp) > time.Minute {
				t.Fatalf("timestamp %v after %v", r.Timestamp, last)
			}
			last = r.Timestamp
		}
		if levels[contract.LevelUnknown] != 0 {
			t.Fatalf("unknown levels: %v", levels)
		}
		if levels[contract.LevelDebug]+levels[contract.LevelInfo] < 200 {
			t.Fatalf("want mostly DEBUG and INFO, got %v", levels)
		}
	})

	t.Run("e starts an ERROR and CRITICAL burst in one flow", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "20", "--seed", "2")
		g.Next(t, 5*time.Second)
		g.Send(t, "e\n")

		// Records written before the command may still be in flight: wait
		// for the first error, then expect a run of them.
		deadline := time.Now().Add(5 * time.Second)
		r := g.Next(t, 5*time.Second)
		for !isErrorLevel(r) {
			if time.Now().After(deadline) {
				t.Fatal("no ERROR/CRITICAL after e")
			}
			r = g.Next(t, 5*time.Second)
		}
		flow := r.FlowID
		for range 20 {
			r = g.Next(t, 5*time.Second)
			if !isErrorLevel(r) || r.ErrorCode <= 0 || r.FlowID != flow {
				t.Fatalf("burst record %+v, want ERROR/CRITICAL with an error code in flow %d", r, flow)
			}
		}
	})

	t.Run("n ends an error episode at once", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "50", "--seed", "3")
		g.Send(t, "e")
		for !isErrorLevel(g.Next(t, 5*time.Second)) { //nolint:revive // drain until the episode shows
		}
		g.Send(t, "n")
		// The episode would last 5 s; after n, DEBUG and INFO return well before that.
		deadline := time.Now().Add(2 * time.Second)
		for {
			r := g.Next(t, 2*time.Second)
			if r.Level == contract.LevelDebug || r.Level == contract.LevelInfo {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("still in the episode after n")
			}
		}
	})

	t.Run("s multiplies the rate", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "20", "--seed", "4")
		g.Next(t, 5*time.Second)
		normal := countFor(g, time.Second) // about 20
		g.Send(t, "s")
		storm := countFor(g, time.Second) // about 1,000
		if storm < 10*max(normal, 1) {
			t.Fatalf("storm wrote %d records in 1 s, normal %d", storm, normal)
		}
	})

	t.Run("q quits with status 0", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--seed", "5")
		g.Send(t, "x q")
		if code := g.Wait(t, 5*time.Second); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if !strings.Contains(g.Stderr.String(), "unknown control command 0x78") {
			t.Fatalf("stderr %q", g.Stderr.String())
		}
	})

	t.Run("q stops a storm at the highest rate", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "1000", "--seed", "8")
		g.Send(t, "s")
		time.Sleep(200 * time.Millisecond) // the writer is now as busy as it gets
		g.Send(t, "q")
		if code := g.Wait(t, 3*time.Second); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})

	t.Run("closed stdin keeps it running until SIGTERM", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "100", "--seed", "6")
		if err := g.Stdin.Close(); err != nil {
			t.Fatal(err)
		}
		if n := countFor(g, 500*time.Millisecond); n < 10 {
			t.Fatalf("only %d records after stdin closed", n)
		}
		if err := g.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if code := g.Wait(t, 5*time.Second); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})

	t.Run("serves the next agent after one disconnects", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--rate", "200", "--seed", "9")
		g.Next(t, 5*time.Second)
		g.Disconnect()
		g.Connect(t)
		g.Next(t, 5*time.Second)
		if !g.Running() {
			t.Fatal("mockgen exited when its agent disconnected")
		}
	})

	t.Run("removes its socket on exit", func(t *testing.T) {
		t.Parallel()
		g := kerneltest.Start(t, bin, "--seed", "10")
		if err := g.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if code := g.Wait(t, 5*time.Second); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if _, err := os.Lstat(g.Socket); !os.IsNotExist(err) {
			t.Fatalf("socket left after exit: %v", err)
		}
	})

	t.Run("replaces a stale socket left by a crash", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(kerneltest.ShortDir(t), "k.sock")
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "unix", path)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false) //nolint:forcetypeassert // a unix listener
		_ = ln.Close()                                 // the socket file stays, as after a SIGKILL

		g := kerneltest.RunAt(t, bin, path, "--seed", "11")
		g.Connect(t)
		g.Next(t, 5*time.Second)
	})

	t.Run("leaves a live socket and other files alone", func(t *testing.T) {
		t.Parallel()
		dir := kerneltest.ShortDir(t)
		live := filepath.Join(dir, "live.sock")
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "unix", live)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		file := filepath.Join(dir, "records.bin")
		if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]string{live: "another process is serving", file: "is not a socket"} {
			out, err := exec.CommandContext(t.Context(), bin, path).CombinedOutput() //nolint:gosec // G204: test binary.
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), want) {
				t.Errorf("mockgen %s: %v %q, want exit 1 saying %q", path, err, out, want)
			}
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
			t.Fatalf("regular file changed: %q, %v", data, err)
		}
		if _, err := os.Lstat(live); err != nil {
			t.Fatalf("live socket removed: %v", err)
		}
	})

	t.Run("exits when its parent dies", func(t *testing.T) {
		t.Parallel()
		sock := filepath.Join(kerneltest.ShortDir(t), "k.sock")
		// A shell starts the generator in the background and exits soon after
		// (but not before the generator has seen its parent).
		out, err := exec.CommandContext(t.Context(), "sh", "-c", `"$0" --seed 12 "$1" </dev/null >/dev/null 2>&1 & echo $!; sleep 0.3`, bin, sock).Output() //nolint:gosec // G204: test binary.
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		if _, err := fmt.Sscan(string(out), &pid); err != nil {
			t.Fatalf("pid %q: %v", out, err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		testutil.Eventually(t, 5*time.Second, func() bool { return syscall.Kill(pid, 0) != nil })
		testutil.Eventually(t, 2*time.Second, func() bool { _, err := os.Lstat(sock); return os.IsNotExist(err) })
	})

	t.Run("exits 1 when it cannot create the socket", func(t *testing.T) {
		t.Parallel()
		cmd := exec.CommandContext(t.Context(), bin, filepath.Join(t.TempDir(), "missing", "k.sock")) //nolint:gosec // G204: test binary.
		var exit *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("mockgen = %v, want exit 1", err)
		}
	})

	t.Run("the same seed gives the same records", func(t *testing.T) {
		t.Parallel()
		a := kerneltest.Start(t, bin, "--rate", "500", "--seed", "7")
		b := kerneltest.Start(t, bin, "--rate", "500", "--seed", "7")
		for i := range 100 {
			ra, rb := a.Next(t, 5*time.Second), b.Next(t, 5*time.Second)
			ra.Timestamp, rb.Timestamp = time.Time{}, time.Time{}
			if ra != rb {
				t.Fatalf("record %d: %+v != %+v", i, ra, rb)
			}
		}
	})
}

// The committed golden files (kernel/testdata) are exactly what the current
// generator writes: `make -C kernel golden` into a temporary directory, twice,
// gives identical bytes, and the same bytes as the committed files.
func TestGoldenFilesAreCurrentAndReproducible(t *testing.T) {
	kerneltest.BuildMockgen(t) // skips without a C compiler
	var runs [2]string
	for i := range runs {
		runs[i] = t.TempDir()
		out, err := exec.CommandContext(t.Context(), "make", "-s", "-C", kerneltest.KernelDir(), "golden", "GOLDEN_OUT="+runs[i]).CombinedOutput() //nolint:gosec // G204: fixed target.
		if err != nil {
			t.Fatalf("make golden: %v\n%s", err, out)
		}
	}
	for _, name := range []string{"records.bin", "records.json"} {
		a, errA := os.ReadFile(filepath.Join(runs[0], name))
		b, errB := os.ReadFile(filepath.Join(runs[1], name))
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			t.Fatalf("two runs with the same seed differ (%s)", name)
		}
		want, err := os.ReadFile(filepath.Join(kerneltest.KernelDir(), "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, want) {
			t.Errorf("kernel/testdata/%s is stale: run `make -C kernel golden` and commit the result", name)
		}
	}
}

func TestGoldenModeErrors(t *testing.T) {
	bin := kerneltest.BuildMockgen(t)
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"--golden", "5", "out.bin"}, 2}, // no --seed
		{[]string{"--golden", "5", "--seed", "1", filepath.Join(t.TempDir(), "missing", "out.bin")}, 1},
	} {
		err := exec.CommandContext(t.Context(), bin, tc.args...).Run() //nolint:gosec // G204: test binary.
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != tc.code {
			t.Errorf("mockgen %v: %v, want exit %d", tc.args, err, tc.code)
		}
	}
}
