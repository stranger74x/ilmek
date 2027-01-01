// Package shim implements the behavior ilmek exhibits when it is
// invoked via one of its symlinked names (e.g. "clangd", "gopls",
// "yaml-language-server"): read the editor's initial LSP `initialize`
// message to find the project, resolve routing, exec the real language
// server inside the target container via `<engine> exec`, and proxy
// Content-Length-framed JSON-RPC stdio in both directions while rewriting
// file:// URIs (and, once per session, nulling the initialize request's
// processId and translating rootPath - see rewrite.Body) so the host editor
// never notices it isn't talking to a locally installed language server.
//
// Shims are for language servers only: any invocation whose stdin is a
// terminal or does not start with an LSP Content-Length header is refused
// before anything is started. Formatters run through `ilmek format-lsp`.
package shim

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stranger74x/ilmek/internal/broker"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/framing"
	"github.com/stranger74x/ilmek/internal/hostpath"
	"github.com/stranger74x/ilmek/internal/matcache"
	"github.com/stranger74x/ilmek/internal/naming"
	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/project"
	"github.com/stranger74x/ilmek/internal/rewrite"
	"github.com/stranger74x/ilmek/internal/trace"
)

// contentLengthPrefix and contentTypePrefix are the valid LSP header names
// a message may start with (case-insensitively, per the LSP base protocol
// spec), and what we peek stdin for to tell an LSP session apart from a plain
// CLI invocation without consuming/losing any bytes either way - see proxyExec.
const (
	contentLengthPrefix = "content-length:"
	contentTypePrefix   = "content-type:"
)

// shutdownGrace is how long we give the podman-exec'd LSP process to exit
// on its own after we have nothing left to send it (editor's stdin closed,
// or we were asked to shut down) before escalating (SIGTERM, then
// SIGKILL). LSP servers are only *supposed* to exit on the shutdown/exit
// request pair or on a closed stdin, but neither is guaranteed by every
// implementation, so this bounds how long a misbehaving or wedged server
// can keep the shim (and, unkilled, the exec session inside the
// container) alive.
//
// Declared as a var, not a const, purely so tests can shrink it - the
// production default is 5s.
var shutdownGrace = 5 * time.Second

// killGrace is the wait between SIGTERM and the final SIGKILL when
// escalating against the local process group (see escalate). Also a var
// for the same test-speed reason; production default is 2s.
var killGrace = 2 * time.Second

// Target is where a program runs and how paths map between the editor's
// side and the container's: the answer to "which project, which container"
// for one program name. Resolve builds it; the shim and the formatter server
// both start from it.
type Target struct {
	Engine      container.Engine
	Container   string // the container's real name (not the "universal" keyword)
	Binary      string // canonical binary name from config (for exec inside the Linux container)
	ProjectRoot string // the project's directory on the host, absolute
	Mapper      pathmap.Mapper
}

// lookupRoute finds binaryName in routes. Exact match always wins; on Windows
// (where editors may invoke a shim with different casing, e.g. GOPLS.EXE), a
// case-insensitive fallback returns the canonical route key so the Linux
// container receives the exact binary name configured in definitions.toml.
func lookupRoute(routes map[string]config.Route, binaryName string, f hostpath.Flavor) (string, config.Route, bool) {
	if r, ok := routes[binaryName]; ok {
		return binaryName, r, true
	}
	if !f.IsWindows() {
		return "", config.Route{}, false
	}
	for name, r := range routes {
		if strings.EqualFold(name, binaryName) {
			return name, r, true
		}
	}
	return "", config.Route{}, false
}

