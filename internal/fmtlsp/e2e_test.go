package fmtlsp

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/agent"
	agentserver "github.com/stranger74x/ilmek/internal/agent/server"
	"github.com/stranger74x/ilmek/internal/config"
)

// The test binary is three things. With LSPA_TEST_MODE=format-lsp it runs
// Main (the usual re-exec trick), so the end-to-end tests talk to a real
// process over real pipes - the same kind of pipe an editor hands a language
// server, which is why the tests about how the server ends are here and not
// over the in-process pipes of the other tests. Started under the agent's
// name (which is what happens to the copy the engine "puts in the
// container") it is the agent, as main.go does it. Otherwise it runs the tests.
func TestMain(m *testing.M) {
	if strings.HasPrefix(filepath.Base(os.Args[0]), agent.NamePrefix) {
		os.Exit(agentserver.Main())
	}
	if os.Getenv("LSPA_TEST_MODE") == "format-lsp" {
		agentBinary = func(string) ([]byte, error) {
			exe, err := os.Executable()
			if err != nil {
				return nil, err
			}
			return os.ReadFile(exe)
		}
		os.Exit(Main(os.Args[1:]))
	}
	stderr = io.Discard // the tests read errors from the answers
	os.Exit(m.Run())
}

// fakeEngineScript is a stand-in for the container engine, with "the
// container" a directory ($FAKE_ROOT): `cp` puts a file in it, `exec -i`
// runs a file from it, and `inspect` says whether the container runs
// ($FAKE_RUNNING=false: it does not, as with a stopped one). Every call is
// logged to $FAKE_LOG.
const fakeEngineScript = `#!/bin/bash
echo "$*" >> "$FAKE_LOG"
case "$1" in
inspect)
	case "$*" in
	*State.Pid*) [ "$FAKE_RUNNING" = false ] && echo 0 || echo 4242 ;;
	*.Image*) [ "$FAKE_RUNNING" = false ] && { echo "Error: no such container" >&2; exit 125; } || echo "sha256:fakeimage" ;;
	*) [ "$FAKE_RUNNING" = false ] && echo false || echo true ;;
	esac ;;
image)
	echo "amd64" ;;
exec)
	[ "$FAKE_RUNNING" = false ] && { echo "Error: can only create exec sessions on running containers" >&2; exit 125; }
	shift; [ "$1" = -i ] && shift
	shift # the container's name
	prog="$1"; shift
	exec "$FAKE_ROOT$prog" "$@" ;;
cp)
	dst="${3#*:}"
	mkdir -p "$FAKE_ROOT$dst" && tar -xf - -C "$FAKE_ROOT$dst" ;;
esac
`

// world is a project on disk, a stand-in engine, and the configuration that
// ties them. The container "box" has the project at mount, a path that exists
// on this machine too (it leads to the project through a link), so that the
// agent, which really runs here, can start commands there.
type world struct {
	t       *testing.T
	project string // the project's directory
	mount   string // where the container has it
	log     string
	env     []string
}

func newWorld(t *testing.T, running bool) *world {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, project: filepath.Join(root, "project"), mount: filepath.Join(root, "ctr", "ws", "proj"), log: filepath.Join(root, "engine.log")}
	for _, d := range []string{w.project, filepath.Dir(w.mount), filepath.Join(root, "cfg")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(w.project, w.mount); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(root, "engine")
	if err := os.WriteFile(engine, []byte(fakeEngineScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgHome := filepath.Join(root, "cfg")
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	rootCfg, err := config.RootConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rootCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+engine+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.env = append(os.Environ(),
		"LSPA_TEST_MODE=format-lsp",
		"XDG_CONFIG_HOME="+cfgHome,
		"FAKE_ROOT="+filepath.Join(root, "container"),
		"FAKE_LOG="+w.log,
		"FAKE_RUNNING="+strconv.FormatBool(running),
	)
	return w
}

// config writes the project's config: the container "box" with the given
// extra lines in its own section, and the given [box.format] table.
func (w *world) config(box, format string) {
	w.t.Helper()
	text := "[box]\nmount = \"" + w.mount + "\"\nlsps = []\n" + box + "\n[box.format]\n" + format + "\n"
	w.writeConfig(text)
}

func (w *world) writeConfig(text string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.project, config.ProjectConfigFile), []byte(text), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) uri(name string) string { return "file://" + filepath.Join(w.project, name) }

// calls is how many times the engine was run with the given verb.
func (w *world) calls(verb string) int {
	data, _ := os.ReadFile(w.log)
	n := 0
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, verb+" ") {
			n++
		}
	}
	return n
}

