package shim

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/stranger74x/ilmek/internal/config"
)

// What Run does with the project: these tests start Run as an editor would
// (messages on stdin, nothing in the environment) with a stand-in engine, and
// look at what the "server" in the container was started with and was sent.

// tapPodmanScript is an engine whose `exec -i` records its arguments in
// $LOGFILE, records everything it is sent in $LOGFILE.in, and echoes it back.
const tapPodmanScript = `#!/bin/sh
if [ "$1" = exec ] && [ "$2" = -i ]; then
	echo "exec $*" >> "$LOGFILE"
	tee -a "$LOGFILE.in"
	exit 0
elif [ "$1" = inspect ]; then
	echo 1
	exit 0
fi
exit 1
`

type runWorld struct {
	t      *testing.T
	root   string // a temporary directory, symlinks resolved
	log    string
	stdinW *os.File
	stdout chan string
}

// newRunWorld sets up the engine and the configuration, and redirects the
// process's stdin and stdout for the test. The project "proj" routes gopls to
// the container "box" (the project at /ws/proj in it).
func newRunWorld(t *testing.T) *runWorld {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgHome := filepath.Join(root, "cfg")
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	// The agent has tests of its own. Left on, it starts in the background and
	// may still be at work in the temporary directory when the test ends.
	t.Setenv("ILMEK_NO_AGENT", "1")
	bin := filepath.Join(root, "podman")
	if err := os.WriteFile(bin, []byte(tapPodmanScript), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "log")
	t.Setenv("LOGFILE", log)

	rootCfg, err := config.RootConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rootCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+bin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"proj/services/api", "proj2", "loose"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"proj", "proj2"} {
		projCfg := "[box]\nmount = \"/ws/" + d + "\"\nlsps = [\"gopls\"]\n"
		if err := os.WriteFile(filepath.Join(root, d, config.ProjectConfigFile), []byte(projCfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	origIn, origOut := os.Stdin, os.Stdout
	t.Cleanup(func() { os.Stdin, os.Stdout = origIn, origOut })
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin, os.Stdout = stdinR, stdoutW
	w := &runWorld{t: t, root: root, log: log, stdinW: stdinW, stdout: make(chan string, 1)}
	go func() {
		out, _ := io.ReadAll(stdoutR)
		w.stdout <- string(out)
	}()
	t.Cleanup(func() { stdinW.Close() })
	return w
}

func frame(body string) string {
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
}

func (w *runWorld) uri(rel string) string { return "file://" + filepath.Join(w.root, rel) }

func initialize(params string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` + params + `}`
}

// run sends the messages, closes the editor's side, and runs gopls through
// Run; it returns what Run returned and what the editor got on stdout.
func (w *runWorld) run(messages ...string) (code int, editorGot string, err error) {
	w.t.Helper()
	var raw strings.Builder
	for _, m := range messages {
		raw.WriteString(frame(m))
	}
	return w.runRaw(raw.String())
}

// runRaw is run for bytes that are not necessarily messages.
func (w *runWorld) runRaw(raw string) (code int, editorGot string, err error) {
	w.t.Helper()
	go func() {
		w.stdinW.WriteString(raw)
		w.stdinW.Close()
	}()
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		c, e := Run("gopls", nil)
		os.Stdout.Close() // so that the capture ends
		done <- result{c, e}
	}()
	select {
	case r := <-done:
		return r.code, <-w.stdout, r.err
	case <-time.After(10 * time.Second):
		w.t.Fatal("Run did not return")
		return
	}
}

func (w *runWorld) file(name string) string {
	data, _ := os.ReadFile(name)
	return string(data)
}

// With nothing in the environment, the editor's own message says where the
// project is: a folder deep inside the project finds the project's file, the
// server starts in the project's place in its container, and it is sent the
// very message the editor sent (with the paths of its side).
func TestRunFindsTheProjectFromInitialize(t *testing.T) {
	w := newRunWorld(t)
	init := initialize(`{"processId":null,"rootUri":"` + w.uri("proj/services/api") + `","capabilities":{}}`)
	didOpen := `{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"` + w.uri("proj/services/api/main.go") + `","text":"x"}}}`
	code, editorGot, err := w.run(init, didOpen)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}

	if got := w.file(w.log); !strings.Contains(got, "exec exec -i -w /ws/proj box gopls") {
		t.Errorf("the engine was run as %q", got)
	}
	sent := w.file(w.log + ".in")
	// both messages arrive, the first one first, with container paths
	i, j := strings.Index(sent, `"method":"initialize"`), strings.Index(sent, `"method":"textDocument/didOpen"`)
	if i < 0 || j < i {
		t.Fatalf("the server got %q", sent)
	}
	if !strings.Contains(sent, `"rootUri":"file:///ws/proj/services/api"`) || !strings.Contains(sent, `file:///ws/proj/services/api/main.go`) {
		t.Errorf("paths were not translated: %q", sent)
	}
	// and what comes back is translated the other way
	if !strings.Contains(editorGot, `"rootUri":"`+w.uri("proj/services/api")+`"`) {
		t.Errorf("the editor got %q", editorGot)
	}
}

