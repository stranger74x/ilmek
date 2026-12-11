//go:build linux

// ilmek-agent is the in-container file and command helper. It is compiled as a
// tiny static Linux binary, embedded into ilmek, and injected into containers
// on demand.
package main

import (
	"os"

	"github.com/stranger74x/ilmek/internal/agent/server"
)

func main() {
	os.Exit(server.Main())
}
