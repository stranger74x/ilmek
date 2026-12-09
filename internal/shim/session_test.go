package shim

import (
	"bufio"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/pathmap"
)

// Tests for how a session ends: exit codes come through, and a process that
// ignores everything is still stopped when we are told to stop.

const lspFrame = "Content-Length: 2\r\n\r\n{}"

// podmanRunning returns a fake engine whose `exec -i` runs body (shell).
func podmanRunning(t *testing.T, body string) container.Engine {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "podman")
	script := "#!/bin/sh\nif [ \"$1\" = exec ] && [ \"$2\" = -i ]; then\n" + body + "\nelif [ \"$1\" = inspect ]; then echo 1; exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return container.New(bin)
}

type sessionResult struct {
	code int
	err  error
}

func startSession(t *testing.T, engine container.Engine) <-chan sessionResult {
	t.Helper()
	mapper := pathmap.New("/home/user/proj", "/workspace", "/proc/1/root")
	done := make(chan sessionResult, 1)
	go func() {
		code, err := proxyExec(bufio.NewReader(os.Stdin), engine, "ctr", "tool", nil, mapper, nil)
		done <- sessionResult{code, err}
	}()
	return done
}

func waitFor(t *testing.T, done <-chan sessionResult, what string) sessionResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: proxyExec did not return", what)
		return sessionResult{}
	}
}

// blockingStdin makes os.Stdin a plain blocking pipe, like the one an editor
// hands a child process, and returns the editor's end. Unlike the pipes of
// os.Pipe, a Read on it cannot be freed by closing it, so a test using it
// shows whether a session really ends without the editor's help.
func blockingStdin(t *testing.T) (editorEnd *os.File) {
	t.Helper()
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		t.Fatal(err)
	}
	r, w := os.NewFile(uintptr(fds[0]), "stdin"), os.NewFile(uintptr(fds[1]), "editor")
	os.Stdin = r // put back by withRedirectedStdio's cleanup, which must have run first
	t.Cleanup(func() { w.Close() })
	return w
}

func fastGraces(t *testing.T) {
	t.Helper()
	oldShutdown, oldKill := shutdownGrace, killGrace
	shutdownGrace, killGrace = 200*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { shutdownGrace, killGrace = oldShutdown, oldKill })
}

func TestExitCodeIsPassedOn(t *testing.T) {
	stdin := withRedirectedStdio(t)
	stdin.WriteString(lspFrame)
	stdin.Close()
	r := waitFor(t, startSession(t, podmanRunning(t, "cat >/dev/null; exit 4")), "exit code")
	if r.err != nil || r.code != 4 {
		t.Errorf("got code %d, err %v; want 4, nil", r.code, r.err)
	}
}

// A signal sent to the shim (the editor cancelling) must end a process that
// ignores both a closed stdin and SIGTERM, after the grace period.
func TestSignalStopsAWedgedProcess(t *testing.T) {
	fastGraces(t)
	const wedged = `trap '' TERM; while true; do :; done`
	stdin := withRedirectedStdio(t)
	stdin.WriteString(lspFrame) // stdin stays open: only the signal ends this
	done := startSession(t, podmanRunning(t, wedged))
	time.Sleep(250 * time.Millisecond) // let the process start
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if r := waitFor(t, done, "signal"); r.code == 0 {
		t.Errorf("a killed process reported exit code 0")
	}
}

// The terminal the editor runs in closing sends SIGHUP to the shim as well,
// and the default for SIGHUP is to die on the spot: with no grace period and
// no SIGTERM and SIGKILL for the process group. It must end the session in
// the same way as SIGTERM does.
func TestHangupStopsAWedgedProcess(t *testing.T) {
	fastGraces(t)
	const wedged = `trap '' TERM; while true; do :; done`
	stdin := withRedirectedStdio(t)
	stdin.WriteString(lspFrame)
	done := startSession(t, podmanRunning(t, wedged))
	time.Sleep(250 * time.Millisecond) // let the process start
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if r := waitFor(t, done, "hangup"); r.code == 0 {
		t.Errorf("a killed process reported exit code 0")
	}
}

// A language server that exits on its own (crash, or a library that quits
// when it thinks its client is gone) must end the shim too, even though
// the editor keeps its pipe open and has nothing more to say. Otherwise
// the editor sees a live pipe and never learns the server is gone.
func TestLSPSessionEndsWhenTheServerExits(t *testing.T) {
	fastGraces(t)
	withRedirectedStdio(t)
	stdinWrite := blockingStdin(t)
	if _, err := stdinWrite.WriteString(lspFrame); err != nil { // delivered while the server is still up
		t.Fatal(err)
	}
	// stdinWrite stays open: the editor is still connected.
	done := startSession(t, podmanRunning(t, "sleep 0.2; exit 3"))
	if r := waitFor(t, done, "server exited, editor still connected"); r.code != 3 || r.err != nil {
		t.Errorf("got code %d, err %v; want the server's exit code 3", r.code, r.err)
	}
}

// An editor that is gone shows up as a broken pipe on the shim's stdout.
// The session must still end the server, even one that ignores SIGTERM and
// never stops writing: the pump that fails to write ends first, so what
// bounds the wait for the server is the countdown, not the pumps.
func TestLSPSessionEndsWhenTheEditorsPipeBreaks(t *testing.T) {
	fastGraces(t)
	withRedirectedStdio(t)
	stdinWrite := blockingStdin(t)
	if _, err := stdinWrite.WriteString(lspFrame); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe() // an output pipe with nobody reading it
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	os.Stdout = w // restored by withRedirectedStdio's cleanup
	t.Cleanup(func() { w.Close() })

	wedged := `trap '' TERM; while true; do printf 'Content-Length: 2\r\n\r\n{}'; done`
	done := startSession(t, podmanRunning(t, wedged))
	if r := waitFor(t, done, "editor's pipe broken, server wedged"); r.code == 0 {
		t.Errorf("a force-killed server should not give exit code 0")
	}
}
