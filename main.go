// ilmek is a single static binary with two host-side faces, selected purely
// by the name it was invoked under (argv[0]):
//
//   - invoked as "ilmek": the CLI (init/sync/up/down/status/run/clean/version/format-lsp)
//   - invoked as anything else (via a symlink in ~/.config/ilmek/shims,
//     e.g. "clangd", "gopls", "yaml-language-server"): shim mode - resolve
//     routing for that name, exec the real LSP inside its target container,
//     and proxy stdio with path rewriting in both directions.
//
// The in-container agent (cmd/ilmek-agent) is a separate static Linux binary
// embedded into release builds of ilmek and streamed into containers on demand.
// No wrapper scripts, no second binary on PATH: everything reachable from PATH
// is this one executable under different names.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/cli"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/shim"
)

func main() {
	invokedAs := filepath.Base(os.Args[0])
	if runtime.GOOS == "windows" {
		invokedAs = stripExeSuffix(invokedAs)
	}

	if invokedAs == config.SelfName || (runtime.GOOS == "windows" && strings.EqualFold(invokedAs, config.SelfName)) {
		os.Exit(cli.Run(os.Args[1:]))
	}

	if strings.HasPrefix(invokedAs, agent.NamePrefix) || (runtime.GOOS == "windows" && strings.HasPrefix(strings.ToLower(invokedAs), agent.NamePrefix)) {
		fmt.Fprintf(os.Stderr, "ilmek: %s is a reserved name for the embedded in-container agent\n", invokedAs)
		os.Exit(1)
	}

	code, err := shim.Run(invokedAs, os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "ilmek (as %s): %v\n", invokedAs, err)
	}
	os.Exit(code)
}

func stripExeSuffix(name string) string {
	if len(name) > 4 && strings.EqualFold(name[len(name)-4:], ".exe") {
		return name[:len(name)-4]
	}
	return name
}
