package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

// FileError is a request the agent answered with an error: this file
// could not be served, but the agent itself is healthy.
type FileError struct{ Msg string }

func (e *FileError) Error() string { return e.Msg }

// CommandError is a run the agent answered with an error: the command could
// not be run (not found, bad directory), was cancelled, or printed too much;
// the agent itself is healthy.
type CommandError struct{ Msg string }

func (e *CommandError) Error() string { return e.Msg }

// Timeouts, vars so tests can shorten them.
var (
	// StartTimeout bounds the wait for the agent's Hello.
	StartTimeout = 5 * time.Second
	// FetchTimeout bounds one fetch round trip. A wedged (or hostile) agent
	// must not be able to stall the language server's output stream.
	FetchTimeout = 10 * time.Second
	// RunGrace is how long past a command's own time limit the client waits
	// for the agent's answer. The agent enforces the limit itself; an agent
	// that has not answered by then is wedged, and is stopped.
	RunGrace = 3 * time.Second
	// CloseGrace is how long Close waits for the agent to exit on its own
	// after its stdin closes before killing it.
	CloseGrace = time.Second
)

// process is what a Client needs from the started agent process (see
// cmdProc in client.go for the *exec.Cmd adapter).
type process interface {
	Kill() error
	Wait() error
}

// call is a request waiting for its answer.
type call struct {
	kind  byte
	limit int64 // the most payload bytes accepted with statusOK
	timer *time.Timer
	slot  chan struct{}   // optional runSlot released when this call finishes
	done  chan callResult // gets exactly one result; buffered, so the reader never waits
}

type callResult struct {
	status  byte
	payload []byte
	err     error
}

// Client talks to a started agent. Any number of requests may be waiting at
// once: answers are matched to them by id.
type Client struct {
	proc process
	in   io.WriteCloser
	out  *bufio.Reader

	wmu sync.Mutex // one request written at a time

	mu      sync.Mutex // guards nextID, pending and cause
	nextID  uint32
	pending map[uint32]*call
	cause   error // why the client is dead, once it is

	// dead is atomic, not under mu: Close must be able to mark it (and
	// then kill a stuck agent) while requests are waiting.
	dead atomic.Bool

	readDone  chan struct{}
	closeOnce sync.Once

	// runSlots limits the runs in flight to what the agent runs at once, so
	// a request never waits in the agent's queue with its time limit ticking.
	runSlots chan struct{}
}

// maxInFlightRuns matches the agent's own limit on concurrent runs.
const maxInFlightRuns = 4

// ErrDead is what a request gets once the agent has failed or been closed
// (errors.Is it; the message says why).
var ErrDead = errors.New("agent is not running")

// deadError is ErrDead with the reason.
type deadError struct{ cause error }

func (e *deadError) Error() string { return "agent is not running: " + e.cause.Error() }
func (e *deadError) Unwrap() error { return ErrDead }

// maxStderrKept bounds how much of the agent's stderr is remembered: enough
// to say why it failed to start ("exec format error", "no such file"),
// never unbounded.
const maxStderrKept = 512

// stderrTail keeps the first maxStderrKept bytes written to it.
type stderrTail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if room := maxStderrKept - len(t.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		t.buf = append(t.buf, p[:room]...)
	}
	return len(p), nil
}

func (t *stderrTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

// cmdProc adapts *exec.Cmd to process.
type cmdProc struct{ cmd *exec.Cmd }

func (p cmdProc) Kill() error { return killCmd(p.cmd) }
func (p cmdProc) Wait() error { return p.cmd.Wait() }

// Start launches cmd (which must run the agent, e.g. `podman exec -i
// <container> <agent binary>`), wires up its stdio and waits for the
// Hello. The start of the agent's stderr is kept to explain a failed start;
// the rest is discarded. On any failure the process is stopped and reaped
// before returning.
func Start(cmd *exec.Cmd) (*Client, error) {
	return StartContext(context.Background(), cmd)
}

// StartContext is Start bounded by ctx as well as StartTimeout.
func StartContext(ctx context.Context, cmd *exec.Cmd) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = time.Second
	}
	prepareCmd(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return startTransport(ctx, cmdProc{cmd}, stdin, stdout, stderr)
}

func startStream(ctx context.Context, proc process, stdin io.WriteCloser, stdout, stderr io.Reader) (*Client, error) {
	if err := ctx.Err(); err != nil {
		_ = proc.Kill()
		_ = proc.Wait()
		return nil, err
	}
	tail := &stderrTail{}
	if stderr != nil {
		go func() {
			_, _ = io.Copy(tail, stderr)
		}()
	}
	return startTransport(ctx, proc, stdin, stdout, tail)
}

