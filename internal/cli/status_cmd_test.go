package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/naming"
)

// cmdStatus itself, not only the printing of it: it finds the project, reads
// the config, asks the engine which containers run, and prints. The engine is a
// script that says the universal container of the project runs, and that
// nothing else does.
func statusEngine(t *testing.T, cfg, runningContainer string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *inspect*\" " + runningContainer + "\") echo 4242;;\n" +
		"  *inspect*) echo 'no such container' >&2; exit 1;;\n" +
		"esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+bin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStatusCommandShowsTheProjectsRoutesAndFormatters(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	repo := mustMkdir(t, filepath.Join(home, "repo"))
	mustMkdir(t, filepath.Join(repo, ".git"))
	sub := mustMkdir(t, filepath.Join(repo, "pkg", "deep"))
	universal, err := naming.UniversalContainer(repo)
	if err != nil {
		t.Fatal(err)
	}
	statusEngine(t, cfg, universal)
	project := `[universal]
mount = "/workspaces/{name}"
lsps = ["gopls"]

[universal.format]
"*.go" = [["goimports"], ["gofmt", "-s"]]
"*.py" = ["black", "-q", "-"]

[other-box]
container = "other-box"
mount = "/src"
`
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}

	// run from a subdirectory: it is the repository's status
	code, out, errOut := runCLI(t, "status", "--project", sub)
	if code != 0 {
		t.Fatalf("status: code %d: %s", code, errOut)
	}
	rows := statusRows(out)
	if r := rows["gopls"]; !strings.Contains(r, "running (pid 4242)") {
		t.Errorf("the universal route is not shown as running: %q\n%s", r, out)
	}
	if r := rows["other-box"]; !strings.Contains(r, "stopped") {
		t.Errorf("another container must be shown as stopped: %q", r)
	}
	if r := rows["*.go"]; !strings.Contains(r, "running (pid 4242)") || !strings.HasSuffix(strings.TrimSpace(r), "goimports | gofmt -s") {
		t.Errorf("the go formatter row: %q", r)
	}
	if r := rows["*.py"]; !strings.HasSuffix(strings.TrimSpace(r), "black -q -") {
		t.Errorf("the python formatter row: %q", r)
	}
}

func TestStatusCommandShowsAFormatterConfigErrorAndStillTheRoutes(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	repo := mustMkdir(t, filepath.Join(home, "repo"))
	mustMkdir(t, filepath.Join(repo, ".git"))
	statusEngine(t, cfg, "nothing-runs")
	bad := "[universal]\nmount = \"/w\"\nlsps = [\"gopls\"]\n\n[universal.format]\n\"*.ts\" = [[\"a\"], [\"{file}\"]]\n"
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "status", "--project", repo)
	if code != 0 {
		t.Fatalf("status must still work: code %d: %s", code, errOut)
	}
	for _, want := range []string{"gopls", "formatters: CONFIG ERROR", "the command itself cannot be {file}"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
}

func TestStatusCommandResolvesNamePlaceholderInContainer(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	repo := mustMkdir(t, filepath.Join(home, "myapp"))
	mustMkdir(t, filepath.Join(repo, ".git"))
	statusEngine(t, cfg, "myapp-dev")
	project := `[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls"]

[{name}-dev.format]
"*.go" = ["goimports"]
`
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, "status", "--project", repo)
	if code != 0 {
		t.Fatalf("status: code %d: %s", code, errOut)
	}
	rows := statusRows(out)
	if r := rows["gopls"]; !strings.Contains(r, "myapp-dev") || !strings.Contains(r, "running (pid 4242)") {
		t.Errorf("gopls row did not resolve container: %q\n%s", r, out)
	}
	if r := rows["*.go"]; !strings.Contains(r, "myapp-dev") || !strings.Contains(r, "running (pid 4242)") {
		t.Errorf("*.go formatter row did not resolve container: %q\n%s", r, out)
	}

	bad := mustMkdir(t, filepath.Join(home, "bad name"))
	if err := os.WriteFile(filepath.Join(bad, ".ilmek.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "status", "--project", bad)
	if code == 0 || !strings.Contains(errOut, "not a valid container name") {
		t.Errorf("expected loud error for invalid dir name, got code %d, stderr %q", code, errOut)
	}
}
