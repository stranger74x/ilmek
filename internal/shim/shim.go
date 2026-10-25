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
	"fmt"
	"io"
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
	"lsp-adapter/internal/rewrite"
)

const projectRootEnv = "LSP_ADAPTER_PROJECT_ROOT"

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

// Run executes shim mode for binaryName (the LSP command the editor thinks
// it is launching), forwarding extraArgs to the real in-container binary.
// It returns the process exit code to use, and an error only for setup
// failures that never got as far as spawning the LSP (routing/config
// problems) - those are reported distinctly so main can print something
// actionable instead of just "exit status 1".
func Run(binaryName string, extraArgs []string) (int, error) {
	projectRoot := os.Getenv(projectRootEnv)
	if projectRoot == "" {
		return 1, fmt.Errorf(
			"%s is not set - lsp-adapter shims only work when the editor was "+
				"started via `lsp-adapter run`, which injects it (editors that "+
				"manage several projects must set it per project themselves - see "+
				"the README)", projectRootEnv)
	}
	projectRoot, err := filepath.Abs(projectRoot)
	if err != nil {
		return 1, fmt.Errorf("resolving project root %q: %w", projectRoot, err)
	}

	root, err := config.LoadRoot()
	if err != nil {
		return 1, fmt.Errorf("loading config: %w", err)
	}

	routes, err := config.Resolve(projectRoot)
	if err != nil {
		return 1, fmt.Errorf("loading routing: %w", err)
	}
	route, ok := routes[binaryName]
	if !ok {
		return 1, fmt.Errorf(
			"no route defined for %q (checked %s and universal definitions.toml)",
			binaryName, filepath.Join(projectRoot, config.ProjectConfigFile))
	}

	containerName := route.Container
	if containerName == config.UniversalKeyword {
		containerName, err = naming.UniversalContainer(projectRoot)
		if err != nil {
			return 1, fmt.Errorf("computing universal container name: %w", err)
		}
	}

	engine := container.New(root.OCIEngine)
	if !engine.IsRunning(containerName) {
		return 1, fmt.Errorf(
			"container %q for %q is not running - is it started? "+
				"(`lsp-adapter up` for the universal environment, or check your "+
				"project's own compose.yaml)", containerName, binaryName)
	}

	cache := matcache.New(engine.Bin, containerName)
	mapper := pathmap.New(projectRoot, route.ResolveMount(projectRoot), matcache.Root(containerName))
	mapper.Materialize = cache.EnsureLocal

	return proxyExec(engine, containerName, binaryName, extraArgs, mapper, cache)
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

// proxyExec actually spawns `<engine> exec -i <container> <binaryName> args...`
// and proxies stdio through the rewrite pumps until the child exits.
//
// Shutdown/zombie handling, in order of escalation, all bounded by timeouts
// so nothing can hang the shim (or the podman exec session) forever:
//
//  1. Normal path: editor sends LSP shutdown+exit, server exits on its own,
//     its stdout closes, our pumps finish, cmd.Wait() reaps it immediately.
//  2. Editor dies/closes stdin without a clean LSP shutdown: our stdin pump
//     sees EOF and closes the podman exec process's stdin, which *should*
//     make the in-container server exit too - but isn't guaranteed to. A
//     shutdownGrace timer starts the moment stdin closes; if the stdout
//     pump hasn't also finished by then, we escalate.
//  3. We (the shim) are sent SIGINT/SIGTERM directly: same escalation path
//     is armed immediately instead of waiting on stdin EOF.
//  4. Escalation: SIGTERM the local process group, wait killGrace, then
//     SIGKILL it. This is deliberately the last step: killing the local
//     `podman exec` client is not guaranteed to also kill the *remote*
//     process it was attached to inside the container (that depends on
//     how the engine implements exec sessions), so in the rare case
//     where the remote side doesn't exit on its own once the connection
//     drops, a lingering process can be left running in the container.
//     There's no engine-agnostic, name-based way to reach in and clean
//     that up without risking signalling an unrelated process - see the
//     project's README for why that trade-off wasn't taken - so the
//     documented recourse is `lsp-adapter down`, which is guaranteed to
//     clean up everything inside the container regardless.
func proxyExec(engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper, cache *matcache.Cache) (int, error) {
	engineBin := engine.Bin

	// Argument path translation: any argument that is (or is a
	// path-segment descendant of) the host project root or the local
	// cache root gets rewritten to its container-side equivalent - as a
	// whole argument, or after an "=" for flag=value syntax - via the
	// exact same Mapper.ToContainer logic the JSON URI rewriter uses
	// (see rewriteArg). This is unconditional and safe for every other
	// argument - flags, plain values, anything not matching those
	// prefixes - because ToContainer already leaves non-matching strings
	// untouched (see pathmap.go's hasPrefixSegment). It mainly matters
	// for CLI-mode tools below, which sometimes take a path as a
	// positional argument or flag value (e.g. a formatter's
	// --stdin-filepath, or a linter's --compile-commands-dir=...); LSP
	// servers are normally launched with no meaningful positional
	// arguments, so this is a no-op there.
	rewrittenArgs := make([]string, len(extraArgs))
	for i, a := range extraArgs {
		rewrittenArgs[i] = rewriteArg(a, mapper)
	}

	// -w <mapper.C> starts the process with its cwd at the project root
	// INSIDE the container (mapper.C is exactly that path). Both LSPs and
	// CLI tools generally expect to be launched at the project root
	// rather than an arbitrary container default working_dir, and relying
	// on the container image's own default (or whatever `working_dir:`
	// the compose file happens to set) would silently break the moment
	// those two didn't agree with the route's configured mount point.
	argv := append([]string{"exec", "-i", "-w", mapper.C, containerName, binaryName}, rewrittenArgs...)
	cmd := exec.Command(engineBin, argv...)

	// New process group so we can reliably signal the whole subtree
	// (podman exec's own client process plus anything it spawns locally)
	// on shutdown, instead of leaving orphans behind. Shared by both the
	// LSP and CLI paths below.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Peek (not consume) stdin's first bytes to tell whether the editor
	// is speaking LSP's Content-Length-framed JSON-RPC, or this is a
	// plain CLI invocation (e.g. a formatter piping a buffer through
	// stdin/stdout with no framing). Whichever branch runs below still
	// sees these exact bytes - Peek doesn't lose them. Not done on a
	// terminal: see stdinIsCharDevice.
	stdinReader := bufio.NewReader(os.Stdin)
	isLSP := false
	if !stdinIsCharDevice() {
		peeked, _ := stdinReader.Peek(len(contentLengthPrefix))
		isLSP = strings.HasPrefix(strings.ToLower(string(peeked)), contentLengthPrefix)
	}

	if !isLSP {
		return execCLI(engine, binaryName, cmd, stdinReader)
	}

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return 1, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return 1, err
	}
	cmd.Stderr = os.Stderr // LSP server logs pass through untouched

	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("starting %s exec: %w", engineBin, err)
	}

	// LSP sessions fetch out-of-project files all the time, so they get
	// the in-container agent (started in the background, after the
	// server's own exec so it doesn't compete with it for the engine).
	// CLI-mode tools don't, so they never reach this point. The agent is
	// stopped when the session ends.
	if cache != nil {
		cache.StartAgent()
		defer cache.Close()
	}

	shutdown := make(chan struct{})
	var shutdownOnce sync.Once
	armShutdown := func() { shutdownOnce.Do(func() { close(shutdown) }) }

	// Declared here (rather than right before the watchdog below) so the
	// signal-handling goroutine can also select on it - without that, a
	// session that ends normally without ever receiving a signal would
	// leave this goroutine blocked on sigCh forever (harmless in
	// practice since the whole process exits shortly after anyway, but
	// worth avoiding for the same reason execCLI's equivalent goroutine
	// does the same thing).
	pumpsDone := make(chan struct{})

	// External signal (editor/session tearing us down directly) arms the
	// same escalation path as a stdin EOF would.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case <-sigCh:
			// Closing stdin here is a no-op for a real editor (its side
			// is a pipe, where the pump's Read() is already unblocked
			// by armShutdown's own EOF path below) - it only matters
			// for manual terminal testing: on a real TTY, one Ctrl-D
			// only satisfies one blocked Read(), so the editor->LSP
			// pump's own Read() call can be left waiting on a second
			// EOF that never comes, the same failure mode execCLI's
			// equivalent handler closes stdin to avoid.
			_ = os.Stdin.Close()
			armShutdown()
		case <-pumpsDone:
		}
	}()
	defer signal.Stop(sigCh)

	var wg sync.WaitGroup
	wg.Add(2)

	// editor -> LSP (outgoing): rewrite host paths to container paths
	go func() {
		defer wg.Done()
		defer stdinPipe.Close()
		defer armShutdown() // editor's side is done, start the grace clock
		framing.Pump(stdinReader, stdinPipe,
			func(body []byte) []byte { return rewrite.Body(body, mapper, rewrite.ToContainer) },
			func(err error) { fmt.Fprintf(os.Stderr, "lsp-adapter: editor->lsp: %v\n", err) },
		)
	}()

	// LSP -> editor (incoming): rewrite container paths to host paths
	go func() {
		defer wg.Done()
		framing.Pump(bufio.NewReader(stdoutPipe), os.Stdout,
			func(body []byte) []byte { return rewrite.Body(body, mapper, rewrite.ToHost) },
			func(err error) {
				if err != io.EOF {
					fmt.Fprintf(os.Stderr, "lsp-adapter: lsp->editor: %v\n", err)
				}
			},
		)
	}()

	go func() {
		wg.Wait()
		close(pumpsDone)
	}()

	// Escalation watchdog: once shutdown is armed (stdin EOF or a signal),
	// give the remote process shutdownGrace to exit on its own before we
	// start forcing it. Runs concurrently with the pumps and is a no-op if
	// pumpsDone fires first. watchdogDone only closes once escalate() (if
	// it ran at all) has fully finished, so proxyExec can wait on it and
	// guarantee cleanup is complete before reaping/returning - not just
	// that the local process is gone.
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		select {
		case <-pumpsDone:
			return
		case <-shutdown:
		}
		select {
		case <-pumpsDone:
			return
		case <-time.After(shutdownGrace):
		}
		escalate(binaryName, cmd.Process.Pid, pumpsDone)
	}()

	<-pumpsDone
	<-watchdogDone

	// cmd.Wait() reaps the child so it never lingers as a zombie, and
	// gives us its real exit code to propagate to the editor. By the time
	// pumpsDone has fired the process is either already gone (normal path)
	// or was just force-killed by escalate() above, so this should return
	// promptly either way.
	err = cmd.Wait()
	if err == nil {
		return 0, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode(), nil
	}
	return 1, fmt.Errorf("waiting for %s exec: %w", engineBin, err)
}

