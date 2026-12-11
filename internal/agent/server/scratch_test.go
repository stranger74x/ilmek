//go:build linux

package server

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

// --- helpers ---------------------------------------------------------------

// useScratchList points the list of copies at a directory of the test's own.
func useScratchList(t *testing.T) string {
	t.Helper()
	old := scratchRoot
	scratchRoot = filepath.Join(t.TempDir(), "list")
	t.Cleanup(func() { scratchRoot = old })
	return scratchRoot
}

// runOnCopy runs argv on a copy of the file realPath with the text in, the way
// a request with a copyOf does, and returns what the helper answers.
func runOnCopy(t *testing.T, realPath, in string, timeout time.Duration, argv ...string) (status byte, exit int, stdout, stderr []byte, msg string) {
	t.Helper()
	st, payload := runCommand(context.Background(), proto.RunSpec{
		Timeout: timeout, Dir: filepath.Dir(realPath), CopyOf: realPath, Argv: argv, Stdin: []byte(in),
	})
	if st != proto.StatusOK && st != proto.StatusTimeout {
		return st, 0, nil, nil, string(payload)
	}
	exit, stdout, stderr, err := proto.DecodeRunResult(payload)
	if err != nil {
		t.Fatal(err)
	}
	return st, exit, stdout, stderr, ""
}

// names is what is in dir.
func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// upper makes a file's text upper case, in place, the way an editing tool does.
const upper = `tr a-z A-Z <"$1" >"$1.part" && mv "$1.part" "$1"`

// --- what the command is given ---------------------------------------------

func TestRunOnACopyGivesTheCopyBackAndLeavesTheFileAlone(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "main.go")
	if err := os.WriteFile(real, []byte("the saved file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, exit, out, _, msg := runOnCopy(t, real, "abc\n", 5*time.Second, "sh", "-c", upper, "sh", "{file}")
	if st != proto.StatusOK || exit != 0 || string(out) != "ABC\n" {
		t.Fatalf("status %d, exit %d, stdout %q, %s", st, exit, out, msg)
	}
	if data, _ := os.ReadFile(real); string(data) != "the saved file\n" {
		t.Errorf("the real file was changed: %q", data)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "main.go" {
		t.Errorf("the directory holds %q afterwards, want only main.go", got)
	}
}

// The copy is next to the real file, so that the command finds its
// configuration the way it would for the real one, and its name has the fixed
// prefix, a random part, and the file's own name at the end.
func TestTheCopyIsNextToTheFileWithAPredictableName(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "sub dir", "Dockerfile.dev")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	// the command says where its copy is, by writing that into the copy itself
	st, exit, out, _, msg := runOnCopy(t, real, "x", 5*time.Second, "sh", "-c", `printf %s "$1" >"$1"`, "sh", "{file}")
	if st != proto.StatusOK || exit != 0 {
		t.Fatalf("status %d, exit %d, %s", st, exit, msg)
	}
	got := string(out)
	if filepath.Dir(got) != filepath.Dir(real) || !filepath.IsAbs(got) {
		t.Errorf("the copy was at %q, want it in %q", got, filepath.Dir(real))
	}
	if !regexp.MustCompile(`^` + regexp.QuoteMeta(proto.ScratchPrefix) + `[0-9a-f]{32}-Dockerfile\.dev$`).MatchString(filepath.Base(got)) {
		t.Errorf("the copy's name is %q", filepath.Base(got))
	}
}

// The prefix is what a project lists in its .gitignore: it must match the
// copies and never the project's own .ilmek.toml.
func TestThePrefixCanBeIgnoredWithoutIgnoringTheProjectFile(t *testing.T) {
	pattern := proto.ScratchPrefix + "*"
	for name, want := range map[string]bool{
		proto.ScratchPrefix + strings.Repeat("a", 32) + "-main.go": true,
		".ilmek.toml": false, ".ilmek": false, "main.go": false,
	} {
		if got, _ := path.Match(pattern, name); got != want {
			t.Errorf("%q matches %q: %v, want %v", pattern, name, got, want)
		}
	}
}

// The copy can hold an unsaved buffer: only its owner may read it.
func TestTheCopyIsReadableByItsOwnerOnly(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	st, exit, out, _, msg := runOnCopy(t, filepath.Join(dir, "a.env"), "TOKEN=x\n", 5*time.Second, "sh", "-c", `stat -c %a "$1" >"$1"`, "sh", "{file}")
	if st != proto.StatusOK || exit != 0 || string(out) != "600\n" {
		t.Errorf("status %d, exit %d, mode %q, %s", st, exit, out, msg)
	}
}

func TestTheCommandRunsInTheGivenDirectoryAndReadsNothing(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "a.txt")
	// reading standard input would block forever if it were not empty
	st, exit, out, _, msg := runOnCopy(t, real, "text", 5*time.Second, "sh", "-c", `pwd >"$1"; cat >>"$1"`, "sh", "{file}")
	if st != proto.StatusOK || exit != 0 {
		t.Fatalf("status %d, exit %d, %s", st, exit, msg)
	}
	wd, _ := filepath.EvalSymlinks(dir)
	if string(out) != wd+"\n" {
		t.Errorf("the command saw %q, want its directory %q and an empty standard input", out, wd)
	}
}

