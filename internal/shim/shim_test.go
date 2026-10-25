package shim

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/container"
	"lsp-adapter/internal/pathmap"
)

// fakePodmanScript emulates just enough of `podman exec` to exercise the
// escalation path: the primary "-i <container> <binary>" invocation spawns
// a process that (a) never reacts to its stdin closing and (b) ignores
// SIGTERM, so the only way to end it is SIGKILL - exactly the "wedged LSP
// server" scenario that used to be able to deadlock the old implementation.
const fakePodmanScript = `#!/bin/sh
LOG="$LOGFILE"
if [ "$1" = "exec" ] && [ "$2" = "-i" ]; then
	echo "exec-i workdir=$4 container=$5 binary=$6" >> "$LOG"
	trap '' TERM
	# Busy-loop entirely in shell builtins (no forked child) so there is
	# nothing for SIGTERM to reach except this trapping shell itself, and
	# nothing reacts to stdin closing either - the only way out is SIGKILL,
	# which cannot be trapped or ignored.
	while true; do :; done
elif [ "$1" = "inspect" ]; then
	echo "1"
	exit 0
fi
exit 1
`

// cliEchoPodmanScript emulates just enough of `podman exec` to exercise
// the CLI (non-LSP) path: it logs the full argv it received (so the test
// can assert argument path rewriting happened) and echoes stdin to stdout
// completely unmodified (so the test can assert content passthrough is
// truly raw, with no framing or body rewriting applied).
const cliEchoPodmanScript = `#!/bin/sh
if [ "$1" = "exec" ] && [ "$2" = "-i" ]; then
	echo "argv: $*" >> "$LOGFILE"
	cat
	exit 0
elif [ "$1" = "inspect" ]; then
	echo "1"
	exit 0
fi
exit 1
`

func TestRewriteArg(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	cases := []struct{ in, want string }{
		{"/home/user/proj/src/x.js", "/workspace/src/x.js"},
		{"--compile-commands-dir=/home/user/proj/build", "--compile-commands-dir=/workspace/build"},
		{"--stdin-filepath", "--stdin-filepath"},
		{"-w", "-w"},
		{"--define=KEY=VALUE", "--define=KEY=VALUE"},
	}
	for _, c := range cases {
		if got := rewriteArg(c.in, m); got != c.want {
			t.Errorf("rewriteArg(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExecCLIPassthroughAndArgRewrite(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	if err := os.WriteFile(bin, []byte(cliEchoPodmanScript), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "log")
	os.Setenv("LOGFILE", logFile)
	defer os.Unsetenv("LOGFILE")

	origStdin, origStdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = origStdin, origStdout }()

	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = stdinRead
	os.Stdout = stdoutWrite

	// Ordinary source code, NOT an LSP frame - must be classified as CLI
	// and passed through byte-for-byte, with zero rewriting.
	const buffer = "package main\n\nfunc main() {}\n"

	captured := make(chan string, 1)
	go func() {
		out, _ := io.ReadAll(stdoutRead)
		captured <- string(out)
	}()

	go func() {
		stdinWrite.WriteString(buffer)
		stdinWrite.Close()
	}()

	engine := container.New(bin)
	mapper := pathmap.New("/home/user/proj", "/workspace", "/proc/1/root")

	code, err := proxyExec(engine, "testcontainer", "prettier",
		[]string{"--stdin-filepath", "/home/user/proj/src/x.js", "--compile-commands-dir=/home/user/proj/build"}, mapper, nil)
	stdoutWrite.Close()

	if err != nil {
		t.Fatalf("proxyExec returned error: %v", err)
	}
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}

	got := <-captured
	if got != buffer {
		t.Errorf("stdin was not passed through unmodified:\ngot  %q\nwant %q", got, buffer)
	}

	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	log := string(logBytes)
	if !strings.Contains(log, "/workspace/src/x.js") {
		t.Errorf("host path argument was not rewritten to the container path, log:\n%s", log)
	}
	if strings.Contains(log, "/home/user/proj/src/x.js") {
		t.Errorf("host path argument leaked through unrewritten, log:\n%s", log)
	}
	if !strings.Contains(log, "--compile-commands-dir=/workspace/build") {
		t.Errorf("=-embedded host path argument was not rewritten, log:\n%s", log)
	}
}

func writeFakePodman(t *testing.T) (bin, logFile string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "podman")
	if err := os.WriteFile(bin, []byte(fakePodmanScript), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile = filepath.Join(dir, "log")
	return bin, logFile
}

// withRedirectedStdio temporarily replaces os.Stdin with a pipe whose write
// end the caller controls, and os.Stdout with a pipe that's drained into a
// discard goroutine, restoring both on cleanup. This lets proxyExec (which
// always talks to the real os.Stdin/os.Stdout, matching production - a
// shim's stdio IS the editor's LSP child stdio) be driven by the test.
func withRedirectedStdio(t *testing.T) (stdinWrite *os.File) {
	t.Helper()
	origStdin, origStdout := os.Stdin, os.Stdout

	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = stdinRead
	os.Stdout = stdoutWrite

	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := stdoutRead.Read(buf); err != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		os.Stdin, os.Stdout = origStdin, origStdout
		stdinRead.Close()
		stdoutWrite.Close()
		stdoutRead.Close()
	})
	return stdinWrite
}

