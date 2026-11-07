package fmtlsp

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"lsp-adapter/internal/project"
	"lsp-adapter/internal/shim"
	"lsp-adapter/internal/trace"
)

const usage = `usage: lsp-adapter format-lsp --like PROGRAM [--match GLOB] [--timeout DURATION] [--] COMMAND [ARGS...]

  --like PROGRAM     take the container and the project's place inside it from
                     where PROGRAM (a language server in the same project, say
                     gopls) is routed
  --match GLOB       only format files whose name matches GLOB (*.go); default: all
  --timeout DURATION how long the command may run (default 5s)
  COMMAND [ARGS...]  the formatter, run in the container with the project's root as its
                     working directory: it reads the text on stdin and prints the result on
                     stdout. "{path}" in an argument is the file's path in the container.`

// Main is `lsp-adapter format-lsp`: a language server on the process's own
// standard input and output, for an editor to start. It returns the exit
// code.
func Main(args []string) int {
	fs := flag.NewFlagSet("format-lsp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	like := fs.String("like", "", "")
	match := fs.String("match", "", "")
	timeout := fs.Duration("timeout", 5*time.Second, "")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	argv := fs.Args()
	switch {
	case *like == "":
		return usageError("--like is needed: the program whose container and project path to use")
	case len(argv) == 0:
		return usageError("no formatter command")
	case *timeout <= 0:
		return usageError("--timeout must be longer than zero")
	case strings.Contains(*match, "/"):
		return usageError("--match is for a file's name, not a path: no \"/\"")
	}
	if _, err := path.Match(*match, "x"); err != nil {
		return usageError(fmt.Sprintf("--match %q: %v", *match, err))
	}

	trace.SetName("format-lsp")
	// Where the project is, and so which container, is for the editor to say
	// in its initialize request; until then there is nothing to look up.
	return ServeLazy(os.Stdin, os.Stdout, func(params json.RawMessage) (Options, error) {
		folders, err := project.FromInitializeParams(params)
		if err != nil {
			if os.Getenv(project.RootEnv) == "" {
				return Options{}, err
			}
			trace.Logf("%v; going by %s", err, project.RootEnv)
		}
		found, err := project.Find(folders, os.Getenv(project.RootEnv))
		if err != nil {
			return Options{}, err
		}
		trace.Logf("project %s (%s)", found.Root, found.Why)
		t, err := shim.Resolve(*like, found.Root)
		if err != nil {
			return Options{}, err
		}
		trace.Logf("formatter %v in container %s (%s), project %s mounted at %s",
			argv, t.Container, t.Engine.Bin, t.ProjectRoot, t.Mapper.C)
		return Options{
			Name:    filepath.Base(argv[0]),
			Match:   *match,
			Argv:    argv,
			Mapper:  t.Mapper,
			Timeout: *timeout,
			Runner:  ExecRunner{Engine: t.Engine, Container: t.Container},
		}, nil
	})
}

func usageError(msg string) int {
	fmt.Fprintf(os.Stderr, "lsp-adapter format-lsp: %s\n\n%s\n", msg, usage)
	return 2
}
