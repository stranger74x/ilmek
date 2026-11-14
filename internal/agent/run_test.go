package agent

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- the codec -------------------------------------------------------------

func TestRunRequestRoundTrip(t *testing.T) {
	for _, in := range []runSpec{
		{Timeout: 5 * time.Second, Dir: "/ws/proj", Argv: []string{"goimports"}, Stdin: []byte("package main\n")},
		{Timeout: 250 * time.Millisecond, Dir: "/", Argv: []string{"black", "-q", "--stdin-filename", "/ws/ünï cödé.py", "-"}},
		{Timeout: time.Second, Dir: "/x", Argv: []string{"a", "", "b"}, Stdin: []byte{0, 1, 2, 0xff, '\n', 0}},
		{Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/pkg/ünï.go", Argv: []string{"fmt", "-w", "{file}"}, Stdin: []byte("package x\n")},
	} {
		got, err := decodeRun(encodeRun(in))
		if err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if got.Timeout != in.Timeout || got.Dir != in.Dir || got.CopyOf != in.CopyOf || !reflect.DeepEqual(got.Argv, in.Argv) || !bytes.Equal(got.Stdin, in.Stdin) {
			t.Errorf("got %+v, want %+v", got, in)
		}
	}
}

func TestDecodeRunRejectsWhatIsWrong(t *testing.T) {
	good := runSpec{Timeout: time.Second, Dir: "/ws", Argv: []string{"fmt"}, Stdin: []byte("x")}
	for name, spec := range map[string]runSpec{
		"no time":            {Timeout: 0, Dir: "/ws", Argv: []string{"fmt"}},
		"too much time":      {Timeout: maxRunTimeout + time.Second, Dir: "/ws", Argv: []string{"fmt"}},
		"a relative dir":     {Timeout: time.Second, Dir: "ws", Argv: []string{"fmt"}},
		"no dir":             {Timeout: time.Second, Dir: "", Argv: []string{"fmt"}},
		"no command":         {Timeout: time.Second, Dir: "/ws", Argv: nil},
		"an empty command":   {Timeout: time.Second, Dir: "/ws", Argv: []string{"", "x"}},
		"too many arguments": {Timeout: time.Second, Dir: "/ws", Argv: make([]string, maxArgs+1)},
		"an argument too long": {Timeout: time.Second, Dir: "/ws",
			Argv: []string{"fmt", strings.Repeat("a", maxArgLen+1)}},
		"a dir too long":             {Timeout: time.Second, Dir: "/" + strings.Repeat("a", maxPathLen), Argv: []string{"fmt"}},
		"a relative file to copy":    {Timeout: time.Second, Dir: "/ws", CopyOf: "pkg/a.go", Argv: []string{"fmt", "{file}"}},
		"a copy with no {file}":      {Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/a.go", Argv: []string{"fmt", "-w"}},
		"{file} only as the command": {Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/a.go", Argv: []string{"{file}"}},
		"a file path too long":       {Timeout: time.Second, Dir: "/ws", CopyOf: "/" + strings.Repeat("a", maxPathLen), Argv: []string{"fmt", "{file}"}},
	} {
		if spec.Argv != nil && spec.Argv[0] == "" && name == "too many arguments" {
			spec.Argv[0] = "fmt"
		}
		if _, err := decodeRun(encodeRun(spec)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	whole := encodeRun(good)
	for n := 0; n < len(whole)-1; n++ { // every truncation that cuts into the command line
		if _, err := decodeRun(whole[:n]); err == nil && n < len(whole)-len(good.Stdin) {
			t.Fatalf("a body cut to %d of %d bytes was accepted", n, len(whole))
		}
	}
}

func TestRunResultRoundTrip(t *testing.T) {
	for _, exit := range []int32{0, 1, 2, 137, -1} {
		payload := encodeRunResult(exit, []byte("out\n"), []byte("err"))
		gotExit, out, errOut, err := decodeRunResult(payload)
		if err != nil || gotExit != int(exit) || string(out) != "out\n" || string(errOut) != "err" {
			t.Errorf("exit %d: %d %q %q %v", exit, gotExit, out, errOut, err)
		}
	}
	// the lengths are claims: they are checked
	bad := encodeRunResult(0, []byte("abc"), nil)
	binary.BigEndian.PutUint32(bad[4:8], 99)
	for name, p := range map[string][]byte{"short": {1, 2, 3}, "a lying length": bad} {
		if _, _, _, err := decodeRunResult(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// --- the helper, driven directly ---------------------------------------------

// helper is Serve running in this process, behind pipes. Its answers are read
// in the background, as the client does, so that a test that sends many
// requests before reading any answer does not stop the helper from writing.
type helper struct {
	t       *testing.T
	in      *io.PipeWriter
	answers chan answer
	done    chan error
}

type answer struct {
	id      uint32
	status  byte
	payload []byte
}

func startHelper(t *testing.T) *helper {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h := &helper{t: t, in: inW, answers: make(chan answer, 64), done: make(chan error, 1)}
	go func() {
		err := Serve(inR, outW)
		outW.Close()
		h.done <- err
	}()
	out := bufio.NewReader(outR)
	if got := make([]byte, len(Hello)); true {
		if _, err := io.ReadFull(out, got); err != nil || string(got) != Hello {
			t.Fatalf("greeting %q, %v", got, err)
		}
	}
	go func() {
		defer close(h.answers)
		for {
			var hdr [13]byte
			if _, err := io.ReadFull(out, hdr[:]); err != nil {
				return
			}
			p := make([]byte, binary.BigEndian.Uint64(hdr[5:13]))
			if _, err := io.ReadFull(out, p); err != nil {
				return
			}
			h.answers <- answer{binary.BigEndian.Uint32(hdr[0:4]), hdr[4], p}
		}
	}()
	t.Cleanup(func() { inW.Close() })
	return h
}

func (h *helper) send(b []byte) {
	h.t.Helper()
	if _, err := h.in.Write(b); err != nil {
		h.t.Fatal(err)
	}
}

func (h *helper) run(id uint32, spec runSpec) { h.send(frame(id, kindRun, encodeRun(spec))) }

// next returns the next response, failing if none comes in time.
func (h *helper) next() (id uint32, status byte, payload []byte) {
	h.t.Helper()
	select {
	case a, ok := <-h.answers:
		if !ok {
			h.t.Fatal("the helper's output ended")
		}
		return a.id, a.status, a.payload
	case <-time.After(30 * time.Second):
		h.t.Fatal("no response")
		return
	}
}

// close closes the helper's input and returns what Serve returned, failing if
// it does not return.
func (h *helper) close() error {
	h.t.Helper()
	h.in.Close()
	select {
	case err := <-h.done:
		return err
	case <-time.After(10 * time.Second):
		h.t.Fatal("Serve did not return when its input closed")
		return nil
	}
}

func spec(timeout time.Duration, argv ...string) runSpec {
	return runSpec{Timeout: timeout, Dir: "/", Argv: argv}
}

// alive reports whether the process is running (a zombie is not).
func alive(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// "pid (comm) S ..." - the state follows the last ")"
	rest := string(data[bytes.LastIndexByte(data, ')')+1:])
	return !strings.HasPrefix(strings.TrimSpace(rest), "Z")
}

// waitGone waits for the process whose number is in the file to be gone.
func waitGone(t *testing.T, pidFile string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second) // generous: a loaded machine is slow, a quick one never waits
	var pid int
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidFile); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				pid = p
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("%s was never written", pidFile)
	}
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("process %d is still running", pid)
}

func TestRunCapturesOutputAndExitCode(t *testing.T) {
	h := startHelper(t)
	s := spec(5*time.Second, "sh", "-c", "cat; echo to-stderr >&2; exit 3")
	s.Stdin = []byte("hello\n")
	h.run(1, s)
	id, status, payload := h.next()
	exit, out, errOut, err := decodeRunResult(payload)
	if id != 1 || status != statusOK || err != nil || exit != 3 || string(out) != "hello\n" || string(errOut) != "to-stderr\n" {
		t.Errorf("(%d, %d): exit %d, stdout %q, stderr %q, %v", id, status, exit, out, errOut, err)
	}
	if err := h.close(); err != nil {
		t.Errorf("Serve: %v", err)
	}
}

func TestRunUsesTheDirectoryAndNoShell(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t)
	// no shell: the argument stays one argument, whatever is in it
	h.run(1, runSpec{Timeout: 5 * time.Second, Dir: dir, Argv: []string{"sh", "-c", `pwd; printf '[%s]' "$1"`, "sh", "a b; $(touch pwned) *"}})
	_, status, payload := h.next()
	_, out, _, _ := decodeRunResult(payload)
	if status != statusOK || string(out) != dir+"\n[a b; $(touch pwned) *]" {
		t.Errorf("status %d, stdout %q", status, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("an argument was run by a shell")
	}
}

func TestRunSignalExitIsSaidLikeAShell(t *testing.T) {
	h := startHelper(t)
	h.run(1, spec(5*time.Second, "sh", "-c", "kill -TERM $$"))
	_, status, payload := h.next()
	if exit, _, _, _ := decodeRunResult(payload); status != statusOK || exit != 128+int(syscall.SIGTERM) {
		t.Errorf("status %d, exit %d, want %d", status, exit, 128+int(syscall.SIGTERM))
	}
}

func TestRunCommandThatCannotStart(t *testing.T) {
	h := startHelper(t)
	h.run(1, spec(5*time.Second, "no-such-formatter-anywhere"))
	h.run(2, runSpec{Timeout: 5 * time.Second, Dir: "/no/such/dir", Argv: []string{"true"}})
	h.run(3, spec(5*time.Second, "true")) // and the helper carries on
	// answers come in the order the commands finish, not the order they were asked
	got := map[uint32]answer{}
	for i := 0; i < 3; i++ {
		id, status, payload := h.next()
		got[id] = answer{id, status, payload}
	}
	for _, want := range []struct {
		id     uint32
		status byte
		text   string
	}{{1, statusErr, "not found"}, {2, statusErr, "no such file"}, {3, statusOK, ""}} {
		a := got[want.id]
		if a.status != want.status || (want.status == statusErr && !strings.Contains(string(a.payload), want.text)) {
			t.Errorf("request %d: (%d, %q), want (%d, ...%s...)", want.id, a.status, a.payload, want.status, want.text)
		}
	}
}

func TestRunTimeout(t *testing.T) {
	h := startHelper(t)
	start := time.Now()
	h.run(1, spec(200*time.Millisecond, "sh", "-c", "echo partial; echo why >&2; sleep 30"))
	_, status, payload := h.next()
	exit, out, errOut, _ := decodeRunResult(payload)
	if status != statusTimeout || exit != -1 || len(out) != 0 || string(errOut) != "why\n" {
		t.Errorf("status %d, exit %d, stdout %q, stderr %q", status, exit, out, errOut)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v for a 200ms limit", d)
	}
}

// What the command started goes with it: the whole process group is killed.
func TestRunTimeoutKillsWhatTheCommandStarted(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	h := startHelper(t)
	h.run(1, spec(300*time.Millisecond, "sh", "-c", "sleep 31.1 & echo $! > "+pid+"; wait"))
	if _, status, _ := h.next(); status != statusTimeout {
		t.Fatalf("status %d", status)
	}
	waitGone(t, pid)
}

func TestRunNothingOutlivesTheCommand(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	h := startHelper(t)
	// the command exits at once and leaves a child behind, which does not hold the output
	h.run(1, spec(5*time.Second, "sh", "-c", "sleep 31.2 >/dev/null 2>&1 & echo $! > "+pid))
	if _, status, _ := h.next(); status != statusOK {
		t.Fatalf("status %d", status)
	}
	waitGone(t, pid)
}

// A child that keeps the output open would hold the answer back for ever.
func TestRunChildHoldingTheOutputOpen(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	h := startHelper(t)
	start := time.Now()
	h.run(1, spec(10*time.Second, "sh", "-c", "sleep 31.3 & echo $! > "+pid))
	_, status, payload := h.next()
	if status != statusErr || !strings.Contains(string(payload), "kept its output open") {
		t.Errorf("status %d, %q", status, payload)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	waitGone(t, pid)
}

func TestRunCancel(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	h := startHelper(t)
	h.run(7, spec(30*time.Second, "sh", "-c", "echo $$ > "+pid+"; exec sleep 31.4"))
	waitFor(t, func() bool { _, err := os.Stat(pid); return err == nil })
	start := time.Now()
	h.send(frame(8, kindCancel, binary.BigEndian.AppendUint32(nil, 7)))
	id, status, payload := h.next()
	if id != 7 || status != statusErr || string(payload) != "cancelled" {
		t.Errorf("(%d, %d, %q)", id, status, payload)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
	waitGone(t, pid)
	// the cancel itself has no answer, nor has a cancel of something that is not running
	h.send(frame(9, kindCancel, binary.BigEndian.AppendUint32(nil, 7)))
	h.send(frame(10, kindCancel, binary.BigEndian.AppendUint32(nil, 12345)))
	h.send(request(11, "/"))
	if id, _, _ := h.next(); id != 11 {
		t.Errorf("the next answer is to request %d, want 11 (cancels have none)", id)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

func TestRunOutputLimit(t *testing.T) {
	old := maxStdout
	maxStdout = 4096
	defer func() { maxStdout = old }()
	// "yes" ends by itself once its output is refused (a broken pipe); the
	// second command goes on sleeping, and only the kill stops it.
	for _, argv := range [][]string{
		{"yes"},
		{"sh", "-c", "head -c 100000 /dev/zero; sleep 31.8"},
	} {
		h := startHelper(t)
		start := time.Now()
		h.run(1, spec(10*time.Second, argv...))
		_, status, payload := h.next()
		if status != statusErr || !strings.Contains(string(payload), "printed more than 4096 bytes") {
			t.Errorf("%v: status %d, %q", argv, status, payload)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%v: took %v", argv, d)
		}
	}
}

func TestRunChattyStderrIsKeptShort(t *testing.T) {
	h := startHelper(t)
	h.run(1, spec(10*time.Second, "sh", "-c", "head -c 300000 /dev/zero | tr '\\0' x >&2; echo done"))
	_, status, payload := h.next()
	exit, out, errOut, _ := decodeRunResult(payload)
	if status != statusOK || exit != 0 || string(out) != "done\n" || len(errOut) != stderrKept {
		t.Errorf("status %d, exit %d, stdout %q, %d bytes of stderr", status, exit, out, len(errOut))
	}
}

// Commands run at the same time, not one after another, up to a limit; and a
// fetch does not wait for a command.
func TestRunsAreConcurrent(t *testing.T) {
	h := startHelper(t)
	start := time.Now()
	for id := uint32(1); id <= 3; id++ {
		h.run(id, spec(10*time.Second, "sleep", "0.5"))
	}
	for i := 0; i < 3; i++ {
		h.next()
	}
	if d := time.Since(start); d > 1200*time.Millisecond {
		t.Errorf("three half-second commands took %v: they ran one after another", d)
	}
}

func TestRunsAreLimited(t *testing.T) {
	h := startHelper(t)
	start := time.Now()
	n := 2 * maxConcurrentRuns
	for id := 1; id <= n; id++ {
		h.run(uint32(id), spec(10*time.Second, "sleep", "0.4"))
	}
	for i := 0; i < n; i++ {
		h.next()
	}
	if d := time.Since(start); d < 750*time.Millisecond {
		t.Errorf("%d commands took %v: more than %d ran at once", n, d, maxConcurrentRuns)
	}
}

func TestFetchDoesNotWaitForARunningCommand(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "f.txt", "content")
	h := startHelper(t)
	h.run(1, spec(10*time.Second, "sleep", "1"))
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	h.send(request(2, p))
	id, status, payload := h.next()
	if id != 2 || status != statusOK || string(payload) != "content" {
		t.Errorf("(%d, %d, %q)", id, status, payload)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("the fetch took %v: it waited for the command", d)
	}
	if id, _, _ := h.next(); id != 1 {
		t.Errorf("then the command's answer, got %d", id)
	}
}

// When the shim goes away the helper stops what it was running: nothing is
// left behind in the container.
func TestEOFStopsRunningCommands(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	h := startHelper(t)
	h.run(1, spec(time.Minute, "sh", "-c", "echo $$ > "+pid+"; exec sleep 31.5"))
	waitFor(t, func() bool { _, err := os.Stat(pid); return err == nil })
	start := time.Now()
	if err := h.close(); err != nil {
		t.Errorf("Serve: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Serve took %v to end", d)
	}
	waitGone(t, pid)
}

func TestBadRequestsAreAnsweredAndTheHelperCarriesOn(t *testing.T) {
	h := startHelper(t)
	badArgs := []byte{}
	badArgs = binary.BigEndian.AppendUint32(badArgs, 1000) // ms
	badArgs = appendString(badArgs, "/")
	badArgs = binary.BigEndian.AppendUint32(badArgs, 0) // no arguments
	for i, req := range [][]byte{
		frame(1, kindRun, []byte{0, 0, 0, 1}), // cut short
		frame(2, kindRun, badArgs),            // no command
		frame(3, kindRun, encodeRun(runSpec{Timeout: time.Second, Dir: "rel", Argv: []string{"true"}})),
		frame(4, 9, []byte("x")),           // a kind nobody knows
		frame(5, kindCancel, []byte{1, 2}), // a cancel without an id
	} {
		h.send(req)
		id, status, payload := h.next()
		if id != uint32(i+1) || status != statusErr || len(payload) == 0 {
			t.Errorf("request %d: (%d, %d, %q)", i+1, id, status, payload)
		}
	}
	h.run(6, spec(5*time.Second, "true"))
	if id, status, _ := h.next(); id != 6 || status != statusOK {
		t.Errorf("a good request after the bad ones: (%d, %d)", id, status)
	}
}

func TestOversizedRequestBodyIsBrokenFraming(t *testing.T) {
	var out bytes.Buffer
	in := frame(1, kindRun, []byte{1})
	binary.BigEndian.PutUint32(in[5:9], uint32(maxBody)+1)
	if err := Serve(bytes.NewReader(in), &out); err == nil {
		t.Error("Serve accepted a body over the limit")
	}
	if err := Serve(bytes.NewReader(frame(1, kindRun, nil)), &out); err == nil {
		t.Error("Serve accepted an empty run body")
	}
	_ = fmt.Sprint
}

// A whole request with a file to copy, through the helper's real loop and over
// its wire format: the command edits the copy in place, and what comes back is
// the copy.
func TestRunOnACopyOverTheWire(t *testing.T) {
	useScratchList(t)
	dir := t.TempDir()
	h := startHelper(t)
	h.run(7, runSpec{Timeout: 5 * time.Second, Dir: dir, CopyOf: filepath.Join(dir, "main.go"),
		Argv: []string{"sh", "-c", `printf '// edited\n' >>"$1"`, "sh", "{file}"}, Stdin: []byte("package main\n")})
	id, status, payload := h.next()
	exit, out, _, err := decodeRunResult(payload)
	if id != 7 || status != statusOK || err != nil || exit != 0 || string(out) != "package main\n// edited\n" {
		t.Errorf("(%d, %d): exit %d, stdout %q, %v", id, status, exit, out, err)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left behind: %q", got)
	}
	// a request that asks for a copy without saying where it goes in the command
	// is refused as malformed, and the helper carries on
	h.send(frame(8, kindRun, encodeRun(runSpec{Timeout: time.Second, Dir: dir, CopyOf: filepath.Join(dir, "main.go"), Argv: []string{"true"}})))
	if id, status, _ := h.next(); id != 8 || status != statusErr {
		t.Errorf("(%d, %d): want a refusal", id, status)
	}
	if err := h.close(); err != nil {
		t.Errorf("Serve: %v", err)
	}
}
