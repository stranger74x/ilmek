package matcache

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/framing"
)

// The shim, run the way an editor runs it: the built lsp-adapter, started
// under a program's name, talking over pipes to a real `podman exec`. The
// "language server" is `cat` - it hands back every message it gets, which is
// all a round trip needs - started in a directory made for this test, so it
// can be told apart from everything else in the container by its working
// directory and nothing else is ever touched.
//
// These are the ends of a session that unit tests can only imitate: the
// server dying while the editor stays connected (the editor must be told by
// the shim's exit), and the editor going away (the server must go too). Both
// must leave no server and no agent behind.

// shell scripts run in the container; the directory comes in as $1.
const (
	// pids of processes whose working directory is $1: only our server.
	serversScript = `for p in /proc/[0-9]*; do [ "$(readlink $p/cwd 2>/dev/null)" = "$1" ] && echo ${p#/proc/}; done; true`
	killScript    = `for p in /proc/[0-9]*; do [ "$(readlink $p/cwd 2>/dev/null)" = "$1" ] && kill -9 ${p#/proc/}; done; true`
	// how many agents are running (the pattern's [t] keeps this very command out).
	agentsScript = `n=0; for f in /proc/[0-9]*/cmdline; do case "$(tr '\0' ' ' < $f 2>/dev/null)" in *lsp-adapter-agen[t]-*) n=$((n+1));; esac; done; echo $n`
)

func inContainer(t *testing.T, engine, ctr, script string, args ...string) string {
	t.Helper()
	argv := append([]string{"exec", ctr, "sh", "-c", script, "sh"}, args...)
	return strings.TrimSpace(engineOut(t, engine, argv...))
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

// liveShim is one running shim and the editor's end of its pipes.
type liveShim struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr *bytes.Buffer
	done   chan error
}

func (s *liveShim) roundTrip(t *testing.T, body string) {
	t.Helper()
	if err := framing.WriteMessage(s.in, []byte(body)); err != nil {
		t.Fatalf("writing to the shim: %v\n%s", err, s.stderr)
	}
	got := make(chan []byte, 1)
	go func() {
		b, _ := framing.ReadMessage(s.out)
		got <- b
	}()
	select {
	case b := <-got:
		if string(b) != body {
			t.Fatalf("the message came back changed:\n sent %s\n got  %s\n%s", body, b, s.stderr)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("no answer from the shim within 15s\n%s", s.stderr)
	}
}

// waitExit returns the shim's exit code, failing the test if it is still
// running after limit - which is the thing being tested.
func (s *liveShim) waitExit(t *testing.T, limit time.Duration, what string) (int, time.Duration) {
	t.Helper()
	start := time.Now()
	select {
	case err := <-s.done:
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("waiting for the shim: %v", err)
		}
		return code, time.Since(start)
	case <-time.After(limit):
		_ = s.cmd.Process.Kill()
		t.Fatalf("the shim was still running %v after %s\nits stderr:\n%s", limit, what, s.stderr)
		return 0, 0
	}
}

