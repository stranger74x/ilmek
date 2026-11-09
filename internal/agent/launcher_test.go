package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeEngine is a stand-in for the container engine, with "the container" a
// directory: `cp` puts a file under it, and `exec -i` runs a file from it. The
// binary that gets copied is the test binary itself, started in agent mode.
// Options by environment: FAKE_NO_INJECT (the copy is refused), FAKE_CP_HANG
// (the copy never finishes), FAKE_NOEXEC (nothing can be run, like a noexec
// directory). Every call is logged.
type fakeEngine struct {
	bin, root, log string
}

const fakeEngineScript = `#!/bin/bash
echo "$*" >> "$FAKE_LOG"
case "$1" in
exec)
	shift; [ "$1" = -i ] && shift; shift # the container's name
	prog="$1"; shift
	[ -n "$FAKE_NOEXEC" ] && { echo "permission denied" >&2; exit 126; }
	exec "$FAKE_ROOT$prog" "$@" ;;
cp)
	[ -n "$FAKE_NO_INJECT" ] && { echo "Error: read-only file system" >&2; exit 1; }
	[ -n "$FAKE_CP_HANG" ] && exec sleep 30
	dst="${3#*:}"
	mkdir -p "$FAKE_ROOT$(dirname "$dst")" && cp "$2" "$FAKE_ROOT$dst" && chmod 755 "$FAKE_ROOT$dst" ;;
esac
`

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	dir := t.TempDir()
	e := &fakeEngine{bin: filepath.Join(dir, "engine"), root: filepath.Join(dir, "container"), log: filepath.Join(dir, "log")}
	if err := os.WriteFile(e.bin, []byte(fakeEngineScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ROOT", e.root)
	t.Setenv("FAKE_LOG", e.log)
	t.Setenv("LSPA_TEST_MODE", "serve") // the copied test binary then runs as the agent
	return e
}

func (e *fakeEngine) count(verb string) int {
	data, _ := os.ReadFile(e.log)
	n := 0
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, verb+" ") {
			n++
		}
	}
	return n
}

func (e *fakeEngine) launcher() Launcher {
	return Launcher{Engine: e.bin, Container: "box", Dir: "/agents", CopyTimeout: 2 * time.Second}
}

// The first start puts the binary in and runs it; later ones find it there.
func TestLauncherPlantsOnceAndThenJustRuns(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	l := e.launcher()

	c, err := l.Start()
	if err != nil {
		t.Fatal(err)
	}
	if res, err := c.Run(t.Context(), req(5*time.Second, "echo", "planted")); err != nil || string(res.Stdout) != "planted\n" {
		t.Errorf("%q, %v", res.Stdout, err)
	}
	c.Close()
	entries, _ := os.ReadDir(filepath.Join(e.root, "agents"))
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), NamePrefix) || len(entries[0].Name()) != len(NamePrefix)+12 {
		t.Fatalf("the container holds %v", entries)
	}
	if n := e.count("cp"); n != 1 {
		t.Errorf("%d copies", n)
	}

	c2, err := l.Start()
	if err != nil {
		t.Fatal(err)
	}
	c2.Close()
	if n := e.count("cp"); n != 1 {
		t.Errorf("%d copies after the second start: it copied again", n)
	}
}

func TestLauncherSaysWhyTheCopyFailed(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	t.Setenv("FAKE_NO_INJECT", "1")
	_, err := e.launcher().Start()
	if err == nil || !strings.Contains(err.Error(), "copying the agent into box:/agents/"+NamePrefix) || !strings.Contains(err.Error(), "read-only file system") {
		t.Errorf("err %v", err)
	}
}

// A copy that never finishes is given up on, and the wait is bounded.
func TestLauncherBoundsTheCopy(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	t.Setenv("FAKE_CP_HANG", "1")
	l := e.launcher()
	l.CopyTimeout = 300 * time.Millisecond
	start := time.Now()
	_, err := l.Start()
	if err == nil || !strings.Contains(err.Error(), "no answer within 300ms") {
		t.Errorf("err %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

// Copied, but it cannot run (a noexec directory, another architecture).
func TestLauncherSaysWhyTheCopiedAgentWillNotRun(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	t.Setenv("FAKE_NOEXEC", "1")
	_, err := e.launcher().Start()
	if err == nil || !strings.Contains(err.Error(), "running the copied agent") || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("err %v", err)
	}
	if n := e.count("cp"); n != 1 {
		t.Errorf("%d copies", n)
	}
}

func TestLauncherWhenItCannotFindItself(t *testing.T) {
	e := newFakeEngine(t)
	l := e.launcher()
	l.Self = func() (string, error) { return "", errors.New("no executable") }
	if _, err := l.Start(); err == nil || !strings.Contains(err.Error(), "locating this binary") {
		t.Errorf("err %v", err)
	}
	l.Self = func() (string, error) { return "/no/such/binary", nil }
	if _, err := l.Start(); err == nil || !strings.Contains(err.Error(), "reading this binary") {
		t.Errorf("err %v", err)
	}
}

// The name is the binary's content: another binary is another file, so
// versions never collide.
func TestLauncherNamesTheFileByItsContent(t *testing.T) {
	dir := t.TempDir()
	a := writeFile(t, dir, "a", "one")
	b := writeFile(t, dir, "b", "two")
	a2 := writeFile(t, dir, "a2", "one")
	ha, _ := fileHash(a)
	hb, _ := fileHash(b)
	ha2, _ := fileHash(a2)
	if ha == hb || ha != ha2 || len(ha) != 12 {
		t.Errorf("hashes %q %q %q", ha, hb, ha2)
	}
}