// Resolve finds the route for binaryName in the project at projectRoot (see
// package project for how that is found). It does not look at whether the
// container runs: what to do about that depends on the caller.
func Resolve(binaryName, projectRoot string) (Target, error) {
	projectRoot, err := filepath.Abs(projectRoot)
	if err != nil {
		return Target{}, fmt.Errorf("resolving project root %q: %w", projectRoot, err)
	}

	root, err := config.LoadRoot()
	if err != nil {
		return Target{}, fmt.Errorf("loading config: %w", err)
	}

	routes, err := config.Resolve(projectRoot)
	if err != nil {
		return Target{}, fmt.Errorf("loading routing: %w", err)
	}
	canonicalName, route, ok := lookupRoute(routes, binaryName, hostpath.Native())
	if !ok {
		return Target{}, fmt.Errorf(
			"no route defined for %q (checked %s and universal definitions.toml)",
			binaryName, filepath.Join(projectRoot, config.ProjectConfigFile))
	}

	containerName := route.Container
	if containerName == config.UniversalKeyword {
		containerName, err = naming.UniversalContainer(projectRoot)
		if err != nil {
			return Target{}, fmt.Errorf("computing universal container name: %w", err)
		}
	} else {
		containerName, err = route.ResolveContainer(projectRoot)
		if err != nil {
			return Target{}, err
		}
	}
	return Target{
		Engine:      container.New(root.OCIEngine),
		Container:   containerName,
		Binary:      canonicalName,
		ProjectRoot: projectRoot,
		Mapper:      pathmap.New(projectRoot, route.ResolveMount(projectRoot), matcache.Root(containerName)),
	}, nil
}

// Run executes shim mode for binaryName (the LSP command the editor thinks
// it is launching), forwarding extraArgs to the real in-container binary.
// It returns the process exit code to use, and an error only for setup
// failures that never got as far as spawning the LSP (routing/config
// problems) - those are reported distinctly so main can print something
// actionable instead of just "exit status 1".
//
// Shims are for language servers only. The project comes from what the editor
// says in its first message, `initialize`: Run reads that message before it
// starts the server, and hands it to the server afterwards as if nothing had
// happened. A start that is not an LSP session (a person at a terminal, a
// tool that checks `gopls version`) is refused with a message.
func Run(binaryName string, extraArgs []string) (int, error) {
	trace.SetName(binaryName)
	stdin := bufio.NewReaderSize(os.Stdin, 64<<10)

	if stdinIsCharDevice() || !startsLikeLSP(stdin) {
		if strings.HasPrefix(strings.ToLower(binaryName), config.SelfName+"-") {
			return 1, fmt.Errorf("it looks like this binary was invoked as %q instead of %q; "+
				"rename the downloaded binary to %q (or %q on Windows) before running CLI commands",
				binaryName, config.SelfName, config.SelfName, config.SelfName+".exe")
		}
		return 1, fmt.Errorf("this is not a language server session: %s here is a shim for the language "+
			"server, and its input did not start with an LSP message (a terminal, or something else). "+
			"Command-line tools are not run through shims; to run the tool by hand, run it in its "+
			"container, for example `podman exec -it CONTAINER %s`", binaryName, binaryName)
	}
	first, err := framing.ReadMessage(stdin)
	if err != nil {
		return 1, fmt.Errorf("reading the editor's first message: %w", err)
	}
	folders, err := project.FromInitialize(first)
	if err != nil {
		return 1, err
	}
	found, err := project.Find(folders)
	if err != nil {
		return 1, err
	}
	trace.Logf("project %s (%s)", found.Root, found.Why)

	t, err := Resolve(binaryName, found.Root)
	if err != nil {
		return 1, err
	}

	cache := matcache.NewWithBroker(t.Engine.Bin, t.Engine.BrokerSocket, t.Container)
	mapper := t.Mapper
	mapper.Materialize = cache.EnsureLocal
	if t.Engine.UsingBroker() {
		trace.Logf("container %s (broker %s), project %s mounted at %s, cache %s", t.Container, t.Engine.BrokerSocket, t.ProjectRoot, mapper.C, mapper.R)
	} else {
		trace.Logf("container %s (%s), project %s mounted at %s, cache %s", t.Container, t.Engine.Bin, t.ProjectRoot, mapper.C, mapper.R)
	}

	return proxyExecWithFirst(first, stdin, t.Engine, t.Container, t.Binary, extraArgs, mapper, cache)
}

