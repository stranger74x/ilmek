package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSetupExtractsUniversalAndProjectTemplatesWithoutOverwriting(t *testing.T) {
	cfg := isolated(t)
	if code, out, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	} else if !strings.Contains(out, "universal/Containerfile") || !strings.Contains(out, "templates") {
		t.Errorf("setup output should mention universal Containerfile and templates:\n%s", out)
	}

	mustExist := []string{
		"universal/Containerfile",
		"templates/default/template.toml",
		"templates/default/project/compose.yaml",
		"templates/default/project/compose.podman.yaml",
		"templates/default/project/compose.docker.yaml",
		"templates/default/project/Makefile",
		"templates/default/project/justfile",
		"templates/default/project/.ilmek.toml",
		"templates/default/project/dev/Containerfile",
		"templates/default/langs/go/lang.toml",
		"templates/default/langs/go/Containerfile.snippet",
		"templates/default/langs/python/lang.toml",
		"templates/default/langs/rust/lang.toml",
		"templates/default/langs/ts/lang.toml",
		"templates/default/langs/cpp/lang.toml",
		"templates/default/langs/zig/lang.toml",
		"templates/default/langs/lua/lang.toml",
		"templates/default/langs/java/lang.toml",
		"templates/default/langs/ruby/lang.toml",
		"templates/default/langs/csharp/lang.toml",
	}
	for _, rel := range mustExist {
		p := filepath.Join(cfg, "ilmek", filepath.FromSlash(rel))
		if _, err := os.Stat(p); err != nil {
			t.Errorf("setup did not write %s: %v", rel, err)
		}
	}

	// Default universal setup ships the unified docker-language-server.
	defsRaw, err := os.ReadFile(filepath.Join(cfg, "ilmek", "definitions.toml"))
	if err != nil {
		t.Fatalf("read definitions.toml: %v", err)
	}
	if !strings.Contains(string(defsRaw), `"docker-language-server"`) {
		t.Errorf("definitions.toml should include docker-language-server:\n%s", defsRaw)
	}
	cfRaw, err := os.ReadFile(filepath.Join(cfg, "ilmek", "universal", "Containerfile"))
	if err != nil {
		t.Fatalf("read universal/Containerfile: %v", err)
	}
	cfStr := string(cfRaw)
	if !strings.Contains(cfStr, "docker-language-server") {
		t.Errorf("universal/Containerfile should install docker-language-server:\n%s", cfStr)
	}
	for _, legacy := range []string{"dockerfile-language-server-nodejs", "compose-language-service"} {
		if strings.Contains(cfStr, legacy) {
			t.Errorf("universal/Containerfile should not mention legacy %q:\n%s", legacy, cfStr)
		}
	}

	// Every shipped language preset must parse cleanly and declare at least one LSP.
	langsDir := filepath.Join(cfg, "ilmek", "templates", "default", "langs")
	for _, lang := range listAvailableLangs(langsDir) {
		preset, err := loadLangPreset(langsDir, lang)
		if err != nil {
			t.Errorf("preset %q failed to load: %v", lang, err)
			continue
		}
		if len(preset.lsps) == 0 {
			t.Errorf("preset %q declares no lsps", lang)
		}
		if preset.snippets["containerfile"] == "" {
			t.Errorf("preset %q has an empty Containerfile.snippet", lang)
		}
	}

	// Custom edits in extracted templates must survive a second `ilmek setup`.
	custom := filepath.Join(cfg, "ilmek", "universal", "Containerfile")
	if err := os.WriteFile(custom, []byte("# custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("second setup: code %d: %s", code, errOut)
	}
	if got, _ := os.ReadFile(custom); string(got) != "# custom\n" {
		t.Errorf("second setup overwrote user edit: %q", got)
	}
}

