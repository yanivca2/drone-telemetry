package testutil

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// helperEnv marks a re-executed test binary that should run a command's main instead of its tests.
const helperEnv = "DRONE_TELEMETRY_HELPER_PROCESS"

// RunAsHelperProcess runs mainFn and exits with status 0 when the test binary was
// started by RunUntilSIGTERM or RunHelperProcess; otherwise it returns at once.
// Call it first in TestMain.
func RunAsHelperProcess(mainFn func()) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	// The command parses its own flags: hide the test binary's.
	os.Args = slices.DeleteFunc(os.Args, func(a string) bool { return strings.HasPrefix(a, "-test.") })
	mainFn()
	os.Exit(0)
}

// RunHelperProcess re-executes the current test binary as the command under
// test (see RunAsHelperProcess) with extra environment variables (KEY=value),
// waits for it to exit, and returns its combined output and exit code.
// testName is the test calling it, which the child names in -test.run.
func RunHelperProcess(t *testing.T, testName string, env ...string) (string, int) {
	t.Helper()
	//nolint:gosec // G204: re-runs this test binary, chosen by the test itself.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(append(os.Environ(), helperEnv+"=1"), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	default:
		t.Fatalf("run helper process: %v", err)
		return "", -1
	}
}

// RunUntilSIGTERM re-executes the current test binary as the command under test
// (see RunAsHelperProcess), waits for a stdout line containing readyMarker, sends
// SIGTERM and requires the process to exit with status 0 within timeout.
// testName is the test calling it, so the child runs no other tests. It returns
// the child's stdout and stderr.
func RunUntilSIGTERM(t *testing.T, testName, readyMarker string, timeout time.Duration) string {
	t.Helper()
	return RunUntilSIGTERMAfter(t, testName, readyMarker, timeout, nil)
}

// RunUntilSIGTERMAfter is RunUntilSIGTERM with a step between the ready line
// and the signal: beforeSignal, if not nil, gets the ready line and returns
// when SIGTERM is due, for example once load is running. It runs on another
// goroutine, so it reports failure by returning an error, never through t;
// the process is then killed and the test fails. timeout covers the whole
// run.
func RunUntilSIGTERMAfter(t *testing.T, testName, readyMarker string, timeout time.Duration, beforeSignal func(readyLine string) error) string {
	t.Helper()

	//nolint:gosec // G204: re-runs this test binary, chosen by the test itself.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	var stderr SyncBuffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatalf("start helper process: %v", err)
	}

	var out strings.Builder
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()

	deadline := time.After(timeout)
	readyLine := ""
	for readyLine == "" {
		select {
		case line, ok := <-lines:
			if !ok {
				_ = cmd.Wait()
				t.Fatalf("process exited before logging %q:\n%s%s", readyMarker, out.String(), stderr.String())
			}
			out.WriteString(line + "\n")
			if strings.Contains(line, readyMarker) {
				readyLine = line
			}
		case <-deadline:
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("process did not log %q within %v:\n%s%s", readyMarker, timeout, out.String(), stderr.String())
		}
	}

	if beforeSignal != nil {
		// Keep reading output meanwhile, so the process never blocks on a full pipe.
		stepDone := make(chan error, 1)
		go func() { stepDone <- beforeSignal(readyLine) }()
		for waiting := true; waiting; {
			select {
			case stepErr := <-stepDone:
				if stepErr != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					t.Fatalf("before SIGTERM: %v\n%s%s", stepErr, out.String(), stderr.String())
				}
				waiting = false
			case line, ok := <-lines:
				if !ok {
					stepErr := <-stepDone
					_ = cmd.Wait()
					t.Fatalf("process exited before SIGTERM (step: %v):\n%s%s", stepErr, out.String(), stderr.String())
				}
				out.WriteString(line + "\n")
			case <-deadline:
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("process not signaled within %v:\n%s%s", timeout, out.String(), stderr.String())
			}
		}
	}
	if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	for drained := false; !drained; {
		select {
		case line, ok := <-lines:
			if !ok {
				drained = true
				break
			}
			out.WriteString(line + "\n")
		case <-deadline:
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("process did not exit within %v of SIGTERM:\n%s%s", timeout, out.String(), stderr.String())
		}
	}

	err = cmd.Wait()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		t.Fatalf("process exited with status %d after SIGTERM:\n%s%s", exitErr.ExitCode(), out.String(), stderr.String())
	} else if err != nil {
		t.Fatalf("wait for process: %v", err)
	}
	return out.String() + stderr.String()
}

// Helper is a helper process StartHelper started: the command under test,
// running.
type Helper struct {
	// ReadyLine is the output line that carried the ready marker.
	ReadyLine string
	cmd       *exec.Cmd
	out       SyncBuffer
	done      chan struct{} // closed once the process has exited
}

// StartHelper re-executes the current test binary as the command under test
// (see RunAsHelperProcess), with the test's environment, and returns it once
// it logs a line containing readyMarker, within timeout. Its output keeps
// being read. testName is the test calling it. The test's end kills it.
func StartHelper(t *testing.T, testName, readyMarker string, timeout time.Duration) *Helper {
	t.Helper()
	//nolint:gosec // G204: re-runs this test binary, chosen by the test itself.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	h := &Helper{cmd: cmd, done: make(chan struct{})}
	cmd.Stderr = &h.out
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatalf("start helper process: %v", err)
	}
	ready := make(chan string, 1)
	go func() {
		defer close(h.done)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 16<<20) // log lines can be long
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = h.out.Write([]byte(line + "\n"))
			if strings.Contains(line, readyMarker) {
				select {
				case ready <- line:
				default:
				}
			}
		}
		// Drain what is left after a line too long even for that, so the
		// process never blocks on a full pipe.
		_, _ = io.Copy(io.Discard, stdout)
		_ = cmd.Wait()
	}()
	t.Cleanup(h.Kill)
	select {
	case h.ReadyLine = <-ready:
		return h
	case <-h.done:
		select {
		case h.ReadyLine = <-ready: // it logged ready, then exited
			return h
		default:
		}
		t.Fatalf("process exited before logging %q:\n%s", readyMarker, h.out.String())
	case <-time.After(timeout):
		h.Kill()
		t.Fatalf("process did not log %q within %v:\n%s", readyMarker, timeout, h.out.String())
	}
	return nil
}

// Kill sends SIGKILL, as kill -9 does, and waits for the process to end.
// Killing it again does nothing.
func (h *Helper) Kill() {
	_ = h.cmd.Process.Kill()
	<-h.done
}

// Output returns what the process has written so far.
func (h *Helper) Output() string { return h.out.String() }