// The replayed first message is complete: the server gets exactly the stream
// the editor sent, byte for byte but for the translated paths - nothing of it
// or of what follows is lost, cut or doubled.
func TestRunReplaysEverything(t *testing.T) {
	w := newRunWorld(t)
	big := strings.Repeat("é", 50000)
	init := initialize(`{"rootUri":"` + w.uri("proj") + `","initializationOptions":{"blob":"` + big + `"}}`)
	msgs := []string{init}
	for i := 0; i < 20; i++ {
		msgs = append(msgs, fmt.Sprintf(`{"jsonrpc":"2.0","method":"$/note","params":{"n":%d}}`, i))
	}
	if code, _, err := w.run(msgs...); err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	var want strings.Builder
	for _, m := range msgs {
		want.WriteString(frame(strings.ReplaceAll(m, w.uri("proj"), "file:///ws/proj")))
	}
	if got := w.file(w.log + ".in"); got != want.String() {
		t.Errorf("the server got %d bytes that differ from the %d the editor sent", len(got), want.Len())
	}
}

// A folder without a project file above it is its own project, with the
// universal definitions: here none route gopls, so it says so.
func TestRunFolderWithoutAProjectFile(t *testing.T) {
	w := newRunWorld(t)
	_, _, err := w.run(initialize(`{"rootUri":"` + w.uri("loose") + `"}`))
	if err == nil || !strings.Contains(err.Error(), `no route defined for "gopls"`) || !strings.Contains(err.Error(), filepath.Join(w.root, "loose")) {
		t.Errorf("err %v", err)
	}
}

// The old variable is gone: one left over in a shell is ignored, and the
// editor's own folder decides.
func TestRunIgnoresAnOldVariable(t *testing.T) {
	w := newRunWorld(t)
	t.Setenv("ILMEK_PROJECT_ROOT", filepath.Join(w.root, "proj2"))
	code, _, err := w.run(initialize(`{"rootUri":"` + w.uri("proj") + `"}`))
	if err != nil || code != 0 || !strings.Contains(w.file(w.log), "-w /ws/proj box gopls") {
		t.Fatalf("code %d, err %v, log %q", code, err, w.file(w.log))
	}
}

// What cannot be decided is said, and the server is never started.
func TestRunErrorsStartNothing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		messages func(w *runWorld) []string
		want     string
	}{
		{"no folder", func(w *runWorld) []string {
			return []string{initialize(`{"rootUri":null}`)}
		}, "did not say which folder"},
		{"folders of two projects", func(w *runWorld) []string {
			return []string{initialize(`{"workspaceFolders":[{"uri":"` + w.uri("proj") + `","name":"a"},{"uri":"` + w.uri("proj2") + `","name":"b"}]}`)}
		}, "different projects"},
		{"a folder on another machine", func(w *runWorld) []string {
			return []string{initialize(`{"rootUri":"file://server/share"}`)}
		}, "not a folder on this machine"},
		{"the first message is not initialize", func(w *runWorld) []string {
			return []string{`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{}}`}
		}, "not initialize"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRunWorld(t)
			code, _, err := w.run(tc.messages(w)...)
			if err == nil || code == 0 || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("code %d, err %v: want an error with %q", code, err, tc.want)
			}
			if got := w.file(w.log); got != "" {
				t.Errorf("the engine was run: %q", got)
			}
		})
	}
}

