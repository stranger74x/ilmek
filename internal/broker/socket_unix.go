//go:build !windows

package broker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// DefaultSocketPath returns $XDG_RUNTIME_DIR/ilmek/broker.sock when
// XDG_RUNTIME_DIR is set and absolute, falling back to
// <tempdir>/ilmek-<uid>/broker.sock.
func DefaultSocketPath() (string, error) {
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "ilmek", "broker.sock"), nil
	}
	return filepath.Join(os.TempDir(), "ilmek-"+strconv.Itoa(os.Getuid()), "broker.sock"), nil
}

// prepareSocketDir ensures dir is a real directory (not a symlink), owned by
// the current user, with mode 0700.
func prepareSocketDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil { //nolint:gosec // G301: parent may be /tmp or XDG_RUNTIME_DIR
		return fmt.Errorf("creating socket parent dir %s: %w", filepath.Dir(dir), err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("creating socket dir %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspecting socket dir %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to use %s: not a plain directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("refusing to use %s: directory is owned by another user", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: private socket directory
			return fmt.Errorf("setting mode 0700 on %s: %w", dir, err)
		}
	}
	return nil
}

func isRemovableSocket(info os.FileInfo) bool {
	return info.Mode()&os.ModeSocket != 0
}

func tightenSocketPerms(sockPath string) error {
	if err := os.Chmod(sockPath, 0o600); err != nil {
		return fmt.Errorf("setting mode 0600 on %s: %w", sockPath, err)
	}
	return nil
}
