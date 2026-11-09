package agent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as the agent process: with LSPA_TEST_MODE set it
// behaves as the mode says instead of running tests (the usual re-exec
// trick), so Client is tested against a real child process and real pipes.
func TestMain(m *testing.M) {
	switch os.Getenv("LSPA_TEST_MODE") {
	case "serve":
		os.Exit(Main())
	case "hang": // greets, then never answers
		os.Stdout.WriteString(Hello)
		time.Sleep(time.Minute)
		os.Exit(0)
	case "badhello":
		os.Stdout.WriteString("something else entirely\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	case "complains": // fails to start, saying why on stderr
		os.Stderr.WriteString("exec format error\n")
		os.Exit(126)
	case "diesaftergreeting":
		os.Stdout.WriteString(Hello)
		os.Exit(0)
	case "wrongid": // answers with the wrong id
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 8) // part of a request is enough
		var hdr [13]byte
		binary.BigEndian.PutUint32(hdr[0:4], 99)
		os.Stdout.Write(hdr[:])
		time.Sleep(time.Minute)
		os.Exit(0)
	case "dieonrequest": // greets, takes a request, and is gone
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 9)
		os.Exit(0)
	case "shortrunresult": // answers any request with a "result" of three bytes
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 9)
		var hdr [13]byte
		hdr[4] = statusOK
		binary.BigEndian.PutUint64(hdr[5:13], 3)
		os.Stdout.Write(hdr[:])
		os.Stdout.Write([]byte{1, 2, 3})
		time.Sleep(time.Minute)
		os.Exit(0)
	case "timeoutforfetch": // answers a request with the status only a run may have
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 9)
		var hdr [13]byte
		hdr[4] = statusTimeout
		os.Stdout.Write(hdr[:])
		time.Sleep(time.Minute)
		os.Exit(0)
	case "unknownstatus":
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 9)
		var hdr [13]byte
		hdr[4] = 9
		os.Stdout.Write(hdr[:])
		time.Sleep(time.Minute)
		os.Exit(0)
	case "hugeclaim": // claims a gigantic payload
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 8)
		var hdr [13]byte
		hdr[4] = statusOK
		binary.BigEndian.PutUint64(hdr[5:13], 1<<40)
		os.Stdout.Write(hdr[:])
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func spawn(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	// GORACE: a -race binary otherwise sleeps a second at exit, which would
	// make "exits promptly on EOF" untestable under the race detector.
	cmd.Env = append(os.Environ(), "LSPA_TEST_MODE="+mode, "GORACE=atexit_sleep_ms=0")
	return cmd
}

func quickTimeouts(t *testing.T) {
	t.Helper()
	oldS, oldF, oldC, oldR := StartTimeout, FetchTimeout, CloseGrace, RunGrace
	StartTimeout, FetchTimeout, CloseGrace, RunGrace = 300*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { StartTimeout, FetchTimeout, CloseGrace, RunGrace = oldS, oldF, oldC, oldR })
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// --- server, driven directly -------------------------------------------

// frame is a request: id | kind | body length | body.
func frame(id uint32, kind byte, body []byte) []byte {
	b := make([]byte, 9, 9+len(body))
	binary.BigEndian.PutUint32(b[0:4], id)
	b[4] = kind
	binary.BigEndian.PutUint32(b[5:9], uint32(len(body)))
	return append(b, body...)
}

// request is a fetch request for path.
func request(id uint32, path string) []byte { return frame(id, kindFetch, []byte(path)) }

// readResponse parses one response frame.
func readResponse(t *testing.T, r io.Reader) (id uint32, status byte, payload []byte) {
	t.Helper()
	var hdr [13]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		t.Fatal(err)
	}
	n := binary.BigEndian.Uint64(hdr[5:13])
	payload = make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		t.Fatal(err)
	}
	return binary.BigEndian.Uint32(hdr[0:4]), hdr[4], payload
}

