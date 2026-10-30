package matcache

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/pathmap"
	"lsp-adapter/internal/rewrite"
)

// Live tests: the real code against a real engine and a real running
// container, instead of the stand-ins the other tests use. They are skipped
// unless LSP_ADAPTER_LIVE_CONTAINER is set, so a normal `go test` never
// touches your containers. Run them with one command (the grep keeps the
// output short; "live:" lines carry the measurements):
//
//	make live CONTAINER=lsp-adapter-dev
//
// With Go on the machine that has the engine, that is `go test` underneath.
// Without it (the engine is on the host, Go only in the dev container), run
// `make live-build` in the container first: it leaves a static ./live.test
// and ./lsp-adapter in the project directory, which is the same directory
// on the host, and `make live` on the host then runs those.
//
// Optional: LSP_ADAPTER_LIVE_ENGINE (default podman), LSP_ADAPTER_LIVE_BIN
// (a prebuilt lsp-adapter to inject instead of building one) and
// LSP_ADAPTER_LIVE_DIR (a directory inside the container whose files are
// fetched; default /usr/local/go/src/os, the standard-library package that
// used to take seconds).
//
// What they check on the real thing: that `cp <ctr>:<path> -` output is read
// correctly (files, symlinks, directories, missing files), that the agent can
// be injected, started and used in this container, that it returns exactly
// what `cat` does, that it is faster, that it is gone after Close, and that
// the cache tree is clean afterwards. Nothing is left in the container except
// what normal use leaves too: the injected agent file in /tmp.

type live struct {
	engine, ctr, dir string
	files            []string
	want             map[string]string // path -> content, straight from the container
}

func engineOut(t *testing.T, engine string, args ...string) string {
	t.Helper()
	out, err := exec.Command(engine, args...).Output()
	if err != nil {
		t.Fatalf("%s %s: %v", engine, strings.Join(args, " "), err)
	}
	return string(out)
}

func newLive(t *testing.T) *live {
	t.Helper()
	ctr := os.Getenv("LSP_ADAPTER_LIVE_CONTAINER")
	if ctr == "" {
		t.Skip("set LSP_ADAPTER_LIVE_CONTAINER=<a running container> to test against a real engine")
	}
	l := &live{engine: "podman", ctr: ctr, dir: "/usr/local/go/src/os", want: map[string]string{}}
	if e := os.Getenv("LSP_ADAPTER_LIVE_ENGINE"); e != "" {
		l.engine = e
	}
	if d := os.Getenv("LSP_ADAPTER_LIVE_DIR"); d != "" {
		l.dir = d
	}

	// a private cache location, so a live run never touches the real cache
	t.Setenv("TMPDIR", t.TempDir())
	top := filepath.Dir(Root(ctr))
	t.Cleanup(func() {
		for _, p := range cacheTreeProblems(top) {
			t.Errorf("live: cache invariant violated by the real engine's output: %s", p)
		}
	})

	listing := engineOut(t, l.engine, "exec", ctr, "find", l.dir, "-maxdepth", "1", "-type", "f")
	for _, p := range strings.Split(strings.TrimSpace(listing), "\n") {
		if p != "" {
			l.files = append(l.files, p)
		}
	}
	sort.Strings(l.files)
	if len(l.files) > 60 {
		l.files = l.files[:60]
	}
	if len(l.files) == 0 {
		t.Fatalf("no files found in %s:%s (set LSP_ADAPTER_LIVE_DIR to a directory that exists there)", ctr, l.dir)
	}
	for _, p := range l.files {
		l.want[p] = engineOut(t, l.engine, "exec", ctr, "cat", p)
	}
	t.Logf("live: container %s, %d files from %s", ctr, len(l.files), l.dir)
	return l
}

func (l *live) fetchAll(t *testing.T, c *Cache, label string) time.Duration {
	t.Helper()
	start := time.Now()
	for _, p := range l.files {
		local, err := c.EnsureLocal(p)
		if err != nil {
			t.Fatalf("%s: %s: %v", label, p, err)
		}
		got, err := os.ReadFile(local)
		if err != nil || string(got) != l.want[p] {
			t.Fatalf("%s: %s: content differs from what the container has (%v)", label, p, err)
		}
	}
	return time.Since(start)
}

