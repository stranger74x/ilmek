package container

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComposeUpInjectsProjectName(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nenv | grep LSP_ADAPTER_ >> \"$OUTFILE\"\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dir, "env.log")
	t.Setenv("OUTFILE", outFile)

	e := New(bin)
	if err := e.ComposeUp("compose.yaml", "lsp-universal-backend-abc123", "/home/user/projects/backend"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "LSP_ADAPTER_PROJECT_NAME=backend") {
		t.Errorf("expected LSP_ADAPTER_PROJECT_NAME=backend in env, got:\n%s", got)
	}
}

func TestComposeDownInjectsProjectName(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nenv | grep LSP_ADAPTER_ >> \"$OUTFILE\"\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dir, "env.log")
	t.Setenv("OUTFILE", outFile)

	e := New(bin)
	if err := e.ComposeDown("compose.yaml", "lsp-universal-backend-abc123", "/home/user/projects/backend/"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	// trailing slash on project root must not leak into the basename
	if !strings.Contains(string(got), "LSP_ADAPTER_PROJECT_NAME=backend") {
		t.Errorf("expected LSP_ADAPTER_PROJECT_NAME=backend in env, got:\n%s", got)
	}
}
