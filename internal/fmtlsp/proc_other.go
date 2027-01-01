//go:build !unix

package fmtlsp

import "os"

func ignoreBrokenPipe() {}

func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