// stdinIsCharDevice reports whether stdin is a terminal (or /dev/null).
// An editor talks LSP over a pipe or a socket - never a terminal. A terminal
// means a person ran the shim by hand, and peeking there would wait for them
// to type something before anything happens.
func stdinIsCharDevice() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// rewriteArg translates a into its container-side equivalent for two
// shapes the arguments of a language server actually take (clangd's
// --compile-commands-dir=/path, say): a bare path (the whole
// argument is the path, e.g. a positional filename or a value in its own
// argv slot like ["--stdin-filepath", "/home/user/proj/x.js"]), or a
// path embedded after an "=" in a single flag=value argument (e.g.
// "--compile-commands-dir=/home/user/proj/build") - a syntax some tools
// use instead of a separate argv element. The bare-path form is tried
// first so an unusual filename that itself contains "=" still gets
// rewritten as a whole rather than being incorrectly split.
func rewriteArg(a string, m pathmap.Mapper) string {
	if rewritten := m.ToContainer(a); rewritten != a {
		return rewritten
	}
	if key, value, ok := strings.Cut(a, "="); ok {
		return key + "=" + m.ToContainer(value)
	}
	return a
}

// proxyExec runs `<engine> exec -i <container> <binaryName> args...` for an
// LSP session and proxies the editor's side (stdin, which may already hold
// bytes read from os.Stdin: see Run) and its own stdout through the rewrite
// pumps until the process exits. The arguments are translated too (see
// rewriteArg), since a language server can take a path as a flag value.
//
// Ending a session, in order of escalation (see session):
//
//  1. Normal: the editor sends shutdown+exit, the server exits, its stdout
//     closes, the pumps finish, Wait reaps it.
//  2. The editor goes away without that (stdin EOF): the server *should*
//     exit once its stdin closes, but nothing guarantees it, so the grace
//     timer starts.
//  3. The server exits (or crashes) by itself: its stdout closes, which ends
//     the session at once - nothing waits for the editor, whose pipe stays
//     open and cannot be interrupted. The same timer covers a server that
//     closed its output but is not really gone. Without this the shim would
//     sit there, and the editor would not learn the server had died.
//  4. The shim is sent SIGINT/SIGTERM: the same timer is armed at once.
//  5. Escalation: SIGTERM the local process group, then SIGKILL. That
//     kills the local `podman exec` client; whether the remote process
//     dies with it depends on the engine, and there is no engine-agnostic,
//     name-based way to reach in without risking an unrelated process (see
//     docs/shutdown.md), so the documented recourse is `ilmek down`.
func proxyExec(stdin *bufio.Reader, engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper, cache *matcache.Cache) (int, error) {
	return proxyExecWithFirst(nil, stdin, engine, containerName, binaryName, extraArgs, mapper, cache)
}

