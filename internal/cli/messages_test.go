package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a person sees when something is wrong decides whether they can fix it
// without asking. These tests pin the cases where the message used to say too
// little, or the wrong thing.

// Before `ilmek setup`, every command that needs the config says so, and says
// what to do. `sync` used to report "up to date, 0 programs", and `up` handed
// the compose tool a file that was not there.
func TestCommandsBeforeSetupSayToRunSetup(t *testing.T) {
	isolated(t)
	project := t.TempDir()
	for _, args := range [][]string{
		{"init", "--project", project},
		{"sync", "--project", project},
		{"status", "--project", project},
		{"up", "--project", project},
		{"down", "--project", project},
		{"run", "true"},
	} {
		code, _, errOut := runCLI(t, args...)
		if code == 0 || !strings.Contains(errOut, "run `ilmek setup` first") {
			t.Errorf("%v: code %d, stderr %q: want a failure that says to run `ilmek setup` first", args, code, errOut)
		}
	}
}

// A compose file that is gone (deleted, or never written) is named, with the
// command that writes it.
func TestUpNamesAMissingComposeFile(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: %s", errOut)
	}
	compose := filepath.Join(cfg, "ilmek", "universal-compose.yaml")
	if err := os.Remove(compose); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "up", "--project", t.TempDir())
	if code == 0 || !strings.Contains(errOut, compose) || !strings.Contains(errOut, "ilmek setup") {
		t.Errorf("code %d, stderr %q: want the missing file named, and `ilmek setup`", code, errOut)
	}
}

// status cannot know the state of a container when there is no engine to ask,
// and must not say "stopped".
func TestStatusWithoutAnEngineSaysUnknownNotStopped(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: %s", errOut)
	}
	t.Setenv("PATH", t.TempDir()) // nothing in it: no podman
	code, out, errOut := runCLI(t, "status", "--project", t.TempDir())
	if code != 0 {
		t.Fatalf("status: code %d: %s", code, errOut)
	}
	if strings.Contains(out, "stopped") || !strings.Contains(out, "unknown: container engine not found") {
		t.Errorf("status said:\n%s\nwant \"unknown: container engine not found\", not \"stopped\"", out)
	}
}

// A mistake in a project file names the file.
func TestProjectFileErrorNamesTheFile(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: %s", errOut)
	}
	project := t.TempDir()
	file := filepath.Join(project, ".ilmek.toml")
	if err := os.WriteFile(file, []byte("[gopls\ncontainer = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"sync", "status"} {
		code, _, errOut := runCLI(t, cmd, "--project", project)
		if code == 0 || !strings.Contains(errOut, file+": line 1") {
			t.Errorf("%s: code %d, stderr %q: want %q", cmd, code, errOut, file+": line 1")
		}
	}
}

// When the compose tool fails it has printed its reasons already; the last line
// says which command failed instead of a bare "exit status".
func TestComposeFailureNamesTheCommand(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: %s", errOut)
	}
	// Remove universal/Containerfile so `up` skips auto-build and goes straight to compose.
	_ = os.Remove(filepath.Join(cfg, "ilmek", "universal", "Containerfile"))
	bin := t.TempDir()
	fake := "#!/bin/sh\necho 'Error: statfs /.git: no such file or directory' >&2\nexit 125\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("ILMEK_COMPOSE_BIN", "")
	code, _, errOut := runCLI(t, "up", "--project", t.TempDir())
	if code == 0 || !strings.Contains(errOut, "podman compose failed") || !strings.Contains(errOut, "its own output is above") {
		t.Errorf("code %d, stderr %q: want \"podman compose failed (...): its own output is above\"", code, errOut)
	}
	if !strings.Contains(errOut, "exit status 125") {
		t.Errorf("the exit status is lost from: %q", errOut)
	}
}

// A program that is not installed is said in words.
func TestRunNamesAMissingEditor(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: %s", errOut)
	}
	code, _, errOut := runCLI(t, "run", "no-such-editor-anywhere")
	if code == 0 || !strings.Contains(errOut, `"no-such-editor-anywhere" is not in your PATH`) {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}