// Shims are for language servers: a start whose input is not an LSP session
// is refused with a message, and nothing is started.
func TestRunRefusesWhatIsNotAnLSPSession(t *testing.T) {
	for name, raw := range map[string]string{
		"plain text":                    "package main\n\nfunc main() {}\n",
		"nothing at all (input closed)": "",
		"a header that is not LSP's":    "X-Custom: x\r\n\r\n{}",
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunWorld(t)
			code, _, err := w.runRaw(raw)
			if err == nil || code == 0 || !strings.Contains(err.Error(), "not a language server session") {
				t.Errorf("code %d, err %v", code, err)
			}
			if got := w.file(w.log); got != "" {
				t.Errorf("the engine was run: %q", got)
			}
		})
	}
}

func TestRunAcceptsContentTypeBeforeContentLength(t *testing.T) {
	w := newRunWorld(t)
	init := initialize(`{"processId":null,"rootUri":"` + w.uri("proj") + `","capabilities":{}}`)
	raw := fmt.Sprintf("Content-Type: application/vscode-jsonrpc; charset=utf-8\r\nContent-Length: %d\r\n\r\n%s", len(init), init)
	code, _, err := w.runRaw(raw)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if got := w.file(w.log); !strings.Contains(got, "exec exec -i -w /ws/proj box gopls") {
		t.Errorf("engine was not invoked as expected: %q", got)
	}
}

func TestRunSuggestsRenameForDownloadedBinary(t *testing.T) {
	for _, binName := range []string{"ilmek-linux-amd64", "ILMEK-windows-amd64"} {
		t.Run(binName, func(t *testing.T) {
			w := newRunWorld(t)
			go func() {
				_ = w.stdinW.Close()
			}()
			code, err := Run(binName, nil)
			_ = os.Stdout.Close()
			<-w.stdout
			if code != 1 || err == nil {
				t.Fatalf("Run(%q) = (%d, %v), want code 1 and error", binName, code, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "rename") || !strings.Contains(msg, `"ilmek"`) || !strings.Contains(msg, `"ilmek.exe"`) {
				t.Errorf("unexpected error message: %q", msg)
			}
		})
	}
}

// Run by hand in a terminal, a shim says what it is at once. It must not
// wait for someone to type: there is nothing to wait for.
func TestRunOnATerminalDoesNotWait(t *testing.T) {
	w := newRunWorld(t)
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("pty not available in this environment: %v", err)
	}
	t.Cleanup(func() { master.Close(); slave.Close() })
	os.Stdin = slave // newRunWorld puts the original back when the test ends

	done := make(chan error, 1)
	go func() {
		_, err := Run("gopls", nil)
		os.Stdout.Close()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a language server session") {
			t.Errorf("err %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run is waiting for input on the terminal")
	}
	if got := w.file(w.log); got != "" {
		t.Errorf("the engine was run: %q", got)
	}
}

// An engine that is not installed is said to be that. "The container is not
// running, is it started?" would send a person to start something that was
// never the problem.
func TestRunSaysWhenTheEngineIsNotInstalled(t *testing.T) {
	w := newRunWorld(t)
	rootCfg, err := config.RootConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \"no-such-engine-for-ilmek\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, err := w.run(initialize(`{"rootUri":"` + w.uri("proj") + `"}`))
	if code == 0 || err == nil {
		t.Fatalf("code %d, err %v: want a failure", code, err)
	}
	if !strings.Contains(err.Error(), "no-such-engine-for-ilmek") || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("the error does not say the engine is missing: %v", err)
	}
	if strings.Contains(err.Error(), "is not running") {
		t.Errorf("a missing engine was reported as a stopped container: %v", err)
	}
}