func proxyExecWithFirst(first []byte, stdin *bufio.Reader, engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper, cache *matcache.Cache) (int, error) {
	if engine.BrokerSocket != "" {
		return proxyExecViaBroker(first, stdin, engine, containerName, binaryName, extraArgs, mapper, cache)
	}
	args := []string{"exec", "-i", "-w", mapper.C, containerName, binaryName} // -w: start at the project root inside the container
	for _, a := range extraArgs {
		args = append(args, rewriteArg(a, mapper))
	}
	trace.Logf("running %s %s", engine.Bin, strings.Join(args, " "))
	cmd := exec.Command(engine.Bin, args...) //nolint:gosec // G204: running the user's own engine, to start their language server in their container
	prepareCmd(cmd)                          // Unix: own process group so one signal reaches the subtree
	cmd.Stderr = os.Stderr                   // server logs pass through untouched

	// stdin goes through a pipe the pump feeds, not through cmd.Stdin: with a
	// reader that is not an *os.File, cmd.Wait would wait for os/exec's own
	// copy goroutine, which stays blocked in Read for as long as the editor's
	// pipe is open.
	toTool, err := cmd.StdinPipe()
	if err != nil {
		return 1, err
	}
	fromTool, err := cmd.StdoutPipe()
	if err != nil {
		return 1, err
	}
	if err := cmd.Start(); err != nil {
		// Distinguish a missing engine binary from other exec failures.
		pidCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, pidErr := engine.PIDContext(pidCtx, containerName)
		cancel()
		if errors.Is(pidErr, container.ErrEngineMissing) {
			return 1, pidErr
		}
		return 1, fmt.Errorf("starting %s exec: %w", engine.Bin, err)
	}
	defer attachChild(cmd.Process)()

	// LSP sessions that fetch out-of-project files get the in-container
	// agent. It starts with the first such fetch, not with the session: many
	// sessions never need it, and the server's own exec is not competed with
	// for the engine. It is stopped when the session ends.
	if cache != nil {
		cache.AgentOnDemand()
		defer cache.Close()
	}
	s := newSession(
		binaryName,
		func() { terminateChild(cmd.Process) },
		func() { killChild(cmd.Process) },
		shutdownGrace,
		toTool,
	)
	ignoreBrokenPipe()
	var gotServerMsg atomic.Bool
	pumpLSP(s, first, stdin, toTool, fromTool, mapper, &gotServerMsg)
	// Wait first, then finish: a pump can end while the server is still
	// alive (the editor's pipe broke), and the countdown it armed is what
	// bounds this Wait. finish then marks exited and waits for any escalation.
	waitErr := cmd.Wait()
	s.finish()
	if waitErr != nil && !gotServerMsg.Load() {
		// Avoid paying an upfront `inspect` on every healthy LSP startup; only
		// check container state if exec exited non-zero before delivering a
		// single LSP message.
		pidCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, pidErr := engine.PIDContext(pidCtx, containerName)
		cancel()
		switch {
		case errors.Is(pidErr, container.ErrEngineMissing):
			return 1, pidErr
		case pidErr != nil:
			return 1, fmt.Errorf(
				"container %q for %q is not running - is it started? "+
					"(`ilmek up` for the universal environment, or check your "+
					"project's own compose.yaml)", containerName, binaryName)
		}
	}
	return tracedExit(binaryName, engine.Bin, waitErr)
}

func proxyExecViaBroker(first []byte, stdin *bufio.Reader, engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper, cache *matcache.Cache) (int, error) {
	argv := make([]string, 0, 1+len(extraArgs))
	argv = append(argv, binaryName)
	for _, a := range extraArgs {
		argv = append(argv, rewriteArg(a, mapper))
	}
	trace.Logf("running via broker %s: exec -i -w %s -- %s %s", engine.BrokerSocket, mapper.C, containerName, strings.Join(argv, " "))

	startCtx, cancelStart := context.WithTimeout(context.Background(), 10*time.Second)
	stream, err := broker.Client{SocketPath: engine.BrokerSocket}.StartExec(startCtx, containerName, mapper.C, argv)
	cancelStart()
	if err != nil {
		if errors.Is(err, broker.ErrEngineMissing) {
			return 1, fmt.Errorf("%w: %w", container.ErrEngineMissing, err)
		}
		return 1, fmt.Errorf("starting broker exec: %w", err)
	}

	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(os.Stderr, stream.Stderr)
	}()

	if cache != nil {
		cache.AgentOnDemand()
		defer cache.Close()
	}
	s := newSession(
		binaryName,
		func() { _ = stream.Terminate() },
		func() { _ = stream.Kill(); _ = stream.Close() },
		shutdownGrace,
		stream.Stdin,
	)
	ignoreBrokenPipe()
	var gotServerMsg atomic.Bool
	pumpLSP(s, first, stdin, stream.Stdin, stream.Stdout, mapper, &gotServerMsg)
	// Drain any trailing stdout after pumpLSP returns (e.g. if os.Stdout broke
	// before the server exited) so ExecStream.readLoop can reach frameExit
	// instead of blocking on the unbuffered pipe.
	go func() { _, _ = io.Copy(io.Discard, stream.Stdout) }()

	code, waitErr := stream.Wait()
	<-stderrDone
	s.finish()

	if (waitErr != nil || code != 0) && !gotServerMsg.Load() {
		pidCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, pidErr := engine.PIDContext(pidCtx, containerName)
		cancel()
		switch {
		case errors.Is(pidErr, container.ErrEngineMissing):
			return 1, pidErr
		case pidErr != nil:
			return 1, fmt.Errorf(
				"container %q for %q is not running - is it started? "+
					"(`ilmek up` for the universal environment, or check your "+
					"project's own compose.yaml)", containerName, binaryName)
		}
	}
	trace.Logf("%s exited with code %d", binaryName, code)
	if waitErr != nil {
		return 1, fmt.Errorf("waiting for broker exec: %w", waitErr)
	}
	return code, nil
}

