//go:build !windows

package config

import (
	"os"
	"path/filepath"
)

// Dir returns ~/.config/ilmek (respecting XDG_CONFIG_HOME). Kept the same on
// macOS as on Linux so configs and docs match developer expectations.
func Dir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "ilmek"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "ilmek"), nil
}

// ShimsDir returns ~/.config/ilmek/shims.
func ShimsDir() (string, error) { return inDir("shims") }
