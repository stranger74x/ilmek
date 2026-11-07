package shim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// projectWith makes a project directory whose own config routes gopls to the
// container "box", and points the environment at an empty config directory.
func projectWith(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	proj := filepath.Join(t.TempDir(), "myproj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[box]\nmount = \"/ws/{name}\"\nlsps = [\"gopls\"]\n"
	if err := os.WriteFile(filepath.Join(proj, ".lsp-adapter.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return proj
}

func TestResolve(t *testing.T) {
	proj := projectWith(t)
	got, err := Resolve("gopls", proj)
	if err != nil {
		t.Fatal(err)
	}
	if got.Container != "box" || got.ProjectRoot != proj {
		t.Errorf("container %q, project %q", got.Container, got.ProjectRoot)
	}
	if got.Mapper.H != proj || got.Mapper.C != "/ws/myproj" {
		t.Errorf("mapper maps %q to %q, want %q to /ws/myproj", got.Mapper.H, got.Mapper.C, proj)
	}
	if got.Mapper.Materialize != nil {
		t.Error("Resolve must not set up file fetching: only a shim wants it")
	}
}

func TestResolveSaysWhatIsWrong(t *testing.T) {
	proj := projectWith(t)
	if _, err := Resolve("clangd", proj); err == nil || !strings.Contains(err.Error(), `no route defined for "clangd"`) {
		t.Errorf("unknown program: %v", err)
	}
}