func TestLiveEnginePath(t *testing.T) {
	l := newLive(t)
	c := New(l.engine, l.ctr)

	d := l.fetchAll(t, c, "engine")
	t.Logf("live: engine path (cp -): %d files in %v (%.0f ms per file)", len(l.files), d.Round(time.Millisecond), float64(d.Milliseconds())/float64(len(l.files)))

	// what the real engine says about things that are not files
	if _, err := c.EnsureLocal(l.dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("live: a directory should be refused as not a regular file, got: %v", err)
	}
	if _, err := c.EnsureLocal("/no/such/path/at/all.h"); err == nil {
		t.Error("live: a missing file should be an error")
	} else {
		t.Logf("live: a missing file is reported as: %v", err)
	}

	// a symlink to a regular file: does the real `cp -` hand back the link or the content?
	out, err := exec.Command(l.engine, "exec", l.ctr, "find", "/etc", "/usr/bin", "-maxdepth", "1", "-type", "l", "-xtype", "f").Output()
	link := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	if err != nil || link == "" {
		t.Logf("live: no symlink to a regular file found in /etc or /usr/bin to try")
		return
	}
	want := engineOut(t, l.engine, "exec", l.ctr, "cat", link)
	local, err := c.EnsureLocal(link)
	if err != nil {
		t.Fatalf("live: symlink %s: %v", link, err)
	}
	if got, _ := os.ReadFile(local); string(got) != want {
		t.Errorf("live: symlink %s: cached content differs from `cat`", link)
	}
	t.Logf("live: symlink %s is followed correctly", link)
}

// shippedBinary is the binary that gets injected into the container, so the
// test runs on the actual artifact. It is LSP_ADAPTER_LIVE_BIN when that is
// set - how these tests run on a host without Go, from a test binary built
// elsewhere (`make live-build`) - and otherwise built here the way a release
// is built.
func shippedBinary(t *testing.T) string {
	t.Helper()
	if bin := os.Getenv("LSP_ADAPTER_LIVE_BIN"); bin != "" {
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("LSP_ADAPTER_LIVE_BIN: %v", err)
		}
		return bin
	}
	out := filepath.Join(t.TempDir(), "lsp-adapter")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", out, ".")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the binary (no Go here? set LSP_ADAPTER_LIVE_BIN, see `make live-build`): %v\n%s", err, b)
	}
	return out
}

func agentVisibleInTop(engine, ctr string) bool {
	out, err := exec.Command(engine, "top", ctr).Output()
	return err == nil && strings.Contains(string(out), "lsp-adapter-agent-")
}

func TestLiveAgent(t *testing.T) {
	l := newLive(t)
	bin := shippedBinary(t)

	// engine baseline on a fresh cache
	engineTime := l.fetchAll(t, New(l.engine, l.ctr), "engine")

	c := New(l.engine, l.ctr)
	c.selfPath = func() (string, error) { return bin, nil }
	start := time.Now()
	cl, err := c.startAgent() // like StartAgent, but synchronous and with the reason when it fails
	if err != nil {
		t.Fatalf("live: the agent cannot run in container %s: %v\n"+
			"(in normal use the shim prints this to stderr and falls back to cp)", l.ctr, err)
	}
	c.agent.Store(cl)
	t.Logf("live: agent started in %v (injection + exec; later sessions skip the injection)", time.Since(start).Round(time.Millisecond))
	defer c.Close()

	topSupported := true
	if !agentVisibleInTop(l.engine, l.ctr) {
		topSupported = false
		t.Logf("live: `%s top` does not list the agent; skipping the process checks", l.engine)
	}

	agentTime := l.fetchAll(t, c, "agent")
	t.Logf("live: %d files - engine %v, agent %v (%.0fx faster)", len(l.files),
		engineTime.Round(time.Millisecond), agentTime.Round(time.Millisecond), float64(engineTime)/float64(agentTime))
	if agentTime >= engineTime {
		t.Errorf("live: the agent (%v) is not faster than cp (%v)", agentTime, engineTime)
	}

	// the same thing the editor sees: one answer with every file in it
	var items []string
	for _, p := range l.files {
		items = append(items, `{"uri":"file://`+p+`"}`)
	}
	msg := []byte(`{"jsonrpc":"2.0","id":1,"result":[` + strings.Join(items, ",") + `]}`)
	m := pathmap.New("/home/user/proj", "/workspaces/proj", Root(l.ctr))
	m.Materialize = New(l.engine, l.ctr).EnsureLocal
	t0 := time.Now()
	rewrite.Body(msg, m, rewrite.ToHost)
	engineMsg := time.Since(t0)
	c.mu.Lock()
	c.seen = map[string]bool{} // forget the earlier fetches so this one does the work
	c.mu.Unlock()
	m.Materialize = c.EnsureLocal
	t0 = time.Now()
	rewrite.Body(msg, m, rewrite.ToHost)
	agentMsg := time.Since(t0)
	t.Logf("live: one answer with %d locations (a go-to-definition on a package import) - engine %v, agent %v",
		len(l.files), engineMsg.Round(time.Millisecond), agentMsg.Round(time.Millisecond))

	// the agent goes away with its session
	c.Close()
	if topSupported {
		deadline := time.Now().Add(5 * time.Second)
		for agentVisibleInTop(l.engine, l.ctr) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if agentVisibleInTop(l.engine, l.ctr) {
			t.Errorf("live: the agent is still running in %s after Close (`%s top %s | grep lsp-adapter-agent`)", l.ctr, l.engine, l.ctr)
		} else {
			t.Logf("live: the agent is gone after Close")
		}
	}
	fmt.Fprintln(os.Stderr, "") // keep grep-filtered output readable
}