// --- every way it can end removes the copy ----------------------------------

func TestTheCopyIsRemovedWhateverHappens(t *testing.T) {
	for name, tc := range map[string]struct {
		argv       []string
		timeout    time.Duration
		wantStatus byte
		wantExit   int
	}{
		"a command that fails":        {[]string{"sh", "-c", `echo broken >&2; exit 3`, "sh", "{file}"}, 5 * time.Second, proto.StatusOK, 3},
		"a command that times out":    {[]string{"sh", "-c", `sleep 30`, "sh", "{file}"}, 150 * time.Millisecond, proto.StatusTimeout, 0},
		"a command that is not there": {[]string{"no-such-formatter-xyz", "{file}"}, 5 * time.Second, proto.StatusErr, 0},
	} {
		t.Run(name, func(t *testing.T) {
			useScratchList(t)
			dir := t.TempDir()
			real := filepath.Join(dir, "a.go")
			st, exit, out, _, _ := runOnCopy(t, real, "x\n", tc.timeout, tc.argv...)
			if st != tc.wantStatus || (st == proto.StatusOK && exit != tc.wantExit) {
				t.Errorf("status %d, exit %d, want %d, %d", st, exit, tc.wantStatus, tc.wantExit)
			}
			if len(out) != 0 {
				t.Errorf("a failed command's output was handed on: %q", out)
			}
			if got := names(t, dir); len(got) != 0 {
				t.Errorf("left behind: %q", got)
			}
			if got := names(t, scratchRoot+"/"+filepath.Base(ownScratchDir())); len(got) != 0 {
				t.Errorf("the list still has %q", got)
			}
		})
	}
}

func TestTheCopyIsRemovedWhenTheRunIsCancelled(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan byte)
	go func() {
		st, _ := runCommand(ctx, proto.RunSpec{Timeout: 30 * time.Second, Dir: dir, CopyOf: filepath.Join(dir, "a.go"),
			Argv: []string{"sh", "-c", `sleep 30`, "sh", "{file}"}, Stdin: []byte("x")})
		done <- st
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case st := <-done:
		if st != proto.StatusErr {
			t.Errorf("status %d, want %d (cancelled)", st, proto.StatusErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not stop")
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left behind: %q", got)
	}
}

// --- what is read back is checked ------------------------------------------

func TestACommandThatRemovesItsCopyIsToldSo(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	st, _, _, _, msg := runOnCopy(t, filepath.Join(dir, "a.go"), "x\n", 5*time.Second, "sh", "-c", `rm "$1"`, "sh", "{file}")
	if st != proto.StatusErr || !strings.Contains(msg, "removed the temporary copy") || !strings.Contains(msg, "sh") {
		t.Errorf("status %d: %q", st, msg)
	}
}

// A command that swaps the copy for a link is not followed: whatever the link
// points at is neither read nor handed on, and the copy is still cleaned up.
func TestALinkInPlaceOfTheCopyIsNotFollowed(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("do not read me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _, out, _, msg := runOnCopy(t, filepath.Join(dir, "a.go"), "x\n", 5*time.Second,
		"sh", "-c", `rm "$1" && ln -s "$2" "$1"`, "sh", "{file}", secret)
	if st != proto.StatusErr || !strings.Contains(msg, "no longer a plain file") || bytes.Contains(out, []byte("read me")) {
		t.Errorf("status %d, stdout %q: %q", st, out, msg)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left behind: %q", got)
	}
	if data, _ := os.ReadFile(secret); string(data) != "do not read me\n" {
		t.Errorf("the link's target was changed: %q", data)
	}
}

// --- where it cannot be made ------------------------------------------------

func TestNoCopyWhereTheDirectoryIsMissing(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "no", "such", "dir", "a.go")
	st, _, _, _, msg := runOnCopy(t, missing, "x\n", 5*time.Second, "sh", "-c", upper, "sh", "{file}")
	if st != proto.StatusErr || !strings.Contains(msg, "could not make a temporary copy next to "+missing) ||
		!strings.Contains(msg, "needs the directory to be writable") {
		t.Errorf("status %d: %q", st, msg)
	}
	// nothing was made anywhere else instead
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("the directory holds %q", got)
	}
}

