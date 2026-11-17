package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The dev environment's own scripts: dev-entrypoint.sh keeps the tools in
// /go/bin in line with the recipe in git, and dev-sync-tools.sh does the work.
// They are run for real, in a copy of the repository in a temporary directory,
// with a `go` and a `golangci-lint` that only record what they were asked to do,
// and with the tools directory set by LSP_ADAPTER_BIN_DIR, so that these tests
// can never touch the real /go/bin of the container they run in.

type devEnv struct {
	t    *testing.T
	repo string // the copy of the repository
	bin  string // stands for /go/bin
	fake string // the fake programs, first on PATH
	log  string // what they were asked to do
	env  []string
}

func newDevEnv(t *testing.T) *devEnv {
	t.Helper()
	root := t.TempDir()
	e := &devEnv{t: t, repo: filepath.Join(root, "repo"), bin: filepath.Join(root, "bin"),
		fake: filepath.Join(root, "fake"), log: filepath.Join(root, "calls.log")}
	for _, d := range []string{e.repo, e.bin, e.fake} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// the real scripts and the real files that make up the recipe
	for _, f := range []string{"dev-entrypoint.sh", "dev-sync-tools.sh", "tools/go.mod", "tools/go.sum",
		"tools/gopls/go.mod", "tools/gopls/go.sum", "tools/govulncheck/go.mod", "tools/govulncheck/go.sum"} {
		data, err := os.ReadFile(f)
		if os.IsNotExist(err) {
			continue // a go.sum that is not there yet
		}
		if err != nil {
			t.Fatal(err)
		}
		e.write(filepath.Join(e.repo, f), string(data), 0o755)
	}
	// the version of golangci-lint the script pins: the fake one reports it, so that
	// the script does not try to download anything
	script, err := os.ReadFile("dev-sync-tools.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`GOLANGCI_LINT_VERSION="v([0-9.]+)"`).FindSubmatch(script)
	if m == nil {
		t.Fatal("no GOLANGCI_LINT_VERSION in dev-sync-tools.sh")
	}
	e.write(filepath.Join(e.bin, "golangci-lint"), "#!/bin/sh\necho \"golangci-lint has version "+string(m[1])+" built with go1.27.0 from x on y\"\n", 0o755)
	e.write(filepath.Join(e.fake, "go"), `#!/bin/sh
echo "go $*" >> "$FAKE_LOG"
if [ "$1" = env ]; then echo "${FAKE_GO_VERSION:-go1.27.4}"; exit 0; fi
if [ "$1" = -C ]; then
	if [ -n "$FAKE_GO_FAIL" ]; then echo "fake go: the network is down" >&2; exit 1; fi
	case "$2" in
	tools) touch "$LSP_ADAPTER_BIN_DIR/goimports" "$LSP_ADAPTER_BIN_DIR/golangci-lint-langserver" ;;
	tools/gopls) touch "$LSP_ADAPTER_BIN_DIR/gopls" ;;
	tools/govulncheck) touch "$LSP_ADAPTER_BIN_DIR/govulncheck" ;;
	esac
	exit 0
fi
`, 0o755)
	e.env = []string{"PATH=" + e.fake + ":" + os.Getenv("PATH"), "LSP_ADAPTER_BIN_DIR=" + e.bin, "FAKE_LOG=" + e.log}
	return e
}

func (e *devEnv) write(path, content string, mode os.FileMode) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		e.t.Fatal(err)
	}
}

// run runs a script of the copy with extra environment ("NAME=value") and
// returns what it printed on its standard output and standard error, and
// whether it succeeded.
func (e *devEnv) run(extraEnv []string, script string, args ...string) (stdout, stderr string, ok bool) {
	e.t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join(e.repo, script)}, args...)...)
	cmd.Env = append(append(os.Environ(), e.env...), extraEnv...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err == nil
}