// process is a running `format-lsp` and the editor's end of it.
type process struct {
	*client
	w      *world
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan error
	errOut *bytes.Buffer
}

func (w *world) start() *process {
	w.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(exe)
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

// end returns how the process ended, failing if it does not end.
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

func (p *process) shutdown() {
	p.t.Helper()
	p.call("shutdown", nil)
	p.notify("exit", nil)
}

// format opens (or changes) a file and asks for it to be formatted.
func (p *process) format(name, text string) reply {
	p.t.Helper()
	uri := p.w.uri(name)
	p.open(uri, text)
	return p.wait(p.startFormat(uri))
}

const sedTrim = `"*.go" = ["sed", "-e", "s/[[:space:]]*$//"]`

// The whole path: an editor starts the command, opens a file, asks for a
// format, and gets the lines that changed, from a command that ran in the
// project's directory in the container, through the helper that was put
// there and started when the first format needed it.
func TestEndToEnd(t *testing.T) {
	w := newWorld(t, true)
	w.config("", sedTrim)
	p := w.start()
	p.handshake()
	if n := w.calls("exec") + w.calls("cp"); n != 0 {
		t.Fatalf("the engine was used (%d times) before any format: the helper must start when it is needed", n)
	}

	text := "package main   \n\nfunc main() {}\t\n"
	got := edits(t, p.format("main.go", text))
	if a := applyLSP(t, text, got); a != "package main\n\nfunc main() {}\n" {
		t.Errorf("applied: %q", a)
	}
	if len(got) != 2 {
		t.Errorf("edits %+v: want the two changed lines and nothing else", got)
	}
	// planted once, started once; more formats do not touch the engine
	if w.calls("cp") != 1 || w.calls("exec") != 2 { // exec: the try before it was there, and after
		t.Errorf("engine calls: %d cp, %d exec", w.calls("cp"), w.calls("exec"))
	}
	for i := 0; i < 3; i++ {
		p.change(w.uri("main.go"), 2+i, "x   \n")
		got = edits(t, p.wait(p.startFormat(w.uri("main.go"))))
		if a := applyLSP(t, "x   \n", got); a != "x\n" {
			t.Errorf("applied: %q", a)
		}
	}
	if w.calls("cp") != 1 || w.calls("exec") != 2 {
		t.Errorf("after more formats: %d cp, %d exec: the helper was not reused", w.calls("cp"), w.calls("exec"))
	}

	p.shutdown()
	if c := p.end(5 * time.Second); c != 0 {
		t.Errorf("exit code %d (stderr: %s)", c, p.errOut)
	}
}

// {path} is the file's place in the container, not on the host, and the
// command runs in the project's place there.
func TestEndToEndPathInTheContainer(t *testing.T) {
	w := newWorld(t, true)
	w.config("", `"*.go" = ["sh", "-c", "cat; echo \"// $0\"; pwd", "{path}"]`)
	p := w.start()
	p.handshake()
	got := edits(t, p.format("sub/x.go", "x\n"))
	want := "x\n// " + w.mount + "/sub/x.go\n" + w.mount + "\n"
	if a := applyLSP(t, "x\n", got); a != want {
		t.Errorf("applied %q, want %q", a, want)
	}
}

// Formatters of different containers, each file to its own: the helper of
// each container is started when its first command comes.
func TestEndToEndTwoContainers(t *testing.T) {
	w := newWorld(t, true)
	w.writeConfig("[box]\nmount = \"" + w.mount + "\"\nlsps = []\n[box.format]\n" + sedTrim + "\n" +
		"[other]\nmount = \"" + w.mount + "\"\nlsps = []\n[other.format]\n\"*.md\" = [\"tr\", \"a-z\", \"A-Z\"]\n")
	p := w.start()
	p.handshake()
	if a := applyLSP(t, "x  \n", edits(t, p.format("a.go", "x  \n"))); a != "x\n" {
		t.Errorf("a.go: %q", a)
	}
	if a := applyLSP(t, "text\n", edits(t, p.format("b.md", "text\n"))); a != "TEXT\n" {
		t.Errorf("b.md: %q", a)
	}
	log, _ := os.ReadFile(w.log)
	if !strings.Contains(string(log), "exec -i box ") || !strings.Contains(string(log), "exec -i other ") {
		t.Errorf("the engine was run for: %q", log)
	}
}

// What can go wrong with a format is an error that says what, from a real
// process; and the next format works.
func TestEndToEndErrors(t *testing.T) {
	w := newWorld(t, true)
	w.config(`format-timeout = "400ms"`, `"*.go" = ["sh", "-c", "echo bad input >&2; exit 2"]
"*_test.go" = ["true"]
"*.slow" = ["sh", "-c", "exec sleep 28.5"]
"*.nope" = ["no-such-formatter-anywhere"]
"*.txt" = ["sh", "-c", "head -c 100 /dev/zero; exit 0"]`)
	p := w.start()
	p.handshake()

	for _, tc := range []struct {
		file string
		want []string
	}{
		{"main.go", []string{"sh failed (exit 2)", "bad input"}},
		{"notes.md", []string{"no formatter is configured for notes.md"}},
		{"main_test.go", []string{"main_test.go matches more than one formatter", `"*.go"`, `"*_test.go"`}},
		{"x.slow", []string{"sh did not finish within 400ms"}},
		{"x.nope", []string{"no-such-formatter-anywhere", "not found"}},
	} {
		start := time.Now()
		r := p.format(tc.file, "x\n")
		if r.Error == nil {
			t.Errorf("%s: no error", tc.file)
			continue
		}
		for _, s := range tc.want {
			if !strings.Contains(r.Error.Message, s) {
				t.Errorf("%s: message %q lacks %q", tc.file, r.Error.Message, s)
			}
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: took %s", tc.file, took)
		}
	}
	// the helper is fine after all of that
	w2 := edits(t, p.format("a.txt", "keep\n"))
	_ = w2
}

// A stopped container is said so, with what to do about it.
func TestEndToEndStoppedContainer(t *testing.T) {
	w := newWorld(t, false)
	w.config("", sedTrim)
	p := w.start()
	p.handshake()
	r := p.format("main.go", "x  \n")
	if r.Error == nil || !strings.Contains(r.Error.Message, `container "box" is not running`) {
		t.Errorf("answer %+v", r)
	}
}

// The helper is killed: the next format starts another, and the file that
// was already put in the container is not put there again.
func TestEndToEndTheHelperDiesAndComesBack(t *testing.T) {
	w := newWorld(t, true)
	w.config("", sedTrim)
	p := w.start()
	p.handshake()
	edits(t, p.format("a.go", "x  \n"))

	var killed int
	for _, pid := range childrenOf(p.cmd.Process.Pid) {
		_ = exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
		killed++
	}
	if killed == 0 {
		t.Fatal("found no helper to kill")
	}
	time.Sleep(300 * time.Millisecond) // it is noticed at once; this is only for the scheduler

	got := edits(t, p.format("b.go", "y  \n"))
	if a := applyLSP(t, "y  \n", got); a != "y\n" {
		t.Errorf("applied %q", a)
	}
	if w.calls("cp") != 1 || w.calls("exec") != 3 {
		t.Errorf("engine calls: %d cp, %d exec", w.calls("cp"), w.calls("exec"))
	}
}

// childrenOf lists the processes whose parent is pid.
func childrenOf(pid int) []int {
	var out []int
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		rest := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(rest) > 1 && rest[1] == strconv.Itoa(pid) {
			out = append(out, n)
		}
	}
	return out
}

