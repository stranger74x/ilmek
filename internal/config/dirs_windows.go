//go:build windows

package config

import (
	"os"
	"path/filepath"
)

// Dir returns %APPDATA%\ilmek on Windows.
func Dir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "ilmek"), nil
}

// ShimsDir returns %LOCALAPPDATA%\ilmek\shims on Windows so machine-specific
// shims do not roam with %APPDATA%. Falls back to Dir()\shims if LOCALAPPDATA
// is unset.
func ShimsDir() (string, error) {
	if local := os.Getenv("LOCALAPPDATA"); local != "" && filepath.IsAbs(local) {
		return filepath.Join(local, "ilmek", "shims"), nil
	}
	return inDir("shims")
}
