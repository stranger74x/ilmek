// Package shim implements the behavior lsp-adapter exhibits when it is
// invoked via one of its symlinked names (e.g. "clangd", "gopls",
// "yaml-language-server"): resolve routing, exec the real binary inside the
// target container via `podman exec`, and proxy stdio.
//
// Two invocation shapes share this one entry point, distinguished
// automatically (not by config - see proxyExec) by the shape of the first
// bytes the editor sends:
//
//   - LSP: the editor speaks Content-Length-framed JSON-RPC. Stdio is
//     proxied through framing.Pump in both directions, rewriting file://
//     URIs (and, once per session, nulling the initialize request's
//     processId - see rewrite.Body) so the host editor never notices it
//     isn't talking to a locally installed language server.
//   - CLI: anything else (a terminal always is) - e.g. a formatter invoked via an editor's
//     external-formatter integration, which pipes the buffer through
//     stdin/stdout with no framing at all. Stdio is passed through
//     completely untouched; only the command's own arguments get path
//     translation (see proxyExec), since some such tools take a file path as
//     a flag value.
package shim

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"lsp-adapter/internal/trace"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"lsp-adapter/internal/config"
	"lsp-adapter/internal/container"
	"lsp-adapter/internal/framing"
	"lsp-adapter/internal/matcache"
	"lsp-adapter/internal/naming"
	"lsp-adapter/internal/pathmap"
	"lsp-adapter/internal/project"
	"lsp-adapter/internal/rewrite"
)

