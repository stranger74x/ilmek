package cli

import (
	"os"
	"path/filepath"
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
		"templates/project/compose.yaml",
		"templates/project/compose.podman.yaml",
		"templates/project/compose.docker.yaml",
		"templates/project/Makefile",
		"templates/project/justfile",
		"templates/project/.ilmek.toml",
		"templates/project/dev/Containerfile",
		"templates/langs/go/lang.toml",
		"templates/langs/go/Containerfile.snippet",
		"templates/langs/python/lang.toml",
		"templates/langs/rust/lang.toml",
		"templates/langs/ts/lang.toml",
		"templates/langs/cpp/lang.toml",
		"templates/langs/zig/lang.toml",
		"templates/langs/lua/lang.toml",
		"templates/langs/java/lang.toml",
		"templates/langs/ruby/lang.toml",
		"templates/langs/csharp/lang.toml",
	}
	for _, rel := range mustExist {
		p := filepath.Join(cfg, "ilmek", filepath.FromSlash(rel))
		if _, err := os.Stat(p); err != nil {
			t.Errorf("setup did not write %s: %v", rel, err)
		}
	}

	// Every shipped language preset must parse cleanly and declare at least one LSP.
	langsDir := filepath.Join(cfg, "ilmek", "templates", "langs")
	for _, lang := range listAvailableLangs(langsDir) {
		preset, err := loadLangPreset(langsDir, lang)
		if err != nil {
			t.Errorf("preset %q failed to load: %v", lang, err)
			continue
		}
		if len(preset.lsps) == 0 {
			t.Errorf("preset %q declares no lsps", lang)
		}
		if preset.snippet == "" {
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
	if strings.Contains(cf, "{{PACKAGES}}") || strings.Contains(cf, "{{SNIPPETS}}") {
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
	if !strings.Contains(cf, "# Add your toolchain and language servers here.") {
		t.Errorf("expected skeleton comment in Containerfile:\n%s", cf)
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