func TestLiveShimEndsWithItsServer(t *testing.T) {
	engine, ctr := liveTarget(t)
	bin := shippedBinary(t)
	for _, tool := range []string{"readlink", "tr", "mkdir", "kill"} {
		if _, err := exec.Command(engine, "exec", ctr, "sh", "-c", "command -v "+tool).Output(); err != nil {
			t.Skipf("the container has no %s, which this test needs", tool)
		}
	}

	// A directory of our own in the container: it becomes the shim's mount,
	// so its server (and only it) runs with this working directory.
	dir := fmt.Sprintf("/tmp/lsp-adapter-live-%d-%d", os.Getpid(), time.Now().UnixNano())
	engineOut(t, engine, "exec", ctr, "mkdir", "-p", dir)
	t.Cleanup(func() {
		inContainer(t, engine, ctr, killScript, dir)
		_, _ = exec.Command(engine, "exec", ctr, "rm", "-rf", dir).Output()
	})

	cfg, proj, shims := t.TempDir(), t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(cfg, "lsp-adapter"), 0o755))
	must(os.WriteFile(filepath.Join(cfg, "lsp-adapter", "config.toml"), []byte(fmt.Sprintf("oci_engine = %q\n", engine)), 0o644))
	must(os.WriteFile(filepath.Join(cfg, "lsp-adapter", "definitions.toml"),
		[]byte(fmt.Sprintf("[%s]\nmount = %q\nlsps = [\"cat\"]\n", ctr, dir)), 0o644))
	shim := filepath.Join(shims, "cat")
	must(os.Symlink(bin, shim))
	env := append(os.Environ(), "XDG_CONFIG_HOME="+cfg, "TMPDIR="+t.TempDir())

	// start runs a shim and proves a message makes the whole trip first.
	start := func(t *testing.T) *liveShim {
		t.Helper()
		s := &liveShim{stderr: &bytes.Buffer{}, done: make(chan error, 1)}
		s.cmd = exec.Command(shim)
		s.cmd.Env = env
		s.cmd.Stderr = s.stderr
		var err error
		if s.in, err = s.cmd.StdinPipe(); err != nil {
			t.Fatal(err)
		}
		stdout, err := s.cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		s.out = bufio.NewReader(stdout)
		if err := s.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { s.done <- s.cmd.Wait() }()
		t.Cleanup(func() { _ = s.cmd.Process.Kill() })
		// The first message is what tells the shim where the project is: the
		// folder the editor opened. proj has no project file, so it is its own
		// project, and the universal definitions above route the server.
		s.roundTrip(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootUri":"file://`+proj+`","uri":"file://`+proj+`/a.go"}}`)
		if n := countLines(inContainer(t, engine, ctr, serversScript, dir)); n != 1 {
			t.Fatalf("expected one server in %s, found %d", dir, n)
		}
		return s
	}
	agents := func() int {
		// Output that is not a number is a failed command, not "no agents": a wait
		// for zero would otherwise succeed on garbage.
		out := inContainer(t, engine, ctr, agentsScript)
		var n int
		if _, err := fmt.Sscan(out, &n); err != nil {
			t.Fatalf("cannot read the number of agents from %q: %v", out, err)
		}
		return n
	}
	// waitAgents waits for the agent count to reach want (the agent starts and
	// stops a little after the session does); false if it never does.
	waitAgents := func(want int) bool {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if agents() == want {
				return true
			}
		}
		return false
	}

	// checkAgent: the session's agent must be gone once the shim is. If it
	// never showed up, there is nothing to check, and the log says so.
	checkAgent := func(t *testing.T, sawAgent bool, before int) {
		t.Helper()
		switch {
		case !sawAgent:
			t.Logf("live: no agent was seen running for this session, so its cleanup was not checked")
		case !waitAgents(before):
			t.Errorf("the session's agent is still running in the container")
		default:
			t.Logf("live: the session's agent is gone")
		}
	}

	t.Run("the server dies", func(t *testing.T) {
		before := agents() // other sessions (an open editor) have agents here too
		s := start(t)      // the editor stays connected from here on
		sawAgent := waitAgents(before + 1)
		inContainer(t, engine, ctr, killScript, dir)
		code, took := s.waitExit(t, 5*time.Second, "its server was killed")
		if code == 0 {
			t.Errorf("exit code 0 after the server was killed; the editor needs to be told it failed")
		}
		t.Logf("live: server killed, editor still connected - the shim exited after %v with code %d", took.Round(time.Millisecond), code)
		if n := countLines(inContainer(t, engine, ctr, serversScript, dir)); n != 0 {
			t.Errorf("%d server process(es) left in the container", n)
		}
		checkAgent(t, sawAgent, before)
	})

	t.Run("the editor closes", func(t *testing.T) {
		before := agents()
		s := start(t)
		sawAgent := waitAgents(before + 1)
		s.in.Close() // what an editor's exit looks like from here
		code, took := s.waitExit(t, 10*time.Second, "the editor closed its end")
		if code != 0 {
			t.Errorf("exit code %d after a normal close\n%s", code, s.stderr)
		}
		t.Logf("live: editor closed - the shim and its server ended after %v", took.Round(time.Millisecond))
		if n := countLines(inContainer(t, engine, ctr, serversScript, dir)); n != 0 {
			t.Errorf("%d server process(es) left in the container", n)
		}
		checkAgent(t, sawAgent, before)
	})
}
