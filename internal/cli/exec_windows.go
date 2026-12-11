//go:build windows

package cli

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
)

// execEditor spawns the editor with inherited stdio and forwards its exit code
// (Windows has no execve equivalent, so this ilmek process remains as parent).
func execEditor(editorPath string, args, env []string) error {
	var rest []string
	if len(args) > 1 {
		rest = args[1:]
	}
	cmd := exec.Command(editorPath, rest...) //nolint:gosec // G204: starting the editor the user asked for is what `run` does
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Console Ctrl+C is delivered to every process attached to the console;
	// absorb it here so ilmek stays alive until the editor itself exits.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	err := cmd.Run()
	if err == nil {
		os.Exit(0)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		os.Exit(exitErr.ExitCode())
	}
	return err
}
