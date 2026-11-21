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
	for engine, composeFile := range map[string]string{"podman": "compose.yaml", "docker": "compose.docker.yaml"} {
		out := dry("dev-up", "ENGINE="+engine)
		build := strings.Index(out, engine+" build --label ilmek.recipe=")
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
		"podman exec -w /workspaces/ilmek ilmek-dev env CGO_ENABLED=0 go build",
		"podman exec -w /workspaces/ilmek ilmek-dev go vet ./...",
		"podman exec -w /workspaces/ilmek ilmek-dev gofmt -l -w .",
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

// dev-build builds only when tools/ is not what the image was built from, shows
// the build's output only when it fails, and removes what it leaves by name
// and id, never with a prune.
// The engine is a fake that keeps the label of the "image" in a file.
func TestDevBuildBuildsOnlyWhenToolsChanged(t *testing.T) {
	dir := t.TempDir()
	copyFile := func(from, to string) {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyFile("Makefile", filepath.Join(dir, "Makefile"))
	copyFile("go.mod", filepath.Join(dir, "go.mod"))
	files, err := filepath.Glob("tools/*")
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := filepath.Glob("tools/*/*")
	for _, f := range append(files, sub...) {
		if st, err := os.Stat(f); err == nil && !st.IsDir() {
			copyFile(f, filepath.Join(dir, f))
		}
	}
	fake := filepath.Join(dir, "fakebin")
	state := filepath.Join(dir, "label")
	calls := filepath.Join(dir, "calls")
	// The fake keeps the label and the id of the "image" in files; every build of
	// the final image (no --target) makes a new id.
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
     case "$*" in
     *--target*) ;;
     *) for a in "$@"; do case "$a" in ilmek.recipe=*) printf '%s\n' "${a#*=}" > "$FAKE_STATE" ;; esac; done
        n=$(cat "$FAKE_STATE.n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_STATE.n"; echo "sha256:image$n" > "$FAKE_STATE.id" ;;
     esac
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
		cmd := exec.Command("make", append([]string{"--no-print-directory", "dev-build", "ENGINE=podman"}, extra...)...)
		cmd.Dir, cmd.Env = dir, append(env, extra...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	builds := func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "build --label")
	}

	out, err := run()
	if err != nil || builds() != 1 || !strings.Contains(out, "built localhost/ilmek-dev:local") || strings.Contains(out, "STEP 1") {
		t.Fatalf("first build: err=%v builds=%d (want 1, with the build's output hidden):\n%s", err, builds(), out)
	}
	data, _ := os.ReadFile(calls)
	for _, want := range []string{"build --target golangci-lint -t localhost/ilmek-dev-stage-golangci-lint:build",
		"build --target go-tools -t localhost/ilmek-dev-stage-go-tools:build",
		"rmi localhost/ilmek-dev-stage-golangci-lint:build", "rmi localhost/ilmek-dev-stage-go-tools:build"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the calls lack %q:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "prune") || strings.Contains(string(data), "rmi sha256") {
		t.Errorf("a first build has no old image to remove, and nothing is pruned:\n%s", data)
	}
	if out, err = run(); err != nil || builds() != 1 || !strings.Contains(out, "up to date") {
		t.Fatalf("second run must not build: err=%v builds=%d:\n%s", err, builds(), out)
	}
	appendTo(t, filepath.Join(dir, "tools/go.mod"), "\n// bumped\n")
	if out, err = run(); err != nil || builds() != 2 {
		t.Fatalf("a changed pin must build: err=%v builds=%d:\n%s", err, builds(), out)
	}
	if data, _ := os.ReadFile(calls); !strings.Contains(string(data), "rmi sha256:image1") || strings.Contains(string(data), "rmi sha256:image2") {
		t.Errorf("the second build must remove the first image by id, and keep its own:\n%s", data)
	}
	appendTo(t, filepath.Join(dir, "tools/Containerfile"), "\n# changed\n")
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
	helpers := map[string]bool{"require-dev-container": true, "live-files": true}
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
	out, err := exec.Command("make", "help", "ENGINE=podman").CombinedOutput()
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