func startTransport(ctx context.Context, proc process, stdin io.WriteCloser, stdout io.Reader, stderr *stderrTail) (*Client, error) {
	c := &Client{
		proc:     proc,
		in:       stdin,
		out:      bufio.NewReader(stdout),
		pending:  map[uint32]*call{},
		readDone: make(chan struct{}),
		runSlots: make(chan struct{}, maxInFlightRuns),
	}

	var (
		startMu   sync.Mutex
		ready     bool
		cancelled bool
		cancelErr error
	)
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		timer := time.NewTimer(StartTimeout)
		defer timer.Stop()
		select {
		case <-stopWatch:
		case <-timer.C:
			startMu.Lock()
			if !ready {
				cancelled = true
				cancelErr = fmt.Errorf("timed out after %v", StartTimeout)
				_ = c.proc.Kill()
			}
			startMu.Unlock()
		case <-ctx.Done():
			startMu.Lock()
			if !ready {
				cancelled = true
				cancelErr = ctx.Err()
				_ = c.proc.Kill()
			}
			startMu.Unlock()
		}
	}()

	hello := make([]byte, len(Hello))
	_, err := io.ReadFull(c.out, hello)
	startMu.Lock()
	ready = true
	wasCancelled, cErr := cancelled, cancelErr
	startMu.Unlock()
	close(stopWatch)
	<-watchDone

	if wasCancelled || err != nil || string(hello) != Hello {
		_ = c.proc.Kill()
		_ = c.proc.Wait()
		if wasCancelled && cErr != nil {
			if errors.Is(cErr, context.Canceled) || errors.Is(cErr, context.DeadlineExceeded) {
				return nil, cErr
			}
			err = cErr
		} else if err == nil {
			err = fmt.Errorf("unexpected greeting %q", hello)
		}
		if msg := stderr.String(); msg != "" {
			return nil, fmt.Errorf("agent did not start: %w (%s)", err, msg)
		}
		return nil, fmt.Errorf("agent did not start: %w", err)
	}
	go c.readLoop()
	return c, nil
}

// Dead reports whether the agent has failed or been closed: every request
// would now get ErrDead.
func (c *Client) Dead() bool { return c.dead.Load() }

// markDead records why the client is dead (the first reason stands) and
// answers every waiting request with it. Returns true only for the caller
// that transitioned the client to dead.
func (c *Client) markDead(cause error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead.Swap(true) {
		return false
	}
	c.cause = cause
	for id, cl := range c.pending {
		if cl.timer != nil {
			cl.timer.Stop()
		}
		if cl.slot != nil {
			<-cl.slot
			cl.slot = nil
		}
		cl.done <- callResult{err: &deadError{cause}}
		delete(c.pending, id)
	}
	return true
}

// fail is markDead and the end of the agent process: the agent is broken, or
// lying, or stuck, and nothing it says is believed any more. Only the first
// failure kills the process, so a graceful Close() is never raced with SIGKILL.
func (c *Client) fail(cause error) {
	if c.markDead(cause) {
		_ = c.proc.Kill()
	}
}

// deadErr is the error for a request made after the client died.
func (c *Client) deadErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cause == nil {
		return ErrDead
	}
	return &deadError{c.cause}
}

// readLoop reads the agent's responses and hands each to the request it
// answers. Anything out of order or out of bounds kills the agent.
func (c *Client) readLoop() {
	defer close(c.readDone)
	for {
		var hdr [13]byte
		if _, err := io.ReadFull(c.out, hdr[:]); err != nil {
			c.fail(fmt.Errorf("agent: reading response: %w", err))
			return
		}
		id := binary.BigEndian.Uint32(hdr[0:4])
		status := hdr[4]
		n := binary.BigEndian.Uint64(hdr[5:13])

		c.mu.Lock()
		cl := c.pending[id]
		c.mu.Unlock()
		if cl == nil {
			c.fail(fmt.Errorf("agent: response %d to a request that is not waiting", id))
			return
		}
		limit := int64(proto.MaxErrLen)
		switch {
		case status == proto.StatusErr:
		case status == proto.StatusOK:
			limit = cl.limit
		case status == proto.StatusTimeout && cl.kind == proto.KindRun:
			limit = cl.limit
		default:
			c.fail(fmt.Errorf("agent: unknown status %d", status))
			return
		}
		if limit < 0 || n > uint64(limit) {
			c.fail(fmt.Errorf("agent: response of %d bytes, over the %d byte limit", n, limit))
			return
		}
		// Read exact-sized up to 64 KiB to avoid ReadAll's doubling growth
		// on typical source files; above 64 KiB read progressively so an
		// untrusted claim never allocates a large buffer up front.
		payload, err := readPayload(c.out, n)
		if err != nil {
			c.fail(fmt.Errorf("agent: reading payload: %w", err))
			return
		}
		if uint64(len(payload)) != n {
			c.fail(fmt.Errorf("agent: short payload (%d of %d bytes)", len(payload), n))
			return
		}

		c.mu.Lock()
		if c.pending[id] == cl { // not failed in the meantime
			delete(c.pending, id)
			if cl.timer != nil {
				cl.timer.Stop()
			}
			if cl.slot != nil {
				<-cl.slot
				cl.slot = nil
			}
			cl.done <- callResult{status: status, payload: payload}
		}
		c.mu.Unlock()
	}
}

