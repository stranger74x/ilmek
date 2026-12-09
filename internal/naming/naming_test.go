package naming

import (
	"strings"
	"testing"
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
