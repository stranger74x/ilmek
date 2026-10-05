package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAllKnownBinaryNamesIncludesBlockFormFromProject(t *testing.T) {
	dir := t.TempDir()
	// no universal definitions.toml present - XDG_CONFIG_HOME points
	// somewhere empty, so LoadUniversal() just yields nothing
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "empty-config"))

	projectRoot := filepath.Join(dir, "proj")
	if err := os.MkdirAll(projectRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "gopls = \"universal:/workspace\"\n\n" +
		"[my-cpp-dev]\n" +
		"mount = \"/src\"\n" +
		"lsps = [\"clangd\", \"clang-tidy\"]\n"
	if err := os.WriteFile(filepath.Join(projectRoot, ProjectConfigFile), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	names, err := AllKnownBinaryNames(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"gopls": true, "clangd": true, "clang-tidy": true}
	if len(names) != len(want) {
		t.Fatalf("got %v, want keys of %v", names, want)
	}
	for _, n := range names {
		if !want[n] {
			t.Errorf("unexpected name %q", n)
		}
	}
}

func TestResolveSourcedLayersProjectOverUniversal(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "xdg")
	t.Setenv("XDG_CONFIG_HOME", cfg)
	if err := os.MkdirAll(filepath.Join(cfg, "lsp-adapter"), 0o755); err != nil {
		t.Fatal(err)
	}
	universal := "[universal]\nmount = \"/workspace/{name}\"\nlsps = [\"bash-language-server\", \"gopls\"]\n"
	if err := os.WriteFile(filepath.Join(cfg, "lsp-adapter", "definitions.toml"), []byte(universal), 0o644); err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(dir, "proj")
	if err := os.MkdirAll(projectRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	project := "gopls = \"proj-dev:/src\"\n"
	if err := os.WriteFile(filepath.Join(projectRoot, ProjectConfigFile), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveSourced(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d routes, want 2: %+v", len(got), got)
	}
	// sorted by name: bash-language-server, gopls
	if got[0].Name != "bash-language-server" || got[0].Source != SourceUniversal || got[0].Container != UniversalKeyword {
		t.Errorf("bash entry wrong (falls back to universal): %+v", got[0])
	}
	if got[1].Name != "gopls" || got[1].Source != SourceProject || got[1].Container != "proj-dev" || got[1].Mount != "/src" {
		t.Errorf("gopls entry should be the project's override: %+v", got[1])
	}

	flat, err := Resolve(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if flat["gopls"].Container != "proj-dev" || flat["bash-language-server"].Container != UniversalKeyword {
		t.Errorf("Resolve disagrees with ResolveSourced: %+v", flat)
	}
}
