package fmtlsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/naming"
	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/project"
	"github.com/stranger74x/ilmek/internal/trace"
)

const usage = `usage: ilmek format-lsp

A language server for an editor to start, that only formats. It takes no
arguments: where the project is comes from the editor, and which command
formats which files comes from the project's config, in a [container.format]
table (see docs/formatting.md).`

// Main is `ilmek format-lsp`: a language server on the process's own
// standard input and output, for an editor to start. It returns the exit
// code.
func Main(args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(os.Stdout, usage)
		return 0
	}
	if len(args) > 0 {
		fmt.Fprintf(os.Stderr, "ilmek format-lsp: takes no arguments, got %q\n\n%s\n", args, usage)
		return 2
	}
	engineBin := "podman"
	if root, err := config.LoadRoot(); err == nil && root.OCIEngine != "" {
		engineBin = root.OCIEngine
	}
	if agentBinary == nil && !agent.HasEmbedded() && !container.New(engineBin).UsingBroker() {
		fmt.Fprintf(os.Stderr, "ilmek format-lsp: %v\n", agent.ErrNoEmbeddedAgent)
		return 1
	}
	trace.SetName("format-lsp")
	ignoreBrokenPipe()
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	// Where the project is is for the editor to say in its initialize
	// request; until then there is nothing to look up.
	return serveContext(ctx, os.Stdin, os.Stdout, setup, Options{})
}

// setup learns what to run from the editor's initialize params: the project,
// its formatters, and the containers they run in.
func setup(params json.RawMessage) (Options, error) {
	folders, err := project.FromInitializeParams(params)
	if err != nil {
		return Options{}, err
	}
	found, err := project.Find(folders)
	if err != nil {
		return Options{}, err
	}
	trace.Logf("project %s (%s)", found.Root, found.Why)

	rules, err := config.LoadFormatRules(found.Root)
	if err != nil {
		return Options{}, err
	}
	if len(rules) == 0 {
		return Options{}, fmt.Errorf("no formatters are configured for %s: add a table like [%s.format] "+
			"to %s (see docs/formatting.md)", found.Root, "my-container", config.ProjectConfigFile)
	}
	root, err := config.LoadRoot()
	if err != nil {
		return Options{}, fmt.Errorf("loading config: %w", err)
	}
	engine := container.New(root.OCIEngine)
	return buildOptions(found.Root, rules, engine)
}

// buildOptions sets up a target for every container the rules name. Nothing
// is started: a helper starts when its first command is run.
func buildOptions(projectRoot string, rules []config.FormatRule, engine container.Engine) (opts Options, err error) {
	opts = Options{Project: projectRoot, Rules: rules, Targets: map[string]Target{}}
	byResolved := map[string]Target{}
	var closers []func()
	defer func() {
		if err != nil {
			for _, c := range closers {
				c()
			}
		}
	}()
	for _, r := range rules {
		mapper := pathmap.New(projectRoot, r.ResolveMount(projectRoot), "")
		name := r.Container
		if name == config.UniversalKeyword {
			var err error
			if name, err = naming.UniversalContainer(projectRoot); err != nil {
				return Options{}, fmt.Errorf("computing universal container name: %w", err)
			}
		} else {
			var err error
			if name, err = r.ResolveContainer(projectRoot); err != nil {
				return Options{}, err
			}
		}
		if t, ok := byResolved[name]; ok {
			if t.Mapper.C != mapper.C {
				return Options{}, fmt.Errorf("container %q is mounted at two different places by its formatters (%s and %s)",
					name, t.Mapper.C, mapper.C)
			}
			opts.Targets[r.Container] = t
			continue
		}
		runner, closeRunner := NewAgentRunner(engine, name)
		closers = append(closers, closeRunner)
		t := Target{Mapper: mapper, Runner: runner}
		byResolved[name] = t
		opts.Targets[r.Container] = t
		if engine.UsingBroker() {
			trace.Logf("formatters of %s run in container %s (broker %s), project mounted at %s", r.Section, name, engine.BrokerSocket, mapper.C)
		} else {
			trace.Logf("formatters of %s run in container %s (%s), project mounted at %s", r.Section, name, engine.Bin, mapper.C)
		}
	}
	opts.Close = func() {
		for _, c := range closers {
			c()
		}
	}
	return opts, nil
}
