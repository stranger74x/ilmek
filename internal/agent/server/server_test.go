//go:build linux

package server

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// frame is a request: id | kind | body length | body.
func frame(id uint32, kind byte, body []byte) []byte {
	b := make([]byte, 9, 9+len(body))
	binary.BigEndian.PutUint32(b[0:4], id)
	b[4] = kind
	binary.BigEndian.PutUint32(b[5:9], uint32(len(body)))
	return append(b, body...)
}

// request is a fetch request for path.
func request(id uint32, path string) []byte { return frame(id, proto.KindFetch, []byte(path)) }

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

	if got := string(out.Next(len(proto.Hello))); got != proto.Hello {
		t.Fatalf("greeting = %q", got)
	}
	want := []struct {
		id     uint32
		status byte
		text   string // payload for OK, a substring of the message for errors
	}{
		{1, proto.StatusOK, "alpha"},
		{2, proto.StatusErr, "no such file"},
		{3, proto.StatusErr, "not a regular file"},
		{4, proto.StatusErr, "not an absolute path"},
		{5, proto.StatusOK, "bravo"},
	}
	for _, w := range want {
		id, status, payload := readResponse(t, &out)
		if id != w.id || status != w.status {
			t.Errorf("response (%d, %d), want (%d, %d)", id, status, w.id, w.status)
		}
		if status == proto.StatusOK && string(payload) != w.text {
			t.Errorf("request %d: payload %q, want %q", w.id, payload, w.text)
		}
		if status == proto.StatusErr && !strings.Contains(string(payload), w.text) {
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
	out.Next(len(proto.Hello))
	if _, status, payload := readResponse(t, &out); status != proto.StatusOK || string(payload) != "payload" {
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
	if err := f.Truncate(proto.MaxFileBytes + 1); err != nil {
		f.Close()
		t.Skipf("cannot create a sparse file here: %v", err)
	}
	f.Close()

	var in, out bytes.Buffer
	in.Write(request(1, p))
	if err := Serve(&in, &out); err != nil {
		t.Fatal(err)
	}
	out.Next(len(proto.Hello))
	if _, status, payload := readResponse(t, &out); status != proto.StatusErr || !strings.Contains(string(payload), "limit") {
		t.Errorf("status %d payload %q, want a size-limit error", status, payload)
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
	self := touch(t, dir, proto.NamePrefix+"aaaaaaaaaaaa", time.Hour)
	older := touch(t, dir, proto.NamePrefix+"bbbbbbbbbbbb", 3*time.Hour)
	newer := touch(t, dir, proto.NamePrefix+"cccccccccccc", 0)
	// look similar but are not injected copies: never touched
	wrongLen := touch(t, dir, proto.NamePrefix+"dddd", 5*time.Hour)
	wrongHex := touch(t, dir, proto.NamePrefix+"gggggggggggg", 5*time.Hour)
	unrelated := touch(t, dir, "something-else", 5*time.Hour)
	if err := os.Mkdir(filepath.Join(dir, proto.NamePrefix+"eeeeeeeeeeee"), 0o755); err != nil {
		t.Fatal(err)
	}

	pruneSuperseded(self)

	if exists(older) {
		t.Error("an older injected copy should have been removed")
	}
	for name, p := range map[string]string{"self": self, "newer copy": newer, "wrong length": wrongLen, "non-hex": wrongHex, "unrelated": unrelated, "directory": filepath.Join(dir, proto.NamePrefix+"eeeeeeeeeeee")} {
		if !exists(p) {
			t.Errorf("%s must not be removed", name)
		}
	}
}

func TestPruneSupersededDoesNothingUnlessRunningAsAnInjectedCopy(t *testing.T) {
	dir := t.TempDir()
	self := touch(t, dir, "not-an-agent-name", 0)
	older := touch(t, dir, proto.NamePrefix+"bbbbbbbbbbbb", 3*time.Hour)
	pruneSuperseded(self)
	if !exists(older) {
		t.Error("nothing may be pruned when the running binary is not named like an injected agent")
	}
}