// installs is how many times the tools have been installed so far (three per
// sync: one for each tools module).
func (e *devEnv) installs() int {
	e.t.Helper()
	data, err := os.ReadFile(e.log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return strings.Count(string(data), " install tool")
}

func (e *devEnv) start(extraEnv ...string) (stdout, stderr string, ok bool) {
	e.t.Helper()
	return e.run(extraEnv, "dev-entrypoint.sh", "echo", "started")
}

func (e *devEnv) mustStart(extraEnv ...string) {
	e.t.Helper()
	out, errOut, ok := e.start(extraEnv...)
	if !ok || !strings.Contains(out, "started") {
		e.t.Fatalf("the container did not start: ok=%v stdout=%q stderr=%q", ok, out, errOut)
	}
	// a sync that failed is not what a test about a successful one means
	if strings.Contains(errOut, "WARNING") {
		e.t.Fatalf("the sync failed, and the test did not ask for that:\n%s", errOut)
	}
}

// expectSync checks that a start made exactly one sync, or none.
func (e *devEnv) expectSync(what string, wantSyncs int, extraEnv ...string) {
	e.t.Helper()
	before := e.installs()
	e.mustStart(extraEnv...)
	if got := (e.installs() - before) / 3; got != wantSyncs {
		e.t.Errorf("%s: %d syncs, want %d", what, got, wantSyncs)
	}
}

// --- the cases --------------------------------------------------------------

func TestAFirstStartInstallsTheToolsAndAnUnchangedRestartDoesNothing(t *testing.T) {
	e := newDevEnv(t)
	e.expectSync("a new environment", 1)
	for _, tool := range []string{"gopls", "goimports", "golangci-lint-langserver", "govulncheck", ".recipe-stamp"} {
		if _, err := os.Stat(filepath.Join(e.bin, tool)); err != nil {
			t.Errorf("%s was not installed: %v", tool, err)
		}
	}
	e.expectSync("a restart with nothing changed", 0)
	e.expectSync("another restart", 0)
}

// The weakness this exists to remove: a pin that is bumped must reach the tools
// at the next start, with nothing to remember to run.
func TestEveryKindOfRecipeChangeIsAppliedAtTheNextStart(t *testing.T) {
	for name, change := range map[string]func(e *devEnv) (extraEnv []string){
		"a change in tools/go.mod": func(e *devEnv) []string {
			appendTo(t, filepath.Join(e.repo, "tools/go.mod"), "\n// bumped\n")
			return nil
		},
		"a change in tools/gopls/go.mod": func(e *devEnv) []string {
			appendTo(t, filepath.Join(e.repo, "tools/gopls/go.mod"), "\n// bumped\n")
			return nil
		},
		"a go.sum that appears (a module populated)": func(e *devEnv) []string {
			e.write(filepath.Join(e.repo, "tools/govulncheck/go.sum"), "golang.org/x/vuln v1 h1:abc=\n", 0o644)
			return nil
		},
		"a bumped golangci-lint pin in the script": func(e *devEnv) []string {
			path := filepath.Join(e.repo, "dev-sync-tools.sh")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			bumped := regexp.MustCompile(`GOLANGCI_LINT_VERSION="v[0-9.]+"`).ReplaceAllString(string(data), `GOLANGCI_LINT_VERSION="v2.99.0"`)
			e.write(path, bumped, 0o755)
			// the fake reports the new version, so that no download is attempted
			e.write(filepath.Join(e.bin, "golangci-lint"), "#!/bin/sh\necho 'golangci-lint has version 2.99.0 built with go1.27.0'\n", 0o755)
			return nil
		},
		"a newer Go (a pulled image)": func(e *devEnv) []string { return []string{"FAKE_GO_VERSION=go1.27.9"} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDevEnv(t)
			e.expectSync("a new environment", 1)
			e.expectSync("unchanged", 0)
			extra := change(e)
			e.expectSync("after the change", 1, extra...)
			e.expectSync("a restart after that", 0, extra...)
		})
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A tool that is missing outright is installed again even when the stored
// fingerprint still matches.
func TestADeletedToolIsInstalledAgain(t *testing.T) {
	e := newDevEnv(t)
	e.expectSync("a new environment", 1)
	if err := os.Remove(filepath.Join(e.bin, "gopls")); err != nil {
		t.Fatal(err)
	}
	e.expectSync("after deleting a tool", 1)
	if _, err := os.Stat(filepath.Join(e.bin, "gopls")); err != nil {
		t.Errorf("gopls is still missing: %v", err)
	}
	e.expectSync("a restart after that", 0)
}

// Running the sync by hand always syncs, and --if-changed is the quiet one.
func TestSyncByHandAlwaysSyncs(t *testing.T) {
	e := newDevEnv(t)
	e.expectSync("a new environment", 1)
	before := e.installs()
	if out, errOut, ok := e.run(nil, "dev-sync-tools.sh"); !ok || !strings.Contains(out, "tools synced to current recipe") {
		t.Fatalf("sync by hand: ok=%v stdout=%q stderr=%q", ok, out, errOut)
	}
	if (e.installs()-before)/3 != 1 {
		t.Errorf("a sync by hand with an unchanged recipe did not sync")
	}
	before = e.installs()
	if out, _, ok := e.run(nil, "dev-sync-tools.sh", "--if-changed"); !ok || out != "" || e.installs() != before {
		t.Errorf("--if-changed with nothing changed must say nothing and install nothing: ok=%v stdout=%q", ok, out)
	}
}

// A sync that fails must not keep the container from starting, must say so in
// words, and must be tried again at the next start: the fingerprint is only
// stored after a sync succeeded.
func TestAFailedSyncWarnsStartsAnywayAndIsRetried(t *testing.T) {
	e := newDevEnv(t)
	_, errOut, ok := e.start("FAKE_GO_FAIL=1")
	if !ok {
		t.Fatalf("the container must still start: %q", errOut)
	}
	for _, want := range []string{"the network is down", "WARNING", "out of date", "dev-sync-tools.sh"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("the warning lacks %q:\n%s", want, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(e.bin, ".recipe-stamp")); err == nil {
		t.Error("a fingerprint was stored for a sync that failed")
	}
	e.expectSync("the next start, with the network back", 1)
	e.expectSync("and then", 0)

	// the same when only a change failed to apply: the old tools stay, the next start retries
	appendTo(t, filepath.Join(e.repo, "tools/go.mod"), "\n// bumped\n")
	if _, errOut, ok := e.start("FAKE_GO_FAIL=1"); !ok || !strings.Contains(errOut, "WARNING") {
		t.Errorf("a failed update: ok=%v stderr=%q", ok, errOut)
	}
	e.expectSync("the next start", 1)
}

// What the entrypoint is asked to run is run, and with nothing asked it stays up.
func TestTheEntrypointRunsWhatItIsGiven(t *testing.T) {
	e := newDevEnv(t)
	out, _, ok := e.run(nil, "dev-entrypoint.sh", "sh", "-c", "echo $0-$1", "a", "b")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if !ok || lines[len(lines)-1] != "a-b" {
		t.Errorf("ok=%v stdout=%q", ok, out)
	}
	data, err := os.ReadFile("dev-entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "set -- sleep infinity") {
		t.Error("with nothing to run, the entrypoint must stay up (sleep infinity)")
	}
}

// A download that fails must not leave its temporary directory behind: the
// script runs at every container start, and a start without network is normal.
func TestAFailedDownloadLeavesNoTemporaryFiles(t *testing.T) {
	e := newDevEnv(t)
	tmp := t.TempDir()
	// golangci-lint is not there, so the script downloads it; the download fails
	if err := os.Remove(filepath.Join(e.bin, "golangci-lint")); err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(e.fake, "curl"), "#!/bin/sh\necho 'curl: (6) could not resolve host' >&2\nexit 6\n", 0o755)
	_, errOut, ok := e.start("TMPDIR=" + tmp)
	if !ok || !strings.Contains(errOut, "WARNING") {
		t.Fatalf("a failed download must warn and still start: ok=%v stderr=%q", ok, errOut)
	}
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the failed download left %d file(s) in the temporary directory: %v", len(left), left)
	}
}
