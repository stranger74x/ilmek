package fmtlsp

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/config"
)

// The test binary doubles as `lsp-adapter format-lsp`: with LSPA_TEST_MODE
// set it runs Main instead of the tests (the usual re-exec trick), so the
// end-to-end tests talk to a real process over real pipes - the same kind of
// pipe an editor hands a language server, which is why the tests about how
// the server ends are here and not over the in-process pipes of the other
// tests.
func TestMain(m *testing.M) {
	if os.Getenv("LSPA_TEST_MODE") == "format-lsp" {
		os.Exit(Main(os.Args[1:]))
	}
	stderr = io.Discard // the tests read errors from the answers
	os.Exit(m.Run())
}

// world is a project on disk, a stand-in engine, and the configuration that
// ties them: gopls is routed to the container "box", which has the project
// at /ws/proj.
type world struct {
	t       *testing.T
	project string
	env     []string
}

func newWorld(t *testing.T, running bool) *world {
	t.Helper()
	project := t.TempDir()
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	engine := standIn(t, project, running)

	rootCfg, err := config.RootConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rootCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+engine.Bin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projCfg := "[box]\nmount = \"/ws/proj\"\nlsps = [\"gopls\"]\n"
	if err := os.WriteFile(filepath.Join(project, config.ProjectConfigFile), []byte(projCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return &world{t: t, project: project, env: append(os.Environ(),
		"LSPA_TEST_MODE=format-lsp",
		"XDG_CONFIG_HOME="+cfgHome,
		noProjectRoot(),
	)}
}

// noProjectRoot keeps a variable of the developer's own shell out of
// the tests: an editor does not set it.
func noProjectRoot() string { return "LSP_ADAPTER_PROJECT_ROOT=" }

func (w *world) uri(name string) string { return "file://" + filepath.Join(w.project, name) }

// process is a running `format-lsp` and the editor's end of it.
type process struct {
	*client
	w      *world
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan error
	errOut *bytes.Buffer
}

func (w *world) start(args ...string) *process {
	w.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = w.env
	p := &process{w: w, cmd: cmd, errOut: &bytes.Buffer{}, exited: make(chan error, 1)}
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		w.t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd.Stderr = p.errOut
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	p.client = newClient(w.t, p.stdin, stdout)
	go func() { p.exited <- cmd.Wait() }()
	w.t.Cleanup(func() { _ = cmd.Process.Kill() })
	return p
}

// wait returns how the process ended, failing if it does not end.
func (p *process) end(within time.Duration) (code int) {
	p.t.Helper()
	select {
	case err := <-p.exited:
		if err == nil {
			return 0
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		p.t.Fatal(err)
	case <-time.After(within):
		p.t.Fatalf("the process did not end within %s (stderr: %s)", within, p.errOut)
	}
	return -1
}

// initializeWith sends initialize with the given params and returns the
// answer.
func (p *process) initializeWith(params map[string]any) reply {
	p.t.Helper()
	params["processId"] = os.Getpid()
	params["capabilities"] = map[string]any{}
	return p.call("initialize", params)
}

// handshake is what an editor does at the start: it opens the project's folder.
func (p *process) handshake() {
	p.t.Helper()
	if r := p.initializeWith(map[string]any{"rootUri": "file://" + p.w.project}); r.Error != nil {
		p.t.Fatalf("initialize: %+v (stderr: %s)", r.Error, p.errOut)
	}
	p.notify("initialized", map[string]any{})
}

// sedTrim is a formatter that takes trailing blanks off every line.
var sedTrim = []string{"--like", "gopls", "--", "sed", "-e", "s/[[:space:]]*$//"}

// The whole path: an editor starts the command, opens a file, asks for a
// format, and gets the lines that changed, from a command that ran through
// the engine in the project's directory in the container.
func TestEndToEnd(t *testing.T) {
	w := newWorld(t, true)
	p := w.start(sedTrim...)
	p.handshake()

	text := "package main   \n\nfunc main() {}\t\n"
	uri := w.uri("main.go")
	p.open(uri, text)
	got := edits(t, p.wait(p.startFormat(uri)))
	if a := applyLSP(t, text, got); a != "package main\n\nfunc main() {}\n" {
		t.Errorf("applied: %q", a)
	}
	if len(got) != 2 {
		t.Errorf("edits %+v: want the two changed lines and nothing else", got)
	}

	// after a change, the new text is what is formatted
	p.change(uri, 2, "x   \n")
	got = edits(t, p.wait(p.startFormat(uri)))
	if a := applyLSP(t, "x   \n", got); a != "x\n" {
		t.Errorf("applied: %q", a)
	}

	p.call("shutdown", nil)
	p.notify("exit", nil)
	if c := p.end(5 * time.Second); c != 0 {
		t.Errorf("exit code %d (stderr: %s)", c, p.errOut)
	}
}

// {path} is the file's place in the container, not on the host.
func TestEndToEndPathInTheContainer(t *testing.T) {
	w := newWorld(t, true)
	p := w.start("--like", "gopls", "--", "sh", "-c", `cat; echo "// $0"; pwd`, "{path}")
	p.handshake()
	uri := w.uri("sub/x.go")
	p.open(uri, "x\n")
	got := edits(t, p.wait(p.startFormat(uri)))
	// pwd prints the stand-in's real directory for /ws/proj; the path
	// argument is the container's.
	want := "x\n// /ws/proj/sub/x.go\n" + w.project + "\n"
	if a := applyLSP(t, "x\n", got); a != want {
		t.Errorf("applied %q, want %q", a, want)
	}
}

// A formatter's failure and a stopped container come back as errors that say
// what is wrong, from a real process.
func TestEndToEndErrors(t *testing.T) {
	w := newWorld(t, true)
	p := w.start("--like", "gopls", "--match", "*.go", "--timeout", "300ms", "--", "sh", "-c", `case "$0" in *slow*) exec sleep 28.5;; esac; echo "bad input" >&2; exit 2`, "{path}")
	p.handshake()

	for _, tc := range []struct {
		file string
		want []string
	}{
		{"main.go", []string{"sh failed (exit 2)", "bad input"}},
		{"notes.txt", []string{"no formatter for notes.txt"}},
		{"slow.go", []string{"did not finish within 300ms"}},
	} {
		p.open(w.uri(tc.file), "x\n")
		start := time.Now()
		r := p.wait(p.startFormat(w.uri(tc.file)))
		if r.Error == nil {
			t.Errorf("%s: no error", tc.file)
			continue
		}
		for _, s := range tc.want {
			if !strings.Contains(r.Error.Message, s) {
				t.Errorf("%s: message %q lacks %q", tc.file, r.Error.Message, s)
			}
		}
		if took := time.Since(start); took > 4*time.Second {
			t.Errorf("%s: took %s", tc.file, took)
		}
	}

	stopped := newWorld(t, false)
	q := stopped.start(sedTrim...)
	q.handshake()
	q.open(stopped.uri("main.go"), "x  \n")
	r := q.wait(q.startFormat(stopped.uri("main.go")))
	if r.Error == nil || !strings.Contains(r.Error.Message, `container "box" is not running`) {
		t.Errorf("stopped container: %+v", r)
	}
}

// The server ends when the editor says exit, and does not wait for the
// editor's pipe to close: an editor keeps it open until the process is gone.
func TestEndToEndEndsOnExit(t *testing.T) {
	w := newWorld(t, true)
	p := w.start(sedTrim...)
	p.handshake()
	p.call("shutdown", nil)
	p.notify("exit", nil)
	// p.stdin is still open, as it is for an editor
	if c := p.end(5 * time.Second); c != 0 {
		t.Errorf("exit code %d", c)
	}
}

// The editor's side closing, with no exit sent, also ends it (an editor
// that crashed).
func TestEndToEndEndsWhenTheEditorIsGone(t *testing.T) {
	w := newWorld(t, true)
	p := w.start(sedTrim...)
	p.handshake()
	p.stdin.Close()
	p.end(5 * time.Second)
}

// Exiting while a format runs does not wait for the formatter, and the
// formatter does not live on.
func TestEndToEndExitDuringFormat(t *testing.T) {
	w := newWorld(t, true)
	marker := filepath.Join(w.project, "started")
	p := w.start("--like", "gopls", "--timeout", "60s", "--", "sh", "-c", `touch "`+marker+`"; exec sleep 29.5`)
	p.handshake()
	uri := w.uri("main.go")
	p.open(uri, "x\n")
	p.startFormat(uri)
	waitFor(t, func() bool { _, err := os.Stat(marker); return err == nil }, "the formatter to start")

	start := time.Now()
	p.call("shutdown", nil)
	p.notify("exit", nil)
	p.end(5 * time.Second)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s to end", took)
	}
	// the stand-in replaced itself with the formatter, so killing the
	// engine's client killed the formatter too
	waitFor(t, func() bool {
		out, _ := exec.Command("pgrep", "-f", "[s]leep 29.5").Output()
		return len(bytes.TrimSpace(out)) == 0
	}, "the formatter to be gone")
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Mistakes in the command line are said at the start, in words, and the
// process ends: nothing is left for the editor to wait for.
func TestMainSetupErrors(t *testing.T) {
	w := newWorld(t, true)
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no --like", []string{"--", "sed"}, 2, "--like is needed"},
		{"no command", []string{"--like", "gopls"}, 2, "no formatter command"},
		{"bad timeout", []string{"--like", "gopls", "--timeout", "0s", "--", "sed"}, 2, "--timeout"},
		{"bad pattern", []string{"--like", "gopls", "--match", "[", "--", "sed"}, 2, "--match"},
		{"pattern with a directory", []string{"--like", "gopls", "--match", "a/b.go", "--", "sed"}, 2, "not a path"},
		{"unknown flag", []string{"--nope"}, 2, "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, _ := os.Executable()
			cmd := exec.Command(exe, tc.args...)
			cmd.Env = w.env
			cmd.Stdin = strings.NewReader("")
			out, err := cmd.CombinedOutput()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
			if code != tc.code || !strings.Contains(string(out), tc.want) {
				t.Errorf("exit %d, output %q: want exit %d with %q", code, out, tc.code, tc.want)
			}
		})
	}
}

// Where the project is comes from the editor's initialize request, with no
// variable set: a folder deep inside the project finds the project's file,
// and the formatter runs in the project's place in the container.
func TestEndToEndProjectFromInitialize(t *testing.T) {
	w := newWorld(t, true)
	if err := os.MkdirAll(filepath.Join(w.project, "services", "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := w.start("--like", "gopls", "--", "sh", "-c", `cat; echo "// $0"; pwd`, "{path}")
	if r := p.initializeWith(map[string]any{"rootUri": w.uri("services/api")}); r.Error != nil {
		t.Fatalf("initialize: %+v", r.Error)
	}
	uri := w.uri("services/api/x.go")
	p.open(uri, "x\n")
	got := edits(t, p.wait(p.startFormat(uri)))
	want := "x\n// /ws/proj/services/api/x.go\n" + w.project + "\n"
	if a := applyLSP(t, "x\n", got); a != want {
		t.Errorf("applied %q, want %q", a, want)
	}
}

// The variable still works as an override, with an editor that sends no
// folder.
func TestEndToEndProjectFromTheVariable(t *testing.T) {
	w := newWorld(t, true)
	w.env = append(w.env, "LSP_ADAPTER_PROJECT_ROOT="+w.project)
	p := w.start(sedTrim...)
	if r := p.initializeWith(map[string]any{"rootUri": nil}); r.Error != nil {
		t.Fatalf("initialize: %+v", r.Error)
	}
	p.open(w.uri("a.go"), "x  \n")
	got := edits(t, p.wait(p.startFormat(w.uri("a.go"))))
	if a := applyLSP(t, "x  \n", got); a != "x\n" {
		t.Errorf("applied %q", a)
	}
}

// A setup that cannot be done is the answer to initialize, in words, and is
// in the server's log; the editor can then say so, and nothing is formatted.
func TestEndToEndSetupErrors(t *testing.T) {
	w := newWorld(t, true)
	other := t.TempDir()
	for _, tc := range []struct {
		name   string
		args   []string
		params map[string]any
		want   string
	}{
		{"no folder and no variable", sedTrim, map[string]any{"rootUri": nil}, "did not say which folder"},
		{"a program with no route", []string{"--like", "clangd", "--", "sed"}, map[string]any{"rootUri": "file://" + w.project}, `no route defined for "clangd"`},
		{"a folder that is not local", sedTrim, map[string]any{"rootUri": "https://example.com/x"}, "not a folder on this machine"},
		{"folders of different projects", sedTrim, map[string]any{"workspaceFolders": []any{
			map[string]any{"uri": "file://" + w.project, "name": "a"},
			map[string]any{"uri": "file://" + other, "name": "b"}}}, "different projects"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := w.start(tc.args...)
			r := p.initializeWith(tc.params)
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Fatalf("answer %+v: want an error with %q", r, tc.want)
			}
			// nothing is formatted afterwards, and it says why
			p.open(w.uri("a.go"), "x  \n")
			f := p.wait(p.startFormat(w.uri("a.go")))
			if f.Error == nil || !strings.Contains(f.Error.Message, "could not be set up") {
				t.Errorf("a format after the failed setup: %+v", f)
			}
			p.call("shutdown", nil)
			p.notify("exit", nil)
			p.end(5 * time.Second)
			if !strings.Contains(p.errOut.String(), tc.want) {
				t.Errorf("not in the server's log: %q", p.errOut)
			}
		})
	}
}

// A folder the editor names in a way that cannot be used does not matter when
// the variable says where the project is.
func TestEndToEndUnusableFolderButVariableSet(t *testing.T) {
	w := newWorld(t, true)
	w.env = append(w.env, "LSP_ADAPTER_PROJECT_ROOT="+w.project)
	p := w.start(sedTrim...)
	if r := p.initializeWith(map[string]any{"rootUri": "untitled:Untitled-1"}); r.Error != nil {
		t.Fatalf("initialize: %+v", r.Error)
	}
	p.open(w.uri("a.go"), "x  \n")
	got := edits(t, p.wait(p.startFormat(w.uri("a.go"))))
	if a := applyLSP(t, "x  \n", got); a != "x\n" {
		t.Errorf("applied %q", a)
	}
}