// startsLikeLSP peeks (without consuming) at the first bytes of r: an LSP
// client starts with a Content-Length or Content-Type header, anything else
// is not an LSP session.
func startsLikeLSP(r *bufio.Reader) bool {
	peeked, _ := r.Peek(len(contentLengthPrefix))
	lower := strings.ToLower(string(peeked))
	return strings.HasPrefix(lower, contentLengthPrefix) || strings.HasPrefix(lower, contentTypePrefix)
}

// pumpLSP forwards messages both ways, rewriting paths, until the server's
// output ends: the server exited, crashed, or was stopped. When the editor's
// side ends first, the tool's stdin is closed and the session's grace timer
// starts, and the server's output ends when it exits (or is killed).
func pumpLSP(s *session, first []byte, in *bufio.Reader, toTool io.WriteCloser, fromTool io.Reader, mapper pathmap.Mapper, gotServerMsg *atomic.Bool) {
	toCtr := rewrite.NewRewriter(mapper)
	toHost := rewrite.NewRewriter(mapper)
	go func() { // editor -> server: host paths become container paths
		defer s.closeToolStdin()
		defer s.arm()
		defer trace.Logf("the editor's side ended")
		if len(first) > 0 {
			rewritten := toCtr.Body(first, rewrite.ToContainer)
			if err := framing.WriteMessage(toTool, rewritten); err != nil {
				if !errors.Is(err, os.ErrClosed) {
					fmt.Fprintf(os.Stderr, "ilmek: editor->lsp: %v\n", err)
				}
				return
			}
		}
		framing.Pump(in, toTool,
			func(body []byte) []byte { return toCtr.Body(body, rewrite.ToContainer) },
			func(err error) {
				if !errors.Is(err, os.ErrClosed) { // our own close on a signal, not a fault
					fmt.Fprintf(os.Stderr, "ilmek: editor->lsp: %v\n", err)
				}
			})
	}()
	// server -> editor: container paths become host paths. Its end is the
	// end of the session, so it runs here and nothing waits for the other
	// direction: that one may be blocked reading the editor's stdin, which
	// nothing can interrupt (closing it does not free a Read on the plain
	// pipe an editor hands a child) and which stays open as long as the
	// editor does.
	defer s.arm()            // server gone or editor unreachable: start the countdown
	defer s.closeToolStdin() // let a still-alive server see stdin EOF immediately instead of waiting shutdownGrace
	defer trace.Logf("the server's output ended")
	framing.Pump(fromTool, os.Stdout,
		func(body []byte) []byte {
			if gotServerMsg != nil {
				gotServerMsg.Store(true)
			}
			return toHost.Body(body, rewrite.ToHost)
		},
		func(err error) {
			fmt.Fprintf(os.Stderr, "ilmek: lsp->editor: %v\n", err)
		})
}

