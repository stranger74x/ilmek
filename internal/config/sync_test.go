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
