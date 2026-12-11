//go:build windows

package shim

import (
	"os"
	"os/exec"
	"syscall"
)

func prepareCmd(_ *exec.Cmd) {}

func ignoreBrokenPipe() {}

func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

// Windows has no SIGTERM escalation for console/non-console children;
// terminating ends the engine client process directly.
func terminateChild(proc *os.Process) {
	_ = proc.Kill()
}

func killChild(proc *os.Process) {
	_ = proc.Kill()
}