// The server ends when the editor says exit, and does not wait for the
// editor's pipe to close: an editor keeps it open until the process is gone.
func TestEndToEndEndsOnExit(t *testing.T) {
	w := newWorld(t, true)
	w.config("", sedTrim)
	p := w.start()
	p.handshake()
	edits(t, p.format("a.go", "x  \n")) // with a helper running
	p.shutdown()
	// p.stdin is still open, as it is for an editor
	if c := p.end(5 * time.Second); c != 0 {
		t.Errorf("exit code %d", c)
	}
}

// The editor's side closing, with no exit sent, also ends it (an editor
// that crashed).
func TestEndToEndEndsWhenTheEditorIsGone(t *testing.T) {
	w := newWorld(t, true)
	w.config("", sedTrim)
	p := w.start()
	p.handshake()
	edits(t, p.format("a.go", "x  \n"))
	p.stdin.Close()
	p.end(5 * time.Second)
}

// Exiting while a format runs does not wait for the formatter, and the
// formatter does not live on in the container: the helper is stopped and
// takes it along.
func TestEndToEndExitDuringFormat(t *testing.T) {
	w := newWorld(t, true)
	marker := filepath.Join(w.project, "started")
	w.config(`format-timeout = "60s"`, `"*.go" = ["sh", "-c", "touch \"`+marker+`\"; exec sleep 29.5"]`)
	p := w.start()
	p.handshake()
	uri := w.uri("main.go")
	p.open(uri, "x\n")
	p.startFormat(uri)
	waitFor(t, func() bool { _, err := os.Stat(marker); return err == nil }, "the formatter to start")

	start := time.Now()
	p.shutdown()
	p.end(5 * time.Second)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s to end", took)
	}
	waitFor(t, func() bool {
		out, _ := exec.Command("pgrep", "-f", "[s]leep 29.5").Output()
		return len(bytes.TrimSpace(out)) == 0
	}, "the formatter to be gone")
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Mistakes in the command line are said at the start, in words, and the
// process ends: nothing is left for the editor to wait for.
func TestMainTakesNoArguments(t *testing.T) {
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "--like", "gopls")
	cmd.Env = append(os.Environ(), "LSPA_TEST_MODE=format-lsp")
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	if code != 2 || !strings.Contains(string(out), "takes no arguments") {
		t.Errorf("exit %d, output %q", code, out)
	}
}