func readPayload(r io.Reader, n uint64) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	const directLimit = 64 << 10
	if n <= directLimit {
		buf := make([]byte, n)
		got, err := io.ReadFull(r, buf)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return buf[:got], nil
		}
		return buf[:got], err
	}
	var buf bytes.Buffer
	buf.Grow(directLimit)
	if _, err := io.CopyN(&buf, r, int64(n)); err != nil && !errors.Is(err, io.EOF) {
		return buf.Bytes(), err
	}
	return buf.Bytes(), nil
}

// send writes a request and registers it. wait is how long the agent may
// take to answer; past it the agent is stopped (the write is covered too: a
// full pipe to an agent that reads nothing must not block us for ever).
func (c *Client) send(kind byte, body []byte, limit int64, wait time.Duration, slot chan struct{}) (uint32, *call, error) {
	c.mu.Lock()
	if c.dead.Load() {
		c.mu.Unlock()
		if slot != nil {
			<-slot
		}
		return 0, nil, c.deadErr()
	}
	id := c.nextID
	c.nextID++
	cl := &call{kind: kind, limit: limit, slot: slot, done: make(chan callResult, 1)}
	cl.timer = time.AfterFunc(wait, func() { c.fail(fmt.Errorf("agent: no answer to request %d within %v", id, wait)) })
	c.pending[id] = cl
	c.mu.Unlock()

	if err := c.write(id, kind, body); err != nil {
		c.fail(fmt.Errorf("agent: sending request: %w", err))
		return 0, nil, c.deadErr()
	}
	return id, cl, nil
}

func (c *Client) write(id uint32, kind byte, body []byte) error {
	var hdr [9]byte
	binary.BigEndian.PutUint32(hdr[0:4], id)
	hdr[4] = kind
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(body)))

	c.wmu.Lock()
	defer c.wmu.Unlock()
	if len(body) <= 4096 {
		var small [9 + 4096]byte
		copy(small[:9], hdr[:])
		copy(small[9:], body)
		_, err := c.in.Write(small[:9+len(body)])
		return err
	}
	if _, err := c.in.Write(hdr[:]); err != nil {
		return err
	}
	_, err := c.in.Write(body)
	return err
}

// Fetch asks the agent for the file at path (an absolute container path)
// and returns its content, at most maxBytes of it. A *FileError means the
// agent could not serve this file but is fine; any other error means the
// agent is broken (and from then on every request gets ErrDead): the
// caller should stop using it.
func (c *Client) Fetch(path string, maxBytes int64) ([]byte, error) {
	if len(path) == 0 || len(path) > proto.MaxPathLen {
		return nil, &FileError{Msg: fmt.Sprintf("bad path length %d", len(path))}
	}
	if maxBytes < 0 || maxBytes > MaxFileBytes {
		return nil, &FileError{Msg: fmt.Sprintf("bad maxBytes %d", maxBytes)}
	}
	_, cl, err := c.send(proto.KindFetch, []byte(path), maxBytes, FetchTimeout, nil)
	if err != nil {
		return nil, err
	}
	res := <-cl.done
	switch {
	case res.err != nil:
		return nil, res.err
	case res.status == proto.StatusErr:
		return nil, &FileError{Msg: string(res.payload)}
	}
	return res.payload, nil
}

// RunRequest is a command to run in the container.
type RunRequest struct {
	Argv    []string      // the command and its arguments; no shell is involved
	Dir     string        // the working directory, an absolute path in the container
	CopyOf  string        // "", or the absolute path of the file Stdin is a new text of (see scratch.go)
	Stdin   []byte        // what the command reads on its standard input
	Timeout time.Duration // how long it may run, at most 10 minutes
}