func TestInitComposesMultipleLanguagesAndSyncsShims(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	proj := t.TempDir()
	code, out, errOut := runCLI(t, "init", "--project", proj, "go", "python", "go")
	if code != 0 {
		t.Fatalf("init go python: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "synced shims") {
		t.Errorf("expected init to sync shims:\n%s", out)
	}

	// All project template files exist.
	for _, rel := range []string{"compose.yaml", "compose.podman.yaml", "compose.docker.yaml", "Makefile", "justfile", ".ilmek.toml", "dev/Containerfile"} {
		if _, err := os.Stat(filepath.Join(proj, rel)); err != nil {
			t.Errorf("init did not create %s: %v", rel, err)
		}
	}

	// dev/Containerfile has a single apt-get install with merged deduplicated packages and both snippets.
	cfBytes, err := os.ReadFile(filepath.Join(proj, "dev", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	cf := string(cfBytes)
	if strings.Count(cf, "apt-get update") != 1 {
		t.Errorf("expected exactly 1 apt-get update in Containerfile:\n%s", cf)
	}
	for _, want := range []string{
		"ca-certificates curl git gcc libc6-dev python3 python3-venv",
		"# --- Go",
		"# --- Python",
		"gopls@latest",
		"uv tool install basedpyright",
	} {
		if !strings.Contains(cf, want) {
			t.Errorf("Containerfile lacks %q:\n%s", want, cf)
		}
	}
	if strings.Contains(cf, "{{PACKAGES}}") || strings.Contains(cf, "{{SNIPPET:") {
		t.Errorf("unreplaced placeholder left in Containerfile:\n%s", cf)
	}

	// .ilmek.toml contains merged LSPs and no placeholders.
	tomlBytes, err := os.ReadFile(filepath.Join(proj, ".ilmek.toml"))
	if err != nil {
		t.Fatal(err)
	}
	toml := string(tomlBytes)
	for _, lsp := range []string{`"gopls"`, `"golangci-lint-langserver"`, `"basedpyright-langserver"`, `"ruff"`} {
		if !strings.Contains(toml, lsp) {
			t.Errorf(".ilmek.toml lacks %s:\n%s", lsp, toml)
		}
	}
	if strings.Contains(toml, "{{LSPS}}") {
		t.Errorf("unreplaced placeholder left in .ilmek.toml:\n%s", toml)
	}

	// Shims were automatically created for the project's LSPs.
	for _, lsp := range []string{"gopls", "golangci-lint-langserver", "basedpyright-langserver", "ruff"} {
		if _, err := os.Lstat(shimPath(t, lsp)); err != nil {
			t.Errorf("init did not create shim for %s: %v", lsp, err)
		}
	}
}

func TestInitWithoutLanguagesCreatesSkeletonAndRefusesConflictsAllOrNothing(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Empty project: creates skeleton cleanly.
	proj := t.TempDir()
	code, _, errOut := runCLI(t, "init", "--project", proj)
	if code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
	}

	cfBytes, err := os.ReadFile(filepath.Join(proj, "dev", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	cf := string(cfBytes)
	if !strings.Contains(cf, "ca-certificates curl git; \\") {
		t.Errorf("expected clean base apt line with no extra packages:\n%s", cf)
	}
	if !strings.Contains(cf, "# Toolchain and language servers") {
		t.Errorf("expected skeleton comment in Containerfile:\n%s", cf)
	}
	if strings.Contains(cf, "{{SNIPPET:") {
		t.Errorf("unreplaced snippet placeholder left in Containerfile:\n%s", cf)
	}

	// Deleting justfile and re-running `ilmek init` must refuse (all-or-nothing)
	// and never resurrect the deleted file.
	if err := os.Remove(filepath.Join(proj, "justfile")); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "init", "--project", proj)
	if code == 0 {
		t.Fatal("second init succeeded when project files already exist")
	}
	for _, want := range []string{"refused", "nothing changed", "Makefile", "ilmek init --diff", "ilmek init --to <dir>"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, "justfile")); !os.IsNotExist(err) {
		t.Error("second init resurrected deleted justfile")
	}

	// Pre-existing Makefile in an otherwise empty dir: refuses without writing ANY other file.
	conflictProj := t.TempDir()
	existing := filepath.Join(conflictProj, "Makefile")
	if err := os.WriteFile(existing, []byte("# my custom makefile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "init", "--project", conflictProj)
	if code == 0 {
		t.Fatal("init succeeded despite pre-existing Makefile")
	}
	if !strings.Contains(errOut, "Makefile") {
		t.Errorf("stderr should list conflicting Makefile:\n%s", errOut)
	}
	if got, _ := os.ReadFile(existing); string(got) != "# my custom makefile\n" {
		t.Errorf("init modified existing Makefile: %q", got)
	}
	if _, err := os.Stat(filepath.Join(conflictProj, ".ilmek.toml")); !os.IsNotExist(err) {
		t.Error("init wrote .ilmek.toml despite Makefile conflict (must be all-or-nothing)")
	}
}

func TestInitUnknownLanguageListsAvailablePresets(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	code, _, errOut := runCLI(t, "init", "--project", t.TempDir(), "cobol")
	if code == 0 {
		t.Fatal("init succeeded for unknown language")
	}
	for _, want := range []string{"unknown language \"cobol\"", "available:", "go", "python", "rust"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr %q lacks %q", errOut, want)
		}
	}
}

func TestUpAutoBuildsUniversalImageOnChangeAndRemovesOldImage(t *testing.T) {
	cfg := isolated(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Stateful fake engine tracking image label and ID like Makefile's test.
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	state := filepath.Join(dir, "state")
	calls := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
echo "$*" >> "` + calls + `"
case "$1 $2" in
"image inspect")
  case "$*" in
  *.Id*Labels*) [ -f "` + state + `" ] && { cat "` + state + `.id"; cat "` + state + `"; } || exit 1 ;;
  *Labels*) [ -f "` + state + `" ] && cat "` + state + `" || exit 1 ;;
  *) [ -f "` + state + `.id" ] && cat "` + state + `.id" || exit 1 ;;
  esac ;;
build*)
  for a in "$@"; do case "$a" in ilmek.recipe=*) printf '%s\n' "${a#*=}" > "` + state + `" ;; esac; done
  n=$(cat "` + state + `.n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "` + state + `.n"
  echo "sha256:univ$n" > "` + state + `.id" ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+bin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	proj := mustMkdir(t, filepath.Join(home, "proj"))
	count := func(sub string) int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), sub)
	}

	// 1. First up builds the universal image.
	if code, _, errOut := runCLI(t, "up", "--project", proj); code != 0 {
		t.Fatalf("first up: code %d: %s", code, errOut)
	}
	if count("build --label ilmek.recipe=") != 1 {
		data, _ := os.ReadFile(calls)
		t.Fatalf("expected 1 build on first up:\n%s", data)
	}

	// 2. Second up skips build (hash matches).
	if code, _, errOut := runCLI(t, "up", "--project", proj); code != 0 {
		t.Fatalf("second up: code %d: %s", code, errOut)
	}
	if count("build --label ilmek.recipe=") != 1 {
		data, _ := os.ReadFile(calls)
		t.Fatalf("expected no rebuild when Containerfile unchanged:\n%s", data)
	}

	// 3. Edit universal/Containerfile -> rebuilds and removes old image by ID.
	cf := filepath.Join(cfg, "ilmek", "universal", "Containerfile")
	f, err := os.OpenFile(cf, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("\n# edited\n")
	_ = f.Close()

	if code, _, errOut := runCLI(t, "up", "--project", proj); code != 0 {
		t.Fatalf("third up: code %d: %s", code, errOut)
	}
	if count("build --label ilmek.recipe=") != 2 || count("rmi sha256:univ1") != 1 {
		data, _ := os.ReadFile(calls)
		t.Fatalf("expected rebuild + rmi sha256:univ1:\n%s", data)
	}

	// 4. Switching universal-compose.yaml to a custom image skips auto-build even if
	// header comments still mention ILMEK_UNIVERSAL_IMAGE and Containerfile changes.
	composePath := filepath.Join(cfg, "ilmek", "universal-compose.yaml")
	customCompose := "# ILMEK_UNIVERSAL_IMAGE - localhost/ilmek-universal:local\nservices:\n  universal:\n    image: custom/img:1\n"
	if err := os.WriteFile(composePath, []byte(customCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cf, []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "up", "--project", proj); code != 0 {
		t.Fatalf("fourth up: code %d: %s", code, errOut)
	}
	if count("build --label ilmek.recipe=") != 2 {
		data, _ := os.ReadFile(calls)
		t.Fatalf("expected custom image to skip auto-build:\n%s", data)
	}
}

func TestInitCustomTemplateNamedSnippetsIndentationAndList(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Build a custom template ~/.config/ilmek/templates/ci/ with no Containerfile,
	// custom list key (tools), indented multiline snippet (volumes), and custom next hint.
	ciDir := filepath.Join(cfg, "ilmek", "templates", "ci")
	for _, sub := range []string{"project", filepath.Join("langs", "go")} {
		if err := os.MkdirAll(filepath.Join(ciDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ciDir, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("template.toml", "description = \"Prebuilt CI image workflow\"\nnext = \"docker compose up -d\"\n")
	write("project/compose.yaml", "services:\n  dev:\n    image: registry.example/dev:latest\n    volumes:\n      - .:/workspaces/app\n      {{SNIPPET:volumes}}\n      {{SNIPPET:extra}}\n")
	write("project/.ilmek.toml", "[{name}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\n{{LSPS}}]\n")
	write("project/tools.txt", "tools:{{TOOLS}}\n")
	write("langs/go/lang.toml", "lsps = [\"gopls\"]\ntools = [\"dlv\", \"air\"]\n")
	write("langs/go/volumes.snippet", "- go-mod:/tmp/gomod\n- go-build:/tmp/gocache\n")

	// --list shows both default and ci with descriptions and langs.
	code, out, errOut := runCLI(t, "init", "--list")
	if code != 0 {
		t.Fatalf("init --list: code %d: %s", code, errOut)
	}
	for _, want := range []string{"default —", "ci — Prebuilt CI image workflow", "langs: go"} {
		if !strings.Contains(out, want) {
			t.Errorf("init --list output lacks %q:\n%s", want, out)
		}
	}

	// -t ci scaffolds using the custom template, preserves indentation, omits empty snippets,
	// and prints the custom next hint.
	proj := t.TempDir()
	code, out, errOut = runCLI(t, "init", "-t", "ci", "--project", proj, "go")
	if code != 0 {
		t.Fatalf("init -t ci go: code %d: %s", code, errOut)
	}
	if strings.Contains(errOut, "langs/") {
		t.Errorf("unexpected template warning in stderr:\n%s", errOut)
	}
	if !strings.Contains(out, "next: docker compose up -d") || strings.Contains(out, "make dev-up") {
		t.Errorf("expected custom next hint in output:\n%s", out)
	}

	composeBytes, err := os.ReadFile(filepath.Join(proj, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	wantCompose := "services:\n  dev:\n    image: registry.example/dev:latest\n    volumes:\n      - .:/workspaces/app\n      - go-mod:/tmp/gomod\n      - go-build:/tmp/gocache\n"
	if string(composeBytes) != wantCompose {
		t.Errorf("compose.yaml mismatch:\ngot:\n%s\nwant:\n%s", composeBytes, wantCompose)
	}

	toolsBytes, err := os.ReadFile(filepath.Join(proj, "tools.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(toolsBytes) != "tools: air dlv\n" {
		t.Errorf("tools.txt = %q, want %q", toolsBytes, "tools: air dlv\n")
	}

	// Unknown template lists available templates.
	code, _, errOut = runCLI(t, "init", "--template", "missing", "--project", t.TempDir())
	if code == 0 {
		t.Fatal("init succeeded for unknown template")
	}
	for _, want := range []string{`unknown template "missing"`, "available:", "ci", "default"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr %q lacks %q", errOut, want)
		}
	}
}

func TestInitWarnsOnUnusedKeysAndSnippets(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	typoDir := filepath.Join(cfg, "ilmek", "templates", "default", "langs", "typo")
	if err := os.MkdirAll(typoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(typoDir, "lang.toml"), []byte("packges = [\"gcc\"]\nlsps = [\"gopls\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(typoDir, "contianerfile.snippet"), []byte("RUN true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runCLI(t, "init", "--project", t.TempDir(), "typo")
	if code != 0 {
		t.Fatalf("init typo: code %d: %s", code, errOut)
	}
	for _, want := range []string{
		`langs/typo/lang.toml defines "packges"`,
		"{{PACKGES}}",
		"langs/typo/contianerfile.snippet",
		"{{SNIPPET:contianerfile}}",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("expected warning containing %q in stderr:\n%s", want, errOut)
		}
	}
}

func TestInitEdgeCasesSnippetsVerbatimCRLFAndFileMode(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// --list rejects incompatible flags.
	if code, _, _ := runCLI(t, "init", "--list", "--diff"); code == 0 {
		t.Fatal("init --list --diff should fail")
	}

	// Custom template with CRLF placeholder line, executable script, and a snippet
	// containing a literal {{UPPER_TOKEN}} that must not be stripped.
	edgeDir := filepath.Join(cfg, "ilmek", "templates", "edge")
	for _, sub := range []string{"project", filepath.Join("langs", "demo")} {
		if err := os.MkdirAll(filepath.Join(edgeDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(edgeDir, "project", "run.sh"), []byte("#!/bin/sh\r\n  {{SNIPPET:body}}\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(edgeDir, "langs", "demo", "body.snippet"), []byte("echo \"{{LITERAL_TOKEN}}\"\r\necho ok\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	proj := t.TempDir()
	if code, _, errOut := runCLI(t, "init", "-t", "edge", "--project", proj, "demo"); code != 0 {
		t.Fatalf("init -t edge demo: code %d: %s", code, errOut)
	}

	runPath := filepath.Join(proj, "run.sh")
	got, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "  echo \"{{LITERAL_TOKEN}}\"\n  echo ok\n") {
		t.Errorf("unexpected run.sh content:\n%q", got)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(runPath); err != nil {
			t.Fatal(err)
		} else if fi.Mode().Perm()&0o111 == 0 {
			t.Errorf("expected run.sh to preserve executable bit, got mode %o", fi.Mode().Perm())
		}
	}
}

func TestInitAppendDirectivesAndAllOrNothing(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Custom template with:
	// - normal .ilmek.toml
	// - {{APPEND}} .gitignore populated from {{SNIPPET:gitignore}}
	// - {{APPEND_IF_EXISTS}} .git/info/exclude
	tmplDir := filepath.Join(cfg, "ilmek", "templates", "app")
	for _, sub := range []string{"project/.git/info", "langs/rust", "langs/lua"} {
		if err := os.MkdirAll(filepath.Join(tmplDir, filepath.FromSlash(sub)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTmpl := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tmplDir, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTmpl("project/.ilmek.toml", "[{name}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\n{{LSPS}}]\n")
	writeTmpl("project/.gitignore", "{{APPEND}}\n{{SNIPPET:gitignore}}\n")
	writeTmpl("project/.git/info/exclude", "{{APPEND_IF_EXISTS}}\n.ilmek.toml\n")
	writeTmpl("langs/rust/lang.toml", "lsps = [\"rust-analyzer\"]\n")
	writeTmpl("langs/rust/gitignore.snippet", "target/\n")
	writeTmpl("langs/lua/lang.toml", "lsps = [\"lua-language-server\"]\n")

	// 1. Non-git dir with lua (no gitignore snippet): empty {{APPEND}} is omitted,
	// {{APPEND_IF_EXISTS}} skips without creating .git/.
	proj1 := t.TempDir()
	code, out, errOut := runCLI(t, "init", "-t", "app", "--project", proj1, "lua")
	if code != 0 {
		t.Fatalf("init lua: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "skipped .git/info/exclude (does not exist)") {
		t.Errorf("expected skipped .git/info/exclude:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(proj1, ".gitignore")); !os.IsNotExist(err) {
		t.Error("empty {{APPEND}} .gitignore should not have been created")
	}
	if _, err := os.Stat(filepath.Join(proj1, ".git")); !os.IsNotExist(err) {
		t.Error("{{APPEND_IF_EXISTS}} must not create .git/ directory")
	}

	// 2. Existing .gitignore (no trailing newline) + existing .git/info/exclude:
	// both are appended cleanly without forced blank lines.
	proj2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj2, ".gitignore"), []byte(".DS_Store"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(proj2, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj2, ".git", "info", "exclude"), []byte("# default\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "init", "-t", "app", "--project", proj2, "rust")
	if code != 0 {
		t.Fatalf("init rust: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "appended .gitignore") || !strings.Contains(out, "appended .git/info/exclude") {
		t.Errorf("expected appended messages:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(proj2, ".gitignore")); string(got) != ".DS_Store\ntarget/\n" {
		t.Errorf(".gitignore = %q, want %q", got, ".DS_Store\ntarget/\n")
	}
	if got, _ := os.ReadFile(filepath.Join(proj2, ".git", "info", "exclude")); string(got) != "# default\n.ilmek.toml\n" {
		t.Errorf("exclude = %q, want %q", got, "# default\n.ilmek.toml\n")
	}

	// 3. Git worktree where .git is a regular file: {{APPEND_IF_EXISTS}} skips cleanly,
	// and {{APPEND}} creates .gitignore when missing.
	proj3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj3, ".git"), []byte("gitdir: /tmp/other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "init", "-t", "app", "--project", proj3, "rust")
	if code != 0 {
		t.Fatalf("init rust in worktree: code %d: %s", code, errOut)
	}
	if got, _ := os.ReadFile(filepath.Join(proj3, ".gitignore")); string(got) != "target/\n" {
		t.Errorf("worktree .gitignore = %q, want %q", got, "target/\n")
	}

	// 4. All-or-nothing: if .ilmek.toml already exists, .gitignore must NOT be appended.
	proj4 := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj4, ".ilmek.toml"), []byte("# existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj4, ".gitignore"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCLI(t, "init", "-t", "app", "--project", proj4, "rust"); code == 0 {
		t.Fatal("init should have refused due to existing .ilmek.toml")
	}
	if got, _ := os.ReadFile(filepath.Join(proj4, ".gitignore")); string(got) != "*.log\n" {
		t.Errorf(".gitignore was modified despite preflight conflict: %q", got)
	}

	// 5. Already-present block is skipped (no duplicate append) even with CRLF.
	proj5 := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj5, ".gitignore"), []byte("*.log\r\ntarget/\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "init", "-t", "app", "--project", proj5, "rust")
	if code != 0 {
		t.Fatalf("init rust with existing block: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "skipped .gitignore (already present)") {
		t.Errorf("expected skipped .gitignore (already present):\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(proj5, ".gitignore")); string(got) != "*.log\r\ntarget/\r\n" {
		t.Errorf(".gitignore modified when block already present: %q", got)
	}
}

func TestInitExportToDir(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Empty --to path rejected.
	if code, _, errOut := runCLI(t, "init", "--to", "   "); code == 0 || !strings.Contains(errOut, "empty") {
		t.Fatalf("init --to whitespace: code %d, err %q", code, errOut)
	}
	// Combining --to with --diff or --project rejected.
	if code, _, errOut := runCLI(t, "init", "--to", filepath.Join(t.TempDir(), "x"), "--diff"); code == 0 || !strings.Contains(errOut, "cannot be combined") {
		t.Fatalf("init --to --diff: code %d, err %q", code, errOut)
	}

	outDir := filepath.Join(t.TempDir(), "exported")
	code, out, errOut := runCLI(t, "init", "--to", outDir, "go")
	if code != 0 || !strings.Contains(out, "exported") {
		t.Fatalf("init --to: code %d, out %q, err %q", code, out, errOut)
	}
	cf, err := os.ReadFile(filepath.Join(outDir, "dev", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cf), "gopls@latest") {
		t.Errorf("exported Containerfile missing go snippet:\n%s", cf)
	}

	// Refuses non-empty target directory.
	if code, _, errOut := runCLI(t, "init", "--to", outDir, "go"); code == 0 || !strings.Contains(errOut, "not empty") {
		t.Fatalf("init --to non-empty: code %d, err %q", code, errOut)
	}
}

func TestInitAppendEdgeCasesBOMPartialLineAndSymlinks(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	tmplDir := filepath.Join(cfg, "ilmek", "templates", "hardened")
	if err := os.MkdirAll(filepath.Join(tmplDir, "project", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	// UTF-8 BOM before {{APPEND}} must still be recognized as an append directive.
	if err := os.WriteFile(filepath.Join(tmplDir, "project", ".gitignore"), []byte("\ufeff{{APPEND}}\ntarget/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "project", "sub", "file.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Commented or partial line (`# target/`, `old_target/`) must NOT trigger a false-positive skip.
	proj1 := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj1, ".gitignore"), []byte("# target/\nold_target/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runCLI(t, "init", "-t", "hardened", "--project", proj1); code != 0 {
		t.Fatalf("init hardened: code %d: %s", code, errOut)
	} else if !strings.Contains(out, "appended .gitignore") {
		t.Errorf("expected appended .gitignore despite partial/commented lines:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(proj1, ".gitignore")); string(got) != "# target/\nold_target/\ntarget/\n" {
		t.Errorf(".gitignore = %q, want %q", got, "# target/\nold_target/\ntarget/\n")
	}

	// 2. Regular file blocking parent dir (`sub` is a file) is caught in preflight before writing .gitignore.
	proj2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj2, "sub"), []byte("not a dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "init", "-t", "hardened", "--project", proj2); code == 0 {
		t.Fatal("init should refuse when parent path is a regular file")
	} else if !strings.Contains(errOut, "parent is not a directory") {
		t.Errorf("expected parent-is-not-a-directory conflict:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(proj2, ".gitignore")); !os.IsNotExist(err) {
		t.Error("init wrote .gitignore despite non-dir ancestor conflict")
	}

	if runtime.GOOS != "windows" {
		// 3. Symlink-to-directory at append target is caught in preflight (all-or-nothing).
		proj3 := t.TempDir()
		realDir := filepath.Join(proj3, "realdir")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realDir, filepath.Join(proj3, ".gitignore")); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runCLI(t, "init", "-t", "hardened", "--project", proj3); code == 0 {
			t.Fatal("init should refuse when append target is a symlink to a directory")
		} else if !strings.Contains(errOut, "is a directory") {
			t.Errorf("expected is-a-directory conflict:\n%s", errOut)
		}
		if _, err := os.Stat(filepath.Join(proj3, "sub", "file.txt")); !os.IsNotExist(err) {
			t.Error("init wrote sub/file.txt despite symlink-to-dir conflict on .gitignore")
		}

		// 4. Symlink-to-directory as parent dir (`sub` -> real directory) is allowed.
		proj4 := t.TempDir()
		targetSub := filepath.Join(proj4, "real_sub")
		if err := os.MkdirAll(targetSub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(targetSub, filepath.Join(proj4, "sub")); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runCLI(t, "init", "-t", "hardened", "--project", proj4); code != 0 {
			t.Fatalf("init with symlinked parent dir failed: code %d: %s", code, errOut)
		}
		if got, err := os.ReadFile(filepath.Join(targetSub, "file.txt")); err != nil || string(got) != "hello\n" {
			t.Errorf("sub/file.txt = %q (err %v), want %q", got, err, "hello\n")
		}
	}
}

func TestInitSortsLanguagesAlphabeticallyForDeterministicOutput(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	projA := t.TempDir()
	projB := t.TempDir()
	if code, _, errOut := runCLI(t, "init", "--project", projA, "rust", "go", "python"); code != 0 {
		t.Fatalf("init rust go python: code %d: %s", code, errOut)
	}
	if code, _, errOut := runCLI(t, "init", "--project", projB, "python", "rust", "go"); code != 0 {
		t.Fatalf("init python rust go: code %d: %s", code, errOut)
	}

	for _, rel := range []string{"dev/Containerfile", ".ilmek.toml"} {
		a, err := os.ReadFile(filepath.Join(projA, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(projB, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if string(a) != string(b) {
			t.Errorf("%s differed when languages were passed in different order:\n--- A ---\n%s\n--- B ---\n%s", rel, a, b)
		}
	}

	// Verify alphabetical order in dev/Containerfile: Go before Python before Rust.
	cfBytes, err := os.ReadFile(filepath.Join(projA, "dev", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	cf := string(cfBytes)
	iGo := strings.Index(cf, "# --- Go")
	iPy := strings.Index(cf, "# --- Python")
	iRs := strings.Index(cf, "# --- Rust")
	if iGo < 0 || iGo >= iPy || iPy >= iRs {
		t.Errorf("expected alphabetical snippet order Go < Python < Rust, got indices %d, %d, %d", iGo, iPy, iRs)
	}

	// `init --diff` with reordered languages must report no differences.
	code, out, errOut := runCLI(t, "init", "--project", projA, "--diff", "python", "go", "rust")
	if code != 0 || !strings.Contains(out, "up to date") {
		t.Errorf("init --diff reordered: code %d, out %q, err %q", code, out, errOut)
	}
}

func TestExpandListPlaceholdersAdjacentBraces(t *testing.T) {
	listVals := map[string][]string{"PACKAGES": {"gcc", "git"}}
	used := map[string]bool{}
	got := expandListPlaceholders("{{{PACKAGES}} {{bad{{PACKAGES}} {{123}} {{SNIPPET:foo}}", "", listVals, used)
	want := "{ gcc git {{bad gcc git {{123}} {{SNIPPET:foo}}"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if !used["PACKAGES"] || len(used) != 1 {
		t.Errorf("unexpected used keys: %v", used)
	}
}

func TestDefaultTemplateCacheVolumeAndEnvVars(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	proj := t.TempDir()
	langs := []string{"go", "rust", "python", "ts", "java", "csharp", "zig", "ruby", "lua"}
	args := append([]string{"init", "--project", proj}, langs...)
	if code, _, errOut := runCLI(t, args...); code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
	}

	composeBytes, err := os.ReadFile(filepath.Join(proj, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	compose := string(composeBytes)
	for _, want := range []string{
		"- dev-cache:/cache",
		"dev-cache:",
		"name: ilmek-dev-cache",
		"no-new-privileges:true",
		"./dev:${DEV_DIR}/dev:ro,z",
	} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose.yaml lacks %q:\n%s", want, compose)
		}
	}

	cfBytes, err := os.ReadFile(filepath.Join(proj, "dev", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	cf := string(cfBytes)
	for _, want := range []string{
		"ENV LANG=C.UTF-8",
		"RUN mkdir -p /cache /tmp/dev-home && chmod 1777 /cache /tmp/dev-home",
		"XDG_CACHE_HOME=/cache/xdg",
		"GOMODCACHE=/cache/go/mod",
		"GOCACHE=/cache/go/build",
		"/cache/go/bin",
		"CARGO_HOME=/cache/cargo",
		"/cache/cargo/bin",
		"UV_CACHE_DIR=/cache/uv",
		"UV_PYTHON_INSTALL_DIR=/cache/uv/python",
		"UV_LINK_MODE=copy",
		"npm_config_cache=/cache/npm",
		"node:lts-trixie-slim",
		"-Dmaven.repo.local=/cache/m2",
		"GRADLE_USER_HOME=/cache/gradle",
		"config_linux_arm",
		`-configuration "$cache/config"`,
		"NUGET_PACKAGES=/cache/nuget",
		"NUGET_HTTP_CACHE_PATH=/cache/nuget-http",
		"ZIG_GLOBAL_CACHE_DIR=/cache/zig",
		"sha256sum -c -",
		"BUNDLE_PATH=/tmp/dev-home/.bundle",
		"GEM_SPEC_CACHE=/cache/gem-specs",
		`--logpath="${HOME:-/tmp}/.cache/lua-language-server/log"`,
	} {
		if !strings.Contains(cf, want) {
			t.Errorf("dev/Containerfile lacks %q:\n%s", want, cf)
		}
	}
	if strings.Contains(cf, "/usr/local/ /usr/local/") {
		t.Errorf("ts preset should not copy entire /usr/local/:\n%s", cf)
	}

	// Makefile and justfile should support FORCE=1 rebuilds.
	for _, rel := range []string{"Makefile", "justfile"} {
		data, err := os.ReadFile(filepath.Join(proj, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "--pull=true --no-cache") {
			t.Errorf("%s lacks FORCE=1 --pull=true --no-cache support", rel)
		}
	}

	// Rust runtime CARGO_HOME must come AFTER `rustup component add` so build-time
	// installs stay in /usr/local/cargo and /cache remains clean for volume copy-up.
	iRustup := strings.Index(cf, "rustup component add")
	iCargoCache := strings.Index(cf, "CARGO_HOME=/cache/cargo")
	if iRustup < 0 || iCargoCache <= iRustup {
		t.Errorf("expected CARGO_HOME=/cache/cargo after rustup component add (indices %d, %d)", iRustup, iCargoCache)
	}
}

func TestInitWarnsWhenGitMissing(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	// Without .git -> note printed.
	noGitProj := filepath.Join(t.TempDir(), "myproj")
	if err := os.MkdirAll(noGitProj, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "init", "--project", noGitProj, "go")
	if code != 0 {
		t.Fatalf("init without .git: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "note: no .git found in") || !strings.Contains(out, "git init") {
		t.Errorf("expected missing-.git note in stdout, got:\n%s", out)
	}

	// With .git -> no note printed.
	withGitProj := filepath.Join(t.TempDir(), "myproj-git")
	if err := os.MkdirAll(filepath.Join(withGitProj, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "init", "--project", withGitProj, "go")
	if code != 0 {
		t.Fatalf("init with .git: code %d: %s", code, errOut)
	}
	if strings.Contains(out, "no .git found") {
		t.Errorf("unexpected missing-.git note when .git exists:\n%s", out)
	}
}

func TestInitWarnsOnInvalidContainerNameDir(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"with-lang", []string{"go"}},
		{"no-lang", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badDir := filepath.Join(t.TempDir(), ".invalid-proj")
			if err := os.MkdirAll(badDir, 0o755); err != nil {
				t.Fatal(err)
			}
			cliArgs := append([]string{"init", "--project", badDir}, tc.args...)
			code, _, errOut := runCLI(t, cliArgs...)
			if code != 0 {
				t.Fatalf("init in invalid dir: code %d: %s", code, errOut)
			}
			if !strings.Contains(errOut, "not a valid container name") || !strings.Contains(errOut, "DEV_CONTAINER") {
				t.Errorf("expected invalid container name warning on stderr, got:\n%s", errOut)
			}
		})
	}
}

func TestInitFlagAfterLanguageHint(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	proj := filepath.Join(t.TempDir(), "myproj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "init", "--project", proj, "go", "--diff")
	if code == 0 {
		t.Fatalf("expected error when flag follows language name")
	}
	if !strings.Contains(errOut, "(place flags before language names)") {
		t.Errorf("expected flag ordering hint in error, got: %s", errOut)
	}
}
