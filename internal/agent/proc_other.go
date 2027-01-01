//go:build !unix

package agent

import "os/exec"

func prepareCmd(_ *exec.Cmd) {}

func killCmd(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