// execCLI runs a non-LSP invocation (e.g. a formatter piping a buffer
// through stdin/stdout) as a plain, unrewritten passthrough: stdin,
// stdout, and stderr are wired straight through to the podman exec'd
// process, with no framing and no body rewriting - argv path translation
// already happened in proxyExec before cmd was built. The tool is expected to
// run once and exit on its own, the same way it would if genuinely
// installed on the host, so none of the LSP path's stdin-EOF-triggered
// shutdown grace timer applies here (stdin closing is a CLI tool's normal,
// expected way to learn it has all its input, not a sign anything died).
//
// A signal sent to the shim itself (the editor cancelling the operation)
// still escalates through the same escalate() the LSP path uses, so a
// wedged formatter can't be left running or orphaned.
func execCLI(engine container.Engine, binaryName string, cmd *exec.Cmd, stdin io.Reader) (int, error) {
	engineBin := engine.Bin
	// stdin goes through a pipe we feed ourselves, not through cmd.Stdin:
	// with a reader that is not an *os.File, cmd.Wait waits for os/exec's
	// own copy goroutine, which on a terminal stays blocked in Read until
	// someone types - so a tool that finished long ago would not return.
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return 1, err
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("starting %s exec: %w", engineBin, err)
	}
	go func() {
		_, _ = io.Copy(stdinPipe, stdin)
		_ = stdinPipe.Close()
	}()

	done := make(chan struct{})
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-sigCh:
			// See the equivalent handler in proxyExec's LSP path for why
			// closing stdin here matters on a real TTY (manual testing)
			// even though it's a no-op for a real editor's pipe.
			_ = os.Stdin.Close()
			escalate(binaryName, cmd.Process.Pid, done)
		case <-done:
		}
	}()

	waitErr := cmd.Wait()
	close(done)
	// Wait for the signal-handling goroutine to fully finish, not just be
	// notified via done, before returning: without this, the goroutine
	// can outlive this function call. Harmless for a real invocation
	// (the whole process exits right after anyway), but this function
	// can be called more than once within a single process (our own test
	// suite does exactly that), where a still-running leaked goroutine
	// from one call reading a package-level var like killGrace can race
	// against a later call's use of it.
	wg.Wait()

	if waitErr == nil {
		return 0, nil
	}
	if exitErr, ok := waitErr.(*exec.ExitError); ok {
		return exitErr.ExitCode(), nil
	}
	return 1, fmt.Errorf("waiting for %s exec: %w", engineBin, waitErr)
}

// escalate forcibly terminates a wedged session: SIGTERM the local process
// group, wait killGrace, then SIGKILL it. It deliberately stops there - see
// proxyExec's doc comment for why there's no further in-container fallback.
func escalate(binaryName string, pgid int, pumpsDone <-chan struct{}) {
	fmt.Fprintf(os.Stderr, "lsp-adapter: %s did not exit within grace period, terminating\n", binaryName)
	_ = syscall.Kill(-pgid, syscall.SIGTERM)

	select {
	case <-pumpsDone:
		return
	case <-time.After(killGrace):
	}

	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}
