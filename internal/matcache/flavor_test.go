package matcache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

func TestEnsureLocalWindowsEncodingAndCaseCollisions(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/foo:bar/con.h", "special windows name")
	f.write(t, "/usr/include/Foo.h", "upper")
	f.write(t, "/usr/include/foo.h", "lower")
	f.write(t, "/usr/Dir/a.h", "dir-upper")
	f.write(t, "/usr/dir/b.h", "dir-lower")

	c := New(f.bin, "ctr-win")
	c.flavor = hostpath.Windows

	// Restricted Windows characters and reserved names are encoded in the cache path
	local, err := c.EnsureLocal("/usr/foo:bar/con.h")
	if err != nil {
		t.Fatalf("EnsureLocal restricted path: %v", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(local), "/usr/foo%3Abar/%_con.h") {
		t.Errorf("encoded cache path = %q, want suffix /usr/foo%%3Abar/%%_con.h", local)
	}
	if got, _ := os.ReadFile(local); string(got) != "special windows name" {
		t.Errorf("content = %q", got)
	}

	// File-level case collision is rejected instead of silently overwriting
	if _, err := c.EnsureLocal("/usr/include/Foo.h"); err != nil {
		t.Fatalf("EnsureLocal Foo.h: %v", err)
	}
	if _, err := c.EnsureLocal("/usr/include/foo.h"); err == nil || !strings.Contains(err.Error(), "case collision") {
		t.Errorf("expected case collision error for foo.h, got %v", err)
	}

	// Directory-level case collision is also rejected
	if _, err := c.EnsureLocal("/usr/Dir/a.h"); err != nil {
		t.Fatalf("EnsureLocal Dir/a.h: %v", err)
	}
	if _, err := c.EnsureLocal("/usr/dir/b.h"); err == nil || !strings.Contains(err.Error(), "case collision") {
		t.Errorf("expected directory case collision error for dir/b.h, got %v", err)
	}
}
