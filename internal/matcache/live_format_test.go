package matcache

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"lsp-adapter/internal/framing"
)

// The formatter server (`lsp-adapter format-lsp`), the real built binary,
// against the real container: it is started as an editor starts it, over
// pipes, and asked to format files. What this checks that the stand-ins
// cannot: that the helper is really put into the container and started
// there, that a format through it is fast, that a formatter that hangs is
// really killed inside the container (and not just given up on), that
// losing the helper is recovered from, that a missing container is said, and
// that nothing is left running in the container afterwards.
//
// The formatters are `sed` and `tr`, which any container with a shell has,
// and the project is a directory made for this test inside the container.
// The "live:" lines carry the measurements.

type liveFormat struct {
	t      *testing.T
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr *bytes.Buffer
	done   chan error
	nextID int
}

type liveReply struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func startFormatServer(t *testing.T, bin string, env []string) *liveFormat {
	t.Helper()
	cmd := exec.Command(bin, "format-lsp")
	cmd.Env = env
	f := &liveFormat{t: t, cmd: cmd, stderr: &bytes.Buffer{}, done: make(chan error, 1)}
	var err error
	if f.in, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	f.out = bufio.NewReader(stdout)
	cmd.Stderr = f.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { f.done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return f
}

func (f *liveFormat) send(body any) {
	f.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := framing.WriteMessage(f.in, b); err != nil {
		f.t.Fatalf("writing to format-lsp: %v\n%s", err, f.stderr)
	}
}

func (f *liveFormat) notify(method string, params any) {
	f.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// call sends a request and waits for its answer.
func (f *liveFormat) call(method string, params any) liveReply {
	f.t.Helper()
	f.nextID++
	id := f.nextID
	f.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	got := make(chan liveReply, 1)
	go func() {
		for {
			b, err := framing.ReadMessage(f.out)
			if err != nil {
				got <- liveReply{ID: -1}
				return
			}
			var r liveReply
			if json.Unmarshal(b, &r) == nil && r.ID == id {
				got <- r
				return
			}
		}
	}()
	select {
	case r := <-got:
		if r.ID == -1 {
			f.t.Fatalf("format-lsp's output ended while waiting for %s\n%s", method, f.stderr)
		}
		return r
	case <-time.After(60 * time.Second):
		f.t.Fatalf("no answer to %s within 60s\n%s", method, f.stderr)
		return liveReply{}
	}
}

// format opens a file and asks for it to be formatted; it returns the text
// that results (the edits applied) or the error message, and how long it took.
func (f *liveFormat) format(uri, text string) (result, errMsg string, took time.Duration) {
	f.t.Helper()
	f.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
		"uri": uri, "languageId": "text", "version": 1, "text": text}})
	start := time.Now()
	r := f.call("textDocument/formatting", map[string]any{
		"textDocument": map[string]any{"uri": uri}, "options": map[string]any{"tabSize": 4, "insertSpaces": true}})
	took = time.Since(start)
	if r.Error != nil {
		return "", r.Error.Message, took
	}
	var edits []struct {
		Range struct {
			Start struct{ Line int } `json:"start"`
			End   struct{ Line int } `json:"end"`
		} `json:"range"`
		NewText string `json:"newText"`
	}
	if err := json.Unmarshal(r.Result, &edits); err != nil {
		f.t.Fatalf("the answer is not a list of edits: %s", r.Result)
	}
	// whole-line edits only (the server never sends another kind), so lines will do
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].Range.Start.Line > edits[j].Range.Start.Line })
	for _, e := range edits {
		s, en := e.Range.Start.Line, min(e.Range.End.Line, len(lines))
		lines = append(lines[:s], append(strings.SplitAfter(e.NewText, "\n"), lines[en:]...)...)
	}
	return strings.Join(lines, ""), "", took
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

func agentCount(t *testing.T, engine, ctr string) int {
	t.Helper()
	n, err := strconv.Atoi(inContainer(t, engine, ctr, agentsScript))
	if err != nil {
		t.Fatalf("counting agents: %v", err)
	}
	return n
}

