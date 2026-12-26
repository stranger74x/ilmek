package matcache

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/agent"
)

// The agent is this very binary run under another name; here that binary is
// the test binary, so the agent tests exercise the real thing.
func TestMain(m *testing.M) {
	if strings.HasPrefix(filepath.Base(os.Args[0]), agent.NamePrefix) {
		os.Exit(serveAgentForTest())
	}
	if os.Getenv("LSPA_TEST_ROLE") == "session" {
		runTestSession() // stands in for a shim process; never returns
	}
	os.Exit(m.Run())
}

// runTestSession is the body of the helper process that stands in for a shim
// in agent_behavior_test.go: it starts a Cache with an agent and waits to be killed.
func runTestSession() {
	c := New(os.Getenv("LSPA_TEST_BIN"), "ctr")
	c.agentDir = os.Getenv("LSPA_TEST_AGENTDIR")
	c.agentBinary = selfAgentBinary
	c.StartAgent()
	for c.agent.Load() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("READY")
	select {}
}

// fakeContainer is a stand-in for `podman`: `cp <ctr>:<path> -` serves
// <root><path> as a tar stream (exactly what the real command does) and logs
// every invocation. Files for the "container" are created under root.
type fakeContainer struct {
	bin     string
	logFile string
	root    string
}

func newFakeContainer(t *testing.T) fakeContainer {
	t.Helper()
	dir := t.TempDir()
	f := fakeContainer{
		bin:     filepath.Join(dir, "podman"),
		logFile: filepath.Join(dir, "log"),
		root:    filepath.Join(dir, "ctr"),
	}
	if err := os.MkdirAll(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1" in
inspect)
	echo "sha256:fakeimage"
	exit 0
	;;
image)
	echo "amd64"
	exit 0
	;;
cp)
	if [ "$3" = "-" ]; then
		# cp <ctr>:<path> -  -> tar stream, like the real thing
		echo "cp $2" >> "$LOGFILE"
		[ -n "$FAKE_HANG_CP" ] && exec sleep 30 # a stuck engine
		# an engine that prints what is not an archive, and then keeps running
		[ -n "$FAKE_GARBAGE_CP" ] && { head -c 1024 /dev/zero | tr '\\0' x; exec sleep 30; }
		full="$FAKE_ROOT${2#*:}"
		if [ ! -e "$full" ] && [ ! -L "$full" ]; then
			echo "Error: no such file or directory" >&2
			exit 125
		fi
		exec tar -C "$(dirname "$full")" -cf - "$(basename "$full")"
	fi
	# cp - <ctr>:<dir>  -> tar stream of the agent being injected
	echo "inject" >> "$LOGFILE"
	if [ -n "$FAKE_NO_INJECT" ]; then
		echo "Error: read-only file system" >&2
		exit 1
	fi
	dest="$FAKE_ROOT${3#*:}"
	mkdir -p "$dest" && tar -xf - -C "$dest"
	exit $?
	;;
exec)
	# exec -i <ctr> <path>  -> run <path> "inside the container"
	echo "exec $4" >> "$LOGFILE"
	echo "pid $$" >> "$LOGFILE" # after exec this very process is the agent
	exec "$FAKE_ROOT$4"
	;;
