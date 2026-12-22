package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/docs"
)

func TestHelpListsAndLoadsAllEmbeddedTopics(t *testing.T) {
	isolated(t)

	// Plain `ilmek help` prints usage and lists all topics.
	code, out, errOut := runCLI(t, "help")
	if code != 0 {
		t.Fatalf("help: code %d: %s", code, errOut)
	}
	for _, topic := range helpTopicNames() {
		if !strings.Contains(out, topic) {
			t.Errorf("help usage does not list topic %q:\n%s", topic, out)
		}
	}

	// Every advertised topic loads non-empty Markdown content (both bare and with .md).
	for _, topic := range helpTopicNames() {
		code, out, errOut := runCLI(t, "help", topic)
		if code != 0 {
			t.Fatalf("help %s: code %d: %s", topic, code, errOut)
		}
		if !strings.HasPrefix(strings.TrimSpace(out), "# ") {
			t.Errorf("help %s did not return Markdown heading:\n%.80q", topic, out)
		}
	}
	if code, out, errOut := runCLI(t, "help", "Configuration.md"); code != 0 || !strings.Contains(out, "# Configuration") {
		t.Fatalf("help Configuration.md: code %d, err %q", code, errOut)
	}

	// Unknown topic fails and lists available topics.
	code, _, errOut = runCLI(t, "help", "nonexistent")
	if code == 0 {
		t.Fatal("help nonexistent succeeded")
	}
	for _, want := range []string{`unknown topic "nonexistent"`, "available:", "index", "configuration", "templates"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}

	// Passing a CLI subcommand name gives a helpful pointer instead of bare unknown-topic.
	code, _, errOut = runCLI(t, "help", "init")
	if code == 0 || !strings.Contains(errOut, "is a command") || !strings.Contains(errOut, "ilmek help templates") {
		t.Fatalf("help init: code %d, err %q", code, errOut)
	}

	// Drift check: every embedded markdown file in docs.FS is registered in helpTopics.
	entries, err := fs.ReadDir(docs.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".md")
		if _, ok := findHelpTopic(name); !ok {
			t.Errorf("docs/%s is embedded in docs.FS but missing from helpTopics", e.Name())
		}
	}

	// Extra arguments rejected.
	if code, _, _ := runCLI(t, "help", "configuration", "extra"); code == 0 {
		t.Fatal("help with two arguments should fail")
	}
}

func TestHelpPagerConfigEnvOverrideAndNonTTY(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh script as fake pager")
	}
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Fake pager records invoked args and verifies the temp .md file exists.
	toolDir := t.TempDir()
	logFile := filepath.Join(toolDir, "pager.log")
	pagerBin := filepath.Join(toolDir, "fakepager")
	script := "#!/bin/sh\necho \"$*\" >> \"" + logFile + "\"\ntest -f \"$2\"\n"
	if err := os.WriteFile(pagerBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Configure help_pager in config.toml.
	cfgPath := filepath.Join(cfg, "ilmek", "config.toml")
	cfgContent := "config_version = \"1\"\noci_engine = \"podman\"\nhelp_pager = \"" + pagerBin + " --from-config\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Non-TTY stdout bypasses pager and writes raw Markdown directly to stdout.
	origTTY := isStdoutTerminal
	t.Cleanup(func() { isStdoutTerminal = origTTY })
	isStdoutTerminal = func() bool { return false }

	code, out, errOut := runCLI(t, "help", "formatting")
	if code != 0 || !strings.Contains(out, "# Formatting") {
		t.Fatalf("non-TTY help formatting: code %d, err %q", code, errOut)
	}
	if _, err := os.Stat(logFile); !os.IsNotExist(err) {
		t.Error("pager must not be invoked when stdout is not a TTY")
	}

	// 2. TTY stdout invokes config.toml help_pager with <topic>.md.
	isStdoutTerminal = func() bool { return true }
	if code, _, errOut := runCLI(t, "help", "formatting"); code != 0 {
		t.Fatalf("TTY help formatting (config): code %d: %s", code, errOut)
	}
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBytes), "--from-config") || !strings.Contains(string(logBytes), "formatting.md") {
		t.Errorf("unexpected pager log from config:\n%s", logBytes)
	}

	// 3. ILMEK_PAGER overrides config.toml help_pager.
	t.Setenv("ILMEK_PAGER", pagerBin+" --from-env")
	if code, _, errOut := runCLI(t, "help", "templates"); code != 0 {
		t.Fatalf("TTY help templates (env): code %d: %s", code, errOut)
	}
	logBytes, err = os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBytes), "--from-env") || !strings.Contains(string(logBytes), "templates.md") {
		t.Errorf("expected ILMEK_PAGER override in pager log:\n%s", logBytes)
	}

	// 4. Explicit empty ILMEK_PAGER="" disables config.toml help_pager on a TTY.
	t.Setenv("ILMEK_PAGER", "")
	code, out, errOut = runCLI(t, "help", "limits")
	if code != 0 || !strings.Contains(out, "# ") {
		t.Fatalf("help with empty ILMEK_PAGER: code %d, err %q", code, errOut)
	}

	// 5. Corrupt config.toml (when ILMEK_PAGER is unset) does not break `ilmek help <topic>`.
	if err := os.Unsetenv("ILMEK_PAGER"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("oci_engine = [broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "help", "limits")
	if code != 0 || !strings.Contains(out, "# ") {
		t.Fatalf("help with corrupt config.toml: code %d, err %q", code, errOut)
	}
}
