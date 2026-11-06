package fmtlsp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"lsp-adapter/internal/container"
)

// Request is one formatter run: a command (never a shell string), where to
// run it, and what it reads on its standard input.
type Request struct {
	Argv  []string
	Dir   string
	Stdin []byte
}

// Result is what a finished command left behind. A command that ran and
// failed is a Result with an ExitCode, not an error.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Runner runs commands somewhere the server cannot: in a container. It
// returns an error when the command could not be run at all, or was stopped
// because ctx ended (then the error is ctx's).
type Runner interface {
	Run(ctx context.Context, r Request) (Result, error)
}

// stderrKept is how much of the command's standard error is kept.
const stderrKept = 4 << 10

// maxOutput is the most a formatter may print: a buffer comes back as text
// edits in one message, so a formatter that prints more than this is not
// formatting. A var so that a test can lower it.
var maxOutput = 64 << 20

// ExecRunner runs commands with `<engine> exec`, one process per run. That
// costs what an engine process costs (tens of milliseconds); the worker in
// the design note replaces it later.
type ExecRunner struct {
	Engine    container.Engine
	Container string
}

var errTooBig = errors.New("printed too much")

func (r ExecRunner) Run(ctx context.Context, req Request) (Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	args := append([]string{"exec", "-i", "-w", req.Dir, r.Container}, req.Argv...)
	cmd := exec.CommandContext(ctx, r.Engine.Bin, args...)
	out := &capped{max: maxOutput, onOverflow: cancel}
	errHead := &head{max: stderrKept}
	cmd.Stdin = bytes.NewReader(req.Stdin)
	cmd.Stdout, cmd.Stderr = out, errHead
	// A process that is gone but left a pipe open to something else must
	// not hold us here.
	cmd.WaitDelay = time.Second

	err := cmd.Run()
	res := Result{Stdout: out.buf.Bytes(), Stderr: errHead.bytes()}
	switch {
	case out.overflowed():
		return res, fmt.Errorf("%w (over %d MiB)", errTooBig, maxOutput>>20)
	case ctx.Err() != nil:
		return res, ctx.Err()
	case err == nil:
		return res, nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return res, fmt.Errorf("running %s: %w", r.Engine.Bin, err) // the engine could not even start
	}
	res.ExitCode = exit.ExitCode()
	// A failed run is the usual way a stopped container shows itself, and
	// asking the engine is only worth its time then.
	if !r.Engine.IsRunning(r.Container) {
		return res, fmt.Errorf("container %q is not running - is it started? "+
			"(`lsp-adapter up` for the universal environment, or check your "+
			"project's own compose.yaml)", r.Container)
	}
	return res, nil
}

// capped collects output up to max bytes; one byte more stops the command.
type capped struct {
	buf        bytes.Buffer
	max        int
	onOverflow func()
	mu         sync.Mutex
	over       bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len()+len(p) > c.max {
		c.over = true
		c.onOverflow()
		return 0, errTooBig
	}
	return c.buf.Write(p)
}

func (c *capped) overflowed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.over
}

// head keeps the start of what is written to it and drops the rest, without
// ever failing: a command that talks a lot on stderr is not an error.
type head struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (h *head) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room := h.max - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (h *head) bytes() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]byte(nil), h.buf...)
}