// Where the project is comes from the editor's initialize request: a folder
// deep inside the project finds the project's file.
func TestEndToEndProjectFromInitialize(t *testing.T) {
	w := newWorld(t, true)
	w.config("", sedTrim)
	if err := os.MkdirAll(filepath.Join(w.project, "services", "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := w.start()
	if r := p.initializeWith(map[string]any{"rootUri": w.uri("services/api")}); r.Error != nil {
		t.Fatalf("initialize: %+v", r.Error)
	}
	got := edits(t, p.format("services/api/x.go", "x  \n"))
	if a := applyLSP(t, "x  \n", got); a != "x\n" {
		t.Errorf("applied %q", a)
	}
}

// A setup that cannot be done is the answer to initialize, in words, and is
// in the server's log; the editor can then say so, and nothing is formatted.
func TestEndToEndSetupErrors(t *testing.T) {
	other := t.TempDir()
	for _, tc := range []struct {
		name   string
		config string // the project's config; empty: no file
		params func(w *world) map[string]any
		want   string
	}{
		{"no folder", "good", func(w *world) map[string]any { return map[string]any{"rootUri": nil} }, "did not say which folder"},
		{"a folder that is not local", "good", func(w *world) map[string]any { return map[string]any{"rootUri": "https://example.com/x"} }, "not a folder on this machine"},
		{"folders of different projects", "good", func(w *world) map[string]any {
			return map[string]any{"workspaceFolders": []any{
				map[string]any{"uri": "file://" + w.project, "name": "a"},
				map[string]any{"uri": "file://" + other, "name": "b"}}}
		}, "different projects"},
		{"no formatters configured", "[box]\nmount = \"/ws\"\nlsps = [\"gopls\"]\n", nil, "no formatters are configured"},
		{"no config at all", "", nil, "no formatters are configured"},
		{"a mistake in the formatters", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"src/*.go\" = [\"x\"]\n", nil, `no "/"`},
		{"a command that is {file} itself", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"{file}\"]\n", nil, "{file}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, true)
			switch tc.config {
			case "good":
				w.config("", sedTrim)
			case "":
			default:
				w.writeConfig(tc.config)
			}
			p := w.start()
			params := map[string]any{"rootUri": "file://" + w.project}
			if tc.params != nil {
				params = tc.params(w)
			}
			r := p.initializeWith(params)
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Fatalf("answer %+v: want an error with %q", r, tc.want)
			}
			// nothing is formatted afterwards, and it says why
			f := p.format("a.go", "x  \n")
			if f.Error == nil || !strings.Contains(f.Error.Message, "could not be set up") {
				t.Errorf("a format after the failed setup: %+v", f)
			}
			p.shutdown()
			p.end(5 * time.Second)
			if !strings.Contains(p.errOut.String(), tc.want) {
				t.Errorf("not in the server's log: %q", p.errOut)
			}
		})
	}
}

