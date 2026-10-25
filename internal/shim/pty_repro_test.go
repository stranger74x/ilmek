package shim

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"lsp-adapter/internal/container"
	"lsp-adapter/internal/pathmap"
)

// blockingCatPodmanScript simulates a CLI tool (like bare `goimports`)
// that blocks reading its whole stdin until EOF, then exits - this is
// exactly what goimports does when given no filename and no -w flag.
const blockingCatPodmanScript = `#!/bin/sh
if [ "$1" = "exec" ] && [ "$2" = "-i" ]; then
	cat > /dev/null
	exit 0
elif [ "$1" = "inspect" ]; then
	echo "1"
	exit 0
fi
exit 1
`

// noStdinPodmanScript simulates a CLI tool that never reads its stdin and
// finishes at once (like `shellcheck file.sh`).
const noStdinPodmanScript = `#!/bin/sh
if [ "$1" = "exec" ] && [ "$2" = "-i" ]; then
	exit 0
elif [ "$1" = "inspect" ]; then
	echo "1"
	exit 0
fi
exit 1
`

type execResult struct {
	code int
	err  error
}

// runOnTTY runs proxyExec for a tool (the fake podman script) with a real
// pseudo-terminal as stdin, and returns the terminal's master side plus
// a channel for the result. stdout and stderr go to /dev/null.
func runOnTTY(t *testing.T, script string, args []string) (*os.File, <-chan execResult) {
	t.Helper()
	ptyMaster, ttySlave, err := pty.Open()
	if err != nil {
		t.Skipf("pty not available in this environment: %v", err)
	}
	t.Cleanup(func() { ptyMaster.Close(); ttySlave.Close() })

	bin := t.TempDir() + "/podman"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	origStdin, origStdout, origStderr := os.Stdin, os.Stdout, os.Stderr
	t.Cleanup(func() { os.Stdin, os.Stdout, os.Stderr = origStdin, origStdout, origStderr })
	os.Stdin = ttySlave
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	t.Cleanup(func() { devnull.Close() })
	os.Stdout = devnull
	os.Stderr = devnull

	engine := container.New(bin)
	mapper := pathmap.New("/home/user/proj", "/workspace", "/proc/1/root")
	done := make(chan execResult, 1)
	go func() {
		code, err := proxyExec(engine, "testcontainer", "goimports", args, mapper, nil)
		done <- execResult{code, err}
	}()
	return ptyMaster, done
}

// TestTerminalStdinDoesNotBlockStart: run by hand in a terminal, a tool
// that never reads stdin must start and finish without anyone typing.
// (Mode detection used to peek at the terminal and wait for input.)
func TestTerminalStdinDoesNotBlockStart(t *testing.T) {
	_, done := runOnTTY(t, noStdinPodmanScript, []string{"/home/user/proj/x.go"})
	select {
	case r := <-done:
		if r.err != nil || r.code != 0 {
			t.Fatalf("proxyExec returned code=%d err=%v", r.code, r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxyExec is waiting for input on the terminal before starting the tool")
	}
}

// TestSingleCtrlDEndsToolOnTTY: a tool that reads all of its stdin (like
// bare `goimports`) gets the one Ctrl-D itself. Mode detection used to
// swallow it, so a second Ctrl-D was needed.
func TestSingleCtrlDEndsToolOnTTY(t *testing.T) {
	ptyMaster, done := runOnTTY(t, blockingCatPodmanScript, nil)
	time.Sleep(150 * time.Millisecond) // let the tool start and block on stdin
	if _, err := ptyMaster.Write([]byte{0x04}); err != nil {
		t.Fatalf("writing Ctrl-D to pty: %v", err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.code != 0 {
			t.Fatalf("proxyExec returned code=%d err=%v", r.code, r.err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("one Ctrl-D did not end the tool")
	}
}

// TestCtrlCOnRealTTY reproduces, using a real pseudo-terminal (not a
// pipe), what used to hang: go's os/exec copies a non-*os.File stdin into
// the child through its own goroutine, and on a terminal that goroutine's
// blocked Read() kept cmd.Wait() from returning even after the local
// process had been killed. The signal handler closes stdin to free it.
func TestCtrlCOnRealTTY(t *testing.T) {
	_, done := runOnTTY(t, blockingCatPodmanScript, nil)
	time.Sleep(150 * time.Millisecond) // let the tool start and block on stdin

	// Ctrl-C: send a real SIGINT to this process, exactly like a terminal
	// would on a foreground job.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("sending SIGINT: %v", err)
	}

	select {
	case result := <-done:
		t.Logf("proxyExec returned code=%d err=%v", result.code, result.err)
	case <-time.After(4 * time.Second):
		t.Fatal("proxyExec did not return within 4s of Ctrl-C - reproduces the reported hang")
	}
}
