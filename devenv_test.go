package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The dev environment is spread over a few files that name the same things: the
// Makefile (which builds the image and starts the container), the two compose
// files and tools/Containerfile. Nothing runs them together in a test, so a
// name changed in one and forgotten in another would only show up when someone
// starts the container. These tests read the files and check that they agree.

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func firstMatch(t *testing.T, re, text, what string) string {
	t.Helper()
	m := regexp.MustCompile(re).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no %s found (pattern %s)", what, re)
	}
	return m[1]
}

func TestMakefileAndComposeFilesNameTheSameImageAndContainer(t *testing.T) {
	mk := readRepoFile(t, "Makefile")
	image := firstMatch(t, `(?m)^DEV_IMAGE\s*:=\s*(\S+)`, mk, "DEV_IMAGE in the Makefile")
	container := firstMatch(t, `(?m)^DEV_CONTAINER\s*:=\s*(\S+)`, mk, "DEV_CONTAINER in the Makefile")
	dir := firstMatch(t, `(?m)^CONTAINER_DIR\s*:=\s*(\S+)`, mk, "CONTAINER_DIR in the Makefile")
	for _, f := range []string{"compose.yaml", "compose.docker.yaml"} {
		text := readRepoFile(t, f)
		if !strings.Contains(text, "image: "+image+"\n") {
			t.Errorf("%s does not use the image the Makefile builds (%s)", f, image)
		}
		if strings.Contains(text, "build:") {
			t.Errorf("%s has a build: section; the Makefile builds the image (see the Makefile)", f)
		}
		if !strings.Contains(text, "container_name: "+container+"\n") {
			t.Errorf("%s: container_name is not %s, as in the Makefile", f, container)
		}
		if !strings.Contains(text, ":"+dir+":Z") && !strings.Contains(text, ":"+dir+"\n") {
			t.Errorf("%s does not mount the project at %s, as in the Makefile", f, dir)
		}
		// everything it mounts read-only on top of the project must exist: a
		// missing path makes the engine fail, or create it empty in the project
		for _, m := range regexp.MustCompile(`(?m)^\s*- (\./\S+?):\S+:ro`).FindAllStringSubmatch(text, -1) {
			if _, err := os.Stat(m[1]); err != nil {
				t.Errorf("%s mounts %s read-only, which does not exist: %v", f, m[1], err)
			}
		}
	}
}

// The Containerfile pins golangci-lint by checksum, one per architecture, and
// installs the Go tools of every module under tools/.
func TestContainerfilePinsAndModules(t *testing.T) {
	cf := readRepoFile(t, "tools/Containerfile")
	for _, arg := range []string{"GOLANGCI_LINT_SHA256_AMD64", "GOLANGCI_LINT_SHA256_ARM64"} {
		sum := firstMatch(t, `(?m)^ARG `+arg+`=(\S+)`, cf, arg)
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(sum) {
			t.Errorf("%s is not a sha256: %q", arg, sum)
		}
	}
	firstMatch(t, `(?m)^ARG GOLANGCI_LINT_VERSION=(v[0-9.]+)$`, cf, "GOLANGCI_LINT_VERSION")
	loop := firstMatch(t, `for module in ([^;]+); do`, cf, "the module loop")
	installed := map[string]bool{}
	for _, m := range strings.Fields(loop) {
		installed[m] = true
	}
	mods, err := filepath.Glob("tools/*/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	mods = append(mods, "tools/go.mod")
	for _, mod := range mods {
		name := strings.TrimPrefix(strings.TrimSuffix(filepath.Dir(mod), "/"), "tools")
		name = strings.TrimPrefix(name, "/")
		if name == "" {
			name = "."
		}
		if !installed[name] {
			t.Errorf("%s is not installed by tools/Containerfile: add %q to its module loop", mod, name)
		}
	}
}

// What the dev targets run, and in which order: the image first, then compose;
// rebuild goes down and up. `make -n` prints the commands without running them.
func TestDevTargetsBuildTheImageBeforeStartingIt(t *testing.T) {
	dry := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("make", append([]string{"-n", "--no-print-directory"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("make -n %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	for engine, composeFile := range map[string]string{"podman": "compose.yaml", "docker": "compose.docker.yaml"} {
		out := dry("dev-up", "ENGINE="+engine)
		build := strings.Index(out, engine+" build -t localhost/lsp-adapter-dev:local -f tools/Containerfile tools")
		up := strings.Index(out, engine+" compose -f "+composeFile+" up -d")
		if build < 0 || up < 0 || build > up {
			t.Errorf("%s: dev-up must build the image, then start compose with %s:\n%s", engine, composeFile, out)
		}
	}
	out := dry("dev-rebuild")
	down, up := strings.Index(out, "dev-down"), strings.Index(out, "dev-up")
	if down < 0 || up < 0 || down > up {
		t.Errorf("dev-rebuild must run dev-down, then dev-up:\n%s", out)
	}
}

// Go commands are run in the dev container, from the host: make never runs Go
// itself.
func TestGoCommandsRunInTheDevContainer(t *testing.T) {
	out, err := exec.Command("make", "-n", "--no-print-directory", "build", "test", "fmt", "ENGINE=podman", "VERSION=v0").CombinedOutput()
	if err != nil {
		t.Fatalf("make -n: %v\n%s", err, out)
	}
	for _, want := range []string{
		"podman exec -w /workspaces/lsp-adapter lsp-adapter-dev env CGO_ENABLED=0 go build",
		"podman exec -w /workspaces/lsp-adapter lsp-adapter-dev go vet ./...",
		"podman exec -w /workspaces/lsp-adapter lsp-adapter-dev gofmt -l -w .",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// The scripts that kept the tools in a volume, and the mode where make ran
// inside the container, are gone; nothing may point at them any more.
func TestNothingPointsAtTheRemovedDevScripts(t *testing.T) {
	out, err := exec.Command("git", "grep", "-l", "-E", "dev-sync|dev-entrypoint|IN_DEV", "--", ".", ":!devenv_test.go").CombinedOutput()
	if err == nil {
		t.Errorf("these files still mention the removed dev scripts:\n%s", out)
	}
}
