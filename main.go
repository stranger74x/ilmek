// ilmek is a single static binary with three faces, selected purely
// by the name it was invoked under (argv[0]):
//
//   - invoked as "ilmek": the CLI (init/sync/up/down/status/run/clean/version)
//   - invoked as "ilmek-agent-<hash>": the in-container file agent
//     (see internal/agent) - only ever started by a shim, inside a container,
//     from a copy of this binary it put there
//   - invoked as anything else (via a symlink in ~/.config/ilmek/shims,
//     e.g. "clangd", "gopls", "yaml-language-server"): shim mode - resolve
//     routing for that name, podman exec the real LSP inside its target
//     container, and proxy stdio with path rewriting in both directions.
//
// No wrapper scripts, no second binary: everything reachable from PATH is
// this one executable under different names.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/agent/server"
	"github.com/stranger74x/ilmek/internal/cli"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/shim"
)

func main() {
	invokedAs := filepath.Base(os.Args[0])

	if invokedAs == config.SelfName {
		os.Exit(cli.Run(os.Args[1:]))
	}

	if strings.HasPrefix(invokedAs, agent.NamePrefix) {
		os.Exit(server.Main())
	}

	code, err := shim.Run(invokedAs, os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "ilmek (as %s): %v\n", invokedAs, err)
	}
	os.Exit(code)
}
