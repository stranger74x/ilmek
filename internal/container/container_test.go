package container

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/broker"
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

// An engine program that is not there is its own kind of failure, for a bare
// name that is not in the PATH and for a path to nothing.
func TestAMissingEngineIsReportedAsSuch(t *testing.T) {
	for _, bin := range []string{"no-such-engine-for-ilmek", filepath.Join(t.TempDir(), "nothing")} {
		e := New(bin)
		if _, err := e.PID("ctr"); !errors.Is(err, ErrEngineMissing) || !strings.Contains(err.Error(), bin) {
			t.Errorf("%q: PID: %v", bin, err)
		}
		if e.IsRunning("ctr") {
			t.Errorf("%q: IsRunning is true", bin)
		}
		if err := e.ComposeDown(nil, "ctr", "/proj"); !errors.Is(err, ErrEngineMissing) {
			t.Errorf("%q: compose: %v", bin, err)
		}
	}
	// An engine that is there and says no is not "missing".
	e := writeFakeEngine(t, "0")
	if _, err := e.PID("ctr"); errors.Is(err, ErrEngineMissing) {
		t.Errorf("a stopped container was reported as a missing engine: %v", err)
	}
}

func TestAutoBrokerDetectionScope(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix XDG_RUNTIME_DIR test")
	}
	dir, err := os.MkdirTemp("", "ctr-brk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv(BrokerEnvVar, "")
	os.Unsetenv(BrokerEnvVar)

	sock := filepath.Join(dir, "ilmek", "broker.sock")
	ln, err := broker.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	// Non-standard engine names and explicit paths must NOT auto-route to the broker.
	for _, bin := range []string{"no-such-engine-for-ilmek", filepath.Join(dir, "podman")} {
		if e := New(bin); e.UsingBroker() {
			t.Errorf("New(%q) unexpectedly auto-detected broker %q", bin, e.BrokerSocket)
		}
	}

	// Standard engine name ("podman") absent on PATH auto-detects the default broker socket.
	t.Setenv("PATH", t.TempDir())
	if e := New("podman"); e.BrokerSocket != sock {
		t.Errorf("New(podman) with empty PATH: BrokerSocket = %q, want %q", e.BrokerSocket, sock)
	}

	// ILMEK_BROKER=off disables auto-detection.
	t.Setenv(BrokerEnvVar, "off")
	if e := New("podman"); e.UsingBroker() {
		t.Errorf("New(podman) with ILMEK_BROKER=off used broker %q", e.BrokerSocket)
	}

	// Unreachable broker socket wraps ErrBrokerUnavailable.
	if _, err := NewBroker(filepath.Join(dir, "missing.sock")).PID("ctr"); !errors.Is(err, ErrBrokerUnavailable) {
		t.Errorf("PID on missing broker = %v, want ErrBrokerUnavailable", err)
	}
}

func TestComposeBinWhitespaceAndMissingCustomBinary(t *testing.T) {
	// Whitespace-only ILMEK_COMPOSE_BIN must fall back to "<engine> compose" instead of panicking.
	t.Setenv("ILMEK_COMPOSE_BIN", "   \t  ")
	e := New("podman")
	got := e.composeBin()
	if len(got) != 2 || got[0] != "podman" || got[1] != "compose" {
		t.Fatalf("composeBin with whitespace env = %v, want [podman compose]", got)
	}

	// Missing custom compose binary names the custom binary, not the engine binary.
	t.Setenv("ILMEK_COMPOSE_BIN", "no-such-compose-tool-for-ilmek")
	if _, err := e.ComposeVersion(); !errors.Is(err, ErrEngineMissing) || !strings.Contains(err.Error(), "no-such-compose-tool-for-ilmek") {
		t.Errorf("ComposeVersion with missing custom bin: %v", err)
	}
}

func TestPIDStatusAndStrictParsing(t *testing.T) {
	// Paused container has a live PID but is not running.
	e := writeFakeEngine(t, "paused 4242")
	if _, err := e.PID("mycontainer"); err == nil {
		t.Error("expected error for paused container")
	}
	e = writeFakeEngine(t, "running 4242")
	if pid, err := e.PID("mycontainer"); err != nil || pid != 4242 {
		t.Errorf("running 4242: pid=%d, err=%v", pid, err)
	}
	e = writeFakeEngine(t, "42abc")
	if _, err := e.PID("mycontainer"); err == nil {
		t.Error("expected error for trailing garbage PID")
	}
}

func TestHasBinariesHandlesMissingLastBinaryAndBuiltins(t *testing.T) {
	dir := t.TempDir()
	// Create a controlled PATH containing only one real executable.
	pathDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(pathDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pathDir, "present-tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Fake engine that runs `sh -c <script> _ <bins...>` with PATH restricted to pathDir.
	bin := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nshift 3\nPATH=\"" + pathDir + "\" exec /bin/sh \"$@\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e := New(bin)
	// Intentionally put a missing binary LAST, plus a POSIX builtin ("eval") and a leading-dash arg.
	got, err := e.HasBinaries("ctr", []string{"present-tool", "eval", "-v", "zz-missing-last"})
	if err != nil {
		t.Fatalf("HasBinaries failed when last binary missing: %v", err)
	}
	if !got["present-tool"] {
		t.Errorf("present-tool should be found: %v", got)
	}
	if got["eval"] {
		t.Errorf("shell builtin eval must not count as executable on PATH: %v", got)
	}
	if got["zz-missing-last"] {
		t.Errorf("missing binary should not be found: %v", got)
	}
}

func TestPIDContextWrapsDeadlineExceeded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake engine")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := (Engine{Bin: bin}).PIDContext(ctx, "slow-ctr")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PIDContext timeout err = %v, want errors.Is(context.DeadlineExceeded)", err)
	}
}
