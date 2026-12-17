package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fake engine that writes the arguments it is called with to a file. up and
// down run it; what they pass tells which compose files they chose.
func fakeEngine(t *testing.T, cfg string) (logFile string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	logFile = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\nif [ \"$1\" = \"image\" ] || [ \"$1\" = \"build\" ] || [ \"$1\" = \"rmi\" ]; then\n  [ -z \"$FAKE_ENGINE_FAIL\" ] || exit 1\n  exit 0\nfi\necho \"$*\" >> \"" + logFile + "\"\n[ -z \"$FAKE_ENGINE_FAIL\" ] || exit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+bin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return logFile
}

func TestUpAndDownMountGitReadOnlyOnlyWhenTheProjectHasOne(t *testing.T) {
	for _, tc := range []struct {
		name        string
		prepare     func(t *testing.T, project, cfg string)
		wantGitFile bool
		wantNote    string
	}{
		{"a .git directory", func(t *testing.T, project, _ string) {
			if err := os.Mkdir(filepath.Join(project, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, true, ".git: read-only in the container"},
		{"a .git file (a worktree or submodule)", func(t *testing.T, project, _ string) {
			if err := os.WriteFile(filepath.Join(project, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, true, ".git: read-only in the container"},
		{"no .git", func(*testing.T, string, string) {}, false, "this project has none"},
		{"a .git but the second file was deleted", func(t *testing.T, project, cfg string) {
			if err := os.Mkdir(filepath.Join(project, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(cfg, "ilmek", "universal-compose.git.yaml")); err != nil {
				t.Fatal(err)
			}
		}, false, "stays writable in the container"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := isolated(t)
			if code, _, errOut := runCLI(t, "setup"); code != 0 {
				t.Fatalf("setup: code %d: %s", code, errOut)
			}
			logFile := fakeEngine(t, cfg)
			project := t.TempDir()
			tc.prepare(t, project, cfg)

			base := filepath.Join(cfg, "ilmek", "universal-compose.yaml")
			gitFile := filepath.Join(cfg, "ilmek", "universal-compose.git.yaml")
			want := "compose -f " + base + " -p "
			if tc.wantGitFile {
				want = "compose -f " + base + " -f " + gitFile + " -p "
			}
			for _, verb := range []string{"up", "down"} {
				code, out, errOut := runCLI(t, verb, "--project", project)
				if code != 0 {
					t.Fatalf("%s: code %d: %s", verb, code, errOut)
				}
				if verb == "up" && !strings.Contains(out, tc.wantNote) {
					t.Errorf("up said %q, want it to say %q", out, tc.wantNote)
				}
			}
			calls, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != 2 {
				t.Fatalf("the engine was called %d times: %q", len(lines), lines)
			}
			for i, verb := range []string{" up -d", " down"} {
				if !strings.Contains(lines[i], want) || !strings.HasSuffix(lines[i], verb) {
					t.Errorf("call %d = %q, want it to contain %q and end with %q", i, lines[i], want, verb)
				}
				if !tc.wantGitFile && strings.Contains(lines[i], "git.yaml") {
					t.Errorf("call %d added the .git file: %q", i, lines[i])
				}
			}
		})
	}
}

func TestSetupWritesTheGitComposeFileForBothEngines(t *testing.T) {
	for _, engine := range []string{"podman", "docker"} {
		cfg := isolated(t)
		if code, _, errOut := runCLI(t, "setup", "--engine", engine); code != 0 {
			t.Fatalf("setup: code %d: %s", code, errOut)
		}
		data, err := os.ReadFile(filepath.Join(cfg, "ilmek", "universal-compose.git.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"type: bind",
			"source: ${ILMEK_PROJECT_ROOT}/.git",
			"target: /workspaces/${ILMEK_PROJECT_NAME}/.git",
			"read_only: true",
			"services:\n  universal:\n    volumes:",
		} {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s: the .git file lacks %q", engine, want)
			}
		}
	}
}
