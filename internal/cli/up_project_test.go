package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/naming"
)

// Helpers: a project directory under a temp "home", so no real .git above it
// can change the result.
func projectUnderTempHome(t *testing.T) (home, cfg string) {
	t.Helper()
	cfg = isolated(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	fakeEngine(t, cfg)
	return home, cfg
}

func mustMkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// In a project with no marker, up plants the project file after the container
// started and down removes it again while it is unchanged. A second up finds the
// file as the marker and writes nothing more.
func TestUpPlantsTheProjectFileAndDownRemovesIt(t *testing.T) {
	home, _ := projectUnderTempHome(t)
	project := mustMkdir(t, filepath.Join(home, "plain"))
	file := filepath.Join(project, config.ProjectConfigFile)

	code, out, errOut := runCLI(t, "up", "--project", project)
	if code != 0 {
		t.Fatalf("up: code %d: %s", code, errOut)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != plantedProjectFile {
		t.Fatalf("project file = %q, %v", data, err)
	}
	if !strings.Contains(out, "created "+file) || !strings.Contains(out, "no .ilmek.toml or .git above it") {
		t.Errorf("up said %q", out)
	}
	if !strings.HasPrefix(string(data), plantedProjectFileMarker) || strings.Count(string(data), "\n") > 6 {
		t.Errorf("the planted file should be a short comment: %q", data)
	}

	// up again: the file is now the marker, nothing is created
	if _, out, _ := runCLI(t, "up", "--project", project); strings.Contains(out, "created") {
		t.Errorf("the second up created something: %q", out)
	}

	code, out, errOut = runCLI(t, "down", "--project", project)
	if code != 0 || exists(file) || !strings.Contains(out, "removed "+file) {
		t.Errorf("down: code %d, file exists %v, out %q, err %q", code, exists(file), out, errOut)
	}
}

// A project with a .git needs no file: nothing is planted, so git never sees one.
func TestUpPlantsNothingInAGitProject(t *testing.T) {
	home, _ := projectUnderTempHome(t)
	repo := mustMkdir(t, filepath.Join(home, "repo"))
	mustMkdir(t, filepath.Join(repo, ".git"))
	if code, _, errOut := runCLI(t, "up", "--project", repo); code != 0 {
		t.Fatalf("up: code %d: %s", code, errOut)
	}
	if exists(filepath.Join(repo, config.ProjectConfigFile)) {
		t.Error("a file was planted in a git project")
	}
}

// The command run in a subdirectory of a project is about the whole project:
// same container name as the shim computes for the project root.
func TestUpInASubdirectoryUsesTheProjectRoot(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	repo := mustMkdir(t, filepath.Join(home, "repo"))
	mustMkdir(t, filepath.Join(repo, ".git"))
	sub := mustMkdir(t, filepath.Join(repo, "services", "api"))
	logFile := fakeEngine(t, cfg)

	code, out, errOut := runCLI(t, "up", "--project", sub)
	if code != 0 {
		t.Fatalf("up: code %d: %s", code, errOut)
	}
	want, err := naming.UniversalContainer(repo)
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(logFile)
	if !strings.Contains(string(calls), " -p "+want+" ") {
		t.Errorf("the engine was not called for the project root's container %q:\n%s", want, calls)
	}
	if !strings.Contains(out, "project: "+repo+" (.git in "+repo+")") {
		t.Errorf("up did not say which project it chose: %q", out)
	}
	if exists(filepath.Join(sub, config.ProjectConfigFile)) {
		t.Error("a file was planted in the subdirectory")
	}
}

// A .git in the home directory is no marker, so a plain project under home gets
// its own file, and the home directory itself is never made the project.
func TestUpIgnoresAGitInTheHomeDirectory(t *testing.T) {
	home, _ := projectUnderTempHome(t)
	mustMkdir(t, filepath.Join(home, ".git")) // a dotfiles repository
	project := mustMkdir(t, filepath.Join(home, "work", "plain"))

	code, out, errOut := runCLI(t, "up", "--project", project)
	if code != 0 {
		t.Fatalf("up: code %d: %s", code, errOut)
	}
	if !exists(filepath.Join(project, config.ProjectConfigFile)) || !strings.Contains(out, "project: "+project+" ") {
		t.Errorf("the project under home did not become its own project: %q", out)
	}
	if exists(filepath.Join(home, config.ProjectConfigFile)) {
		t.Error("a file was planted in the home directory")
	}
}

// down never removes what you changed, and says so only about files up wrote.
func TestDownLeavesWhatWasEdited(t *testing.T) {
	home, _ := projectUnderTempHome(t)

	// planted by up, then edited: left in place, and down says so
	edited := mustMkdir(t, filepath.Join(home, "edited"))
	if code, _, errOut := runCLI(t, "up", "--project", edited); code != 0 {
		t.Fatalf("up: %d %s", code, errOut)
	}
	file := filepath.Join(edited, config.ProjectConfigFile)
	mine := plantedProjectFile + "[my-lsp]\ncontainer = \"universal\"\nmount = \"/workspaces/{name}\"\n"
	if err := os.WriteFile(file, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI(t, "down", "--project", edited)
	if data, _ := os.ReadFile(file); code != 0 || string(data) != mine || !strings.Contains(out, "left "+file+" in place") {
		t.Errorf("edited file: code %d, content %q, out %q", code, data, out)
	}

	// written by the user from the start: not ours, not touched, not mentioned
	own := mustMkdir(t, filepath.Join(home, "own"))
	ownFile := filepath.Join(own, config.ProjectConfigFile)
	if err := os.WriteFile(ownFile, []byte("# my own routes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runCLI(t, "down", "--project", own)
	if data, _ := os.ReadFile(ownFile); code != 0 || string(data) != "# my own routes\n" || strings.Contains(out, "left") || strings.Contains(out, "removed") {
		t.Errorf("user's own file: code %d, content %q, out %q", code, data, out)
	}
}

// If the engine fails, up leaves nothing behind, and down keeps the file.
func TestFailedEngineCallsKeepTheProjectFileConsistent(t *testing.T) {
	home, _ := projectUnderTempHome(t)

	failing := mustMkdir(t, filepath.Join(home, "failing"))
	t.Setenv("FAKE_ENGINE_FAIL", "1")
	if code, _, _ := runCLI(t, "up", "--project", failing); code == 0 {
		t.Error("up succeeded although the engine failed")
	}
	if exists(filepath.Join(failing, config.ProjectConfigFile)) {
		t.Error("a failed up planted a file")
	}

	t.Setenv("FAKE_ENGINE_FAIL", "")
	kept := mustMkdir(t, filepath.Join(home, "kept"))
	if code, _, errOut := runCLI(t, "up", "--project", kept); code != 0 {
		t.Fatalf("up: %d %s", code, errOut)
	}
	t.Setenv("FAKE_ENGINE_FAIL", "1")
	if code, _, _ := runCLI(t, "down", "--project", kept); code == 0 {
		t.Error("down succeeded although the engine failed")
	}
	if !exists(filepath.Join(kept, config.ProjectConfigFile)) {
		t.Error("down removed the file although the container was not stopped")
	}
}

// How many times the fake engine was called.
func engineCalls(t *testing.T, logFile string) int {
	t.Helper()
	data, err := os.ReadFile(logFile)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Split(strings.TrimSpace(string(data)), "\n"))
}

// With nothing marking a directory as a project, the directory itself would be
// the project, and be mounted into the container: for the home directory that
// is everything you have. up refuses before it starts anything, and plants
// nothing. A .ilmek.toml there, written on purpose, is a marker, and
// allowed; down is never refused, so that a container can always be stopped.
func TestUpRefusesTheHomeDirectoryAsAProject(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	logFile := fakeEngine(t, cfg)

	code, out, errOut := runCLI(t, "up", "--project", home)
	if code == 0 || !strings.Contains(errOut, "refusing to use "+home+" as a project") || !strings.Contains(errOut, "your home directory") {
		t.Fatalf("code %d, stdout %q, stderr %q: want a refusal", code, out, errOut)
	}
	if n := engineCalls(t, logFile); n != 0 {
		t.Errorf("the engine was called %d times before the refusal", n)
	}
	if exists(filepath.Join(home, config.ProjectConfigFile)) {
		t.Error("a project file was planted in the home directory")
	}
	// a subdirectory of home is fine, and is not mistaken for home
	sub := mustMkdir(t, filepath.Join(home, "work", "plain"))
	if code, _, errOut := runCLI(t, "up", "--project", sub); code != 0 {
		t.Errorf("up in a subdirectory of home: code %d: %s", code, errOut)
	}

	// a project file in home that someone wrote on purpose is a marker: allowed
	if err := os.WriteFile(filepath.Join(home, config.ProjectConfigFile), []byte("# on purpose\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := engineCalls(t, logFile)
	if code, _, errOut := runCLI(t, "up", "--project", home); code != 0 || engineCalls(t, logFile) != before+1 {
		t.Errorf("up with a project file in home: code %d: %s", code, errOut)
	}
}

func TestDownIsNeverRefusedForTheHomeDirectory(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	logFile := fakeEngine(t, cfg)
	if code, _, errOut := runCLI(t, "down", "--project", home); code != 0 || engineCalls(t, logFile) != 1 {
		t.Errorf("down in home: code %d: %s (engine calls %d)", code, errOut, engineCalls(t, logFile))
	}
}

// A project path that is not a directory is refused before the engine is
// touched, for every command that starts or lists something for a project.
func TestAProjectThatIsNotADirectoryIsRefusedBeforeAnythingStarts(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	logFile := fakeEngine(t, cfg)
	work := mustMkdir(t, filepath.Join(home, "work"))
	file := filepath.Join(work, "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(work, "typo")

	for _, cmd := range []string{"up", "status", "sync"} {
		for path, want := range map[string]string{missing: "no such directory", file: "is not a directory"} {
			code, _, errOut := runCLI(t, cmd, "--project", path)
			if code == 0 || !strings.Contains(errOut, cmd+": --project "+path) || !strings.Contains(errOut, want) {
				t.Errorf("%s --project %s: code %d, stderr %q, want %q", cmd, path, code, errOut, want)
			}
		}
	}
	if n := engineCalls(t, logFile); n != 0 {
		t.Errorf("the engine was called %d times for projects that do not exist", n)
	}
	if exists(missing) || exists(filepath.Join(file, config.ProjectConfigFile)) {
		t.Error("something was created for a project that does not exist")
	}

	// down is the exception: a container whose project is gone must be stoppable
	if code, _, errOut := runCLI(t, "down", "--project", missing); code != 0 || engineCalls(t, logFile) != 1 {
		t.Errorf("down for a deleted project: code %d: %s (engine calls %d)", code, errOut, engineCalls(t, logFile))
	}
}
