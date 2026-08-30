package matcache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeEngine writes a minimal fake podman/docker CLI whose `cp
// <container>:<src> <dst>` just writes a fixed marker string to dst,
// logging every invocation to LOGFILE so tests can assert how many times
// (and with what arguments) it was actually called.
func writeFakeEngine(t *testing.T) (bin, logFile string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "podman")
	script := `#!/bin/sh
if [ "$1" = "cp" ]; then
	echo "cp $2 $3" >> "$LOGFILE"
	echo "fake file contents" > "$3"
	exit 0
fi
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile = filepath.Join(dir, "log")
	return bin, logFile
}

func TestEnsureLocalCopiesFile(t *testing.T) {
	bin, logFile := writeFakeEngine(t)
	os.Setenv("LOGFILE", logFile)
	defer os.Unsetenv("LOGFILE")

	// isolate the cache root under a temp dir instead of the real /tmp
	// default so tests don't touch (or collide with) a real cache
	t.Setenv("TMPDIR", t.TempDir())

	c := New(bin, "mycontainer")
	local, err := c.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}

	want := filepath.Join(Root("mycontainer"), "/usr/include/stdio.h")
	if local != want {
		t.Errorf("got %q, want %q", local, want)
	}
	if _, err := os.Stat(local); err != nil {
		t.Errorf("expected file to exist at %s: %v", local, err)
	}

	info, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("expected mode 0644, got %o", info.Mode().Perm())
	}
}

func TestEnsureLocalIsCachedAcrossCalls(t *testing.T) {
	bin, logFile := writeFakeEngine(t)
	os.Setenv("LOGFILE", logFile)
	defer os.Unsetenv("LOGFILE")
	t.Setenv("TMPDIR", t.TempDir())

	c := New(bin, "mycontainer")
	if _, err := c.EnsureLocal("/usr/include/stdio.h"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EnsureLocal("/usr/include/stdio.h"); err != nil {
		t.Fatal(err)
	}

	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	count := strings.Count(string(logBytes), "cp ")
	if count != 1 {
		t.Errorf("expected exactly 1 podman cp invocation for a repeated path, got %d:\n%s", count, logBytes)
	}
}

func TestEnsureLocalSamePathIsDeterministic(t *testing.T) {
	bin, logFile := writeFakeEngine(t)
	os.Setenv("LOGFILE", logFile)
	defer os.Unsetenv("LOGFILE")
	t.Setenv("TMPDIR", t.TempDir())

	// A fresh Cache instance (simulating a new shim/session) for the same
	// container must resolve the same container path to the same host
	// path - no registry needed, it's purely structural.
	a := New(bin, "mycontainer")
	pa, err := a.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	b := New(bin, "mycontainer")
	pb, err := b.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	if pa != pb {
		t.Errorf("same container+path produced different cache paths: %s vs %s", pa, pb)
	}
}

func TestCleanAllRemovesCacheRoot(t *testing.T) {
	bin, logFile := writeFakeEngine(t)
	os.Setenv("LOGFILE", logFile)
	defer os.Unsetenv("LOGFILE")
	t.Setenv("TMPDIR", t.TempDir())

	c := New(bin, "mycontainer")
	local, err := c.EnsureLocal("/usr/include/stdio.h")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(local); err != nil {
		t.Fatalf("precondition: cached file should exist: %v", err)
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
