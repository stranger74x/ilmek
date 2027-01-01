//go:build unix

package agent

import (
	"os/exec"
	"syscall"
)

// prepareCmd puts the child in its own process group so Kill reaches the whole
// subtree, preventing grandchildren holding stdout open from racing cmd.Wait.
func prepareCmd(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		attr := *cmd.SysProcAttr
		attr.Setpgid = true
		cmd.SysProcAttr = &attr
	}
}

func killCmd(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err == nil || err == syscall.ESRCH {
		return nil
	}
	return cmd.Process.Kill()
}
