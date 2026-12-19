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

func TestInitWithoutLanguagesCreatesSkeletonAndNeverOverwrites(t *testing.T) {
	isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}

	proj := t.TempDir()
	existing := filepath.Join(proj, "Makefile")
	if err := os.WriteFile(existing, []byte("# my custom makefile\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, "init", "--project", proj)
	if code != 0 {
		t.Fatalf("init: code %d: %s", code, errOut)
	}
	if !strings.Contains(out, "skipped Makefile") {
		t.Errorf("expected init to report skipping Makefile:\n%s", out)
	}
	if got, _ := os.ReadFile(existing); string(got) != "# my custom makefile\n" {
		t.Errorf("init overwrote existing Makefile: %q", got)
	}

	cfBytes, err := os.ReadFile(filepath.Join(proj, "dev", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	cf := string(cfBytes)
	if !strings.Contains(cf, "ca-certificates curl git \\") {
		t.Errorf("expected clean base apt line with no extra packages:\n%s", cf)
	}
	if !strings.Contains(cf, "# Toolchain and language servers") {
		t.Errorf("expected skeleton comment in Containerfile:\n%s", cf)
	}
	if strings.Contains(cf, "{{SNIPPET:") {
		t.Errorf("unreplaced snippet placeholder left in Containerfile:\n%s", cf)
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
