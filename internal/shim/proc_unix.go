//go:build unix

package shim

import (
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
)

var ignoreBrokenPipeOnce sync.Once

// prepareCmd puts the child in its own process group so one signal reaches
// the whole subtree.
func prepareCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// attachChild is a no-op on Unix, where Setpgid already binds the child subtree.
func attachChild(_ *os.Process) func() { return func() {} }

// ignoreBrokenPipe ensures a closed editor pipe shows up as a write error
// instead of terminating the shim before cleanup. Notify, not Ignore, so
// children do not inherit SIG_IGN.
func ignoreBrokenPipe() {
	ignoreBrokenPipeOnce.Do(func() {
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	})
}

func shutdownSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
}

func terminateChild(proc *os.Process) {
	_ = syscall.Kill(-proc.Pid, syscall.SIGTERM)
}

func killChild(proc *os.Process) {
	_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
}