func TestLiveFormat(t *testing.T) {
	engine, ctr := liveTarget(t)
	bin := shippedBinary(t)
	for _, tool := range []string{"sed", "tr", "readlink", "kill", "mkdir"} {
		if _, err := exec.Command(engine, "exec", ctr, "sh", "-c", "command -v "+tool).Output(); err != nil {
			t.Skipf("the container has no %s, which this test needs", tool)
		}
	}

	// A directory of our own in the container is the project's place there:
	// the formatters run in it, so they (and only they) have it as their
	// working directory.
	dir := fmt.Sprintf("/tmp/lsp-adapter-live-format-%d-%d", os.Getpid(), time.Now().UnixNano())
	engineOut(t, engine, "exec", ctr, "mkdir", "-p", dir)
	t.Cleanup(func() {
		inContainer(t, engine, ctr, killScript, dir)
		_, _ = exec.Command(engine, "exec", ctr, "rm", "-rf", dir).Output()
	})

	cfg, proj := t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(cfg, "lsp-adapter"), 0o755))
	must(os.WriteFile(filepath.Join(cfg, "lsp-adapter", "config.toml"), []byte(fmt.Sprintf("oci_engine = %q\n", engine)), 0o644))
	projectConfig := func(container string) string {
		return fmt.Sprintf(`[%s]
mount = %q
lsps = []
format-timeout = "2s"

[%s.format]
"*.txt" = ["sed", "-e", "s/[[:space:]]*$//"]
"*.up" = ["tr", "a-z", "A-Z"]
"*.fail" = ["sh", "-c", "echo broken >&2; exit 3"]
"*.slow" = ["sh", "-c", "sleep 97"]
`, container, dir, container)
	}
	must(os.WriteFile(filepath.Join(proj, ".lsp-adapter.toml"), []byte(projectConfig(ctr)), 0o644))
	env := append(os.Environ(), "XDG_CONFIG_HOME="+cfg, "TMPDIR="+t.TempDir())
	uri := func(name string) string { return "file://" + filepath.Join(proj, name) }

	agentsBefore := agentCount(t, engine, ctr)
	f := startFormatServer(t, bin, env)
	if r := f.call("initialize", map[string]any{"processId": os.Getpid(), "rootUri": "file://" + proj, "capabilities": map[string]any{}}); r.Error != nil {
		t.Fatalf("initialize: %+v\n%s", r.Error, f.stderr)
	}
	f.notify("initialized", map[string]any{})
	if n := agentCount(t, engine, ctr); n != agentsBefore {
		t.Errorf("a helper was started before any format: %d agents, was %d", n, agentsBefore)
	}

	// 1. the first format puts the helper in the container and starts it
	got, errMsg, first := f.format(uri("a.txt"), "one  \ntwo\t\nthree\n")
	if errMsg != "" || got != "one\ntwo\nthree\n" {
		t.Fatalf("a.txt: %q, error %q\n%s", got, errMsg, f.stderr)
	}
	if n := agentCount(t, engine, ctr); n != agentsBefore+1 {
		t.Errorf("%d agents running in the container after the first format, want %d", n, agentsBefore+1)
	}
	// 2. later formats reuse it
	var steady []time.Duration
	for i := 0; i < 5; i++ {
		got, errMsg, d := f.format(uri(fmt.Sprintf("b%d.txt", i)), "x  \ny\n")
		if errMsg != "" || got != "x\ny\n" {
			t.Fatalf("b%d.txt: %q, error %q", i, got, errMsg)
		}
		steady = append(steady, d)
	}
	sort.Slice(steady, func(i, j int) bool { return steady[i] < steady[j] })
	t.Logf("live: first format (puts the helper in the container and starts it) %v; next ones: fastest %v, median %v",
		first.Round(time.Millisecond), steady[0].Round(time.Millisecond), steady[len(steady)/2].Round(time.Millisecond))
	if n := agentCount(t, engine, ctr); n != agentsBefore+1 {
		t.Errorf("%d agents after more formats, want %d: the helper was not reused", n, agentsBefore+1)
	}
	// a second pattern, another command, same helper
	if got, errMsg, _ := f.format(uri("c.up"), "hello\n"); errMsg != "" || got != "HELLO\n" {
		t.Errorf("c.up: %q, error %q", got, errMsg)
	}

	// 3. what goes wrong is said
	if _, msg, _ := f.format(uri("d.fail"), "x\n"); !strings.Contains(msg, "sh failed (exit 3)") || !strings.Contains(msg, "broken") {
		t.Errorf("a failing formatter: %q", msg)
	}
	if _, msg, _ := f.format(uri("e.md"), "x\n"); !strings.Contains(msg, "no formatter is configured for e.md") {
		t.Errorf("no pattern for the file: %q", msg)
	}

	// 4. a formatter that hangs is stopped inside the container
	start := time.Now()
	if _, msg, _ := f.format(uri("f.slow"), "x\n"); !strings.Contains(msg, "sh did not finish within 2s") {
		t.Errorf("a slow formatter: %q", msg)
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("a 2s limit took %v", d)
	}
	deadline := time.Now().Add(5 * time.Second)
	for countLines(inContainer(t, engine, ctr, serversScript, dir)) > 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if left := inContainer(t, engine, ctr, serversScript, dir); left != "" {
		t.Errorf("the slow formatter is still running in the container (pids %s)", strings.ReplaceAll(left, "\n", " "))
	}
	// the helper is fine after that
	if got, errMsg, _ := f.format(uri("g.txt"), "after  \n"); errMsg != "" || got != "after\n" {
		t.Errorf("after the timeout: %q, error %q", got, errMsg)
	}

	// 5. the helper's connection is cut (its engine client is killed): the
	// next format starts another helper
	killed := 0
	for _, pid := range childrenOf(f.cmd.Process.Pid) {
		if err := syscallKill(pid); err == nil {
			killed++
		}
	}
	if killed == 0 {
		t.Fatal("found no helper connection to cut")
	}
	time.Sleep(500 * time.Millisecond)
	_, _, again := f.format(uri("h.txt"), "x  \n")
	if got, errMsg, _ := f.format(uri("i.txt"), "back  \n"); errMsg != "" || got != "back\n" {
		t.Errorf("after the helper was cut off: %q, error %q\n%s", got, errMsg, f.stderr)
	}
	t.Logf("live: the format right after the helper's connection was cut took %v (a new helper started)", again.Round(time.Millisecond))

	// 6. the end: nothing is left running in the container
	f.call("shutdown", nil)
	f.notify("exit", nil)
	select {
	case err := <-f.done:
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() != 0 {
			t.Errorf("format-lsp exited with %d\n%s", ee.ExitCode(), f.stderr)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("format-lsp did not end after exit\n%s", f.stderr)
	}
	deadline = time.Now().Add(10 * time.Second)
	for agentCount(t, engine, ctr) > agentsBefore && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	// Step 5 cut the helper's connection by killing the engine's client. Whether the engine then
	// also stops the helper in the container is up to the engine, so one helper left is reported,
	// not failed; more than one would be a leak of ours.
	switch left := agentCount(t, engine, ctr) - agentsBefore; {
	case left == 0:
	case left == 1:
		t.Logf("live: NOTE: one helper is still running in the container: the engine did not stop it " +
			"when its client was killed in step 5 (a helper whose input is closed stops by itself)")
	default:
		t.Errorf("%d helpers left running in the container (before: %d)", left, agentsBefore)
	}
}

