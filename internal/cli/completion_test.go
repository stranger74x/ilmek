package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompletionScriptsAndValidation(t *testing.T) {
	isolated(t)

	for _, shell := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		code, out, errOut := runCLI(t, "completion", shell)
		if code != 0 {
			t.Fatalf("completion %s: code %d: %s", shell, code, errOut)
		}
		for _, want := range []string{"setup", "init", "doctor", "help", "completion", "__complete", "powershell"} {
			if !strings.Contains(out, want) {
				t.Errorf("completion %s script missing %q", shell, want)
			}
		}
		if shell == "bash" {
			if bashBin, err := exec.LookPath("bash"); err == nil {
				cmd := exec.Command(bashBin, "-n")
				cmd.Stdin = strings.NewReader(out)
				if checkOut, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("bash -n failed on generated bash completion:\n%s\n%v", checkOut, err)
				}
			}
		}
	}

	// Missing, unknown, or extra args fail cleanly.
	for _, args := range [][]string{{"completion"}, {"completion", "csh"}, {"completion", "bash", "extra"}} {
		if code, _, _ := runCLI(t, args...); code == 0 {
			t.Errorf("%v unexpectedly succeeded", args)
		}
	}
}

func TestCompletionAndUsageStayInSync(t *testing.T) {
	isolated(t)

	_, usage, _ := runCLI(t, "help")
	commands := []string{
		"setup", "init", "sync", "up", "down", "status",
		"doctor", "run", "clean", "broker", "version", "format-lsp",
		"completion", "help",
	}
	for _, cmd := range commands {
		if !strings.Contains(usage, "ilmek "+cmd) {
			t.Errorf("printUsage missing command %q", cmd)
		}
	}
	if !strings.Contains(usage, "(<tempdir>/ilmek-cache, e.g. /tmp/ilmek-cache)") {
		t.Errorf("printUsage should describe cross-platform cache path, got:\n%s", usage)
	}
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		code, script, errOut := runCLI(t, "completion", shell)
		if code != 0 {
			t.Fatalf("completion %s: code %d: %s", shell, code, errOut)
		}
		if strings.Contains(script, "/tmp/ilmek-cache") {
			t.Errorf("%s completion script should not hardcode /tmp/ilmek-cache", shell)
		}
		if shell != "bash" && !strings.Contains(strings.ToLower(script), "cached out-of-project files") {
			t.Errorf("%s completion script should describe clean as removing cached out-of-project files", shell)
		}
		for _, cmd := range commands {
			if !strings.Contains(script, cmd) {
				t.Errorf("%s completion script missing command %q", shell, cmd)
			}
		}
		for _, s := range []string{"bash", "zsh", "fish", "powershell"} {
			if !strings.Contains(script, s) {
				t.Errorf("%s completion script missing shell %q", shell, s)
			}
		}
		wantJSONFlag := "--json"
		if shell == "fish" {
			wantJSONFlag = "-l json"
		}
		if !strings.Contains(script, wantJSONFlag) {
			t.Errorf("%s completion script missing status JSON flag %q", shell, wantJSONFlag)
		}
	}
}

func TestHiddenCompleteHelper(t *testing.T) {
	cfg := isolated(t)

	// Before setup: templates and langs return empty output with exit 0 (never noisy in shell).
	for _, kind := range []string{"templates", "langs"} {
		code, out, errOut := runCLI(t, "__complete", kind)
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("__complete %s before setup: code=%d out=%q err=%q", kind, code, out, errOut)
		}
	}

	// topics always returns all embedded help topics even before setup.
	code, out, errOut := runCLI(t, "__complete", "topics")
	if code != 0 || errOut != "" {
		t.Fatalf("__complete topics: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"configuration", "templates", "formatting", "limits"} {
		if !strings.Contains(out, want) {
			t.Errorf("__complete topics missing %q:\n%s", want, out)
		}
	}

	// After setup + custom template: templates and langs return exact candidates.
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	customLang := filepath.Join(cfg, "ilmek", "templates", "work", "langs", "elixir")
	if err := os.MkdirAll(filepath.Join(cfg, "ilmek", "templates", "work", "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(customLang, 0o755); err != nil {
		t.Fatal(err)
	}

	code, out, _ = runCLI(t, "__complete", "templates")
	if code != 0 || !strings.Contains(out, "default") || !strings.Contains(out, "work") {
		t.Fatalf("__complete templates: code=%d out=%q", code, out)
	}

	code, out, _ = runCLI(t, "__complete", "langs")
	if code != 0 || !strings.Contains(out, "go") || !strings.Contains(out, "rust") {
		t.Fatalf("__complete langs: code=%d out=%q", code, out)
	}

	code, out, _ = runCLI(t, "__complete", "langs", "work")
	if code != 0 || strings.TrimSpace(out) != "elixir" {
		t.Fatalf("__complete langs work: code=%d out=%q", code, out)
	}
}
