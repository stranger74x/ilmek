package naming

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

func TestDeterministic(t *testing.T) {
	a, err := UniversalContainer("/home/user/proj")
	if err != nil {
		t.Fatal(err)
	}
	b, err := UniversalContainer("/home/user/proj")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Errorf("same path produced different names: %s vs %s", a, b)
	}
	if !strings.HasPrefix(a, "ilmek-universal-proj-") {
		t.Errorf("unexpected container name shape: %q", a)
	}
}

func TestNoCollisionOnSameBasename(t *testing.T) {
	a, _ := UniversalContainer("/home/user/backend")
	b, _ := UniversalContainer("/home/other/backend")
	if a == b {
		t.Errorf("different projects with same basename collided: %s", a)
	}
}

func TestNonASCIIBasenamesNeverCollide(t *testing.T) {
	// Regression test: distinct non-ASCII project basenames must never
	// produce the same container name, even though the slug portion is
	// ASCII-only and may collapse them to the same (or an empty) string -
	// the hash suffix must still disambiguate every time.
	a, err := UniversalContainer("/home/user/iş")
	if err != nil {
		t.Fatal(err)
	}
	b, err := UniversalContainer("/home/user/aş")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Errorf("distinct non-ASCII basenames collided: %s", a)
	}
}

func TestTrailingSlashIrrelevant(t *testing.T) {
	a, _ := UniversalContainer("/home/user/proj")
	b, _ := UniversalContainer("/home/user/proj/")
	if a != b {
		t.Errorf("trailing slash changed the name: %s vs %s", a, b)
	}
}

func TestDeletedProjectUnderSymlinkedParentMatchesDarwin(t *testing.T) {
	tmp := t.TempDir()
	realParent := filepath.Join(tmp, "private", "var")
	proj := filepath.Join(realParent, "myproj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	linkParent := filepath.Join(tmp, "var")
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Fatal(err)
	}
	viaLink := filepath.Join(linkParent, "myproj")

	beforeDelete, err := UniversalContainerWithFlavor(viaLink, hostpath.Darwin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(proj); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := UniversalContainerWithFlavor(viaLink, hostpath.Darwin)
	if err != nil {
		t.Fatal(err)
	}
	if beforeDelete != afterDelete {
		t.Errorf("deleted project name shifted: before=%s after=%s", beforeDelete, afterDelete)
	}
}
