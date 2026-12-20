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

func TestSetupBootstrapNoResurrectionAndScopedDiff(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Delete a template file and a language preset intentionally.
	justfile := filepath.Join(cfg, "ilmek", "templates", "default", "project", "justfile")
	rubyDir := filepath.Join(cfg, "ilmek", "templates", "default", "langs", "ruby")
	if err := os.Remove(justfile); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(rubyDir); err != nil {
		t.Fatal(err)
	}

	// Re-running `ilmek setup` must be a clean no-op (exit 0) and never resurrect deleted files.
	code, out, errOut := runCLI(t, "setup")
	if code != 0 || !strings.Contains(out, "already set up") {
		t.Fatalf("second setup: code %d, out %q, err %q", code, out, errOut)
	}
	if _, err := os.Stat(justfile); !os.IsNotExist(err) {
		t.Error("second setup resurrected deleted justfile")
	}
	if _, err := os.Stat(rubyDir); !os.IsNotExist(err) {
		t.Error("second setup resurrected deleted ruby lang preset")
	}

	// `setup --diff core` ignores template deletions completely.
	if code, out, errOut := runCLI(t, "setup", "--diff", "core"); code != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("setup --diff core: code %d, out %q, err %q", code, out, errOut)
	}

	// `setup --diff templates` summarizes missing files without telling the user to run `ilmek setup`.
	code, out, errOut = runCLI(t, "setup", "--diff", "templates")
	if code != 0 {
		t.Fatalf("setup --diff templates: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "not present locally") || !strings.Contains(out, "templates/default/project/justfile") {
		t.Errorf("expected not-present-locally summary for justfile, got:\n%s", out)
	}
	if strings.Contains(out, "run `ilmek setup` to create it") {
		t.Errorf("setup --diff must not suggest running `ilmek setup` to recreate deleted files:\n%s", out)
	}

	// Unknown scope fails cleanly.
	if code, _, errOut := runCLI(t, "setup", "--diff", "nonexistent"); code == 0 || !strings.Contains(errOut, "unknown scope") {
		t.Fatalf("setup --diff unknown scope: code %d, err %q", code, errOut)
	}
	// Leading ./ and trailing / in scope paths are normalized cleanly.
	if code, out, errOut := runCLI(t, "setup", "--diff", "./core/"); code != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("setup --diff ./core/: code %d, out %q, err %q", code, out, errOut)
	}
}

