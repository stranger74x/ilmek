//go:build windows

package broker

import (
	"fmt"
	"os"
	"path/filepath"
)

// DefaultSocketPath returns %LOCALAPPDATA%\ilmek\broker.sock on Windows,
// falling back to <TempDir>\ilmek\broker.sock.
func DefaultSocketPath() (string, error) {
	if local := os.Getenv("LOCALAPPDATA"); local != "" && filepath.IsAbs(local) {
		return filepath.Join(local, "ilmek", "broker.sock"), nil
	}
	return filepath.Join(os.TempDir(), "ilmek", "broker.sock"), nil
}

func prepareSocketDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating socket dir %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspecting socket dir %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refusing to use %s: not a plain directory", dir)
	}
	return nil
}

func isRemovableSocket(info os.FileInfo) bool {
	if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	// Windows AF_UNIX sockets appear as reparse points (ModeSocket or ModeIrregular).
	return info.Mode()&os.ModeSocket != 0 || info.Mode()&os.ModeIrregular != 0
}

func tightenSocketPerms(_ string) error {
	// Per-user %LOCALAPPDATA% ACLs restrict access on Windows.
	return nil
}
