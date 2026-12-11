//go:build !windows

package cli

import (
	"os"
	"path/filepath"
)

func shimFileName(name string) string { return name }

// ensureShim makes shimsDir/name a symlink to target, and reports whether
// it had to create or fix it.
func ensureShim(shimsDir, target, name string) (changed bool, note string, err error) {
	link := filepath.Join(shimsDir, name)
	if existing, err := os.Readlink(link); err == nil {
		if existing == target {
			return false, "", nil
		}
		if err := os.Remove(link); err != nil {
			return false, "", err
		}
	}
	return true, "", os.Symlink(target, link)
}

func defaultShimState(in statusInput, name string) string {
	target, err := in.Readlink(filepath.Join(in.ShimsDir, name))
	switch {
	case err != nil:
		return "missing (run `ilmek sync`)"
	case target != in.Self:
		return "stale (run `ilmek sync`)"
	default:
		return "ok"
	}
}