func TestServeAnswersPipelinedRequestsInOrder(t *testing.T) {
	dir := t.TempDir()
	a := writeFile(t, dir, "a.txt", "alpha")
	b := writeFile(t, dir, "b.txt", "bravo")

	var in bytes.Buffer
	in.Write(request(1, a))
	in.Write(request(2, filepath.Join(dir, "missing.txt")))
	in.Write(request(3, dir)) // a directory
	in.Write(request(4, "relative/path"))
	in.Write(request(5, b))
	var out bytes.Buffer
	if err := Serve(&in, &out); err != nil {
		t.Fatalf("Serve returned %v at EOF, want nil", err)
	}

	if got := string(out.Next(len(Hello))); got != Hello {
		t.Fatalf("greeting = %q", got)
	}
	want := []struct {
		id     uint32
		status byte
		text   string // payload for OK, a substring of the message for errors
	}{
		{1, statusOK, "alpha"},
		{2, statusErr, "no such file"},
		{3, statusErr, "not a regular file"},
		{4, statusErr, "not an absolute path"},
		{5, statusOK, "bravo"},
	}
	for _, w := range want {
		id, status, payload := readResponse(t, &out)
		if id != w.id || status != w.status {
			t.Errorf("response (%d, %d), want (%d, %d)", id, status, w.id, w.status)
		}
		if status == statusOK && string(payload) != w.text {
			t.Errorf("request %d: payload %q, want %q", w.id, payload, w.text)
		}
		if status == statusErr && !strings.Contains(string(payload), w.text) {
			t.Errorf("request %d: error %q lacks %q", w.id, payload, w.text)
		}
	}
	if out.Len() != 0 {
		t.Errorf("%d unexpected trailing bytes", out.Len())
	}
}

func TestServeFollowsSymlinksButNotDirectories(t *testing.T) {
	dir := t.TempDir()
	real := writeFile(t, dir, "real.txt", "payload")
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	var in, out bytes.Buffer
	in.Write(request(1, link))
	if err := Serve(&in, &out); err != nil {
		t.Fatal(err)
	}
	out.Next(len(Hello))
	if _, status, payload := readResponse(t, &out); status != statusOK || string(payload) != "payload" {
		t.Errorf("through a symlink: status %d payload %q", status, payload)
	}
}

func TestServeRejectsBadFraming(t *testing.T) {
	for name, req := range map[string][]byte{
		"zero length":  request(1, "")[:9],
		"huge length":  append(request(1, "x")[:5], 0xff, 0xff, 0xff, 0xff),
		"truncated":    request(1, "/abc")[:11],
		"short header": {0, 0, 0},
	} {
		var out bytes.Buffer
		if err := Serve(bytes.NewReader(req), &out); err == nil {
			t.Errorf("%s: Serve accepted broken framing", name)
		}
	}
}

func TestServeOversizedFile(t *testing.T) {
	// MaxFileBytes is a const; use a sparse file just over it.
	if testing.Short() {
		t.Skip("skipping sparse-file test in -short mode")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "big")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxFileBytes + 1); err != nil {
		f.Close()
		t.Skipf("cannot create a sparse file here: %v", err)
	}
	f.Close()

	var in, out bytes.Buffer
	in.Write(request(1, p))
	if err := Serve(&in, &out); err != nil {
		t.Fatal(err)
	}
	out.Next(len(Hello))
	if _, status, payload := readResponse(t, &out); status != statusErr || !strings.Contains(string(payload), "limit") {
		t.Errorf("status %d payload %q, want a size-limit error", status, payload)
	}
}

// --- client, against a real child process -------------------------------

