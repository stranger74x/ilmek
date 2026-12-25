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

[universal.format]
"*.toml" = ["taplo", "fmt", "-"]
`
	if err := os.WriteFile(filepath.Join(cfg, "ilmek", "definitions.toml"), []byte(defs), 0o644); err != nil {
		t.Fatal(err)
	}
	project := `[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls"]

[{name}-dev.format]
"*.go" = ["goimports", "--flag=a&b<c>"]
`
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}

	// Without --all (and before sync): only project routes/formatters, plus hidden universal counts.
	code, out, errOut := runCLI(t, "status", "--project", repo, "--json")
	if code != 0 {
		t.Fatalf("status --json: code %d: %s", code, errOut)
	}
	// HTML characters in formatter args must not be escaped as \u0026 / \u003c.
	if !strings.Contains(out, `"--flag=a&b<c>"`) {
		t.Errorf("expected unescaped HTML characters in JSON output:\n%s", out)
	}
	var got statusJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal status --json: %v\n%s", err, out)
	}
	if got.Project != repo {
		t.Errorf("project = %q, want %q", got.Project, repo)
	}
	if !got.Universal.Running || got.Universal.State != "running" || got.Universal.PID != 4242 || got.Universal.Container != universal {
		t.Errorf("universal = %+v, want running pid 4242 %q", got.Universal, universal)
	}
	if len(got.Routes) != 1 {
		t.Fatalf("routes without --all = %+v, want 1", got.Routes)
	}
	r0 := got.Routes[0]
	wantShimPath := filepath.Join(got.ShimsDir, shimFileName("gopls"))
	if r0.Name != "gopls" || r0.Source != "project" || r0.Container != "myapp-dev" || r0.ResolvedContainer != "myapp-dev" ||
		r0.Mount != "/workspaces/myapp" || r0.State != "stopped" || r0.Running || r0.Shim != "missing" || r0.ShimPath != wantShimPath {
		t.Errorf("project route = %+v", r0)
	}
	if len(got.Formatters) != 1 || got.Formatters[0].Pattern != "*.go" || got.Formatters[0].ResolvedContainer != "myapp-dev" ||
		got.Formatters[0].State != "stopped" || got.Formatters[0].Running || len(got.Formatters[0].Steps) != 1 {
		t.Errorf("formatters = %+v", got.Formatters)
	}
	if got.HiddenUniversalRoutes != 1 || got.HiddenUniversalBrokenShims != 0 || got.HiddenUniversalFormatters != 1 {
		t.Errorf("hidden universal counts = routes:%d broken:%d formatters:%d (taplo was synced by setup)",
			got.HiddenUniversalRoutes, got.HiddenUniversalBrokenShims, got.HiddenUniversalFormatters)
	}

	// After removing taplo's shim and running sync for gopls, verify broken hidden shim detection then ok state.
	if err := os.Remove(filepath.Join(got.ShimsDir, shimFileName("taplo"))); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "status", "--project", repo, "--json")
	if code != 0 {
		t.Fatalf("status --json after removing taplo shim: code %d: %s", code, errOut)
	}
	got = statusJSON{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.HiddenUniversalBrokenShims != 1 {
		t.Errorf("hidden_universal_broken_shims = %d, want 1", got.HiddenUniversalBrokenShims)
	}

	if code, _, errOut := runCLI(t, "sync", "--project", repo); code != 0 {
		t.Fatalf("sync: code %d: %s", code, errOut)
	}
	// With --all after sync: includes universal route and universal formatter with resolved_container and shim == "ok".
	code, out, errOut = runCLI(t, "status", "--project", repo, "--all", "--json")
	if code != 0 {
		t.Fatalf("status --all --json: code %d: %s", code, errOut)
	}
	got = statusJSON{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal status --all --json: %v\n%s", err, out)
	}
	if got.HiddenUniversalRoutes != 0 || got.HiddenUniversalBrokenShims != 0 || got.HiddenUniversalFormatters != 0 {
		t.Errorf("expected zero hidden counts with --all, got %+v", got)
	}
	if len(got.Routes) != 2 {
		t.Fatalf("expected 2 routes with --all, got %+v", got.Routes)
	}
	byName := map[string]statusRouteJSON{}
	for _, r := range got.Routes {
		byName[r.Name] = r
	}
	if byName["gopls"].Shim != "ok" {
		t.Errorf("gopls shim after sync = %q, want ok", byName["gopls"].Shim)
	}
	taplo := byName["taplo"]
	if !taplo.Running || taplo.State != "running" || taplo.PID != 4242 || taplo.Source != "universal" ||
		taplo.Container != "universal" || taplo.ResolvedContainer != universal || taplo.Shim != "ok" {
		t.Errorf("universal route = %+v", taplo)
	}
	if len(got.Formatters) != 2 {
		t.Fatalf("expected 2 formatters with --all, got %+v", got.Formatters)
	}
	fmtByPat := map[string]statusFormatterJSON{}
	for _, f := range got.Formatters {
		fmtByPat[f.Pattern] = f
	}
	tomlFmt := fmtByPat["*.toml"]
	if !tomlFmt.Running || tomlFmt.State != "running" || tomlFmt.PID != 4242 || tomlFmt.Source != "universal" ||
		tomlFmt.Container != "universal" || tomlFmt.ResolvedContainer != universal {
		t.Errorf("universal formatter = %+v", tomlFmt)
	}

	// Formatter config error is reported in format_error while routes still serialize and formatters is [] (not null).
	bad := "[{name}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n\n[{name}-dev.format]\n\"*.go\" = [\"{file}\"]\n"
	if err := os.WriteFile(filepath.Join(repo, ".ilmek.toml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "status", "--project", repo, "--json")
	if code != 0 {
		t.Fatalf("status --json with format error: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, `"formatters": []`) {
		t.Errorf("expected empty formatters array [] in JSON, got:\n%s", out)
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

	// Missing engine surfaces structured state == "unknown" and state_detail.
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \"/no/such/engine/bin\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "status", "--project", repo, "--json")
	if code != 0 {
		t.Fatalf("status --json missing engine: code %d: %s", code, errOut)
	}
	got = statusJSON{}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Universal.Running || got.Universal.State != "unknown" || !strings.Contains(got.Universal.StateDetail, "not found") {
		t.Errorf("missing engine universal = %+v", got.Universal)
	}

	// Invalid {name} container resolution fails loudly with empty stdout (no partial JSON).
	badDir := mustMkdir(t, filepath.Join(home, "bad name"))
	if err := os.WriteFile(filepath.Join(badDir, ".ilmek.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "status", "--project", badDir, "--json")
	if code == 0 || out != "" || !strings.Contains(errOut, "not a valid container name") {
		t.Errorf("expected loud error and empty stdout for invalid dir name, got code %d, stdout %q, stderr %q", code, out, errOut)
	}
}
