package fmtlsp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/container"
)

// Request is one formatter run: a command (never a shell string), where to
// run it, what it reads on its standard input, and how long it may take.
type Request struct {
	Argv []string
	Dir  string
	// CopyOf is empty for a command that reads its standard input. For a
	// command that edits a file in place it is the container path of the real
	// file: Stdin is the new text of it, "{file}" in Argv is the path of a
	// temporary copy that the container-side helper makes next to it, and the
	// result's Stdout is that copy after the command.
	CopyOf  string
	Stdin   []byte
	Timeout time.Duration
}

// Result is what a finished command left behind. A command that ran and
// failed is a Result with an ExitCode, not an error.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Runner runs commands somewhere the server cannot: in a container. It
// returns an error when the command could not be run at all, context.DeadlineExceeded
// when it was stopped for running over its time, and ctx's error when ctx ended.
type Runner interface {
	Run(ctx context.Context, r Request) (Result, error)
}

// AgentRunner runs commands with the helper in a container, which a
// Supervisor starts when the first command needs it and starts again if it
// dies.
type AgentRunner struct {
	Sup *agent.Supervisor
}

func (r AgentRunner) Run(ctx context.Context, req Request) (Result, error) {
	res, err := r.Sup.Run(ctx, agent.RunRequest{Argv: req.Argv, Dir: req.Dir, CopyOf: req.CopyOf, Stdin: req.Stdin, Timeout: req.Timeout})
	switch {
	case err != nil:
		return Result{}, err
	case res.TimedOut:
		return Result{Stderr: res.Stderr}, context.DeadlineExceeded
	}
	return Result{Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.Exit}, nil
}

// agentBinary overrides the embedded agent lookup in tests. Nil in production.
var agentBinary func(arch string) ([]byte, error)

// NewAgentRunner makes the runner for one container. The helper is started
// on the first command, not now; a start that fails for a container that is
// not running says so, with what to do.
func NewAgentRunner(engine container.Engine, name string) (AgentRunner, func()) {
	binFn := agentBinary
	sup := agent.NewSupervisorContext(func(ctx context.Context) (*agent.Client, error) {
		c, err := agent.Launcher{Engine: engine.Bin, BrokerSocket: engine.BrokerSocket, Container: name, Binary: binFn}.StartContext(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			pidCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, pidErr := engine.PIDContext(pidCtx, name)
			cancel()
			switch {
			case errors.Is(pidErr, container.ErrEngineMissing):
				return nil, pidErr // the engine is the problem, not the container
			case pidErr != nil:
				return nil, fmt.Errorf("container %q is not running - is it started? "+
					"(`ilmek up` for the universal environment, or check your "+
					"project's own compose.yaml)", name)
			}
		}
		return c, err
	})
	return AgentRunner{Sup: sup}, sup.Close
}
