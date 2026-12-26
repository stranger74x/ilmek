package agent

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeEngine is a stand-in for the container engine, with "the container" a
// directory: `cp - <ctr>:<dir>` extracts a tar stream into it, `exec -i` runs a
// file from it, and `inspect` / `image inspect` return the container's image
// and architecture. Options by environment: FAKE_NO_INJECT, FAKE_CP_HANG,
// FAKE_NOEXEC, FAKE_ARCH. Every call is logged.
type fakeEngine struct {
	bin, root, log string
}

const fakeEngineScript = `#!/bin/bash
echo "$*" >> "$FAKE_LOG"
case "$1" in
inspect)
	[ -n "$FAKE_EMPTY_IMAGE" ] && exit 0
	echo "sha256:fakeimage" ;;
image)
	echo "${FAKE_ARCH:-amd64}" ;;
exec)
	shift; [ "$1" = -i ] && shift; shift # the container's name
	prog="$1"; shift
	[ -n "$FAKE_NOEXEC" ] && { echo "permission denied" >&2; exit 126; }
	exec "$FAKE_ROOT$prog" "$@" ;;
cp)
	[ -n "$FAKE_NO_INJECT" ] && { echo "Error: read-only file system" >&2; exit 1; }
	[ -n "$FAKE_CP_HANG" ] && exec sleep 30
	dst="${3#*:}"
	mkdir -p "$FAKE_ROOT$dst" && tar -xf - -C "$FAKE_ROOT$dst" ;;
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

func selfBytes(t *testing.T) func(string) ([]byte, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return func(string) ([]byte, error) { return data, nil }
}

func (e *fakeEngine) launcher(t *testing.T) Launcher {
	t.Helper()
	return Launcher{
		Engine:      e.bin,
		Container:   "box",
		Dir:         "/agents",
		Binary:      selfBytes(t),
		CopyTimeout: 2 * time.Second,
	}
}

// The first start puts the binary in and runs it; later ones find it there.
func TestLauncherPlantsOnceAndThenJustRuns(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	l := e.launcher(t)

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
	if info, err := entries[0].Info(); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Errorf("copied agent mode = %v, %v; want executable", info.Mode(), err)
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
	_, err := e.launcher(t).Start()
	if err == nil || !strings.Contains(err.Error(), "copying the agent into box:/agents/"+NamePrefix) || !strings.Contains(err.Error(), "read-only file system") {
		t.Errorf("err %v", err)
	}
}

// A copy that never finishes is given up on, and the wait is bounded.
func TestLauncherBoundsTheCopy(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	t.Setenv("FAKE_CP_HANG", "1")
	l := e.launcher(t)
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

// Copied, but it cannot run (a noexec directory).
func TestLauncherSaysWhyTheCopiedAgentWillNotRun(t *testing.T) {
	quickTimeouts(t)
	e := newFakeEngine(t)
	t.Setenv("FAKE_NOEXEC", "1")
	_, err := e.launcher(t).Start()
	if err == nil || !strings.Contains(err.Error(), "running the copied agent") || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("err %v", err)
	}
	if n := e.count("cp"); n != 1 {
		t.Errorf("%d copies", n)
	}
}

func TestLauncherDetectsArchAndReportsErrors(t *testing.T) {
	e := newFakeEngine(t)
	t.Setenv("FAKE_ARCH", "aarch64")
	var gotArch string
	l := e.launcher(t)
	l.Binary = func(arch string) ([]byte, error) {
		gotArch = arch
		return nil, &UnsupportedArchError{Arch: arch}
	}
	_, err := l.Start()
	var ua *UnsupportedArchError
	if !errors.As(err, &ua) || gotArch != "arm64" {
		t.Errorf("gotArch=%q, err=%v; want arm64 and UnsupportedArchError", gotArch, err)
	}

	t.Setenv("FAKE_EMPTY_IMAGE", "1")
	if _, err := e.launcher(t).Start(); err == nil || !strings.Contains(err.Error(), "empty image id") {
		t.Errorf("empty image id: err=%v", err)
	}
}

func TestMakeAgentTarSetsMode0755(t *testing.T) {
	payload := []byte("fake-elf-bytes")
	r, err := newAgentTarReader(NamePrefix+"0123456789ab", payload)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(r)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	if hdr.Name != NamePrefix+"0123456789ab" || hdr.Mode != 0o755 || hdr.Typeflag != tar.TypeReg || hdr.ModTime.IsZero() {
		t.Errorf("unexpected tar header: %+v", hdr)
	}
	got, err := io.ReadAll(tr)
	if err != nil || !bytes.Equal(got, payload) {
		t.Errorf("payload = %q, %v", got, err)
	}
	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("expected io.EOF after single entry, got %v", err)
	}
}

// The name is the binary's content: another binary is another file, so
// versions never collide.
func TestLauncherNamesTheFileByItsContent(t *testing.T) {
	ha := bytesHash([]byte("one"))
	hb := bytesHash([]byte("two"))
	ha2 := bytesHash([]byte("one"))
	if ha == hb || ha != ha2 || len(ha) != 12 {
		t.Errorf("hashes %q %q %q", ha, hb, ha2)
	}
}
