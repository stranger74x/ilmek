package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What setup wrote, read back from the isolated config directory.
func setupFiles(t *testing.T, cfg string) (rootCfg, compose string) {
	t.Helper()
	dir := filepath.Join(cfg, "ilmek")
	r, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := os.ReadFile(filepath.Join(dir, "universal-compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(r), string(c)
}

func TestSetupWritesThePodmanFilesByDefault(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	rootCfg, compose := setupFiles(t, cfg)
	if !strings.Contains(rootCfg, `oci_engine = "podman"`) {
		t.Errorf("config.toml: %q", rootCfg)
	}
	for _, want := range []string{`userns_mode: "keep-id"`, "in_pod: false", "/workspaces/${ILMEK_PROJECT_NAME}"} {
		if !strings.Contains(compose, want) {
			t.Errorf("the podman compose file lacks %q", want)
		}
	}
	if strings.Contains(compose, "    user:") {
		t.Error("the podman compose file has the docker user setting")
	}
}

func TestSetupEngineDockerWritesTheDockerFiles(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup", "--engine", "docker"); code != 0 {
		t.Fatalf("setup --engine docker: code %d: %s", code, errOut)
	}
	rootCfg, compose := setupFiles(t, cfg)
	if !strings.Contains(rootCfg, `oci_engine = "docker"`) {
		t.Errorf("config.toml: %q", rootCfg)
	}
	for _, want := range []string{`user: "${ILMEK_UID}:${ILMEK_GID}"`, "/workspaces/${ILMEK_PROJECT_NAME}"} {
		if !strings.Contains(compose, want) {
			t.Errorf("the docker compose file lacks %q", want)
		}
	}
	// Nothing podman-only may be left: docker compose rejects keep-id.
	if strings.Contains(compose, `userns_mode:`) || strings.Contains(compose, "x-podman:") {
		t.Error("the docker compose file has a podman-only key")
	}
	// Default project template Makefile and justfile should also default to docker.
	mk, err := os.ReadFile(filepath.Join(cfg, "ilmek", "templates", "default", "project", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mk), "CONTAINER_ENGINE ?= docker") {
		t.Errorf("docker setup Makefile should default CONTAINER_ENGINE to docker:\n%s", mk)
	}
	jf, err := os.ReadFile(filepath.Join(cfg, "ilmek", "templates", "default", "project", "justfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jf), `env("CONTAINER_ENGINE", "docker")`) {
		t.Errorf("docker setup justfile should default CONTAINER_ENGINE to docker:\n%s", jf)
	}
}

// With no --engine flag, setup --to and setup --diff follow the engine an
// existing config.toml already names, while plain setup does not resurrect
// missing files once the config dir is initialized.
func TestSetupFollowsTheEngineInAnExistingConfig(t *testing.T) {
	cfg := isolated(t)
	dir := filepath.Join(cfg, "ilmek")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("oci_engine = \"docker\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Plain setup on an initialized config dir is a no-op (exit 0) and must not
	// resurrect missing files.
	if code, out, errOut := runCLI(t, "setup"); code != 0 || !strings.Contains(out, "already set up") {
		t.Fatalf("setup on initialized dir: code %d, out %q, err %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "universal-compose.yaml")); !os.IsNotExist(err) {
		t.Error("plain setup resurrected missing universal-compose.yaml")
	}
	// Export with --to follows the engine in config.toml.
	exportDir := filepath.Join(t.TempDir(), "core")
	if code, _, errOut := runCLI(t, "setup", "--to", exportDir, "core"); code != 0 {
		t.Fatalf("setup --to core: code %d: %s", code, errOut)
	}
	compose, err := os.ReadFile(filepath.Join(exportDir, "universal-compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(compose), "ILMEK_UID") {
		t.Error("exported compose file is not the docker one")
	}
}

func TestUniversalComposeLongSyntaxAndVMFlavour(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, eng := range []string{"podman", "docker"} {
			c := universalComposeForOS(eng, goos)
			for _, want := range []string{"type: bind", "source: ${ILMEK_PROJECT_ROOT}", "target: /workspaces/${ILMEK_PROJECT_NAME}"} {
				if !strings.Contains(c, want) {
					t.Errorf("%s/%s compose lacks %q", goos, eng, want)
				}
			}
			if goos == "linux" {
				if !strings.Contains(c, "selinux: z") {
					t.Errorf("%s/%s compose must set shared SELinux label selinux: z", goos, eng)
				}
			} else {
				for _, forbid := range []string{"userns_mode:", "    user:", "x-podman:", "selinux:"} {
					if strings.Contains(c, forbid) {
						t.Errorf("%s/%s compose must not contain %q", goos, eng, forbid)
					}
				}
			}
		}
		gitCompose := universalComposeGitForOS(goos)
		if !strings.Contains(gitCompose, "read_only: true") || !strings.Contains(gitCompose, "type: bind") {
			t.Errorf("%s universalComposeGit must use long-syntax bind mount with read_only: true", goos)
		}
		if goos == "linux" && !strings.Contains(gitCompose, "selinux: z") {
			t.Errorf("%s universalComposeGit must set shared SELinux label selinux: z", goos)
		}
		if goos != "linux" && strings.Contains(gitCompose, "selinux:") {
			t.Errorf("%s universalComposeGit must not set selinux:", goos)
		}
	}
}

func TestSetupEngineThatDisagreesWithTheConfigIsAnError(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	before, compose := setupFiles(t, cfg)
	code, _, errOut := runCLI(t, "setup", "--engine", "docker")
	if code == 0 || !strings.Contains(errOut, "never overwrites") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	after, composeAfter := setupFiles(t, cfg)
	if before != after || compose != composeAfter {
		t.Error("setup changed files it should have left alone")
	}
}

func TestSetupRefusesWhatItDoesNotKnow(t *testing.T) {
	isolated(t)
	for _, args := range [][]string{
		{"setup", "--engine", "lxc"},
		{"setup", "--engine"},
		{"setup", "--nope"},
		{"setup", "extra"},
	} {
		if code, _, errOut := runCLI(t, args...); code == 0 || errOut == "" {
			t.Errorf("%v: code %d, stderr %q", args, code, errOut)
		}
	}
}

func TestSetupHintsWhenPodmanMissingOnPath(t *testing.T) {
	t.Run("docker-installed-only", func(t *testing.T) {
		cfg := isolated(t)
		binDir := t.TempDir()
		fakeDocker := filepath.Join(binDir, "docker")
		if err := os.WriteFile(fakeDocker, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir)
		code, out, errOut := runCLI(t, "setup")
		if code != 0 {
			t.Fatalf("setup: code %d: %s", code, errOut)
		}
		wantDir := filepath.Join(cfg, "ilmek")
		if !strings.Contains(out, "podman is not on PATH, but docker is") ||
			!strings.Contains(out, wantDir) ||
			!strings.Contains(out, "ilmek setup --engine docker") {
			t.Errorf("expected docker hint in setup output, got:\n%s", out)
		}
	})

	t.Run("neither-installed", func(t *testing.T) {
		isolated(t)
		t.Setenv("PATH", t.TempDir())
		code, out, errOut := runCLI(t, "setup")
		if code != 0 {
			t.Fatalf("setup: code %d: %s", code, errOut)
		}
		if !strings.Contains(out, "neither podman nor docker was found on PATH") {
			t.Errorf("expected missing-engine hint in setup output, got:\n%s", out)
		}
	})

	t.Run("explicit-engine-flag-no-default-hint", func(t *testing.T) {
		isolated(t)
		t.Setenv("PATH", t.TempDir())
		code, out, errOut := runCLI(t, "setup", "--engine", "docker")
		if code != 0 {
			t.Fatalf("setup --engine docker: code %d: %s", code, errOut)
		}
		if strings.Contains(out, "podman is not on PATH") || strings.Contains(out, "neither podman nor docker") {
			t.Errorf("did not expect default-podman hint when --engine was explicit:\n%s", out)
		}
	})
}
