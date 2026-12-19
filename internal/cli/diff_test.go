package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupDiffAndTool(t *testing.T) {
	cfg := isolated(t)
	// Before setup, setup --diff fails with setup instructions.
	if code, _, errOut := runCLI(t, "setup", "--diff"); code == 0 || !strings.Contains(errOut, "ilmek setup") {
		t.Fatalf("setup --diff before setup: code %d, stderr %q", code, errOut)
	}

	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Clean config: no differences.
	if code, out, errOut := runCLI(t, "setup", "--diff"); code != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("setup --diff clean: code %d, out %q, err %q", code, out, errOut)
	}

	// --diff --engine docker against a podman config is allowed (shows migration diff).
	if code, out, errOut := runCLI(t, "setup", "--diff", "--engine", "docker"); code != 0 || !strings.Contains(out, "config.toml") {
		t.Fatalf("setup --diff --engine docker: code %d, out %q, err %q", code, out, errOut)
	}

	// Modify universal/Containerfile -> setup --diff reports it.
	cf := filepath.Join(cfg, "ilmek", "universal", "Containerfile")
	if err := os.WriteFile(cf, []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "setup", "--diff")
	if code != 0 || !strings.Contains(out, "universal/Containerfile") {
		t.Fatalf("setup --diff modified: code %d, out %q, err %q", code, out, errOut)
	}

	// --tool launches the user's diff tool with <destPath> <refPath> for differing files only.
	toolDir := t.TempDir()
	logFile := filepath.Join(toolDir, "tool.log")
	toolBin := filepath.Join(toolDir, "mytool")
	script := "#!/bin/sh\necho \"$1 -> $2\" >> \"" + logFile + "\"\n"
	if err := os.WriteFile(toolBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "setup", "--tool", toolBin); code != 0 {
		t.Fatalf("setup --tool: code %d: %s", code, errOut)
	}
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], cf+" -> ") {
		t.Fatalf("expected 1 tool invocation for %s, got:\n%s", cf, logBytes)
	}
}

func TestInitDiffUsesCurrentUserTemplates(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	proj := t.TempDir()
	if code, _, errOut := runCLI(t, "init", "--project", proj, "go"); code != 0 {
		t.Fatalf("init go: code %d: %s", code, errOut)
	}

	// Immediately after init go, init --diff go reports up to date.
	if code, out, errOut := runCLI(t, "init", "--diff", "--project", proj, "go"); code != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("init --diff clean: code %d, out %q, err %q", code, out, errOut)
	}

	// Edit the user's Makefile template in ~/.config/ilmek/templates/default/project/
	// and delete justfile from the project.
	tmplMakefile := filepath.Join(cfg, "ilmek", "templates", "default", "project", "Makefile")
	f, err := os.OpenFile(tmplMakefile, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("\n# custom template addition\n")
	_ = f.Close()
	if err := os.Remove(filepath.Join(proj, "justfile")); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, "init", "--diff", "--project", proj, "go")
	if code != 0 {
		t.Fatalf("init --diff after template edit: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "Makefile") || !strings.Contains(out, "missing: justfile") {
		t.Errorf("expected diff for Makefile and missing justfile, got:\n%s", out)
	}
	// init --diff must never modify project files.
	if _, err := os.Stat(filepath.Join(proj, "justfile")); !os.IsNotExist(err) {
		t.Error("init --diff recreated deleted justfile")
	}
}