func TestWedgedProcessIsForciblyKilledNotDeadlocked(t *testing.T) {
	bin, logFile := writeFakePodman(t)
	os.Setenv("LOGFILE", logFile)
	defer os.Unsetenv("LOGFILE")

	// Keep the test fast: production defaults are 5s/2s, that's not a
	// deadlock but it's also not something we want in every `go test`.
	origShutdown, origKill := shutdownGrace, killGrace
	shutdownGrace = 200 * time.Millisecond
	killGrace = 200 * time.Millisecond
	defer func() { shutdownGrace, killGrace = origShutdown, origKill }()

	stdinWrite := withRedirectedStdio(t)
	// Write a minimal-but-real LSP frame before closing: proxyExec now peeks
	// stdin's first bytes to tell an LSP session apart from a plain CLI
	// invocation (see execCLI), and a stream that never sent anything at
	// all is indistinguishable from a CLI tool that doesn't use stdin -
	// which correctly does NOT get this stdin-EOF-triggered grace timer.
	// A real editor always sends at least this much before anything else
	// happens, so this keeps the test's "editor died right after
	// connecting" scenario honest.
	stdinWrite.WriteString("Content-Length: 2\r\n\r\n{}")
	// Close the editor's end of stdin immediately after: this is the
	// "editor died / closed the LSP connection" trigger that arms the
	// shutdown grace timer.
	stdinWrite.Close()

	engine := container.New(bin)
	mapper := pathmap.New("/home/user/proj", "/workspace", "/proc/1/root")

	done := make(chan struct{})
	var code int
	var runErr error
	go func() {
		code, runErr = proxyExec(engine, "testcontainer", "wedged-lsp", nil, mapper, nil)
		close(done)
	}()

	select {
	case <-done:
		// good - did not deadlock
	case <-time.After(5 * time.Second):
		t.Fatal("proxyExec deadlocked: did not return after the wedged process should have been force-killed")
	}

	if runErr != nil {
		t.Logf("proxyExec returned err=%v (expected for a SIGKILLed child): ok", runErr)
	}
	if code == 0 {
		t.Errorf("expected a non-zero exit code for a force-killed process, got 0")
	}

	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	log := string(logBytes)
	if !strings.Contains(log, "exec-i workdir=/workspace container=testcontainer binary=wedged-lsp") {
		t.Errorf("expected primary exec invocation in log, got:\n%s", log)
	}
	// Locks in the decision to not reach into the container by name at
	// all (no pkill fallback): the fake podman script here only logs the
	// primary "-i" invocation, so if escalate() ever grows a second call
	// into the container, this log would gain a line this test doesn't
	// expect.
	if lines := strings.Count(strings.TrimSpace(log), "\n") + 1; lines != 1 {
		t.Errorf("expected exactly one podman invocation (no in-container fallback), got %d:\n%s", lines, log)
	}
}