// A formatter that only edits a file in place, through the whole path: the
// helper makes a copy next to the real file, `sed -i` edits the copy, the
// result is what the editor gets, and nothing is left in the project.
func TestEndToEndAFormatterThatEditsInPlace(t *testing.T) {
	w := newWorld(t, true)
	w.config("", `"*.go" = ["sed", "-i", "-e", "s/[[:space:]]*$//", "{file}"]`)
	if err := os.MkdirAll(filepath.Join(w.project, "pkg", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := "the saved text, which the editor's buffer has moved on from   \n"
	for _, f := range []string{"main.go", "pkg/sub/util.go"} {
		if err := os.WriteFile(filepath.Join(w.project, f), []byte(saved), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := w.start()
	p.handshake()

	text := "package main   \n\nfunc main() {}\t\n"
	got := edits(t, p.format("main.go", text))
	if a := applyLSP(t, text, got); a != "package main\n\nfunc main() {}\n" {
		t.Errorf("applied: %q", a)
	}
	// a file in a subdirectory: the copy is next to it, and the result is the same
	p.change(w.uri("pkg/sub/util.go"), 0, "x   \n")
	got = edits(t, p.format("pkg/sub/util.go", "x   \n"))
	if a := applyLSP(t, "x   \n", got); a != "x\n" {
		t.Errorf("a file in a subdirectory: applied %q", a)
	}

	p.shutdown()
	if c := p.end(5 * time.Second); c != 0 {
		t.Errorf("exit code %d (stderr: %s)", c, p.errOut)
	}
	// the files on disk are as they were saved, and no copy is left anywhere
	err := filepath.WalkDir(w.project, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), agent.ScratchPrefix) {
			t.Errorf("a temporary copy was left: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"main.go", "pkg/sub/util.go"} {
		if data, _ := os.ReadFile(filepath.Join(w.project, f)); string(data) != saved {
			t.Errorf("%s on disk was changed: %q", f, data)
		}
	}
}
