package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// `make lint` runs golangci-lint in the dev container, and when that cannot read the standard library
// of the container's Go it says in words what to do. It is run here for real,
// with an engine and a golangci-lint that do what a test tells them to.

// exportDataFailure is what golangci-lint v2.13.2 printed against a newer Go,
// as it was seen: a wall of typecheck lines that ends in the real cause.
const exportDataFailure = `internal/naming/naming.go:12:2: could not import encoding/hex (/usr/local/go/src/encoding/hex/hex.go:9:2: could not import errors (/usr/local/go/src/errors/wrap.go:8:2: could not import internal/reflectlite (/usr/local/go/src/internal/reflectlite/swapper.go:8:2: could not import internal/goarch (-: could not load export data: internal error in importing "internal/goarch" (cannot decode "internal/goarch", export data version 5 is greater than maximum supported version 4); please report an issue)))) (typecheck)
        "encoding/hex"
        ^
6 issues:
* typecheck: 6
`

func runMakeLint(t *testing.T, fakeOutput string, fakeExit int) (output string, ok bool) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = --version ]; then echo 'golangci-lint has version 2.13.2 built with go1.27.0 from x on y'; exit 0; fi\n" +
		"cat <<'END'\n" + fakeOutput + "END\n" +
		"exit " + string(rune('0'+fakeExit)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "golangci-lint"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// A fake engine: `inspect` says the dev container runs, and `exec -w DIR
	// CONTAINER cmd...` runs cmd here, where the fake golangci-lint is.
	engine := "#!/bin/sh\ncase \"$1\" in inspect) echo true ;; exec) shift 4; exec \"$@\" ;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(engine), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("make", "--no-print-directory", "lint", "CONTAINER_ENGINE=podman")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func TestLintSaysWhatToDoWhenGolangciLintCannotReadTheStandardLibrary(t *testing.T) {
	out, ok := runMakeLint(t, exportDataFailure, 1)
	if ok {
		t.Error("make lint succeeded although golangci-lint failed")
	}
	for _, want := range []string{
		"export data version 5 is greater than maximum supported version 4", // the original text stays
		"lint: golangci-lint 2.13.2 is too old for the Go in this container (go",
		"GOLANGCI_LINT_VERSION", "dev/Containerfile", "make dev-rebuild",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// An ordinary finding is shown as it is, without the advice about the version,
// and still fails; a clean run passes quietly.
func TestLintDoesNotBlameTheVersionForAnOrdinaryFinding(t *testing.T) {
	out, ok := runMakeLint(t, "internal/x/x.go:3:2: Error return value of `f.Close` is not checked (errcheck)\n1 issues:\n* errcheck: 1\n", 1)
	if ok || !strings.Contains(out, "(errcheck)") || strings.Contains(out, "too old") {
		t.Errorf("ok=%v:\n%s", ok, out)
	}
	out, ok = runMakeLint(t, "0 issues.\n", 0)
	if !ok || strings.Contains(out, "lint:") {
		t.Errorf("a clean run: ok=%v:\n%s", ok, out)
	}
}
