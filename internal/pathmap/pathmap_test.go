package pathmap

import (
	"errors"
	"testing"
)

func TestToContainer(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")

	cases := []struct{ in, want string }{
		{"/home/user/proj/main.go", "/workspace/main.go"},
		{"/home/user/proj", "/workspace"},
		{"/tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h", "/usr/include/stdio.h"},
		// segment-boundary safety: must NOT match a sibling dir with the
		// same prefix
		{"/home/user/proj2/main.go", "/home/user/proj2/main.go"},
	}
	for _, c := range cases {
		if got := m.ToContainer(c.in); got != c.want {
			t.Errorf("ToContainer(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestToHost(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")

	cases := []struct{ in, want string }{
		{"/workspace/main.go", "/home/user/proj/main.go"},
		{"/workspace", "/home/user/proj"},
		// no Materialize set -> falls back to plain R+path
		{"/usr/include/stdio.h", "/tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h"},
		// segment-boundary safety
		{"/workspace2/main.go", "/tmp/lsp-adapter-cache/mycontainer/workspace2/main.go"},
	}
	for _, c := range cases {
		if got := m.ToHost(c.in); got != c.want {
			t.Errorf("ToHost(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")
	host := "/home/user/proj/internal/foo.go"
	if got := m.ToHost(m.ToContainer(host)); got != host {
		t.Errorf("round trip host->container->host = %q, want %q", got, host)
	}
}

func TestToHostUsesMaterializeWhenSet(t *testing.T) {
	var gotPath string
	m := New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")
	m.Materialize = func(containerPath string) (string, error) {
		gotPath = containerPath
		return "/tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h", nil
	}
	got := m.ToHost("/usr/include/stdio.h")
	if gotPath != "/usr/include/stdio.h" {
		t.Errorf("Materialize called with %q, want /usr/include/stdio.h", gotPath)
	}
	if got != "/tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h" {
		t.Errorf("ToHost returned %q", got)
	}
}

func TestToHostFallsBackWhenMaterializeFails(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")
	m.Materialize = func(containerPath string) (string, error) {
		return "", errors.New("podman cp failed")
	}
	got := m.ToHost("/usr/include/stdio.h")
	want := "/tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h"
	if got != want {
		t.Errorf("expected fallback to plain R+path on Materialize error, got %q, want %q", got, want)
	}
}

func TestRoundTripThroughMaterializedCache(t *testing.T) {
	// A file the editor received via a materialized (cached) path must,
	// if referenced again in a later request, map straight back to the
	// same container-native path - no re-materialization needed for that.
	m := New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")
	m.Materialize = func(containerPath string) (string, error) {
		return "/tmp/lsp-adapter-cache/mycontainer" + containerPath, nil
	}
	cached := m.ToHost("/usr/include/stdio.h")
	back := m.ToContainer(cached)
	if back != "/usr/include/stdio.h" {
		t.Errorf("round trip through cache = %q, want /usr/include/stdio.h", back)
	}
}
