package shim

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/matcache"
	"github.com/stranger74x/ilmek/internal/pathmap"
)

// Where the in-container agent is started is wiring, and wiring is exactly
// what unit tests of the pieces cannot see: the agent must be started for an
// LSP session, and the switch that turns it off must work.

// A stand-in engine that logs its whole argv. The real tool's exec is
// `exec -i -w <dir> <container> <binary> ...`; anything else that tries to
// exec (the agent) simply fails to start, which is fine for a wiring test.
const wiringPodmanScript = `#!/bin/sh
echo "argv: $*" >> "$LOGFILE"
case "$1" in
inspect) echo 1; exit 0 ;;
image) echo amd64; exit 0 ;;
exec)
	if [ "$3" = "-w" ]; then
		[ -n "$SERVER_OUT" ] && printf '%s' "$SERVER_OUT" # what the stand-in server says, if the test wants it to say something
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
	cache = matcache.New(bin, "testcontainer")
	cache.SetAgentBinary(func(string) ([]byte, error) { return []byte("fake-agent"), nil })
	return container.New(bin), cache, logFile
}

func agentAttempts(logFile string) int {
	b, _ := os.ReadFile(logFile)
	return strings.Count(string(b), "ilmek-agent-")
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
	mapper.Materialize = cache.EnsureLocal // as Run sets it up
	done := make(chan error, 1)
	go func() {
		_, err := proxyExec(bufio.NewReader(os.Stdin), engine, "testcontainer", "tool", nil, mapper, cache)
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

func TestAnLSPSessionThatStaysInTheProjectNeverStartsTheAgent(t *testing.T) {
	engine, cache, logFile := wiringSetup(t)
	runSession(t, "Content-Length: 2\r\n\r\n{}", cache, engine)
	time.Sleep(500 * time.Millisecond)
	if n := agentAttempts(logFile); n != 0 {
		t.Fatalf("a session that fetched nothing started the agent (%d attempts)", n)
	}
}

// The other half of the wiring: a session whose server names a file outside
// the project does start it. The stand-in server answers with such a path.
func TestAnLSPSessionThatLeavesTheProjectStartsTheAgent(t *testing.T) {
	engine, cache, logFile := wiringSetup(t)
	body := `{"jsonrpc":"2.0","id":1,"result":{"uri":"file:///usr/include/stdio.h"}}`
	t.Setenv("SERVER_OUT", fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body))
	runSession(t, "Content-Length: 2\r\n\r\n{}", cache, engine)
	if !waitForAgentAttempt(logFile, 3*time.Second) {
		b, _ := os.ReadFile(logFile)
		t.Fatalf("a session that left the project never tried to start the agent; engine calls:\n%s", b)
	}
}

func TestTheAgentCanBeSwitchedOff(t *testing.T) {
	t.Setenv("ILMEK_NO_AGENT", "1")
	engine, cache, logFile := wiringSetup(t)
	runSession(t, "Content-Length: 2\r\n\r\n{}", cache, engine)
	time.Sleep(500 * time.Millisecond)
	if n := agentAttempts(logFile); n != 0 {
		t.Fatalf("ILMEK_NO_AGENT was ignored (%d attempts)", n)
	}
}
