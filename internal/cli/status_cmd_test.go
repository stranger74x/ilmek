package cli

import (
	"encoding/json"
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

func TestStatusJSONOutputsStructuredRoutesAndFormatters(t *testing.T) {
	home, cfg := projectUnderTempHome(t)
	repo := mustMkdir(t, filepath.Join(home, "myapp"))
	mustMkdir(t, filepath.Join(repo, ".git"))
	universal, err := naming.UniversalContainer(repo)
	if err != nil {
		t.Fatal(err)
	}
	statusEngine(t, cfg, universal)

	defs := `[universal]
mount = "/workspaces/{name}"
lsps = ["taplo"]
`
	if err := os.WriteFile(filepath.Join(cfg, "ilmek", "definitions.toml"), []byte(defs), 0o644); err != nil {
		t.Fatal(err)
	}
	project := `[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls"]

[{name}-dev.format]
"*.go" = ["goimports"]
`
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}

	// Without --all: only project routes and formatters.
	code, out, errOut := runCLI(t, "status", "--project", repo, "--json")
	if code != 0 {
		t.Fatalf("status --json: code %d: %s", code, errOut)
	}
	var got statusJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal status --json: %v\n%s", err, out)
	}
	if got.Project != repo {
		t.Errorf("project = %q, want %q", got.Project, repo)
	}
	if !got.Universal.Running || got.Universal.Container != universal {
		t.Errorf("universal = %+v, want running %q", got.Universal, universal)
	}
	if len(got.Routes) != 1 || got.Routes[0].Name != "gopls" || got.Routes[0].Container != "myapp-dev" || got.Routes[0].Running {
		t.Errorf("routes without --all = %+v", got.Routes)
	}
	wantShimPath := filepath.Join(got.ShimsDir, shimFileName("gopls"))
	if got.Routes[0].ShimPath != wantShimPath {
		t.Errorf("shim_path = %q, want %q", got.Routes[0].ShimPath, wantShimPath)
	}
	if len(got.Formatters) != 1 || got.Formatters[0].Pattern != "*.go" {
		t.Errorf("formatters = %+v", got.Formatters)
	}

	// With --all: includes universal routes too.
	code, out, errOut = runCLI(t, "status", "--project", repo, "--all", "--json")
	if code != 0 {
		t.Fatalf("status --all --json: code %d: %s", code, errOut)
	}
	got = statusJSON{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal status --all --json: %v\n%s", err, out)
	}
	if len(got.Routes) != 2 {
		t.Fatalf("expected 2 routes with --all, got %+v", got.Routes)
	}
	byName := map[string]statusRouteJSON{}
	for _, r := range got.Routes {
		byName[r.Name] = r
	}
	if !byName["taplo"].Running || byName["taplo"].Source != "universal" {
		t.Errorf("universal route = %+v", byName["taplo"])
	}

	// Formatter config error is reported in format_error while routes still serialize.
	bad := "[{name}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n\n[{name}-dev.format]\n\"*.go\" = [\"{file}\"]\n"
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "status", "--project", repo, "--json")
	if code != 0 {
		t.Fatalf("status --json with format error: code %d: %s", code, errOut)
	}
	got = statusJSON{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal status --json (format error): %v\n%s", err, out)
	}
	if !strings.Contains(got.FormatError, "the command itself cannot be {file}") {
		t.Errorf("format_error = %q, want {file} error", got.FormatError)
	}
	if len(got.Routes) != 1 || got.Routes[0].Name != "gopls" || len(got.Formatters) != 0 {
		t.Errorf("unexpected routes/formatters on format error: %+v", got)
	}
}
