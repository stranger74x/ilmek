//go:build !windows

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

func shimFileName(name string) string { return name }

func prepareShimsSync(_ string, _ []string) {}

// ensureShim makes shimsDir/name a symlink to target, and reports whether
// it had to create or fix it. Updating an existing symlink uses a temporary
// symlink + rename so there is never a window where the shim disappears.
func ensureShim(shimsDir, target, name string) (changed bool, note string, err error) {
	link := filepath.Join(shimsDir, name)
	existing, err := os.Readlink(link)
	if err == nil {
		if existing == target {
			return false, "", nil
		}
		tmp := filepath.Join(shimsDir, fmt.Sprintf(".ilmek-link-%d-%d", os.Getpid(), time.Now().UnixNano()))
		if err := os.Symlink(target, tmp); err != nil {
			return false, "", err
		}
		if err := os.Rename(tmp, link); err != nil {
			_ = os.Remove(tmp)
			return false, "", err
		}
		return true, "", nil
	}
	return true, "", os.Symlink(target, link)
}

func defaultShimState(in statusInput, name string) string {
	linkPath := filepath.Join(in.ShimsDir, name)
	target, err := in.Readlink(linkPath)
	switch {
	case err != nil:
		if errors.Is(err, fs.ErrNotExist) {
			return "missing (run `ilmek sync`)"
		}
		// Path exists (e.g. a regular file or directory) and is not a symlink to ilmek.
		if _, statErr := os.Lstat(linkPath); statErr == nil {
			return "stale (run `ilmek sync`)"
		}
		return "missing (run `ilmek sync`)"
	case target != in.Self:
		return "stale (run `ilmek sync`)"
	default:
		return "ok"
	}
}
