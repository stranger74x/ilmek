package matcache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
if [ "$1" = "cp" ] && [ "$3" = "-" ]; then
	echo "cp $2" >> "$LOGFILE"
	full="$FAKE_ROOT${2#*:}"
	if [ ! -e "$full" ] && [ ! -L "$full" ]; then
		echo "Error: no such file or directory" >&2
		exit 125
	fi
	exec tar -C "$(dirname "$full")" -cf - "$(basename "$full")"
fi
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

func (f fakeContainer) calls(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(f.logFile)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "cp ")
}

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
