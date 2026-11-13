package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lsp-adapter/internal/config"
	"lsp-adapter/internal/naming"
)

// Helpers: a project directory under a temp "home", so no real .git above it
// can change the result.
func projectUnderTempHome(t *testing.T) (home, cfg string) {
	t.Helper()
	cfg = isolated(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	if code, _, errOut := runCLI(t, "init"); code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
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
	if !strings.Contains(out, "created "+file) || !strings.Contains(out, "no .lsp-adapter.toml or .git above it") {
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
