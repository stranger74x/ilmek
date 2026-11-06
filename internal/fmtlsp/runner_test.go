package fmtlsp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/container"
)

// standIn writes a shell script that behaves like the container engine for
// the three commands the formatter uses: `inspect` (is the container up),
// `exec` with -i, -w and -e (run a command in a directory), and nothing else.
// The container's /ws/proj is the directory real; with running false the
// container is "stopped": inspect says so and exec refuses, as podman does.
func standIn(t *testing.T, real string, running bool) container.Engine {
	t.Helper()
	script := `#!/bin/sh
case "$1" in
inspect)
	case "$*" in
	*State.Pid*) echo ` + map[bool]string{true: "4242", false: "0"}[running] + ` ;;
	*) echo ` + map[bool]string{true: "true", false: "false"}[running] + ` ;;
	esac
	exit 0 ;;
exec)
	` + map[bool]string{true: ":", false: `echo "Error: can only create exec sessions on running containers" >&2; exit 125`}[running] + `
	shift
	while [ $# -gt 0 ]; do
		case "$1" in
		-i) shift ;;
		-w) dir=$2; shift 2 ;;
		-e) shift 2 ;;
		*) break ;;
		esac
	done
	shift # the container's name
	case "$dir" in
	/ws/proj|/ws/proj/*) dir="` + real + `${dir#/ws/proj}" ;;
	esac
	cd "$dir" || exit 125
	exec "$@" ;;
esac
exit 1
`
	bin := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return container.New(bin)
}

func runIn(t *testing.T, e container.Engine, timeout time.Duration, argv ...string) (Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return ExecRunner{Engine: e, Container: "box"}.Run(ctx, Request{Argv: argv, Dir: "/ws/proj", Stdin: []byte("in\n")})
}

func TestExecRunnerRunsInTheProjectDirectory(t *testing.T) {
	real := t.TempDir()
	e := standIn(t, real, true)
	res, err := runIn(t, e, 5*time.Second, "sh", "-c", "pwd; cat")
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%v, exit %d, stderr %q", err, res.ExitCode, res.Stderr)
	}
	// the stand-in maps /ws/proj to real; the command ran there and read stdin
	if got, want := string(res.Stdout), real+"\nin\n"; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}
}

// A command that fails is a result with its exit code and what it said: the
// caller decides what to tell the editor.
func TestExecRunnerFailureIsAResult(t *testing.T) {
	e := standIn(t, t.TempDir(), true)
	res, err := runIn(t, e, 5*time.Second, "sh", "-c", "echo oops >&2; echo partial; exit 3")
	if err != nil {
		t.Fatalf("a failing command is not an error: %v", err)
	}
	if res.ExitCode != 3 || strings.TrimSpace(string(res.Stderr)) != "oops" {
		t.Errorf("exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
}

func TestExecRunnerCommandNotFound(t *testing.T) {
	e := standIn(t, t.TempDir(), true)
	res, err := runIn(t, e, 5*time.Second, "no-such-formatter")
	if err != nil || res.ExitCode == 0 {
		t.Errorf("err %v, exit %d: want a failed result", err, res.ExitCode)
	}
}

// A hung formatter is stopped when time is up, and the wait is not longer.
func TestExecRunnerTimeout(t *testing.T) {
	e := standIn(t, t.TempDir(), true)
	start := time.Now()
	_, err := runIn(t, e, 150*time.Millisecond, "sleep", "30")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s to stop a command that was over time", took)
	}
}

func TestExecRunnerCancel(t *testing.T) {
	e := standIn(t, t.TempDir(), true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	_, err := ExecRunner{Engine: e, Container: "box"}.Run(ctx, Request{Argv: []string{"sleep", "30"}, Dir: "/ws/proj"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want cancelled", err)
	}
}

// A formatter that prints without end is stopped at the limit instead of
// filling memory.
func TestExecRunnerOutputLimit(t *testing.T) {
	e := standIn(t, t.TempDir(), true)
	old := maxOutput
	maxOutput = 4 << 10
	defer func() { maxOutput = old }()
	start := time.Now()
	_, err := runIn(t, e, 10*time.Second, "yes")
	if !errors.Is(err, errTooBig) {
		t.Fatalf("err %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

// A stopped container gets its own message with a hint, however the engine
// phrases its refusal.
func TestExecRunnerContainerNotRunning(t *testing.T) {
	e := standIn(t, t.TempDir(), false)
	_, err := runIn(t, e, 5*time.Second, "cat")
	if err == nil || !strings.Contains(err.Error(), `container "box" is not running`) || !strings.Contains(err.Error(), "lsp-adapter up") {
		t.Errorf("err %v", err)
	}
}

// No engine at all is a failure to start, said with the engine's name.
func TestExecRunnerNoEngine(t *testing.T) {
	_, err := runIn(t, container.New("/no/such/engine"), 5*time.Second, "cat")
	if err == nil || !strings.Contains(err.Error(), "/no/such/engine") {
		t.Errorf("err %v", err)
	}
}

// Standard error is kept only up to a limit, and a chatty command is fine.
func TestExecRunnerChattyStderr(t *testing.T) {
	e := standIn(t, t.TempDir(), true)
	res, err := runIn(t, e, 10*time.Second, "sh", "-c", "head -c 200000 /dev/zero | tr '\\0' x >&2; echo done")
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) != "done" {
		t.Fatalf("err %v exit %d out %q", err, res.ExitCode, res.Stdout)
	}
	if len(res.Stderr) != stderrKept {
		t.Errorf("kept %d bytes of stderr, want %d", len(res.Stderr), stderrKept)
	}
}
