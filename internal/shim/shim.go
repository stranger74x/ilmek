// Package shim implements the behavior lsp-adapter exhibits when it is
// invoked via one of its symlinked names (e.g. "clangd", "gopls",
// "yaml-language-server"): resolve routing, exec the real LSP inside the
// target container via `podman exec`, and proxy stdio in both directions
// while rewriting file:// URIs so the host editor never notices it isn't
// talking to a locally installed language server.
package shim

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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

// shutdownGrace is how long we give the podman-exec'd LSP process to exit
// on its own after we have nothing left to send it (editor's stdin closed,
// or we were asked to shut down) before escalating to SIGKILL. LSP servers
// are only *supposed* to exit on the shutdown/exit request pair or on a
// closed stdin, but neither is guaranteed by every implementation, so this
// bounds how long a misbehaving or wedged server can keep the shim (and,
// unkilled, the exec session inside the container) alive.
//
// Declared as a var, not a const, purely so tests can shrink it - the
// production default is 5s.
var shutdownGrace = 5 * time.Second

// killGrace is the extra wait after escalating to SIGKILL on the local
// process group before we also reach into the container itself. Also a
// var for the same test-speed reason; production default is 2s.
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
				"started via `lsp-adapter launch`, which injects it", projectRootEnv)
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

	return exec_(engine, containerName, binaryName, extraArgs, mapper)
}

// exec_ actually spawns `<engine> exec -i <container> <binaryName> args...`
// and proxies stdio through the rewrite pumps until the child exits.
//
// Shutdown/zombie handling, in order of escalation, all bounded by timeouts
// so nothing can hang the shim (or the podman exec session, or an orphaned
// in-container process) forever:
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
//     SIGKILL it. Killing the local `podman exec` client is not guaranteed
//     to kill the *remote* process it attached to (that depends on how the
//     engine implements exec sessions), so as a best-effort last resort we
//     also issue `<engine> exec <container> pkill -TERM/-KILL binaryName`
//     directly inside the container so no orphaned LSP process is left
//     running there even in the worst case.
func exec_(engine container.Engine, containerName, binaryName string, extraArgs []string, mapper pathmap.Mapper) (int, error) {
	engineBin := engine.Bin
	// -w <mapper.C> starts the LSP with its cwd at the project root INSIDE
	// the container (mapper.C is exactly that path). LSPs generally expect
	// to be launched at the project root rather than an arbitrary
	// container default working_dir, and relying on the container image's
	// own default (or whatever `working_dir:` the compose file happens to
	// set) would silently break the moment those two didn't agree with the
	// route's configured mount point.
	argv := append([]string{"exec", "-i", "-w", mapper.C, containerName, binaryName}, extraArgs...)
	cmd := exec.Command(engineBin, argv...)

	// New process group so we can reliably signal the whole subtree
	// (podman exec's own client process plus anything it spawns locally)
	// on shutdown, instead of leaving orphans behind.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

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

	shutdown := make(chan struct{})
	var shutdownOnce sync.Once
	armShutdown := func() { shutdownOnce.Do(func() { close(shutdown) }) }

	// External signal (editor/session tearing us down directly) arms the
	// same escalation path as a stdin EOF would.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		if _, ok := <-sigCh; ok {
			armShutdown()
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
		framing.Pump(os.Stdin, stdinPipe,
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

	pumpsDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(pumpsDone)
	}()

	// Escalation watchdog: once shutdown is armed (stdin EOF or a signal),
	// give the remote process shutdownGrace to exit on its own before we
	// start forcing it. Runs concurrently with the pumps and is a no-op if
	// pumpsDone fires first. watchdogDone only closes once any escalation
	// it started (including the in-container pkill fallback) has fully
	// finished, so exec_ can wait on it and guarantee cleanup is complete
	// before reaping/returning - not just that the local process is gone.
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
		escalate(engine, containerName, binaryName, cmd.Process.Pid, pumpsDone)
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

// escalate forcibly terminates a wedged session: SIGTERM the local process
// group, wait killGrace, SIGKILL it, and as a last-resort safety net also
// ask the container itself to kill binaryName - because killing the local
// `podman exec` client is not guaranteed to kill the process it was
// attached to inside the container.
func escalate(engine container.Engine, containerName, binaryName string, pgid int, pumpsDone <-chan struct{}) {
	fmt.Fprintf(os.Stderr, "lsp-adapter: %s did not exit within grace period, terminating\n", binaryName)
	_ = syscall.Kill(-pgid, syscall.SIGTERM)

	select {
	case <-pumpsDone:
		return
	case <-time.After(killGrace):
	}

	_ = syscall.Kill(-pgid, syscall.SIGKILL)

	// Best-effort in-container cleanup: don't wait long, don't treat
	// failure (e.g. no pkill in a minimal image) as fatal - this is purely
	// a safety net for engines/setups where killing the local exec client
	// doesn't also tear down the remote process.
	_ = exec.Command(engine.Bin, "exec", containerName, "pkill", "-TERM", binaryName).Run()
	time.Sleep(500 * time.Millisecond)
	_ = exec.Command(engine.Bin, "exec", containerName, "pkill", "-KILL", binaryName).Run()
}
