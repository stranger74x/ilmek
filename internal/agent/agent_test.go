package agent

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

// The test binary doubles as the agent process: with LSPA_TEST_MODE set it
// behaves as the mode says instead of running tests (the usual re-exec
// trick), so Client is tested against a real child process and real pipes.
func TestMain(m *testing.M) {
	switch os.Getenv("LSPA_TEST_MODE") {
	case "serve":
		os.Exit(serveForTest())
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
		hdr[4] = proto.StatusOK
		binary.BigEndian.PutUint64(hdr[5:13], 3)
		os.Stdout.Write(hdr[:])
		os.Stdout.Write([]byte{1, 2, 3})
		time.Sleep(time.Minute)
		os.Exit(0)
	case "timeoutforfetch": // answers a request with the status only a run may have
		os.Stdout.WriteString(Hello)
		io.CopyN(io.Discard, os.Stdin, 9)
		var hdr [13]byte
		hdr[4] = proto.StatusTimeout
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
		hdr[4] = proto.StatusOK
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

func TestStartReportsWhyTheAgentDidNotStart(t *testing.T) {
	quickTimeouts(t)
	_, err := Start(spawn(t, "complains"))
	if err == nil || !strings.Contains(err.Error(), "exec format error") {
		t.Fatalf("err = %v, want the agent's own explanation in it", err)
	}
}