func TestNoCopyOfAWhatIsNotAFilePath(t *testing.T) {
	useScratchList(t)
	for _, bad := range []string{"relative/a.go", "/", "/dir/..", "/dir/.", "/a\x00b.go", "/dir/" + strings.Repeat("n", 250)} {
		if _, _, err := createScratch(bad, nil); err == nil {
			t.Errorf("createScratch(%q) was accepted", bad)
		}
	}
}

// --- several at once --------------------------------------------------------

// Two formats of the same file at the same time each get a copy of their own.
func TestConcurrentRunsOnOneFileDoNotMeet(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "a.go")
	const n = 8
	var wg sync.WaitGroup
	results := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := strings.Repeat(string(rune('a'+i)), 3) + "\n"
			_, _, out, _, _ := runOnCopy(t, real, in, 10*time.Second, "sh", "-c", `sleep 0.2; `+upper, "sh", "{file}")
			results[i] = string(out)
		}(i)
	}
	wg.Wait()
	for i, got := range results {
		if want := strings.ToUpper(strings.Repeat(string(rune('a'+i)), 3)) + "\n"; got != want {
			t.Errorf("run %d got %q, want %q", i, got, want)
		}
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left behind: %q", got)
	}
}

// --- copies that a helper that was killed left behind -----------------------

func TestTheListIsKeptWhileACopyExistsAndEmptiedAfter(t *testing.T) {
	root := useScratchList(t)
	dir := t.TempDir()
	path, release, err := createScratch(filepath.Join(dir, "a.go"), []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	markers := names(t, ownScratchDir())
	if len(markers) != 1 {
		t.Fatalf("the list holds %q while the copy exists, want one note (in %s)", markers, root)
	}
	if data, _ := os.ReadFile(filepath.Join(ownScratchDir(), markers[0])); string(data) != path {
		t.Errorf("the note says %q, want %q", data, path)
	}
	release()
	if _, err := os.Stat(path); err == nil {
		t.Error("the copy is still there")
	}
	if got := names(t, ownScratchDir()); len(got) != 0 {
		t.Errorf("the list still has %q", got)
	}
	finishScratchList()
	if _, err := os.Stat(ownScratchDir()); err == nil {
		t.Error("the helper's directory in the list was not removed at the end")
	}
}

func TestSweepRemovesWhatADeadHelperLeftAndNothingElse(t *testing.T) {
	root := useScratchList(t)
	dir := t.TempDir()
	stale := filepath.Join(dir, proto.ScratchPrefix+strings.Repeat("c", 32)+"-a.go")
	important := filepath.Join(dir, "important.txt") // listed, but not one of ours
	linked := filepath.Join(dir, proto.ScratchPrefix+strings.Repeat("d", 32)+"-b.go")
	target := filepath.Join(dir, "target.txt")
	live := filepath.Join(dir, proto.ScratchPrefix+strings.Repeat("e", 32)+"-c.go") // a helper that still runs
	for p, content := range map[string]string{stale: "x", important: "keep me", target: "keep me too", live: "in use"} {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, linked); err != nil {
		t.Fatal(err)
	}
	// a pid that is not running: take a child that has ended
	dead := deadPid(t)
	note := func(pid int, name, path string) {
		d := filepath.Join(root, itoa(pid))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name), []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	note(dead, "1", stale)
	note(dead, "2", important)
	note(dead, "3", linked)
	note(dead, "4", "relative/"+proto.ScratchPrefix+"x")
	note(os.Getppid(), "1", live) // the parent process is alive

	sweepScratch()

	if _, err := os.Lstat(stale); err == nil {
		t.Errorf("%s was not removed", stale)
	}
	// named like ours, but a link and not a plain file: left alone, and so is
	// whatever it points at
	if _, err := os.Lstat(linked); err != nil {
		t.Errorf("a link named like our copies was removed, but only plain files are")
	}
	for _, kept := range []string{important, target, live} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s was removed", kept)
		}
	}
	if _, err := os.Stat(filepath.Join(root, itoa(dead))); err == nil {
		t.Error("the dead helper's directory in the list was not cleaned up")
	}
	if _, err := os.Stat(filepath.Join(root, itoa(os.Getppid()))); err != nil {
		t.Error("a live helper's directory in the list was removed")
	}
}

func TestSweepWithNoListIsQuiet(t *testing.T) {
	old := scratchRoot
	scratchRoot = filepath.Join(t.TempDir(), "never-made")
	defer func() { scratchRoot = old }()
	sweepScratch() // must not panic or create anything
	if _, err := os.Stat(scratchRoot); err == nil {
		t.Error("sweeping made the list")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// deadPid is the process id of a process that has ended.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if processAlive(cmd.Process.Pid) {
		t.Skip("the id of an ended process is in use again")
	}
	return cmd.Process.Pid
}