// tracedExit is exitStatus plus a line in the trace, which is how a session's
// end shows up there: the code is the server's own (137: it was killed).
func tracedExit(binaryName, engineBin string, waitErr error) (int, error) {
	code, err := exitStatus(engineBin, waitErr)
	trace.Logf("%s exited with code %d", binaryName, code)
	return code, err
}

// exitStatus turns what cmd.Wait returned into the shim's own exit code.
func exitStatus(engineBin string, waitErr error) (int, error) {
	if waitErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil // as a shell reports it: 137 for SIGKILL
		}
		return exitErr.ExitCode(), nil
	}
	return 1, fmt.Errorf("waiting for %s exec: %w", engineBin, waitErr)
}

// session watches one running process and forcibly ends it when it has to:
// SIGTERM to its process group, then SIGKILL after killGrace. It stops
// watching when finish is called.
//
// Ending is triggered by arm - called when the editor's side goes away, when
// the server's output ends, or when a SIGINT, SIGTERM or SIGHUP (what the
// terminal of the editor sends when its window closes) is sent to the shim
// itself - and happens grace later, unless the process has left by then. (A
// signal also closes our stdin: it frees a Read where Go can, which is not
// the case for the plain pipe of an editor.)
type session struct {
	name      string // the tool's name, for messages
	terminate func()
	kill      func()
	grace     time.Duration
	toTool    io.Closer

	mu            sync.Mutex // guards exited against escalate() signaling after finish()
	exited        bool
	closeToolOnce sync.Once
	armed         chan struct{}
	armOnce       sync.Once
	done          chan struct{}
	sigCh         chan os.Signal
	wg            sync.WaitGroup // the watching goroutines
}

func newSession(name string, terminate, kill func(), grace time.Duration, toTool io.Closer) *session {
	s := &session{
		name: name, terminate: terminate, kill: kill, grace: grace, toTool: toTool,
		armed: make(chan struct{}),
		done:  make(chan struct{}),
		sigCh: make(chan os.Signal, 1),
	}
	signal.Notify(s.sigCh, shutdownSignals()...)
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		select {
		case <-s.sigCh:
			s.closeToolStdin()
			_ = os.Stdin.Close()
			s.arm()
		case <-s.done:
		}
	}()
	go func() {
		defer s.wg.Done()
		select {
		case <-s.armed:
		case <-s.done:
			return
		}
		timer := time.NewTimer(s.grace)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.done:
			return
		}
		s.escalate()
	}()
	return s
}

func (s *session) closeToolStdin() {
	if s.toTool != nil {
		s.closeToolOnce.Do(func() { _ = s.toTool.Close() })
	}
}

// arm starts the countdown to ending the process.
func (s *session) arm() { s.armOnce.Do(func() { close(s.armed) }) }

// finish says the process is done (or done for): the watching stops, and
// finish returns once any escalation in progress has completed.
func (s *session) finish() {
	s.mu.Lock()
	s.exited = true
	s.mu.Unlock()
	close(s.done)
	signal.Stop(s.sigCh)
	s.wg.Wait()
}

func (s *session) escalate() {
	s.mu.Lock()
	if s.exited {
		s.mu.Unlock()
		return
	}
	fmt.Fprintf(os.Stderr, "ilmek: %s did not exit within grace period, terminating\n", s.name)
	if s.terminate != nil {
		s.terminate()
	}
	s.mu.Unlock()

	timer := time.NewTimer(killGrace)
	defer timer.Stop()
	select {
	case <-s.done:
		return
	case <-timer.C:
	}
	s.mu.Lock()
	if !s.exited && s.kill != nil {
		s.kill()
	}
	s.mu.Unlock()
}
