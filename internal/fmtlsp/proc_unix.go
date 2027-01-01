//go:build unix

package fmtlsp

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

var ignoreBrokenPipeOnce sync.Once

// ignoreBrokenPipe ensures a closed editor pipe shows up as a write error
// instead of terminating format-lsp before cleanup. Notify, not Ignore, so
// children do not inherit SIG_IGN.
func ignoreBrokenPipe() {
	ignoreBrokenPipeOnce.Do(func() {
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	})
}

func shutdownSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
}
