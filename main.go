// lsp-adapter is a single static binary with three faces, selected purely
// by the name it was invoked under (argv[0]):
//
//   - invoked as "lsp-adapter": the CLI (init/sync/up/down/status/run/clean/version)
//   - invoked as "lsp-adapter-agent-<hash>": the in-container file agent
//     (see internal/agent) - only ever started by a shim, inside a container,
//     from a copy of this binary it put there
//   - invoked as anything else (via a symlink in ~/.config/lsp-adapter/shims,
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

	"lsp-adapter/internal/agent"
	"lsp-adapter/internal/cli"
	"lsp-adapter/internal/shim"
)

// selfNames are the argv[0] basenames that mean "run as the CLI" rather
// than "run as a shim for an LSP of this name". A real LSP is never
// plausibly going to be named exactly this, so this is unambiguous.
var selfNames = map[string]bool{
	"lsp-adapter": true,
}

func main() {
	invokedAs := filepath.Base(os.Args[0])

	if selfNames[invokedAs] {
		os.Exit(cli.Run(os.Args[1:]))
	}

	if strings.HasPrefix(invokedAs, agent.NamePrefix) {
		os.Exit(agent.Main())
	}

	code, err := shim.Run(invokedAs, os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "lsp-adapter (as %s): %v\n", invokedAs, err)
	}
	os.Exit(code)
}
