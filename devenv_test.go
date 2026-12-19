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
// files and dev/Containerfile. Nothing runs them together in a test, so a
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

func TestComposeFilesTakeTheirNamesFromTheMakefile(t *testing.T) {
	mk := readRepoFile(t, "Makefile")
	image := firstMatch(t, `(?m)^DEV_IMAGE\s*:=\s*(\S+)`, mk, "DEV_IMAGE in the Makefile")
	container := firstMatch(t, `(?m)^DEV_CONTAINER\s*:=\s*(\S+)`, mk, "DEV_CONTAINER in the Makefile")
	dir := firstMatch(t, `(?m)^CONTAINER_DIR\s*:=\s*(\S+)`, mk, "CONTAINER_DIR in the Makefile")
	base := readRepoFile(t, "compose.yaml")
	for _, name := range []string{"DEV_IMAGE", "DEV_CONTAINER", "DEV_DIR"} {
		if !strings.Contains(base, "${"+name+":?") {
			t.Errorf("compose.yaml does not read ${%s:?...}: the name comes from the Makefile, and compose must stop with a message when it is missing", name)
		}
	}
	for _, literal := range []string{image, container, dir} {
		if strings.Contains(base, literal) {
			t.Errorf("compose.yaml writes %q itself: the names live in the Makefile only", literal)
		}
	}
	for _, f := range []string{"compose.yaml", "compose.podman.yaml", "compose.docker.yaml"} {
		if strings.Contains(readRepoFile(t, f), "build:") {
			t.Errorf("%s has a build: section; the Makefile builds the image", f)
		}
	}
	// everything compose.yaml mounts read-only on top of the project must exist: a
	// missing path makes the engine fail, or create it empty in the project
	for _, m := range regexp.MustCompile(`(?m)^\s*- (\./\S+?):\S+:ro`).FindAllStringSubmatch(base, -1) {
		if _, err := os.Stat(m[1]); err != nil {
			t.Errorf("compose.yaml mounts %s read-only, which does not exist: %v", m[1], err)
		}
	}
	// the project's own routing file names the same container and mount
	// (using {name} matching Makefile's $(NAME))
	routes := readRepoFile(t, ".ilmek.toml")
	wantContainer := strings.ReplaceAll(container, "$(NAME)", "{name}")
	wantDir := strings.ReplaceAll(dir, "$(NAME)", "{name}")
	if got := firstMatch(t, `(?m)^\[([^\]]+)\]`, routes, "a table in .ilmek.toml"); got != wantContainer {
		t.Errorf(".ilmek.toml routes to %q, but the dev container is %q", got, wantContainer)
	}
	if got := firstMatch(t, `(?m)^mount\s*=\s*"([^"]+)"`, routes, "mount in .ilmek.toml"); got != wantDir {
		t.Errorf(".ilmek.toml mounts %q, but the project is at %q in the container", got, wantDir)
	}
}

// What is engine-specific stays in its own file: keep-id is podman's and docker
// rejects it, user: is docker's and would be wrong with keep-id.
func TestEngineFilesHoldOnlyTheirOwnSettings(t *testing.T) {
	podman, docker := readRepoFile(t, "compose.podman.yaml"), readRepoFile(t, "compose.docker.yaml")
	base := readRepoFile(t, "compose.yaml")
	if !strings.Contains(podman, "userns_mode") || strings.Contains(podman, "user:") {
		t.Error("compose.podman.yaml must set userns_mode and no user:")
	}
	if !strings.Contains(docker, "user:") || strings.Contains(docker, "userns_mode") || strings.Contains(docker, "x-podman") {
		t.Error("compose.docker.yaml must set user: and nothing of podman's")
	}
	for _, word := range []string{"userns_mode", "x-podman", "user:"} {
		if strings.Contains(base, word) {
			t.Errorf("compose.yaml is the part common to both engines, and says %q", word)
		}
	}
}

