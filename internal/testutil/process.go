package testutil

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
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
	ready := false
	for !ready {
		select {
		case line, ok := <-lines:
			if !ok {
				_ = cmd.Wait()
				t.Fatalf("process exited before logging %q:\n%s%s", readyMarker, out.String(), stderr.String())
			}
			out.WriteString(line + "\n")
			ready = strings.Contains(line, readyMarker)
		case <-deadline:
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("process did not log %q within %v:\n%s%s", readyMarker, timeout, out.String(), stderr.String())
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