// contentLengthPrefix is what every LSP message body's framing starts
// with (case-insensitively, per the header spec), and what we peek stdin
// for to tell an LSP session apart from a plain CLI invocation without
// consuming/losing any bytes either way - see proxyExec.
const contentLengthPrefix = "content-length:"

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
	ProjectRoot string // the project's directory on the host, absolute
	Mapper      pathmap.Mapper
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
	route, ok := routes[binaryName]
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
	}
	return Target{
		Engine:      container.New(root.OCIEngine),
		Container:   containerName,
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
// For an LSP session the project comes from what the editor says in its
// first message, `initialize`: Run reads that message before it starts the
// server, and hands it to the server afterwards as if nothing had happened.
// A tool that is not an LSP server has no such message, and needs the
// project root variable (see package project).
func Run(binaryName string, extraArgs []string) (int, error) {
	trace.SetName(binaryName)
	stdin := bufio.NewReader(os.Stdin)

	var folders []string
	if !stdinIsCharDevice() && startsLikeLSP(stdin) {
		first, err := framing.ReadMessage(stdin)
		if err != nil {
			return 1, fmt.Errorf("reading the editor's first message: %w", err)
		}
		var framed bytes.Buffer
		_ = framing.WriteMessage(&framed, first)
		stdin = bufio.NewReader(io.MultiReader(&framed, stdin)) // the server still gets it
		if folders, err = project.FromInitialize(first); err != nil {
			// Without a usable first message the variable may still say.
			if os.Getenv(project.RootEnv) == "" {
				return 1, err
			}
			trace.Logf("%v; going by %s", err, project.RootEnv)
		}
	}
	found, err := project.Find(folders, os.Getenv(project.RootEnv))
	if err != nil {
		return 1, err
	}
	trace.Logf("project %s (%s)", found.Root, found.Why)

	t, err := Resolve(binaryName, found.Root)
	if err != nil {
		return 1, err
	}
	if !t.Engine.IsRunning(t.Container) {
		return 1, fmt.Errorf(
			"container %q for %q is not running - is it started? "+
				"(`lsp-adapter up` for the universal environment, or check your "+
				"project's own compose.yaml)", t.Container, binaryName)
	}

	cache := matcache.New(t.Engine.Bin, t.Container)
	mapper := t.Mapper
	mapper.Materialize = cache.EnsureLocal
	trace.Logf("container %s (%s), project %s mounted at %s, cache %s", t.Container, t.Engine.Bin, t.ProjectRoot, mapper.C, mapper.R)

	return proxyExecFrom(stdin, t.Engine, t.Container, binaryName, extraArgs, mapper, cache)
}

// stdinIsCharDevice reports whether stdin is a terminal (or /dev/null).
// An editor talks LSP, or pipes a buffer to a formatter, over a pipe or a
// socket - never a terminal. A terminal means a person ran the tool by
// hand, and peeking there would wait for them to type something before
// anything starts, which hangs a command like `shellcheck file.sh` that
// never reads its stdin at all. It is CLI mode right away; a single Ctrl-D
// then also reaches the tool instead of being swallowed by the peek.
func stdinIsCharDevice() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// rewriteArg translates a into its container-side equivalent for two
// shapes CLI tool arguments actually take: a bare path (the whole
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

// proxyExec runs `<engine> exec -i <container> <binaryName> args...` and
// proxies stdio until the process exits: through the rewrite pumps for an
// LSP session, untouched for a CLI tool. Only the arguments are translated
// in both cases (see rewriteArg), since CLI tools sometimes take a path as
// a flag value; for an LSP server this is a no-op.
//
// Ending a session, in order of escalation (see session):
//
//  1. Normal: the editor sends shutdown+exit, the server exits, its stdout
//     closes, the pumps finish, Wait reaps it.
//  2. The editor goes away without that (stdin EOF): the server *should*
//     exit once its stdin closes, but nothing guarantees it, so the grace
//     timer starts. A CLI tool is exempt: stdin closing is how it learns
//     it has all its input, not a sign anything died.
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
//     the README), so the documented recourse is `lsp-adapter down`.
func proxyExec(engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper, cache *matcache.Cache) (int, error) {
	return proxyExecFrom(bufio.NewReader(os.Stdin), engine, containerName, binaryName, extraArgs, mapper, cache)
}

// proxyExecFrom is proxyExec reading the editor's side from stdin, which may
// already hold bytes that were read from os.Stdin (see Run).
func proxyExecFrom(stdin *bufio.Reader, engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper, cache *matcache.Cache) (int, error) {
	args := []string{"exec", "-i", "-w", mapper.C, containerName, binaryName} // -w: start at the project root inside the container
	for _, a := range extraArgs {
		args = append(args, rewriteArg(a, mapper))
	}
	trace.Logf("running %s %s", engine.Bin, strings.Join(args, " "))
	cmd := exec.Command(engine.Bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so one signal reaches the whole subtree
	cmd.Stderr = os.Stderr                                // server logs and tool diagnostics pass through untouched

	isLSP := !stdinIsCharDevice() && startsLikeLSP(stdin)

	// stdin goes through a pipe we feed ourselves, not through cmd.Stdin:
	// with a reader that is not an *os.File, cmd.Wait waits for os/exec's
	// own copy goroutine, which on a terminal stays blocked in Read until
	// someone types - so a tool that finished long ago would not return.
	toTool, err := cmd.StdinPipe()
	if err != nil {
		return 1, err
	}
	var fromTool io.Reader
	if isLSP {
		if fromTool, err = cmd.StdoutPipe(); err != nil {
			return 1, err
		}
	} else {
		cmd.Stdout = os.Stdout
	}
	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("starting %s exec: %w", engine.Bin, err)
	}

	if !isLSP {
		s := newSession(binaryName, cmd.Process.Pid, 0)
		go func() {
			_, _ = io.Copy(toTool, stdin)
			_ = toTool.Close()
		}()
		err := cmd.Wait()
		s.finish()
		return tracedExit(binaryName, engine.Bin, err)
	}

	// LSP sessions fetch out-of-project files all the time, so they get the
	// in-container agent (started after the server's own exec so it does not
	// compete with it for the engine, and stopped when the session ends).
	if cache != nil {
		cache.StartAgent()
		defer cache.Close()
	}
	s := newSession(binaryName, cmd.Process.Pid, shutdownGrace)
	// An editor that is gone must show up as a failed write to it, not kill
	// us on the spot (the default for a broken pipe on stdout) before the
	// cleanup below. Notify, not Ignore: a child would inherit "ignored".
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	pumpLSP(s, stdin, toTool, fromTool, mapper)
	// Wait first, then finish: a pump can end while the server is still
	// alive (the editor's pipe broke), and the countdown it armed is what
	// bounds this Wait. finish then waits for an escalation still running.
	waitErr := cmd.Wait()
	s.finish()
	return tracedExit(binaryName, engine.Bin, waitErr)
}

// startsLikeLSP peeks (without consuming) at the first bytes of r: an LSP
// client starts with a Content-Length header, anything else is a plain CLI
// invocation (a formatter getting a buffer on stdin, say).
func startsLikeLSP(r *bufio.Reader) bool {
	peeked, _ := r.Peek(len(contentLengthPrefix))
	return strings.HasPrefix(strings.ToLower(string(peeked)), contentLengthPrefix)
}

// pumpLSP forwards messages both ways, rewriting paths, until the server's
// output ends: the server exited, crashed, or was stopped. When the editor's
// side ends first, the tool's stdin is closed and the session's grace timer
// starts, and the server's output ends when it exits (or is killed).
func pumpLSP(s *session, in *bufio.Reader, toTool io.WriteCloser, fromTool io.Reader, mapper pathmap.Mapper) {
	go func() { // editor -> server: host paths become container paths
		defer toTool.Close()
		defer s.arm()
		defer trace.Logf("the editor's side ended")
		framing.Pump(in, toTool,
			func(body []byte) []byte { return rewrite.Body(body, mapper, rewrite.ToContainer) },
			func(err error) {
				if !errors.Is(err, os.ErrClosed) { // our own close on a signal, not a fault
					fmt.Fprintf(os.Stderr, "lsp-adapter: editor->lsp: %v\n", err)
				}
			})
	}()
	// server -> editor: container paths become host paths. Its end is the
	// end of the session, so it runs here and nothing waits for the other
	// direction: that one may be blocked reading the editor's stdin, which
	// nothing can interrupt (closing it does not free a Read on the plain
	// pipe an editor hands a child) and which stays open as long as the
	// editor does.
	defer s.arm() // server gone or editor unreachable: start the countdown
	defer trace.Logf("the server's output ended")
	framing.Pump(bufio.NewReader(fromTool), os.Stdout,
		func(body []byte) []byte { return rewrite.Body(body, mapper, rewrite.ToHost) },
		func(err error) {
			if !errors.Is(err, io.EOF) {
				fmt.Fprintf(os.Stderr, "lsp-adapter: lsp->editor: %v\n", err)
			}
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
		return exitErr.ExitCode(), nil
	}
	return 1, fmt.Errorf("waiting for %s exec: %w", engineBin, waitErr)
}

// session watches one running process and forcibly ends it when it has to:
// SIGTERM to its process group, then SIGKILL after killGrace. It stops
// watching when finish is called.
//
// Ending is triggered by arm - called when the editor's side goes away, when
// the server's output ends, or when a SIGINT/SIGTERM is sent to the shim
// itself - and happens grace later, unless the process has left by then. (A
// signal also closes our stdin: it frees a Read where Go can, which is not
// the case for the plain pipe of an editor.)
type session struct {
	name  string // the tool's name, for messages
	pgid  int
	grace time.Duration

	armed   chan struct{}
	armOnce sync.Once
	done    chan struct{}
	sigCh   chan os.Signal
	wg      sync.WaitGroup // the watching goroutines
}

func newSession(name string, pid int, grace time.Duration) *session {
	s := &session{
		name: name, pgid: pid, grace: grace,
		armed: make(chan struct{}),
		done:  make(chan struct{}),
		sigCh: make(chan os.Signal, 1),
	}
	signal.Notify(s.sigCh, syscall.SIGINT, syscall.SIGTERM)
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		select {
		case <-s.sigCh:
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
		select {
		case <-time.After(s.grace):
		case <-s.done:
			return
		}
		s.escalate()
	}()
	return s
}

// arm starts the countdown to ending the process.
func (s *session) arm() { s.armOnce.Do(func() { close(s.armed) }) }

// finish says the process is done (or done for): the watching stops, and
// finish returns once any escalation in progress has completed.
func (s *session) finish() {
	close(s.done)
	signal.Stop(s.sigCh)
	s.wg.Wait()
}

func (s *session) escalate() {
	fmt.Fprintf(os.Stderr, "lsp-adapter: %s did not exit within grace period, terminating\n", s.name)
	_ = syscall.Kill(-s.pgid, syscall.SIGTERM)
	select {
	case <-s.done:
		return
	case <-time.After(killGrace):
	}
	_ = syscall.Kill(-s.pgid, syscall.SIGKILL)
}
