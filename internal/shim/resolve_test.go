package shim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/hostpath"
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
	if err := os.WriteFile(filepath.Join(proj, ".ilmek.toml"), []byte(cfg), 0o644); err != nil {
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

func TestResolveNamePlaceholderInContainer(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := "[{name}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n"

	good := filepath.Join(t.TempDir(), "myproj")
	if err := os.Mkdir(good, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(good, ".ilmek.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve("gopls", good)
	if err != nil {
		t.Fatal(err)
	}
	if got.Container != "myproj-dev" || got.Mapper.C != "/workspaces/myproj" {
		t.Errorf("got container %q, mount %q", got.Container, got.Mapper.C)
	}

	bad := filepath.Join(t.TempDir(), "my proj")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, ".ilmek.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve("gopls", bad); err == nil || !strings.Contains(err.Error(), "not a valid container name") {
		t.Errorf("expected invalid container name error, got %v", err)
	}
}

func TestLookupRouteWindowsCaseInsensitive(t *testing.T) {
	routes := map[string]config.Route{
		"gopls": {Container: "box", Mount: "/ws"},
	}
	name, r, ok := lookupRoute(routes, "GOPLS", hostpath.Windows)
	if !ok || name != "gopls" || r.Container != "box" {
		t.Errorf("Windows lookup(GOPLS) = (%q, %+v, %v), want (gopls, box, true)", name, r, ok)
	}
	if _, _, ok := lookupRoute(routes, "GOPLS", hostpath.POSIX); ok {
		t.Error("POSIX lookup(GOPLS) must stay case-sensitive")
	}
}
