package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/config"
)

// runCLI runs a command the way main does and returns its exit code and what
// it wrote. Config and cache go to a throwaway directory.
func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	capture := func(f **os.File, run func()) string {
		orig := *f
		defer func() { *f = orig }()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		*f = w
		run()
		w.Close()
		var buf bytes.Buffer
		buf.ReadFrom(r)
		return buf.String()
	}
	stdout = capture(&os.Stdout, func() {
		stderr = capture(&os.Stderr, func() { code = Run(args) })
	})
	return code, stdout, stderr
}

// isolated points the config directory and the temp directory at fresh ones
// and returns the config directory (the parent of ilmek/).
func isolated(t *testing.T) string {
	t.Helper()
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("TMPDIR", t.TempDir())
	return cfg
}

func shimPath(t *testing.T, name string) string {
	t.Helper()
	dir, err := config.ShimsDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

// setup writes the defaults and a shim for every known program; each shim is a
// link to the binary that ran the command, and a second sync changes nothing.
func TestSetupThenSync(t *testing.T) {
	isolated(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	names, err := config.AllKnownBinaryNames("")
	if err != nil || len(names) == 0 {
		t.Fatalf("no programs after setup: %v %v", names, err)
	}
	for _, n := range names {
		if got, err := os.Readlink(shimPath(t, n)); err != nil || got != self {
			t.Errorf("shim %s: points at %q (%v), want %q", n, got, err, self)
		}
	}
	if code, out, _ := runCLI(t, "sync"); code != 0 || !strings.Contains(out, "already up to date") {
		t.Errorf("second sync: code %d, %q", code, out)
	}
}

func TestSubcommandHelpExitsZeroOnStdout(t *testing.T) {
	for _, args := range [][]string{
		{"setup", "--help"},
		{"init", "--help"},
		{"sync", "-h"},
		{"up", "--help"},
		{"down", "-h"},
		{"status", "--help"},
		{"doctor", "--help"},
		{"run", "--help"},
		{"clean", "--help"},
		{"version", "-h"},
	} {
		code, out, errOut := runCLI(t, args...)
		if code != 0 || !strings.Contains(out, "Usage:") || errOut != "" {
			t.Errorf("%v: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

// A link left by an older install is repaired; a real file is never replaced.
func TestSyncRepairsLinksButNeverFiles(t *testing.T) {
	isolated(t)
	runCLI(t, "setup")
	names, _ := config.AllKnownBinaryNames("")
	stale, file := shimPath(t, names[0]), shimPath(t, names[1])
	self, _ := os.Executable()

	os.Remove(stale)
	if err := os.Symlink("/somewhere/old/ilmek", stale); err != nil {
		t.Fatal(err)
	}
	os.Remove(file)
	if err := os.WriteFile(file, []byte("mine\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, "sync")
	if got, _ := os.Readlink(stale); got != self {
		t.Errorf("the stale link was not repaired: %q", got)
	}
	if data, _ := os.ReadFile(file); string(data) != "mine\n" {
		t.Errorf("a real file was overwritten: %q", data)
	}
	if code == 0 {
		t.Errorf("sync succeeded with a file in the way: %q", out)
	}
	if !strings.Contains(errOut, names[1]) {
		t.Errorf("the error does not say which program: %q", errOut)
	}
}

// A file of yours in the way of one shim must not keep the others from being
// made: every program after it would be left without one, silently.
func TestSyncMakesTheOtherShimsAroundAFileInTheWay(t *testing.T) {
	isolated(t)
	runCLI(t, "setup")
	names, _ := config.AllKnownBinaryNames("")
	if len(names) < 3 {
		t.Fatalf("need at least three default programs for this test, have %v", names)
	}
	middle := names[1]
	if err := os.Remove(shimPath(t, middle)); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{names[0], names[2]} { // ones that must be remade
		if err := os.Remove(shimPath(t, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(shimPath(t, middle), []byte("mine\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runCLI(t, "sync")
	if code == 0 {
		t.Error("sync succeeded with a file in the way")
	}
	for _, n := range []string{names[0], names[2]} {
		if _, err := os.Readlink(shimPath(t, n)); err != nil {
			t.Errorf("%s was not made, although only %s was in the way: %v", n, middle, err)
		}
	}
	if !strings.Contains(errOut, "left alone") || !strings.Contains(errOut, middle) {
		t.Errorf("the message does not say what was left alone and what to do: %q", errOut)
	}
	if strings.Contains(errOut, "file exists") {
		t.Errorf("the message is a system error, not an explanation: %q", errOut)
	}
}

// A project's .ilmek.toml can come from a repository you did not
// write. A program name that climbs out of the shims directory must stop
// `sync` before it creates anything.
func TestSyncRefusesNamesThatEscapeTheShimsDir(t *testing.T) {
	cfg := isolated(t)
	runCLI(t, "setup")
	project := t.TempDir()
	toml := "[universal]\nmount = \"/w\"\nlsps = [\"../../escaped\"]\n"
	if err := os.WriteFile(filepath.Join(project, config.ProjectConfigFile), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runCLI(t, "sync", "--project", project)
	if code == 0 {
		t.Error("sync accepted a name with ../ in it")
	}
	if !strings.Contains(errOut, "not a usable program name") {
		t.Errorf("unexpected message: %q", errOut)
	}
	if _, err := os.Lstat(filepath.Join(cfg, "escaped")); err == nil {
		t.Error("a link was created outside the shims directory")
	}
}

func TestCleanRemovesTheCacheAndIsRepeatable(t *testing.T) {
	isolated(t)
	cache := filepath.Join(os.TempDir(), "ilmek-cache", "c1")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "f.h"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // the second time there is nothing to remove
		if code, _, errOut := runCLI(t, "clean"); code != 0 {
			t.Fatalf("clean #%d: code %d: %s", i+1, code, errOut)
		}
	}
	if _, err := os.Stat(cache); err == nil {
		t.Error("the cache is still there")
	}
}

// `run` replaces the process on success, so only its refusals can be tested
// here - which is where a mistake must not start anything.
func TestRunRefusals(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "run"); code != 1 || !strings.Contains(errOut, "usage") {
		t.Errorf("run without a command: code %d, %q", code, errOut)
	}
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: %s", errOut)
	}
	if code, _, errOut := runCLI(t, "run", "no-such-editor-xyz"); code != 1 || !strings.Contains(errOut, "no-such-editor-xyz") {
		t.Errorf("run with an unknown editor: code %d, %q", code, errOut)
	}
}
