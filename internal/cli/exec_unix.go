//go:build unix

package cli

import "syscall"

// execEditor replaces the current process with the editor, leaving no ilmek
// process behind.
func execEditor(editorPath string, args, env []string) error {
	return syscall.Exec(editorPath, args, env) //nolint:gosec // G204: starting the editor the user asked for is what `run` does
}