func TestClientFetch(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "f.txt", "hello agent")

	c, err := Start(spawn(t, "serve"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	got, err := c.Fetch(p, 1<<20)
	if err != nil || string(got) != "hello agent" {
		t.Fatalf("Fetch = %q, %v", got, err)
	}

	// a failing file is a FileError and does not hurt the agent
	_, err = c.Fetch(filepath.Join(dir, "missing"), 1<<20)
	var fe *FileError
	if !errors.As(err, &fe) {
		t.Fatalf("err = %v, want *FileError", err)
	}
	if got, err := c.Fetch(p, 1<<20); err != nil || string(got) != "hello agent" {
		t.Fatalf("Fetch after a FileError = %q, %v", got, err)
	}

	// the caller's own size limit applies on top of the agent's
	if _, err := c.Fetch(p, 3); err == nil {
		t.Error("expected an error for a response over the caller's limit")
	}
	if _, err := c.Fetch(p, 1<<20); !errors.Is(err, ErrDead) {
		t.Errorf("after a protocol violation the client must be dead, got %v", err)
	}
}

func TestClientCloseStopsTheAgent(t *testing.T) {
	quickTimeouts(t)
	c, err := Start(spawn(t, "serve"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	c.Close() // closing stdin alone must be enough for a well-behaved agent
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("Close took %v for an agent that exits on EOF", d)
	}
	c.Close() // idempotent
	if _, err := c.Fetch("/x", 10); !errors.Is(err, ErrDead) {
		t.Errorf("Fetch after Close = %v, want ErrDead", err)
	}
}

func TestClientKillsAnAgentThatIgnoresEOF(t *testing.T) {
	quickTimeouts(t)
	c, err := Start(spawn(t, "hang"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	c.Close()
	if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
		t.Errorf("Close took %v, want about CloseGrace (300ms) then a kill", d)
	}
}

func TestClientBoundsEveryWait(t *testing.T) {
	quickTimeouts(t)

	// never greets properly
	if _, err := Start(spawn(t, "badhello")); err == nil {
		t.Error("Start accepted a wrong greeting")
	}

	// greets, then never answers: Fetch must come back, and the agent is dead
	c, err := Start(spawn(t, "hang"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	if _, err := c.Fetch("/x", 10); err == nil {
		t.Error("Fetch succeeded against an agent that never answers")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Fetch blocked for %v", d)
	}
	if _, err := c.Fetch("/x", 10); !errors.Is(err, ErrDead) {
		t.Errorf("want ErrDead after a timeout, got %v", err)
	}
}

func TestClientDistrustsTheAgent(t *testing.T) {
	quickTimeouts(t)
	for _, mode := range []string{"diesaftergreeting", "wrongid", "hugeclaim"} {
		c, err := Start(spawn(t, mode))
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		_, err = c.Fetch("/x", 1<<20)
		var fe *FileError
		if err == nil || errors.As(err, &fe) {
			t.Errorf("%s: err = %v, want a transport error", mode, err)
		}
		if _, err := c.Fetch("/x", 10); !errors.Is(err, ErrDead) {
			t.Errorf("%s: client not dead afterwards: %v", mode, err)
		}
		c.Close()
	}
}

// --- housekeeping ---------------------------------------------------------

func touch(t *testing.T, dir, name string, age time.Duration) string {
	t.Helper()
	p := writeFile(t, dir, name, "binary")
	when := time.Now().Add(-age)
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestPruneSuperseded(t *testing.T) {
	dir := t.TempDir()
	self := touch(t, dir, NamePrefix+"aaaaaaaaaaaa", time.Hour)
	older := touch(t, dir, NamePrefix+"bbbbbbbbbbbb", 3*time.Hour)
	newer := touch(t, dir, NamePrefix+"cccccccccccc", 0)
	// look similar but are not injected copies: never touched
	wrongLen := touch(t, dir, NamePrefix+"dddd", 5*time.Hour)
	wrongHex := touch(t, dir, NamePrefix+"gggggggggggg", 5*time.Hour)
	unrelated := touch(t, dir, "something-else", 5*time.Hour)
	if err := os.Mkdir(filepath.Join(dir, NamePrefix+"eeeeeeeeeeee"), 0o755); err != nil {
		t.Fatal(err)
	}

	pruneSuperseded(self)

	if exists(older) {
		t.Error("an older injected copy should have been removed")
	}
	for name, p := range map[string]string{"self": self, "newer copy": newer, "wrong length": wrongLen, "non-hex": wrongHex, "unrelated": unrelated, "directory": filepath.Join(dir, NamePrefix+"eeeeeeeeeeee")} {
		if !exists(p) {
			t.Errorf("%s must not be removed", name)
		}
	}
}

func TestPruneSupersededDoesNothingUnlessRunningAsAnInjectedCopy(t *testing.T) {
	dir := t.TempDir()
	self := touch(t, dir, "not-an-agent-name", 0)
	older := touch(t, dir, NamePrefix+"bbbbbbbbbbbb", 3*time.Hour)
	pruneSuperseded(self)
	if !exists(older) {
		t.Error("nothing may be pruned when the running binary is not named like an injected agent")
	}
}

func TestStartReportsWhyTheAgentDidNotStart(t *testing.T) {
	quickTimeouts(t)
	_, err := Start(spawn(t, "complains"))
	if err == nil || !strings.Contains(err.Error(), "exec format error") {
		t.Fatalf("err = %v, want the agent's own explanation in it", err)
	}
}