// A container that does not exist is said, in words, as the answer to a
// format.
func TestLiveFormatMissingContainer(t *testing.T) {
	engine, _ := liveTarget(t)
	bin := shippedBinary(t)
	cfg, proj := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg, "lsp-adapter"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "lsp-adapter", "config.toml"), []byte(fmt.Sprintf("oci_engine = %q\n", engine)), 0o644); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("lsp-adapter-live-nosuch-%d", os.Getpid())
	text := fmt.Sprintf("[%s]\nmount = \"/tmp\"\nlsps = []\n[%s.format]\n\"*.txt\" = [\"sed\", \"-e\", \"s/x/y/\"]\n", name, name)
	if err := os.WriteFile(filepath.Join(proj, ".lsp-adapter.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	f := startFormatServer(t, bin, append(os.Environ(), "XDG_CONFIG_HOME="+cfg, "TMPDIR="+t.TempDir()))
	if r := f.call("initialize", map[string]any{"rootUri": "file://" + proj, "capabilities": map[string]any{}}); r.Error != nil {
		t.Fatalf("initialize: %+v", r.Error)
	}
	_, msg, _ := f.format("file://"+filepath.Join(proj, "a.txt"), "x\n")
	if !strings.Contains(msg, "is not running") || !strings.Contains(msg, name) {
		t.Errorf("message %q", msg)
	}
	f.call("shutdown", nil)
	f.notify("exit", nil)
}

// syscallKill kills a process hard.
func syscallKill(pid int) error {
	return exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
}
