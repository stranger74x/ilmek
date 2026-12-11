package naming

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

func TestUniversalContainerCaseInsensitiveFlavors(t *testing.T) {
	// Windows: drive case, segment case, and slash vs backslash all produce the same name
	a, err := UniversalContainerWithFlavor(`C:\Users\Rick\Proj`, hostpath.Windows)
	if err != nil {
		t.Fatal(err)
	}
	b, err := UniversalContainerWithFlavor(`c:/users/rick/proj`, hostpath.Windows)
	if err != nil {
		t.Fatal(err)
	}
	c, err := UniversalContainerWithFlavor(`/C:/Users/Rick/Proj`, hostpath.Windows)
	if err != nil {
		t.Fatal(err)
	}
	if a != b || a != c {
		t.Errorf("Windows names differ for same path: %q vs %q vs %q", a, b, c)
	}

	// Darwin: case-insensitive + resolves symlinks
	dir := t.TempDir()
	realDir := filepath.Join(dir, "RealProj")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(dir, "LinkProj")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	d1, err := UniversalContainerWithFlavor(realDir, hostpath.Darwin)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := UniversalContainerWithFlavor(linkDir, hostpath.Darwin)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Errorf("Darwin symlink vs real dir: %q vs %q", d1, d2)
	}

	// POSIX: case-sensitive (existing Linux names never shift)
	p1, err := UniversalContainerWithFlavor("/home/rick/Proj", hostpath.POSIX)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := UniversalContainerWithFlavor("/home/rick/proj", hostpath.POSIX)
	if err != nil {
		t.Fatal(err)
	}
	if p1 == p2 {
		t.Errorf("POSIX must stay case-sensitive: both gave %q", p1)
	}
}
