package shim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/container"
	"lsp-adapter/internal/matcache"
	"lsp-adapter/internal/pathmap"
)

// Where the in-container agent is started is wiring, and wiring is exactly
// what unit tests of the pieces cannot see: the agent must be started for an
// LSP session and must NOT be for a one-shot CLI tool (a formatter run on
// every save must not pay for an extra engine process).

// A stand-in engine that logs its whole argv. The real tool's exec is
// `exec -i -w <dir> <container> <binary> ...`; anything else that tries to
// exec (the agent) simply fails to start, which is fine for a wiring test.
const wiringPodmanScript = `#!/bin/sh
echo "argv: $*" >> "$LOGFILE"
case "$1" in
inspect) echo 1; exit 0 ;;
exec)
	if [ "$3" = "-w" ]; then
		cat > /dev/null # reads until its stdin closes, like a language server or a formatter
		sleep 0.3       # long enough for background start-up attempts to reach the log
		exit 0
	fi
	exit 1 ;;
esac
exit 1
`

func wiringSetup(t *testing.T) (engine container.Engine, cache *matcache.Cache, logFile string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	if err := os.WriteFile(bin, []byte(wiringPodmanScript), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile = filepath.Join(dir, "log")
	t.Setenv("LOGFILE", logFile)
	return container.New(bin), matcache.New(bin, "testcontainer"), logFile
}

func agentAttempts(logFile string) int {
	b, _ := os.ReadFile(logFile)
	return strings.Count(string(b), "lsp-adapter-agent-")
}

func waitForAgentAttempt(logFile string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if agentAttempts(logFile) > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return agentAttempts(logFile) > 0
}

func runSession(t *testing.T, stdin string, cache *matcache.Cache, engine container.Engine) {
	t.Helper()
	stdinWrite := withRedirectedStdio(t)
	stdinWrite.WriteString(stdin)
	stdinWrite.Close()
	mapper := pathmap.New("/home/user/proj", "/workspace", matcache.Root("testcontainer"))
	done := make(chan error, 1)
	go func() {
		_, err := proxyExec(engine, "testcontainer", "tool", nil, mapper, cache)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("proxyExec: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("proxyExec did not return")
	}
}

func TestAnLSPSessionStartsTheAgent(t *testing.T) {
	engine, cache, logFile := wiringSetup(t)
	runSession(t, "Content-Length: 2\r\n\r\n{}", cache, engine)
	if !waitForAgentAttempt(logFile, 3*time.Second) {
		b, _ := os.ReadFile(logFile)
		t.Fatalf("an LSP session never tried to start the agent; engine calls:\n%s", b)
	}
}

func TestACLIToolNeverStartsTheAgent(t *testing.T) {
	engine, cache, logFile := wiringSetup(t)
	runSession(t, "package main\n\nfunc main() {}\n", cache, engine) // plain source: CLI mode
	time.Sleep(500 * time.Millisecond)                               // generous: a wrongly started agent would show by now
	if n := agentAttempts(logFile); n != 0 {
		b, _ := os.ReadFile(logFile)
		t.Fatalf("a CLI tool started the agent (%d attempts); engine calls:\n%s", n, b)
	}
}

func TestTheAgentCanBeSwitchedOff(t *testing.T) {
	t.Setenv("LSP_ADAPTER_NO_AGENT", "1")
	engine, cache, logFile := wiringSetup(t)
	runSession(t, "Content-Length: 2\r\n\r\n{}", cache, engine)
	time.Sleep(500 * time.Millisecond)
	if n := agentAttempts(logFile); n != 0 {
		t.Fatalf("LSP_ADAPTER_NO_AGENT was ignored (%d attempts)", n)
	}
}
