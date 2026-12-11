package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What init wrote, read back from the isolated config directory.
func initFiles(t *testing.T, cfg string) (rootCfg, compose string) {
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

func TestInitWritesThePodmanFilesByDefault(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "init"); code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
	}
	rootCfg, compose := initFiles(t, cfg)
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

func TestInitEngineDockerWritesTheDockerFiles(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "init", "--engine", "docker"); code != 0 {
		t.Fatalf("init --engine docker: code %d: %s", code, errOut)
	}
	rootCfg, compose := initFiles(t, cfg)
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
}

// With no flag, init follows the engine the config already names: a missing
// compose file is written for that engine.
func TestInitFollowsTheEngineInAnExistingConfig(t *testing.T) {
	cfg := isolated(t)
	dir := filepath.Join(cfg, "ilmek")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("oci_engine = \"docker\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "init"); code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
	}
	if _, compose := initFiles(t, cfg); !strings.Contains(compose, "ILMEK_UID") {
		t.Error("the compose file is not the docker one")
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
			if goos != "linux" {
				for _, forbid := range []string{"userns_mode:", "    user:", "x-podman:"} {
					if strings.Contains(c, forbid) {
						t.Errorf("%s/%s compose must not contain %q", goos, eng, forbid)
					}
				}
			}
		}
	}
	if !strings.Contains(universalComposeGit, "read_only: true") || !strings.Contains(universalComposeGit, "type: bind") {
		t.Error("universalComposeGit must use long-syntax bind mount with read_only: true")
	}
}

func TestInitEngineThatDisagreesWithTheConfigIsAnError(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "init"); code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
	}
	before, compose := initFiles(t, cfg)
	code, _, errOut := runCLI(t, "init", "--engine", "docker")
	if code == 0 || !strings.Contains(errOut, "never overwrites") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	after, composeAfter := initFiles(t, cfg)
	if before != after || compose != composeAfter {
		t.Error("init changed files it should have left alone")
	}
}

func TestInitRefusesWhatItDoesNotKnow(t *testing.T) {
	isolated(t)
	for _, args := range [][]string{
		{"init", "--engine", "lxc"},
		{"init", "--engine"},
		{"init", "--nope"},
		{"init", "extra"},
	} {
		if code, _, errOut := runCLI(t, args...); code == 0 || errOut == "" {
			t.Errorf("%v: code %d, stderr %q", args, code, errOut)
		}
	}
}
