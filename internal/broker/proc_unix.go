//go:build !windows

package broker

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func prepareCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

type childHandle struct {
	proc *os.Process
}

func attachChild(proc *os.Process) *childHandle {
	return &childHandle{proc: proc}
}

func (h *childHandle) Terminate() {
	if h != nil && h.proc != nil {
		_ = syscall.Kill(-h.proc.Pid, syscall.SIGTERM)
	}
}

func (h *childHandle) Kill() {
	if h != nil && h.proc != nil {
		_ = syscall.Kill(-h.proc.Pid, syscall.SIGKILL)
	}
}

func (h *childHandle) Close() {}

func exitCodeFromError(err error) (int, bool) {
	if err == nil {
		return 0, true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), true
		}
		return exitErr.ExitCode(), true
	}
	return 1, false
}