esac
echo "unexpected invocation: $*" >&2
exit 1
`
	if err := os.WriteFile(f.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOGFILE", f.logFile)
	t.Setenv("FAKE_ROOT", f.root)
	// isolate the cache root under a temp dir instead of the real /tmp
	// default so tests don't touch (or collide with) a real cache
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	checkInvariantsAtEnd(t, dir) // see invariants_test.go
	return f
}

func (f fakeContainer) write(t *testing.T, containerPath, content string) {
	t.Helper()
	full := filepath.Join(f.root, containerPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f fakeContainer) symlink(t *testing.T, containerPath, target string) {
	t.Helper()
	full := filepath.Join(f.root, containerPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		t.Fatal(err)
	}
}

// logCount counts engine invocations of one kind ("cp" = tar fetches,
// "inject", "exec") in the fake engine's log.
func (f fakeContainer) logCount(t *testing.T, kind string) int {
	t.Helper()
	b, err := os.ReadFile(f.logFile)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if line == kind || strings.HasPrefix(line, kind+" ") {
			n++
		}
	}
	return n
}

// calls is the number of tar fetches through the engine.
func (f fakeContainer) calls(t *testing.T) int { return f.logCount(t, "cp") }

func TestEnsureLocalCopiesFile(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/stdio.h", "hello from the container\n")

	c := New(f.bin, "mycontainer")
	local, err := c.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}

	want := filepath.Join(Root("mycontainer"), "/usr/include/stdio.h")
	if local != want {
		t.Errorf("got %q, want %q", local, want)
	}
	got, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello from the container\n" {
		t.Errorf("content = %q", got)
	}
	info, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("expected mode 0644, got %o", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(local))
	if len(entries) != 1 {
		t.Errorf("expected only the final file in the cache dir, got %v", entries)
	}
}

func TestEnsureLocalIsCachedAcrossCalls(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/stdio.h", "x")

	c := New(f.bin, "mycontainer")
	for i := 0; i < 2; i++ {
		if _, err := c.EnsureLocal("/usr/include/stdio.h"); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.calls(t); n != 1 {
		t.Errorf("expected exactly 1 engine invocation for a repeated path, got %d", n)
	}
}

// `ilmek clean` (or anything else that empties /tmp) can run while an
// editor session lives on. The session must not keep handing out the path
// of a copy that is gone: the editor would be sent to a file that does not
// exist, for as long as the session lasts.
func TestEnsureLocalFetchesAgainWhenTheCopyIsGone(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/stdio.h", "x")

	c := New(f.bin, "mycontainer")
	local, err := c.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CleanAll(); err != nil {
		t.Fatal(err)
	}
	again, err := c.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	if again != local {
		t.Errorf("path changed: %q, then %q", local, again)
	}
	if _, err := os.Stat(again); err != nil {
		t.Errorf("the path handed out does not exist: %v", err)
	}
	if n := f.calls(t); n != 2 {
		t.Errorf("expected a second engine invocation after the clean, got %d in all", n)
	}
}

func TestEnsureLocalSamePathIsDeterministic(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/stdio.h", "x")

	// A fresh Cache instance (simulating a new shim/session) for the same
	// container must resolve the same container path to the same host
	// path - no registry needed, it's purely structural.
	pa, err := New(f.bin, "mycontainer").EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	pb, err := New(f.bin, "mycontainer").EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	if pa != pb {
		t.Errorf("same container+path produced different cache paths: %s vs %s", pa, pb)
	}
}

func TestCleanAllRemovesCacheRoot(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/stdio.h", "x")

	local, err := New(f.bin, "mycontainer").EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	removedPath, err := CleanAll()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Errorf("expected cached file to be gone after CleanAll, stat err = %v", err)
	}
	if _, err := os.Stat(removedPath); !os.IsNotExist(err) {
		t.Errorf("expected cache root %s to be gone after CleanAll", removedPath)
	}
}

func TestEnsureLocalCannotEscapeTheCacheRoot(t *testing.T) {
	// A hostile language server picks the path. ".." must not let the copy
	// land outside the cache root: the path is resolved lexically (so this
	// is the container's /escaped.txt, stored inside the root).
	f := newFakeContainer(t)
	f.write(t, "/escaped.txt", "from the container")
	tmp := os.Getenv("TMPDIR")
	outside := filepath.Join(filepath.Dir(tmp), "escaped.txt") // where the old code wrote

	c := New(f.bin, "ctr")
	local, err := c.EnsureLocal("/../../../../escaped.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !within(Root("ctr"), local) {
		t.Fatalf("local path %q is outside the cache root %q", local, Root("ctr"))
	}
	if want := filepath.Join(Root("ctr"), "escaped.txt"); local != want {
		t.Errorf("got %q, want %q", local, want)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Errorf("a file was written outside the cache root (%s), stat err = %v", outside, err)
	}
}

func TestEnsureLocalRejectsPathsThatAreNotPaths(t *testing.T) {
	f := newFakeContainer(t)
	c := New(f.bin, "ctr")

	for _, p := range []string{
		"relative/path.h",
		"/",
		"/..",
		"",
		// what log text mistaken for a path looks like
		"/workspaces/proj\"\n\tgo_version=\"go1.27\"\n\tenv={GOROOT:/usr/local/go}",
		"/with/nul\x00byte",
	} {
		if _, err := c.EnsureLocal(p); err == nil {
			t.Errorf("EnsureLocal(%q) succeeded, want an error", p)
		}
	}
	if n := f.calls(t); n != 0 {
		t.Errorf("the engine was invoked %d times for rejected paths", n)
	}
	if _, err := os.Stat(Root("ctr")); !os.IsNotExist(err) {
		t.Errorf("rejected paths must not create anything under the cache root, stat err = %v", err)
	}
}

func TestEnsureLocalNeverCopiesADirectory(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/a.h", "a")
	f.write(t, "/usr/include/b.h", "b")

	c := New(f.bin, "ctr")
	if _, err := c.EnsureLocal("/usr/include"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v, want a not-a-regular-file error", err)
	}
	if _, err := os.Stat(Root("ctr")); !os.IsNotExist(err) {
		t.Errorf("nothing may be created for a directory, stat err = %v", err)
	}
}

func TestEnsureLocalFailureLeavesNothingBehindAndIsRemembered(t *testing.T) {
	f := newFakeContainer(t)

	c := New(f.bin, "ctr")
	_, err := c.EnsureLocal("/no/such/file.h")
	if err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("err = %v, want the engine's message", err)
	}
	if _, err := os.Stat(Root("ctr")); !os.IsNotExist(err) {
		t.Errorf("a failed fetch must not leave directories behind, stat err = %v", err)
	}

	// the same bad path within the TTL doesn't call the engine again...
	if _, err := c.EnsureLocal("/no/such/file.h"); err == nil {
		t.Fatal("expected the remembered error")
	}
	if n := f.calls(t); n != 1 {
		t.Errorf("engine calls = %d, want 1 (failure remembered)", n)
	}

	// ...but once the TTL has passed it is tried again (the file may exist now)
	c.failTTL = 0
	f.write(t, "/no/such/file.h", "now it exists")
	if _, err := c.EnsureLocal("/no/such/file.h"); err != nil {
		t.Fatalf("retry after TTL failed: %v", err)
	}
}

func TestEnsureLocalFollowsSymlinks(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/real.h", "the real header")
	f.symlink(t, "/usr/include/link.h", "real.h")             // relative
	f.symlink(t, "/usr/include/abs.h", "/usr/include/real.h") // absolute

	c := New(f.bin, "ctr")
	for _, p := range []string{"/usr/include/link.h", "/usr/include/abs.h"} {
		local, err := c.EnsureLocal(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if got, _ := os.ReadFile(local); string(got) != "the real header" {
			t.Errorf("%s: content = %q", p, got)
		}
	}
}

func TestEnsureLocalGivesUpOnSymlinkLoops(t *testing.T) {
	f := newFakeContainer(t)
	f.symlink(t, "/a", "/b")
	f.symlink(t, "/b", "/a")

	if _, err := New(f.bin, "ctr").EnsureLocal("/a"); err == nil || !strings.Contains(err.Error(), "symbolic links") {
		t.Fatalf("err = %v, want a too-many-symlinks error", err)
	}
}

func TestEnsureLocalRejectsOversizedFiles(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/big.bin", strings.Repeat("x", 100))

	old := maxFileBytes
	maxFileBytes = 10
	defer func() { maxFileBytes = old }()

	if _, err := New(f.bin, "ctr").EnsureLocal("/big.bin"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want a size-limit error", err)
	}
	if _, err := os.Stat(Root("ctr")); !os.IsNotExist(err) {
		t.Errorf("an oversized file must leave nothing behind, stat err = %v", err)
	}
}

// --- the in-container agent ------------------------------------------------

// selfAgentBinary returns the running test binary's bytes so unit tests can
// inject it as the agent (TestMain dispatches agent-prefixed argv[0] to server.Main).
func selfAgentBinary(string) ([]byte, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(exe)
}

// newAgentSetup is a fake container whose "container paths" are plain host
// paths (the agent, being a real process, reads the real filesystem), with
// agentDir standing in for the container's /tmp.
func newAgentSetup(t *testing.T) (f fakeContainer, files string, c *Cache) {
	t.Helper()
	f = newFakeContainer(t)
	t.Setenv("FAKE_ROOT", "")
	files = t.TempDir()
	c = New(f.bin, "ctr")
	c.agentDir = t.TempDir()
	c.agentBinary = selfAgentBinary
	return f, files, c
}

func waitForAgent(t *testing.T, c *Cache) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for c.agent.Load() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the agent did not come up")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func writeHostFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgentIsInjectedOnceThenServesFetches(t *testing.T) {
	f, files, c := newAgentSetup(t)
	p := writeHostFile(t, files, "stdio.h", "via the agent")

	c.StartAgent()
	waitForAgent(t, c)
	defer c.Close()

	local, err := c.EnsureLocal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(local); string(got) != "via the agent" {
		t.Errorf("content = %q", got)
	}
	if n := f.calls(t); n != 0 {
		t.Errorf("%d fetches went through the engine, want 0 (agent in use)", n)
	}
	// first session in a fresh container: one failed exec, the injection,
	// one successful exec
	if n := f.logCount(t, "inject"); n != 1 {
		t.Errorf("injections = %d, want 1", n)
	}
	if n := f.logCount(t, "exec"); n != 2 {
		t.Errorf("exec attempts = %d, want 2", n)
	}
	// the injected file is named after the binary's content hash
	entries, _ := os.ReadDir(c.agentDir)
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), agent.NamePrefix) || len(entries[0].Name()) != len(agent.NamePrefix)+12 {
		t.Errorf("agent dir = %v, want one %s<12 hex digits> file", entries, agent.NamePrefix)
	}

	// a second session finds it already there: no injection, one exec
	c2 := New(f.bin, "ctr")
	c2.agentDir = c.agentDir
	c2.agentBinary = selfAgentBinary
	c2.StartAgent()
	waitForAgent(t, c2)
	defer c2.Close()
	if n := f.logCount(t, "inject"); n != 1 {
		t.Errorf("injections after a second session = %d, want still 1", n)
	}
	if n := f.logCount(t, "exec"); n != 3 {
		t.Errorf("exec attempts after a second session = %d, want 3", n)
	}
}

func TestAgentFetchesManyFilesWithoutTheEngine(t *testing.T) {
	f, files, c := newAgentSetup(t)
	c.StartAgent()
	waitForAgent(t, c)
	defer c.Close()

	for i := 0; i < 200; i++ {
		p := writeHostFile(t, files, fmt.Sprintf("f%03d.go", i), fmt.Sprintf("file %d", i))
		local, err := c.EnsureLocal(p)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(local); string(got) != fmt.Sprintf("file %d", i) {
			t.Fatalf("file %d: content %q", i, got)
		}
	}
	if n := f.calls(t); n != 0 {
		t.Errorf("%d engine fetches, want 0", n)
	}
}

func TestEngineIsUsedWhenTheAgentCannotBeInjected(t *testing.T) {
	f, files, c := newAgentSetup(t)
	t.Setenv("FAKE_NO_INJECT", "1") // e.g. a read-only container
	p := writeHostFile(t, files, "a.h", "through the engine")

	cl, err := c.startAgent()
	if err == nil {
		cl.Close()
		t.Fatal("startAgent succeeded although injection is refused")
	}
	// the reason is carried along, so the user can see why the agent is off
	if !strings.Contains(err.Error(), "copying the agent") || !strings.Contains(err.Error(), "read-only file system") {
		t.Errorf("error does not explain the failure: %v", err)
	}
	local, err := c.EnsureLocal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(local); string(got) != "through the engine" {
		t.Errorf("content = %q", got)
	}
	if n := f.calls(t); n != 1 {
		t.Errorf("engine fetches = %d, want 1", n)
	}
}

func TestAgentCanBeTurnedOff(t *testing.T) {
	f, _, c := newAgentSetup(t)
	t.Setenv("ILMEK_NO_AGENT", "1")
	c.StartAgent()
	time.Sleep(100 * time.Millisecond)
	if c.agent.Load() != nil || f.logCount(t, "exec") != 0 || f.logCount(t, "inject") != 0 {
		t.Error("the agent was started although ILMEK_NO_AGENT is set")
	}
}

func TestEngineTakesOverWhenTheAgentDies(t *testing.T) {
	f, files, c := newAgentSetup(t)
	c.StartAgent()
	waitForAgent(t, c)
	defer c.Close()

	first := writeHostFile(t, files, "first.h", "one")
	if _, err := c.EnsureLocal(first); err != nil {
		t.Fatal(err)
	}
	c.agent.Load().Close() // the agent goes away behind the cache's back

	second := writeHostFile(t, files, "second.h", "two")
	local, err := c.EnsureLocal(second)
	if err != nil {
		t.Fatalf("fetch after the agent died: %v", err)
	}
	if got, _ := os.ReadFile(local); string(got) != "two" {
		t.Errorf("content = %q", got)
	}
	if c.agent.Load() != nil {
		t.Error("a dead agent must be dropped")
	}
	if n := f.calls(t); n != 1 {
		t.Errorf("engine fetches = %d, want 1 (the one after the agent died)", n)
	}
}

func TestEngineHasTheFinalWordWhenTheAgentSaysNo(t *testing.T) {
	f, files, c := newAgentSetup(t)
	c.StartAgent()
	waitForAgent(t, c)
	defer c.Close()

	if _, err := c.EnsureLocal(filepath.Join(files, "missing.h")); err == nil {
		t.Fatal("expected an error for a missing file")
	}
	if n := f.calls(t); n != 1 {
		t.Errorf("engine fetches = %d, want 1 (consulted after the agent said no)", n)
	}
	if c.agent.Load() == nil {
		t.Error("an agent that merely couldn't serve one file must stay in use")
	}
}

func TestCloseStopsAnAgentThatIsStillStarting(t *testing.T) {
	_, _, c := newAgentSetup(t)
	c.StartAgent()
	c.Close() // the session ends before the agent finished starting
	time.Sleep(2 * time.Second)
	if c.agent.Load() != nil {
		t.Error("an agent that finished starting after Close must be closed, not kept")
	}
}

// --- bounds on the cache itself ------------------------------------------

func TestCacheBudgetIsPerSession(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/a.h", "123456")
	f.write(t, "/b.h", "123456")
	old := maxTotalBytes
	maxTotalBytes = 10
	defer func() { maxTotalBytes = old }()

	c := New(f.bin, "ctr")
	if _, err := c.EnsureLocal("/a.h"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EnsureLocal("/a.h"); err != nil { // already there: costs nothing more
		t.Fatalf("a repeated path must not be charged twice: %v", err)
	}
	_, err := c.EnsureLocal("/b.h")
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("err = %v, want the session budget to be reported", err)
	}
	if _, err := os.Stat(filepath.Join(Root("ctr"), "b.h")); !os.IsNotExist(err) {
		t.Errorf("a file over budget must not be written, stat err = %v", err)
	}
	// a new session starts with a new budget
	if _, err := New(f.bin, "ctr").EnsureLocal("/b.h"); err != nil {
		t.Errorf("a new session should have its own budget: %v", err)
	}
}

func TestCacheDirectoriesArePrivate(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/x.h", "x")
	top := filepath.Dir(Root("ctr"))
	// as an older version left it: world-readable
	if err := os.MkdirAll(top, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(top, 0o755); err != nil {
		t.Fatal(err)
	}

	local, err := New(f.bin, "ctr").EnsureLocal("/usr/include/x.h")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{top, Root("ctr"), filepath.Dir(local)} {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %o, want no access for group/others", d, info.Mode().Perm())
		}
	}
}

func TestCacheRefusesASymlinkedTopDirectory(t *testing.T) {
	// the top directory's name is predictable and /tmp is shared: a symlink
	// planted there must not redirect where files are written
	f := newFakeContainer(t)
	exemptFromCacheInvariants(t, "plants a symlink where the cache directory goes, on purpose")
	f.write(t, "/x.h", "x")
	elsewhere := t.TempDir()
	top := filepath.Dir(Root("ctr"))
	if err := os.MkdirAll(filepath.Dir(top), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, top); err != nil {
		t.Fatal(err)
	}

	if _, err := New(f.bin, "ctr").EnsureLocal("/x.h"); err == nil {
		t.Fatal("EnsureLocal used a cache directory that is a symlink")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("files were written through the symlink: %v", entries)
	}
}

func TestEngineThatNeverAnswersDoesNotStallTheFetch(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/x.h", "int x;\n")
	t.Setenv("FAKE_HANG_CP", "1")
	old := engineTimeout
	engineTimeout = 300 * time.Millisecond
	defer func() { engineTimeout = old }()

	c := New(f.bin, "ctr")
	start := time.Now()
	_, err := c.EnsureLocal("/usr/include/x.h")
	if err == nil || !strings.Contains(err.Error(), "no answer within") {
		t.Fatalf("err = %v, want a timeout error", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("gave up after %v", took)
	}
	if _, err := os.Stat(Root("ctr")); !os.IsNotExist(err) {
		t.Errorf("a timed-out fetch must not leave directories behind, stat err = %v", err)
	}
}

// An engine that prints something that is not an archive and then keeps
// running, with nobody reading its output: the fetch fails at once, it does
// not wait for the engine (or for the time limit) to give up.
func TestEngineThatPrintsGarbageAndStaysRunningDoesNotStallTheFetch(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/x.h", "int x;\n")
	t.Setenv("FAKE_GARBAGE_CP", "1")
	oldGrace := exitGrace
	exitGrace = 100 * time.Millisecond
	defer func() { exitGrace = oldGrace }()

	c := New(f.bin, "ctr")
	start := time.Now()
	_, err := c.EnsureLocal("/usr/include/x.h")
	if err == nil || !strings.Contains(err.Error(), "no archive entry") {
		t.Fatalf("err = %v, want an error about the archive", err)
	}
	if took := time.Since(start); took > 3*time.Second { // the engine sleeps for 30 s, the time limit is 30 s
		t.Errorf("the fetch took %v: it waited for the engine", took)
	}
}

func TestEnsureRootRechecksAfterCacheDirReplacedWithSymlink(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/a.h", "int a;\n")
	f.write(t, "/usr/include/b.h", "int b;\n")

	c := New(f.bin, "ctr")
	if _, err := c.EnsureLocal("/usr/include/a.h"); err != nil {
		t.Fatalf("first fetch: %v", err)
	}

	// Simulate mid-session `ilmek clean` followed by a symlink planted at the cache top dir.
	top := filepath.Dir(c.root)
	if err := os.RemoveAll(top); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if err := os.Symlink(target, top); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(top) })

	if _, err := c.EnsureLocal("/usr/include/b.h"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("second fetch through symlink: err = %v, want symlink refusal", err)
	}
}

func TestEnsureRootRejectsEmptyContainerName(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/a.h", "int a;\n")
	c := New(f.bin, "")
	if _, err := c.EnsureLocal("/usr/include/a.h"); err == nil || !strings.Contains(err.Error(), "invalid container name") {
		t.Fatalf("empty container name: err = %v, want refusal", err)
	}
}