func TestSetupExportEdgeCases(t *testing.T) {
	cfg := isolated(t)

	// Empty or whitespace-only --to path is rejected (must not silently run bootstrap).
	for _, bad := range []string{"", "   "} {
		if code, _, errOut := runCLI(t, "setup", "--to", bad); code == 0 || !strings.Contains(errOut, "empty") {
			t.Fatalf("setup --to %q: code %d, err %q", bad, code, errOut)
		}
	}

	// Empty ~/.config/ilmek dir is treated as uninitialized by both setup --diff and setup.
	emptyCfg := filepath.Join(cfg, "ilmek")
	if err := os.MkdirAll(emptyCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "setup", "--diff"); code == 0 || !strings.Contains(errOut, "run `ilmek setup` first") {
		t.Fatalf("setup --diff on empty config dir: code %d, err %q", code, errOut)
	}

	// Corrupt config.toml must not block `setup --to` (warns and falls back to podman defaults).
	if err := os.WriteFile(filepath.Join(emptyCfg, "config.toml"), []byte("oci_engine = [broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallbackDir := filepath.Join(t.TempDir(), "fallback")
	code, _, errOut := runCLI(t, "setup", "--to", fallbackDir, "./core/")
	if code != 0 || !strings.Contains(errOut, "warning:") {
		t.Fatalf("setup --to with corrupt config.toml: code %d, err %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(fallbackDir, "config.toml")); err != nil {
		t.Errorf("fallback export missing config.toml: %v", err)
	}
}

func TestSetupExportToDir(t *testing.T) {
	cfg := isolated(t)

	// --to works even before initial `ilmek setup` has been run.
	fullDir := filepath.Join(t.TempDir(), "full")
	if code, out, errOut := runCLI(t, "setup", "--to", fullDir); code != 0 || !strings.Contains(out, "exported") {
		t.Fatalf("setup --to full: code %d, out %q, err %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(fullDir, "config.toml")); err != nil {
		t.Errorf("full export missing config.toml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fullDir, "templates", "default", "project", "compose.yaml")); err != nil {
		t.Errorf("full export missing templates/default/project/compose.yaml: %v", err)
	}
	// Must not have created ~/.config/ilmek.
	if _, err := os.Stat(filepath.Join(cfg, "ilmek")); !os.IsNotExist(err) {
		t.Error("setup --to must not touch ~/.config/ilmek")
	}

	// Refuses non-empty target directory.
	if code, _, errOut := runCLI(t, "setup", "--to", fullDir); code == 0 || !strings.Contains(errOut, "not empty") {
		t.Fatalf("setup --to non-empty: code %d, err %q", code, errOut)
	}

	// Refuses combining --to with --diff or --tool.
	if code, _, errOut := runCLI(t, "setup", "--to", filepath.Join(t.TempDir(), "x"), "--diff"); code == 0 || !strings.Contains(errOut, "cannot be combined") {
		t.Fatalf("setup --to --diff: code %d, err %q", code, errOut)
	}

	// Scope `core` exports core files directly into target dir, honoring --engine override.
	coreDir := filepath.Join(t.TempDir(), "core")
	if code, _, errOut := runCLI(t, "setup", "--to", coreDir, "--engine", "docker", "core"); code != 0 {
		t.Fatalf("setup --to core: code %d: %s", code, errOut)
	}
	compose, err := os.ReadFile(filepath.Join(coreDir, "universal-compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(compose), "ILMEK_UID") {
		t.Error("core export with --engine docker did not write docker compose")
	}
	if _, err := os.Stat(filepath.Join(coreDir, "templates")); !os.IsNotExist(err) {
		t.Error("core export must not include templates/")
	}

	// Scope `templates` strips `templates/` prefix so all built-in templates sit at target root.
	tmplsDir := filepath.Join(t.TempDir(), "tmpls")
	if code, _, errOut := runCLI(t, "setup", "--to", tmplsDir, "templates"); code != 0 {
		t.Fatalf("setup --to templates: code %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(tmplsDir, "default", "project", "compose.yaml")); err != nil {
		t.Errorf("templates export missing default/project/compose.yaml: %v", err)
	}

	// Bootstrap ~/.config/ilmek, then export `templates/default` side-by-side as `default-v2`
	// and verify `ilmek init -t default-v2` works directly on it.
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	v2Dir := filepath.Join(cfg, "ilmek", "templates", "default-v2")
	if code, _, errOut := runCLI(t, "setup", "--to", v2Dir, "templates/default"); code != 0 {
		t.Fatalf("setup --to default-v2 templates/default: code %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(v2Dir, "project", "compose.yaml")); err != nil {
		t.Errorf("templates/default export missing project/compose.yaml: %v", err)
	}
	proj := t.TempDir()
	if code, _, errOut := runCLI(t, "init", "--project", proj, "-t", "default-v2", "go"); code != 0 {
		t.Fatalf("init -t default-v2 go: code %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(proj, "dev", "Containerfile")); err != nil {
		t.Errorf("init -t default-v2 did not create dev/Containerfile: %v", err)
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
	if !strings.Contains(out, "Makefile") || !strings.Contains(out, "not present locally") || !strings.Contains(out, "justfile") {
		t.Errorf("expected diff for Makefile and not-present-locally justfile, got:\n%s", out)
	}
	if strings.Contains(out, "run `ilmek init") {
		t.Errorf("init --diff must not suggest re-running plain init to recreate deleted files:\n%s", out)
	}
	// init --diff must never modify project files.
	if _, err := os.Stat(filepath.Join(proj, "justfile")); !os.IsNotExist(err) {
		t.Error("init --diff recreated deleted justfile")
	}
}

func TestInitDiffWithAppendDirectives(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	tmplDir := filepath.Join(cfg, "ilmek", "templates", "appdiff")
	if err := os.MkdirAll(filepath.Join(tmplDir, "project", ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTmpl := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tmplDir, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTmpl("project/.gitignore", "{{APPEND}}\ntarget/\n")
	writeTmpl("project/.git/info/exclude", "{{APPEND_IF_EXISTS}}\n.ilmek.toml\n")

	proj := t.TempDir()
	// Existing .gitignore without target/, no .git/ directory.
	if err := os.WriteFile(filepath.Join(proj, ".gitignore"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// --diff shows only +target/ (not -*.log) and does not report missing .git/info/exclude.
	code, out, errOut := runCLI(t, "init", "-t", "appdiff", "--diff", "--project", proj)
	if code != 0 {
		t.Fatalf("init --diff: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "+target/") {
		t.Errorf("expected +target/ in append diff:\n%s", out)
	}
	if strings.Contains(out, "-*.log") {
		t.Errorf("append diff must not show existing lines as deleted:\n%s", out)
	}
	if strings.Contains(out, ".git/info/exclude") {
		t.Errorf("{{APPEND_IF_EXISTS}} missing file should not appear in diff:\n%s", out)
	}

	// Once target/ is present, --diff reports up to date.
	if err := os.WriteFile(filepath.Join(proj, ".gitignore"), []byte("*.log\ntarget/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "init", "-t", "appdiff", "--diff", "--project", proj)
	if code != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("init --diff when block present: code %d, out %q, err %q", code, out, errOut)
	}
}