// RunResult is a command that ran. A command that exited with an error is a
// result, not an error: that is for the caller to judge.
type RunResult struct {
	Exit     int // the exit code, or 128 plus the signal that ended it
	Stdout   []byte
	Stderr   []byte // the start of it
	TimedOut bool   // it was stopped for running over its time; Exit is then -1
}

// Run runs a command in the container and waits for it. A *CommandError means
// the command could not be run or was cancelled but the agent is fine; any
// other error means the agent is broken (see Fetch). When ctx ends first, Run
// returns at once with its error, and the command is stopped.
func (c *Client) Run(ctx context.Context, r RunRequest) (RunResult, error) {
	switch {
	case len(r.Argv) == 0 || r.Argv[0] == "":
		return RunResult{}, &CommandError{Msg: "no command to run"}
	case r.Timeout < MinRunTimeout || r.Timeout > MaxRunTimeout:
		return RunResult{}, &CommandError{Msg: fmt.Sprintf("a time limit of %v (from %v up to %v is allowed)", r.Timeout, MinRunTimeout, MaxRunTimeout)}
	case int64(len(r.Stdin)) > MaxFileBytes:
		return RunResult{}, &CommandError{Msg: fmt.Sprintf("%d bytes of input, over the %d byte limit", len(r.Stdin), MaxFileBytes)}
	}
	switch {
	case r.CopyOf != "" && r.CopyOf[0] != '/':
		return RunResult{}, &CommandError{Msg: fmt.Sprintf("the file %q is not an absolute path", r.CopyOf)}
	case r.CopyOf != "" && !proto.AnyArgHasFile(r.Argv[1:]):
		return RunResult{}, &CommandError{Msg: "a run on a copy of a file needs " + proto.FilePlaceholder + " in an argument"}
	}
	body := proto.EncodeRun(proto.RunSpec{Timeout: r.Timeout, Dir: r.Dir, CopyOf: r.CopyOf, Argv: r.Argv, Stdin: r.Stdin})
	if int64(len(body)) > proto.MaxBody {
		// The agent would drop the connection over this; refuse it here.
		return RunResult{}, &CommandError{Msg: fmt.Sprintf("a request of %d bytes, over the %d byte limit", len(body), proto.MaxBody)}
	}
	var slot chan struct{}
	if c.runSlots != nil {
		select {
		case c.runSlots <- struct{}{}:
			slot = c.runSlots
		case <-ctx.Done():
			return RunResult{}, ctx.Err()
		}
	}
	id, cl, err := c.send(proto.KindRun, body, proto.MaxRunResult, r.Timeout+RunGrace, slot)
	if err != nil {
		return RunResult{}, err
	}
	select {
	case res := <-cl.done:
		return c.runResult(res)
	case <-ctx.Done():
		// Stop the command asynchronously so Run returns at once even if the
		// pipe is full; shorten the watchdog timer to RunGrace, and keep the
		// runSlot held until the agent actually answers (or dies).
		cancelBody := binary.BigEndian.AppendUint32(nil, id)
		c.mu.Lock()
		cancelID := c.nextID
		c.nextID++
		if c.pending[id] == cl && cl.timer != nil {
			cl.timer.Reset(RunGrace)
		}
		c.mu.Unlock()
		go func() { _ = c.write(cancelID, proto.KindCancel, cancelBody) }()
		return RunResult{}, ctx.Err()
	}
}

func (c *Client) runResult(res callResult) (RunResult, error) {
	switch {
	case res.err != nil:
		return RunResult{}, res.err
	case res.status == proto.StatusErr:
		return RunResult{}, &CommandError{Msg: string(res.payload)}
	}
	exit, stdout, stderr, err := proto.DecodeRunResult(res.payload)
	if err != nil {
		c.fail(fmt.Errorf("agent: %w", err))
		return RunResult{}, c.deadErr()
	}
	return RunResult{Exit: exit, Stdout: stdout, Stderr: stderr, TimedOut: res.status == proto.StatusTimeout}, nil
}

// Close stops the agent: closing its stdin is the whole shutdown protocol
// (the agent stops its commands and exits), and a process that doesn't exit
// within CloseGrace is killed. Safe to call more than once and from several
// goroutines; always reaps the process.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.markDead(errors.New("closed"))

		_ = c.in.Close()
		// Wait for readLoop to finish reading stdout before calling proc.Wait()
		// (os/exec requires all StdoutPipe reads to complete before Wait).
		select {
		case <-c.readDone:
		case <-time.After(CloseGrace):
			_ = c.proc.Kill()
			select {
			case <-c.readDone:
			case <-time.After(CloseGrace):
			}
		}
		_ = c.proc.Wait()
	})
}
