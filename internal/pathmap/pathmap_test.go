package pathmap

import (
	"errors"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

func TestToContainer(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")

	cases := []struct{ in, want string }{
		{"/home/user/proj/main.go", "/workspace/main.go"},
		{"/home/user/proj", "/workspace"},
		{"/tmp/ilmek-cache/mycontainer/usr/include/stdio.h", "/usr/include/stdio.h"},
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
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")

	cases := []struct{ in, want string }{
		{"/workspace/main.go", "/home/user/proj/main.go"},
		{"/workspace", "/home/user/proj"},
		// no Materialize set -> falls back to plain R+path
		{"/usr/include/stdio.h", "/tmp/ilmek-cache/mycontainer/usr/include/stdio.h"},
		// segment-boundary safety
		{"/workspace2/main.go", "/tmp/ilmek-cache/mycontainer/workspace2/main.go"},
	}
	for _, c := range cases {
		if got := m.ToHost(c.in); got != c.want {
			t.Errorf("ToHost(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")
	host := "/home/user/proj/internal/foo.go"
	if got := m.ToHost(m.ToContainer(host)); got != host {
		t.Errorf("round trip host->container->host = %q, want %q", got, host)
	}
}

func TestToHostUsesMaterializeWhenSet(t *testing.T) {
	var gotPath string
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")
	m.Materialize = func(containerPath string) (string, error) {
		gotPath = containerPath
		return "/tmp/ilmek-cache/mycontainer/usr/include/stdio.h", nil
	}
	got := m.ToHost("/usr/include/stdio.h")
	if gotPath != "/usr/include/stdio.h" {
		t.Errorf("Materialize called with %q, want /usr/include/stdio.h", gotPath)
	}
	if got != "/tmp/ilmek-cache/mycontainer/usr/include/stdio.h" {
		t.Errorf("ToHost returned %q", got)
	}
}

func TestToHostFallsBackWhenMaterializeFails(t *testing.T) {
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")
	m.Materialize = func(containerPath string) (string, error) {
		return "", errors.New("podman cp failed")
	}
	got := m.ToHost("/usr/include/stdio.h")
	want := "/tmp/ilmek-cache/mycontainer/usr/include/stdio.h"
	if got != want {
		t.Errorf("expected fallback to plain R+path on Materialize error, got %q, want %q", got, want)
	}
}

func TestRoundTripThroughMaterializedCache(t *testing.T) {
	// A file the editor received via a materialized (cached) path must,
	// if referenced again in a later request, map straight back to the
	// same container-native path - no re-materialization needed for that.
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")
	m.Materialize = func(containerPath string) (string, error) {
		return "/tmp/ilmek-cache/mycontainer" + containerPath, nil
	}
	cached := m.ToHost("/usr/include/stdio.h")
	back := m.ToContainer(cached)
	if back != "/usr/include/stdio.h" {
		t.Errorf("round trip through cache = %q, want /usr/include/stdio.h", back)
	}
}

func TestToHostResolvesDotDotBeforeAnythingElse(t *testing.T) {
	// Paths come from the (untrusted) container. ".." must be resolved
	// lexically up front: it must neither let a path claim to be inside
	// the project and then escape it on the host, nor let the R+path
	// fallback climb out of the cache root.
	var materialized []string
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/c")
	m.Materialize = func(p string) (string, error) {
		materialized = append(materialized, p)
		return "", errors.New("fail, to exercise the R+path fallback")
	}

	cases := []struct{ in, want, materialized string }{
		// looks like it is inside the project, resolves to outside it
		{"/workspace/../../etc/passwd", "/tmp/ilmek-cache/c/etc/passwd", "/etc/passwd"},
		// resolves to a place inside the project: stays a project path
		{"/workspace/a/../b.go", "/home/user/proj/b.go", ""},
		// climbing past the root stays at the root
		{"/../../../etc/shadow", "/tmp/ilmek-cache/c/etc/shadow", "/etc/shadow"},
		// repeated slashes and dots
		{"/usr//include/./stdio.h", "/tmp/ilmek-cache/c/usr/include/stdio.h", "/usr/include/stdio.h"},
		// trailing slash is preserved
		{"/workspace/dir/", "/home/user/proj/dir/", ""},
	}
	for _, c := range cases {
		materialized = nil
		if got := m.ToHost(c.in); got != c.want {
			t.Errorf("ToHost(%q) = %q, want %q", c.in, got, c.want)
		}
		got := ""
		if len(materialized) > 0 {
			got = materialized[0]
		}
		if got != c.materialized {
			t.Errorf("ToHost(%q) materialized %q, want %q", c.in, got, c.materialized)
		}
	}
}

func TestToHostDoesNotFetchOrMapNonAbsolutePaths(t *testing.T) {
	var materialized []string
	m := New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/c")
	m.Materialize = func(p string) (string, error) {
		materialized = append(materialized, p)
		return "/never", nil
	}
	for _, in := range []string{"", "server/share", "relative/path.h"} {
		if got := m.ToHost(in); got != in {
			t.Errorf("ToHost(%q) = %q, want it unchanged", in, got)
		}
	}
	if len(materialized) != 0 {
		t.Errorf("Materialize called for non-paths: %q", materialized)
	}
}

func TestToHostLeavesNonAbsolutePathsAlone(t *testing.T) {
	// e.g. the authority part of file://server/share: not a container path
	if got := cleanAbs("server/../share"); got != "server/../share" {
		t.Errorf("non-absolute path was altered: %q", got)
	}
}

func TestHasControlChars(t *testing.T) {
	for s, want := range map[string]bool{
		"/home/u/proj/a.go": false,
		"/tmp/ünïcode ok":   false,
		"a\nb":              true,
		"a\tb":              true,
		"a\x00b":            true,
		"a\x7fb":            true,
		"":                  false,
	} {
		if got := HasControlChars(s); got != want {
			t.Errorf("HasControlChars(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestToHostWindowsBackslashTraversal(t *testing.T) {
	m := NewWithFlavor(
		`C:\Users\Rick\Proj`,
		"/workspace",
		`C:\Users\Rick\AppData\Local\Temp\ilmek-cache\ctr`,
		hostpath.Windows,
	)

	in := `/workspace/a\..\..\..\..\Users\victim\.ssh\config`
	want := "/C:/Users/Rick/AppData/Local/Temp/ilmek-cache/ctr/workspace/a%5C..%5C..%5C..%5C..%5CUsers%5Cvictim%5C.ssh%5Cconfig"

	if got := m.ToHost(in); got != want {
		t.Errorf("ToHost(%q) = %q, want %q", in, got, want)
	} else if strings.HasPrefix(got, m.H) {
		t.Errorf("ToHost(%q) mapped into host project root %q: %q", in, m.H, got)
	}

	head, strip, full, isFull, changed := m.ToHostPrefix(in)
	if !isFull || !changed || head != "" || strip != 0 || full != want {
		t.Errorf("ToHostPrefix(%q) = (%q, %d, %q, %v, %v), want (\"\", 0, %q, true, true)",
			in, head, strip, full, isFull, changed, want)
	}

	// Normal project files on Windows still use the prefix fast path.
	normal := "/workspace/src/main.go"
	head, strip, full, isFull, changed = m.ToHostPrefix(normal)
	if isFull || !changed || head != m.H || strip != len("/workspace") || full != "" {
		t.Errorf("ToHostPrefix(%q) = (%q, %d, %q, %v, %v), want (%q, %d, \"\", false, true)",
			normal, head, strip, full, isFull, changed, m.H, len("/workspace"))
	}

	// Round-tripping the cache-encoded path restores the original container path.
	if back := m.ToContainer(want); back != in {
		t.Errorf("ToContainer(%q) = %q, want %q", want, back, in)
	}
}