// With the real compose tools, when they are installed: the base and the engine
// file merge into what is meant, and a missing name stops compose with a message.
// (`config` prints the merged result and starts nothing.)
func TestComposeFilesMergeWithTheRealTools(t *testing.T) {
	env := append(os.Environ(), "DEV_IMAGE=localhost/x-dev:local", "DEV_CONTAINER=x-dev", "DEV_DIR=/workspaces/x", "DEV_UID=1000", "DEV_GID=1000")
	config := func(cmd *exec.Cmd, env []string) (string, error) {
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Run("podman-compose", func(t *testing.T) {
		if _, err := exec.LookPath("podman-compose"); err != nil {
			t.Skip("podman-compose is not installed")
		}
		if _, err := exec.LookPath("podman"); err != nil {
			t.Skip("podman-compose needs podman to be installed")
		}
		out, err := config(exec.Command("podman-compose", "-f", "compose.yaml", "-f", "compose.podman.yaml", "config"), env)
		if err != nil {
			t.Fatalf("podman-compose config: %v\n%s", err, out)
		}
		for _, want := range []string{"userns_mode: keep-id", "image: localhost/x-dev:local", "container_name: x-dev", "working_dir: /workspaces/x", "in_pod: false"} {
			if !strings.Contains(out, want) {
				t.Errorf("the merged podman config lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "user: ") || strings.Contains(out, "volume-perms") {
			t.Errorf("the merged podman config has docker's settings:\n%s", out)
		}
		out, err = config(exec.Command("podman-compose", "-f", "compose.yaml", "-f", "compose.podman.yaml", "config"), os.Environ())
		if err == nil || !strings.Contains(out, "DEV_IMAGE") {
			t.Errorf("without DEV_IMAGE compose must stop and say so: err=%v\n%s", err, out)
		}
	})
	t.Run("docker compose", func(t *testing.T) {
		if err := exec.Command("docker", "compose", "version").Run(); err != nil {
			t.Skip("docker compose is not available")
		}
		out, err := config(exec.Command("docker", "compose", "-f", "compose.yaml", "-f", "compose.docker.yaml", "config"), env)
		if err != nil {
			t.Fatalf("docker compose config: %v\n%s", err, out)
		}
		for _, want := range []string{"user: 1000:1000", "volume-perms", "service_completed_successfully", "image: localhost/x-dev:local", "container_name: x-dev"} {
			if !strings.Contains(out, want) {
				t.Errorf("the merged docker config lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "keep-id") {
			t.Errorf("the merged docker config has podman's keep-id:\n%s", out)
		}
	})
}

// Every tool in the Containerfile is pinned to a version.
func TestContainerfilePins(t *testing.T) {
	cf := readRepoFile(t, "dev/Containerfile")
	version := regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	for _, arg := range []string{"GOLANGCI_LINT_VERSION", "GOPLS_VERSION", "GOIMPORTS_VERSION", "GOLANGCI_LINT_LANGSERVER_VERSION", "GOVULNCHECK_VERSION"} {
		if v := firstMatch(t, `(?m)^ARG `+arg+`=(\S+)`, cf, arg); !version.MatchString(v) {
			t.Errorf("%s is not a release version (vX.Y.Z): %q", arg, v)
		}
	}
	if !strings.Contains(cf, "FROM docker.io/golangci/golangci-lint:${GOLANGCI_LINT_VERSION} AS golangci-lint") {
		t.Error("the Containerfile must pull golangci-lint from the pinned official image")
	}
	// Every ARG referenced in a FROM line must be declared before the first FROM
	// (an ARG after a FROM is scoped to that stage, not later FROMs).
	firstFrom := strings.Index(cf, "\nFROM ")
	for _, arg := range []string{"GO_VERSION", "GOLANGCI_LINT_VERSION"} {
		if idx := strings.Index(cf, "\nARG "+arg+"="); idx < 0 || idx > firstFrom {
			t.Errorf("ARG %s must be declared before the first FROM", arg)
		}
	}
	// each `go install` uses a pinned version, never @latest or a branch
	installs := regexp.MustCompile(`go install "([^"@]+)@\$\{([A-Z_]+)\}"`).FindAllStringSubmatch(cf, -1)
	if len(installs) < 4 {
		t.Errorf("expected the four Go tools to be installed with go install <tool>@${..._VERSION}, found %d", len(installs))
	}
	for _, m := range installs {
		if !strings.Contains(cf, "ARG "+m[2]+"=") {
			t.Errorf("go install %s uses ${%s}, which no ARG defines", m[1], m[2])
		}
	}
	if strings.Contains(cf, "@latest") {
		t.Error("the Containerfile mentions @latest: every tool has to be pinned")
	}
}

// The build sends this whole directory to the engine and copies nothing from the
// repository, so the Containerfile stays alone in it: anything added would be
// sent with every build.
func TestBuildContextHoldsOnlyTheContainerfile(t *testing.T) {
	entries, err := os.ReadDir("dev")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "Containerfile" {
			t.Errorf("dev/%s: the build context is dev/, and it is meant to hold only the Containerfile", e.Name())
		}
	}
}

// What the dev targets run, and in which order: the image first, then compose;
// rebuild goes down and up. `make -n` prints the commands without running them.
// (When the image is rebuilt or not is tested below, with a fake engine.)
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
	for engine, engineFile := range map[string]string{"podman": "compose.podman.yaml", "docker": "compose.docker.yaml"} {
		out := dry("dev-up", "CONTAINER_ENGINE="+engine)
		build := strings.Index(out, engine+" build --label ilmek.recipe=")
		up := strings.Index(out, engine+" compose -f compose.yaml -f "+engineFile+" up -d")
		if build < 0 || up < 0 || build > up {
			t.Errorf("%s: dev-up must build the image, then start compose with compose.yaml and %s:\n%s", engine, engineFile, out)
		}
		if !strings.Contains(out, "DEV_IMAGE=localhost/ilmek-dev:local DEV_CONTAINER=ilmek-dev DEV_DIR=/workspaces/ilmek ") {
			t.Errorf("%s: compose is not given the names from the Makefile:\n%s", engine, out)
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
	out, err := exec.Command("make", "-n", "--no-print-directory", "build", "test", "fmt", "CONTAINER_ENGINE=podman", "VERSION=v0").CombinedOutput()
	if err != nil {
		t.Fatalf("make -n: %v\n%s", err, out)
	}
	for _, want := range []string{
		"podman exec -w /workspaces/ilmek ilmek-dev env CGO_ENABLED=0 go build",
		"podman exec -w /workspaces/ilmek ilmek-dev golangci-lint run ./...",
		"podman exec -w /workspaces/ilmek ilmek-dev go test -count=1 -race",
		"podman exec -w /workspaces/ilmek ilmek-dev golangci-lint fmt",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// `make test` runs no separate gofmt or go vet: golangci-lint does both, and
// this is what makes that true. Without the formatter in the config, a badly
// formatted file would pass `make test`.
func TestLintAlsoChecksFormatting(t *testing.T) {
	cfg := readRepoFile(t, ".golangci.yml")
	if !regexp.MustCompile(`(?ms)^formatters:.*?^\s+enable:\s*\n(\s+- \w+\n)*\s+- gofmt\b`).MatchString(cfg) {
		t.Error(".golangci.yml does not enable the gofmt formatter: make lint (and so make test) would not catch unformatted files")
	}
	if !regexp.MustCompile(`(?m)^\s*default:\s*standard\b`).MatchString(cfg) {
		t.Error(".golangci.yml does not use the standard linters, which include govet: make test runs no separate go vet")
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

// dev-build builds only when dev/Containerfile is not what the image was built
// from, shows the build's output only when it fails, and removes the image it
// replaced by its id, never with a prune. The engine is a fake that keeps the
// label and the id of the "image" in files; every build makes a new id.
func TestDevBuildBuildsOnlyWhenTheContainerfileChanged(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Makefile", "go.mod", "dev/Containerfile"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fake := filepath.Join(dir, "fakebin")
	state := filepath.Join(dir, "label")
	calls := filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> "$FAKE_CALLS"
case "$1 $2" in
"image inspect")
  case "$*" in
  *Labels*) [ -f "$FAKE_STATE" ] && cat "$FAKE_STATE" || exit 1 ;;
  *) [ -f "$FAKE_STATE.id" ] && cat "$FAKE_STATE.id" || exit 1 ;;
  esac ;;
*) if [ "$1" = build ]; then
     if [ -n "$FAKE_FAIL" ]; then echo "STEP 3: the network is down" >&2; exit 1; fi
     for a in "$@"; do case "$a" in ilmek.recipe=*) printf '%s\n' "${a#*=}" > "$FAKE_STATE" ;; esac; done
     n=$(cat "$FAKE_STATE.n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_STATE.n"; echo "sha256:image$n" > "$FAKE_STATE.id"
     echo "STEP 1: lots of output"
   fi ;;
esac
`
	if err := os.MkdirAll(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PATH="+fake+":"+os.Getenv("PATH"), "FAKE_STATE="+state, "FAKE_CALLS="+calls)
	run := func(extra ...string) (string, error) {
		cmd := exec.Command("make", "--no-print-directory", "dev-build", "CONTAINER_ENGINE=podman")
		cmd.Dir, cmd.Env = dir, append(env, extra...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	calledWith := func(text string) int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), text)
	}

	wantImage := "localhost/" + filepath.Base(dir) + "-dev:local"
	out, err := run()
	if err != nil || calledWith("build --label ilmek.recipe=") != 1 || !strings.Contains(out, "built "+wantImage) || strings.Contains(out, "STEP 1") {
		t.Fatalf("first build: err=%v (want one build, with the build's output hidden):\n%s", err, out)
	}
	if !strings.Contains(out+"", "building") || calledWith("-f dev/Containerfile dev") != 1 {
		t.Errorf("the build must use dev/ as its context:\n%s", out)
	}
	if calledWith("rmi") != 0 || calledWith("prune") != 0 {
		t.Errorf("the first build has no old image to remove, and nothing is pruned")
	}
	if out, err = run(); err != nil || calledWith("build --label") != 1 || !strings.Contains(out, "up to date") {
		t.Fatalf("second run must not build: err=%v:\n%s", err, out)
	}
	appendTo(t, filepath.Join(dir, "dev/Containerfile"), "\n# a pin changed\n")
	if out, err = run(); err != nil || calledWith("build --label") != 2 {
		t.Fatalf("a changed Containerfile must build: err=%v:\n%s", err, out)
	}
	if calledWith("rmi sha256:image1") != 1 || calledWith("rmi sha256:image2") != 0 || calledWith("prune") != 0 {
		data, _ := os.ReadFile(calls)
		t.Errorf("the second build must remove the first image by id, keep its own, and prune nothing:\n%s", data)
	}
	appendTo(t, filepath.Join(dir, "dev/Containerfile"), "\n# changed again\n")
	if out, err = run("FAKE_FAIL=1"); err == nil || !strings.Contains(out, "the network is down") {
		t.Errorf("a failed build must fail and show why: err=%v\n%s", err, out)
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// `make help` is the list of commands, so a command that is missing from it is
// a command nobody finds. Every rule of the Makefile has a description, except
// the two helpers, and every description is listed, in columns that line up and
// that fit a terminal of 80 columns.
func TestHelpListsEveryTargetInAlignedColumns(t *testing.T) {
	helpers := map[string]bool{"require-dev-container": true}
	mk := readRepoFile(t, "Makefile")
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^([a-z][a-z-]*):(.*)$`).FindAllStringSubmatch(mk, -1) {
		if helpers[m[1]] {
			continue
		}
		if !strings.Contains(m[2], "## ") {
			t.Errorf("the target %s has no description (## ...): it would be missing from make help", m[1])
		}
		want = append(want, m[1])
	}
	out, err := exec.Command("make", "help", "CONTAINER_ENGINE=podman").CombinedOutput()
	if err != nil {
		t.Fatalf("make help: %v\n%s", err, out)
	}
	column, listed := -1, map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if len(line) > 80 {
			t.Errorf("help line is longer than 80 columns (%d): %q", len(line), line)
		}
		m := regexp.MustCompile(`^  (\S+)( +)(\S.*)$`).FindStringSubmatch(line)
		if m == nil || strings.HasPrefix(line, "           ") {
			continue
		}
		listed[m[1]] = true
		if col := 2 + len(m[1]) + len(m[2]); column >= 0 && col != column {
			t.Errorf("the description of %s starts at column %d, the others at %d", m[1], col, column)
		} else {
			column = col
		}
	}
	for _, name := range want {
		if !listed[name] {
			t.Errorf("make help does not list %s:\n%s", name, out)
		}
	}
}

// The engine is podman unless CONTAINER_ENGINE says otherwise, from the
// environment or the command line, and the docker compose file goes with docker
// (a path to the docker program counts too). No file of the project chooses it:
// the dev container can write to the project.
func TestEngineComesFromTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	mk, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), mk, 0o644); err != nil {
		t.Fatal(err)
	}
	// a file named like the old setting must change nothing
	if err := os.WriteFile(filepath.Join(dir, "Makefile.local"), []byte("docker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dry := func(env string, args ...string) string {
		t.Helper()
		cmd := exec.Command("make", append([]string{"-n", "--no-print-directory", "dev-up"}, args...)...)
		cmd.Dir = dir
		cmd.Env = os.Environ()
		if env != "" {
			cmd.Env = append(cmd.Env, env)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("make -n dev-up: %v\n%s", err, out)
		}
		return string(out)
	}
	if out := dry(""); !strings.Contains(out, "podman build") || !strings.Contains(out, "compose -f compose.yaml -f compose.podman.yaml") {
		t.Errorf("without CONTAINER_ENGINE (and with a Makefile.local that says docker) it must be podman:\n%s", out)
	}
	if out := dry("CONTAINER_ENGINE=docker"); !strings.Contains(out, "docker build") || !strings.Contains(out, "-f compose.docker.yaml") {
		t.Errorf("CONTAINER_ENGINE=docker in the environment must give docker and its compose file:\n%s", out)
	}
	if out := dry("CONTAINER_ENGINE=/usr/bin/docker"); !strings.Contains(out, "-f compose.docker.yaml") {
		t.Errorf("a path to docker must also pick the docker compose file:\n%s", out)
	}
	if out := dry("", "CONTAINER_ENGINE=docker"); !strings.Contains(out, "docker build") {
		t.Errorf("CONTAINER_ENGINE=docker on the command line must give docker:\n%s", out)
	}
	if out := dry("CONTAINER_ENGINE=nerdctl"); !strings.Contains(out, "nerdctl compose -f compose.yaml -f compose.docker.yaml") {
		t.Errorf("non-podman engine must default to standard compose.docker.yaml:\n%s", out)
	}
	if out := dry("", "COMPOSE_CMD=docker-compose", "COMPOSE_OVERRIDE="); !strings.Contains(out, "docker-compose -f compose.yaml") || strings.Contains(out, "compose.podman.yaml") {
		t.Errorf("COMPOSE_CMD and empty COMPOSE_OVERRIDE must be respected:\n%s", out)
	}
}
