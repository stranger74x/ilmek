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

// TestCtrlCAfterCtrlDOnRealTTY reproduces, using a real pseudo-terminal
// (not a pipe), the exact interactive-terminal sequence that caused a
// real hang: press Ctrl-D once (satisfies exec_'s mode-detection Peek,
// choosing CLI mode), then Ctrl-C. On a real TTY, one Ctrl-D only
// satisfies ONE read call with EOF - go's os/exec spawns its own internal
// goroutine to copy the remaining stdin into the child's pipe when
// cmd.Stdin isn't a plain *os.File, and that goroutine's own, separate
// Read() call blocks waiting for a SECOND EOF that never comes on a
// pipe-fed formatter, but does need to come again on a real TTY - which
// left cmd.Wait() blocked forever even after the local process had
// already been killed.
func TestCtrlCAfterCtrlDOnRealTTY(t *testing.T) {
	ptyMaster, ttySlave, err := pty.Open()
	if err != nil {
		t.Skipf("pty not available in this environment: %v", err)
	}
	defer ptyMaster.Close()
	defer ttySlave.Close()

	dir := t.TempDir()
	bin := dir + "/podman"
	if err := os.WriteFile(bin, []byte(blockingCatPodmanScript), 0o755); err != nil {
		t.Fatal(err)
	}

	origStdin, origStdout, origStderr := os.Stdin, os.Stdout, os.Stderr
	defer func() { os.Stdin, os.Stdout, os.Stderr = origStdin, origStdout, origStderr }()
	os.Stdin = ttySlave
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer devnull.Close()
	os.Stdout = devnull
	os.Stderr = devnull

	engine := container.New(bin)
	mapper := pathmap.New("/home/user/proj", "/workspace", "/proc/1/root")

	done := make(chan struct {
		code int
		err  error
	}, 1)
	go func() {
		code, err := exec_(engine, "testcontainer", "goimports", nil, mapper, nil)
		done <- struct {
			code int
			err  error
		}{code, err}
	}()

	// Give exec_ time to actually be parked in the initial mode-detection
	// Peek() call before we send anything.
	time.Sleep(150 * time.Millisecond)

	// One Ctrl-D (ASCII EOT, 0x04): satisfies exactly one blocking read
	// with EOF - this is what Peek() is waiting on.
	if _, err := ptyMaster.Write([]byte{0x04}); err != nil {
		t.Fatalf("writing Ctrl-D to pty: %v", err)
	}

	// Give exec_ time to decide CLI mode, start the child, and for the
	// child's own `cat` to make progress - and for Go's internal
	// stdin-copying goroutine to reach its own, second, still-blocked
	// Read() on the same tty.
	time.Sleep(150 * time.Millisecond)

	// Now Ctrl-C: send a real SIGINT to this process, exactly like a
	// terminal would on a foreground job.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("sending SIGINT: %v", err)
	}

	select {
	case result := <-done:
		t.Logf("exec_ returned code=%d err=%v", result.code, result.err)
	case <-time.After(4 * time.Second):
		t.Fatal("exec_ did not return within 4s of Ctrl-C after Ctrl-D - reproduces the reported hang")
	}
}
