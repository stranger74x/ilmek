package shim

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/pathmap"
)

const lspFrame = "Content-Length: 2\r\n\r\n{}"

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

// echoPodmanScript emulates just enough of `podman exec` to see what a
// session starts the server with: it logs the full argv it received (so a
// test can assert argument path rewriting happened) and echoes stdin to
// stdout.
const echoPodmanScript = `#!/bin/sh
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

func TestStartsLikeLSP(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"Content-Length: 2\r\n\r\n{}", true},
		{"content-length: 2\r\n\r\n{}", true},
		{"Content-Type: application/vscode-jsonrpc; charset=utf-8\r\nContent-Length: 2\r\n\r\n{}", true},
		{"content-type: utf-8\r\n", true},
		{"X-Custom: x\r\n\r\n{}", false},
		{"package main\n", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := startsLikeLSP(bufio.NewReader(strings.NewReader(tc.in))); got != tc.want {
			t.Errorf("startsLikeLSP(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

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

// A language server can take a path as a flag value (clangd's
// --compile-commands-dir=/path): the arguments are translated to the
// container's side, both as a separate argument and after an "=".
func TestServerArgumentsAreRewritten(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	if err := os.WriteFile(bin, []byte(echoPodmanScript), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "log")
	t.Setenv("LOGFILE", logFile)

	stdinWrite := withRedirectedStdio(t)
	go func() {
		stdinWrite.WriteString(lspFrame)
		stdinWrite.Close()
	}()

	engine := container.New(bin)
	mapper := pathmap.New("/home/user/proj", "/workspace", "/proc/1/root")
	code, err := proxyExec(bufio.NewReader(os.Stdin), engine, "testcontainer", "clangd",
		[]string{"--stdin-filepath", "/home/user/proj/src/x.js", "--compile-commands-dir=/home/user/proj/build"}, mapper, nil)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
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
	// Write a minimal-but-real LSP frame before closing: a real editor always
	// sends at least this much before anything else happens, so this keeps
	// the test's "editor died right after connecting" scenario honest.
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
		code, runErr = proxyExec(bufio.NewReader(os.Stdin), engine, "testcontainer", "wedged-lsp", nil, mapper, nil)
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
