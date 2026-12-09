package fmtlsp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/framing"
	"github.com/stranger74x/ilmek/internal/pathmap"
)

// reply is a message the server sent.
type reply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

// client plays the editor: it writes requests and notifications and reads
// what comes back.
type client struct {
	t      *testing.T
	w      io.Writer
	msgs   chan reply
	nextID int
}

func newClient(t *testing.T, w io.Writer, r io.Reader) *client {
	c := &client{t: t, w: w, msgs: make(chan reply, 64)}
	go func() {
		defer close(c.msgs)
		br := bufio.NewReader(r)
		for {
			body, err := framing.ReadMessage(br)
			if err != nil {
				return
			}
			var m reply
			if json.Unmarshal(body, &m) != nil {
				t.Errorf("the server sent something that is not JSON: %q", body)
				return
			}
			c.msgs <- m
		}
	}()
	return c
}

func (c *client) send(v any) {
	c.t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := framing.WriteMessage(c.w, body); err != nil {
		c.t.Fatalf("writing to the server: %v", err)
	}
}

func (c *client) notify(method string, params any) {
	c.t.Helper()
	c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// start sends a request and returns its id.
func (c *client) start(method string, params any) int {
	c.t.Helper()
	c.nextID++
	c.send(map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method, "params": params})
	return c.nextID
}

// wait returns the answer to request id.
func (c *client) wait(id int) reply {
	c.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m, ok := <-c.msgs:
			if !ok {
				c.t.Fatalf("the server's output ended while waiting for answer %d", id)
			}
			if string(m.ID) == itoa(id) {
				return m
			}
		case <-deadline:
			c.t.Fatalf("no answer to request %d", id)
		}
	}
}

func (c *client) call(method string, params any) reply {
	c.t.Helper()
	return c.wait(c.start(method, params))
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (c *client) open(uri, text string) {
	c.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
		"uri": uri, "languageId": "go", "version": 1, "text": text}})
}

func (c *client) change(uri string, version int, text string) {
	c.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": version},
		"contentChanges": []any{map[string]any{"text": text}}})
}

func (c *client) startFormat(uri string) int {
	return c.start("textDocument/formatting", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"options":      map[string]any{"tabSize": 4, "insertSpaces": true}})
}

// edits decodes an answer that is a list of edits, failing on an error.
func edits(t *testing.T, r reply) []textEdit {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("the server answered with an error: %+v", r.Error)
	}
	var out []textEdit
	if err := json.Unmarshal(r.Result, &out); err != nil {
		t.Fatalf("not a list of edits: %s", r.Result)
	}
	if out == nil {
		t.Fatalf("the answer is %s, not a list", r.Result)
	}
	return out
}

// applyLSP applies edits the way an editor does, written from the LSP's
// rules and not from how the server makes them: a line ends at "\n", "\r\n"
// or "\r"; a column counts UTF-16 units and stops at the end of the line's
// text; a line past the end is the end of the text.
func applyLSP(t *testing.T, text string, edits []textEdit) string {
	t.Helper()
	type line struct{ start, end int } // the line's own text, without its ending
	var lines []line
	for i := 0; ; {
		j := i
		for j < len(text) && text[j] != '\n' && text[j] != '\r' {
			j++
		}
		lines = append(lines, line{i, j})
		if j >= len(text) {
			break
		}
		if text[j] == '\r' && j+1 < len(text) && text[j+1] == '\n' {
			j++
		}
		i = j + 1
	}
	offset := func(p position) int {
		if p.Line >= len(lines) {
			return len(text)
		}
		l, units := lines[p.Line], 0
		for i, r := range text[l.start:l.end] {
			if units >= p.Character {
				return l.start + i
			}
			units++
			if r >= 0x10000 {
				units++
			}
		}
		return l.end
	}
	sorted := append([]textEdit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return offset(sorted[i].Range.Start) < offset(sorted[j].Range.Start)
	})
	var sb strings.Builder
	at := 0
	for _, e := range sorted {
		s, en := offset(e.Range.Start), offset(e.Range.End)
		if s < at || en < s {
			t.Fatalf("edits overlap or run backwards: %+v", e)
		}
		sb.WriteString(text[at:s])
		sb.WriteString(e.NewText)
		at = en
	}
	sb.WriteString(text[at:])
	return sb.String()
}

// fakeRunner is a Runner that does what a test says and records its calls.
type fakeRunner struct {
	mu    sync.Mutex
	calls []Request
	fn    func(ctx context.Context, r Request) (Result, error)
}

func (f *fakeRunner) Run(ctx context.Context, r Request) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, r)
	f.mu.Unlock()
	return f.fn(ctx, r)
}

func (f *fakeRunner) last() Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return Request{}
	}
	return f.calls[len(f.calls)-1]
}

// upper "formats" by turning the text to upper case.
func upper(_ context.Context, r Request) (Result, error) {
	return Result{Stdout: []byte(strings.ToUpper(string(r.Stdin)))}, nil
}

const projectURI = "file:///home/u/proj/"

func testOptions(run Runner) Options {
	return Options{
		Project: "/home/u/proj",
		Rules: []config.FormatRule{{
			Route:   config.Route{Container: "box", Mount: "/ws/proj"},
			Pattern: "*", Steps: [][]string{{"fmt", "{path}"}}, Timeout: 5 * time.Second,
			Source: config.SourceProject, Section: "[box.format]",
		}},
		Targets: map[string]Target{"box": {Mapper: pathmap.New("/home/u/proj", "/ws/proj", "/cache"), Runner: run}},
	}
}

// session is a running server and the editor's end of it, over in-process
// pipes. Tests of how the server ends use a real process instead (see
// e2e_test.go), because a pipe made here can be closed under a read and the
// one an editor hands a child cannot.
type session struct {
	*client
	toServer *io.PipeWriter
	code     chan int
}

func startServer(t *testing.T, opts Options) *session {
	t.Helper()
	return startWith(t, func(in io.Reader, out io.Writer) int { return Serve(in, out, opts) })
}

// startLazy is startServer for a server that learns what to run from
// initialize.
func startLazy(t *testing.T, setup Setup) *session {
	t.Helper()
	return startWith(t, func(in io.Reader, out io.Writer) int { return ServeLazy(in, out, setup) })
}

func startWith(t *testing.T, serve func(io.Reader, io.Writer) int) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &session{client: newClient(t, inW, outR), toServer: inW, code: make(chan int, 1)}
	go func() {
		s.code <- serve(inR, outW)
		outW.Close()
	}()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-s.code:
		case <-time.After(5 * time.Second):
			t.Error("the server did not end when its input closed")
		}
	})
	return s
}

// exitCode waits for the server to end and returns its code.
func (s *session) exitCode() int {
	s.t.Helper()
	select {
	case c := <-s.code:
		s.code <- c // for the cleanup
		return c
	case <-time.After(5 * time.Second):
		s.t.Fatal("the server did not end")
		return -1
	}
}
