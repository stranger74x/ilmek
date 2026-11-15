package matcache

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// What the cache promises, checked on the actual files instead of hoped for.
// Every test that uses newFakeContainer gets this check for free when it
// finishes, so a regression that leaves junk behind (a directory named after
// log text, a stray temp file, a world-readable directory, a write outside the
// cache root) fails the test that caused it - nobody has to open the cache
// by hand to notice.

// cacheTreeProblems returns every way the tree under top departs from the
// promises; nil means all is as it should be.
func cacheTreeProblems(top string) []string {
	var problems []string
	info, err := os.Lstat(top)
	if os.IsNotExist(err) {
		return nil // nothing was cached: nothing to be wrong
	}
	if err != nil {
		return []string{err.Error()}
	}
	if !info.IsDir() {
		return []string{top + " is not a plain directory"}
	}

	_ = filepath.WalkDir(top, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		rel, _ := filepath.Rel(top, p)
		fi, err := d.Info()
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			return nil
		}
		name := d.Name()

		for _, r := range name {
			if r < 0x20 || r == 0x7f || r == '"' {
				problems = append(problems, fmt.Sprintf("%q has a control character or quote in its name", rel))
				break
			}
		}
		if strings.HasPrefix(name, ".lsp-adapter-part-") {
			problems = append(problems, fmt.Sprintf("%q is a leftover temporary file", rel))
		}

		switch mode := fi.Mode(); {
		case mode.IsDir():
			if mode.Perm()&0o077 != 0 {
				problems = append(problems, fmt.Sprintf("directory %q is %o: open to group/others", rel, mode.Perm()))
			}
			if entries, _ := os.ReadDir(p); len(entries) == 0 {
				problems = append(problems, fmt.Sprintf("directory %q is empty (junk)", rel))
			}
		case mode.IsRegular():
			if mode.Perm() != 0o644 {
				problems = append(problems, fmt.Sprintf("file %q is %o, want 644", rel, mode.Perm()))
			}
		default:
			problems = append(problems, fmt.Sprintf("%q is neither a directory nor a regular file (%v)", rel, mode.Type()))
		}
		return nil
	})
	sort.Strings(problems)
	return problems
}

// writesOutsideCache returns the entries of the fake container's scratch
// area that should not be there: TMPDIR may hold only the cache's top
// directory, and the area itself only the fake container's own files.
func writesOutsideCache(scratch string) []string {
	var extra []string
	allowedInScratch := map[string]bool{"podman": true, "log": true, "ctr": true, "tmp": true}
	entries, _ := os.ReadDir(scratch)
	for _, e := range entries {
		if !allowedInScratch[e.Name()] {
			extra = append(extra, e.Name())
		}
	}
	tmp, _ := os.ReadDir(filepath.Join(scratch, "tmp"))
	for _, e := range tmp {
		if e.Name() != "lsp-adapter-cache" {
			extra = append(extra, "tmp/"+e.Name())
		}
	}
	sort.Strings(extra)
	return extra
}

// exemptions lets a test that builds a hostile state on purpose (a symlinked
// cache directory, say) opt out of the final check, with a reason.
var exemptions sync.Map // test name -> reason

func exemptFromCacheInvariants(t *testing.T, reason string) {
	t.Helper()
	exemptions.Store(t.Name(), reason)
}

// checkInvariantsAtEnd registers the check; newFakeContainer calls it.
func checkInvariantsAtEnd(t *testing.T, scratch string) {
	t.Helper()
	t.Cleanup(func() {
		if _, skip := exemptions.Load(t.Name()); skip {
			return
		}
		top := filepath.Join(scratch, "tmp", "lsp-adapter-cache")
		for _, p := range cacheTreeProblems(top) {
			t.Errorf("cache invariant violated: %s", p)
		}
		for _, p := range writesOutsideCache(scratch) {
			t.Errorf("something was written outside the cache root: %s", p)
		}
	})
}

// The checker itself must be able to fail: each of these states is wrong.
func TestInvariantCheckerCatchesWhatItIsFor(t *testing.T) {
	// A setup that fails silently would leave a healthy tree, and the test
	// would then complain that the checker missed nothing: say what went wrong.
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("setting up a bad state: %v", err)
		}
	}
	cases := map[string]func(top string){
		"newline in a name": func(top string) {
			must(os.MkdirAll(filepath.Join(top, "c", "dir\n\tgo_version=x"), 0o700))
			must(os.WriteFile(filepath.Join(top, "c", "dir\n\tgo_version=x", "f"), []byte("x"), 0o644))
		},
		"empty directory": func(top string) { must(os.MkdirAll(filepath.Join(top, "c", "empty"), 0o700)) },
		"leftover temp file": func(top string) {
			must(os.MkdirAll(filepath.Join(top, "c"), 0o700))
			must(os.WriteFile(filepath.Join(top, "c", ".lsp-adapter-part-123"), []byte("x"), 0o644))
		},
		"world-readable directory": func(top string) {
			must(os.MkdirAll(filepath.Join(top, "c"), 0o755))
			must(os.Chmod(filepath.Join(top, "c"), 0o755))
			must(os.WriteFile(filepath.Join(top, "c", "f"), []byte("x"), 0o644))
		},
		"symlink": func(top string) {
			must(os.MkdirAll(filepath.Join(top, "c"), 0o700))
			must(os.Symlink("/etc/passwd", filepath.Join(top, "c", "link")))
		},
		"unexpected file mode": func(top string) {
			must(os.MkdirAll(filepath.Join(top, "c"), 0o700))
			must(os.WriteFile(filepath.Join(top, "c", "f"), []byte("x"), 0o666))
			must(os.Chmod(filepath.Join(top, "c", "f"), 0o666))
		},
	}
	for name, setup := range cases {
		top := filepath.Join(t.TempDir(), "lsp-adapter-cache")
		must(os.MkdirAll(top, 0o700))
		setup(top)
		if len(cacheTreeProblems(top)) == 0 {
			t.Errorf("%s: not noticed", name)
		}
	}
	good := filepath.Join(t.TempDir(), "lsp-adapter-cache")
	must(os.MkdirAll(filepath.Join(good, "c", "usr"), 0o700))
	must(os.WriteFile(filepath.Join(good, "c", "usr", "f.h"), []byte("x"), 0o644))
	if p := cacheTreeProblems(good); len(p) != 0 {
		t.Errorf("a healthy tree was flagged: %v", p)
	}
}
