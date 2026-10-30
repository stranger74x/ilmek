package container

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeEngine writes a minimal fake podman/docker CLI that responds to
// `inspect --format {{.State.Pid}}` with a value controlled by an env var,
// so tests can exercise PID/IsRunning without a real container engine.
func writeFakeEngine(t *testing.T, pid string) Engine {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	script := `#!/bin/sh
if [ "$1" = "inspect" ] && [ "$2" = "--format" ]; then
	case "$3" in
	*State.Pid*) echo "$FAKE_PID" ;;
	esac
	exit 0
fi
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Setenv("FAKE_PID", pid)
	t.Cleanup(func() { os.Unsetenv("FAKE_PID") })
	return New(bin)
}

func TestPIDParsesRunningContainer(t *testing.T) {
	e := writeFakeEngine(t, "4242")
	pid, err := e.PID("mycontainer")
	if err != nil {
		t.Fatal(err)
	}
	if pid != 4242 {
		t.Errorf("got pid %d, want 4242", pid)
	}
}

func TestIsRunningTrueForLivePID(t *testing.T) {
	e := writeFakeEngine(t, "4242")
	if !e.IsRunning("mycontainer") {
		t.Error("expected IsRunning to be true")
	}
}

func TestIsRunningFalseForZeroPID(t *testing.T) {
	e := writeFakeEngine(t, "0")
	if e.IsRunning("mycontainer") {
		t.Error("expected IsRunning to be false for a stopped container (PID 0)")
	}
}

// wrapStderr adds what the engine printed to the error, and must leave the
// exit code reachable for whoever asks with errors.As.
func TestWrapStderrKeepsTheExitCode(t *testing.T) {
	_, err := exec.Command("sh", "-c", "echo boom >&2; exit 3").Output()
	got := wrapStderr(err)
	if !strings.Contains(got.Error(), "boom") {
		t.Errorf("the engine's message is missing: %v", got)
	}
	var ee *exec.ExitError
	if !errors.As(got, &ee) || ee.ExitCode() != 3 {
		t.Errorf("the exit code cannot be reached from %v", got)
	}
}
