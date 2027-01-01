// Package fmtlsp is a language server that only formats. The editor gives it
// the text of each open file; when asked to format one, it pipes the text
// through a formatter command running in a container and answers with the
// lines that changed. It is how a formatter that lives in a container looks
// to an editor that can only run a command on the host (see
// docs/design-formatter-lsp.md).
//
// Which command formats a file, and in which container, comes from the
// project's config (package config): a file is matched by its name. The
// command is run by the helper in the container (package agent), which
// the server starts when the first format needs it. The command reads the
// text on standard input and prints the result on standard output.
package fmtlsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/framing"
	"github.com/stranger74x/ilmek/internal/hostpath"
	"github.com/stranger74x/ilmek/internal/linediff"
	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/trace"
)

// Target is a container the formatters run in, and how to reach it.
type Target struct {
	// Mapper turns a path on the host into one in the container.
	Mapper pathmap.Mapper
	Runner Runner
}

// Options is what one server needs to know.
type Options struct {
	// Project is the project's directory on the host. Only files inside it
	// are formatted.
	Project string
	// Rules say which command formats which files, and in which container
	// (see package config): the rule for a file is found by its name.
	Rules []config.FormatRule
	// Targets are the containers the rules name, by the name a rule has
	// for it (FormatRule.Container).
	Targets map[string]Target
	// Close, if set, is called when the server ends, to stop what the
	// Runners started.
	Close func()
}

// stderr is where problems are written, for the editor's log of the server
// (Helix: `:log-open`). A variable so that tests can read it.
var stderr io.Writer = os.Stderr

// Error codes of the LSP that the server uses.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeCancelled      = -32800
	codeContentChanged = -32801
	codeRequestFailed  = -32803
)

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// document is the editor's buffer as the server last heard of it.
type document struct {
	text    string
	version int
	gen     uint64 // server-internal monotonic generation: catches close+reopen or same-version edits
	// partial is set when the editor sent a change that is not the whole
	// text. The server asked for whole texts, so this is the editor not
	// listening; the text is no longer known and nothing is formatted.
	partial bool
}

type cancelEntry struct {
	uri    string
	cancel context.CancelFunc
}

type server struct {
	out io.Writer
	wmu sync.Mutex // one message at a time on out

	// What to run is known at the start (Serve) or learned from the editor's
	// initialize request (ServeLazy), when setup is not nil.
	setup    Setup
	mu       sync.Mutex // guards opts, ready, setupErr, docs, nextGen and cancels
	opts     Options
	ready    bool
	setupErr error
	nextGen  uint64

	ctx  context.Context // ends when the server does: stops formats in flight
	wg   sync.WaitGroup  // the formats in flight
	docs map[string]*document
	// cancels holds the way to stop each format in flight, by request id,
	// for $/cancelRequest and early invalidation on document changes.
	cancels map[string]*cancelEntry
}

// Setup learns what to run from the params of the editor's initialize
// request: where the project is, and so which container. An error is
// reported to the editor as the answer to initialize, and nothing is
// formatted afterwards.
type Setup func(initializeParams json.RawMessage) (Options, error)

// Serve talks LSP with an editor on in and out until the editor says exit or
// its side closes. It returns the exit code the LSP asks for: 0 when the
// editor shut the server down first, 1 when it did not.
func Serve(in io.Reader, out io.Writer, opts Options) int {
	return serve(in, out, nil, opts)
}

// ServeLazy is Serve for a server that finds out what to run when the editor
// sends initialize.
func ServeLazy(in io.Reader, out io.Writer, setup Setup) int {
	return serve(in, out, setup, Options{})
}

func serve(in io.Reader, out io.Writer, setup Setup, opts Options) int {
	return serveContext(context.Background(), in, out, setup, opts)
}

func serveContext(parent context.Context, in io.Reader, out io.Writer, setup Setup, opts Options) int {
	ctx, stop := context.WithCancel(parent)
	s := &server{
		out: out, ctx: ctx, setup: setup, opts: opts, ready: setup == nil,
		docs:    map[string]*document{},
		cancels: map[string]*cancelEntry{},
	}
	defer func() {
		stop() // formats in flight end, and answer, now
		done := make(chan struct{})
		go func() { s.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second): // a stuck write to a gone editor
		}
		s.mu.Lock()
		closeTargets := s.opts.Close
		s.mu.Unlock()
		if closeTargets != nil {
			closeTargets() // stops the helpers, and with them any command still running
		}
	}()

	type readMsg struct {
		body []byte
		err  error
	}
	msgs := make(chan readMsg)
	go func() {
		r := bufio.NewReader(in)
		for {
			body, err := framing.ReadMessage(r)
			select {
			case msgs <- readMsg{body: body, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	shutdown := false
	for {
		if ctx.Err() != nil {
			trace.Logf("received shutdown signal")
			return 0
		}
		var msg readMsg
		select {
		case <-ctx.Done():
			trace.Logf("received shutdown signal")
			return 0
		case msg = <-msgs:
		}
		if msg.err != nil {
			if errors.Is(msg.err, io.EOF) {
				trace.Logf("the editor closed its side")
				return 0
			}
			fmt.Fprintf(stderr, "ilmek format-lsp: reading from the editor: %v\n", msg.err)
			return 1
		}
		body := msg.body
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			s.reply(json.RawMessage("null"), nil, &rpcError{codeParseError, "could not read the message: " + err.Error()})
			continue
		}
		trimmedID := bytes.TrimSpace(m.ID)
		isRequest := len(trimmedID) > 0 && !bytes.Equal(trimmedID, []byte("null"))

		switch {
		case m.Method == "exit":
			if shutdown {
				return 0
			}
			return 1
		case shutdown && isRequest:
			s.reply(m.ID, nil, &rpcError{codeInvalidRequest, "the server is shutting down"})
		case m.Method == "initialize" && isRequest:
			if err := s.initialize(m.Params); err != nil {
				fmt.Fprintf(stderr, "ilmek format-lsp: %v\n", err)
				s.reply(m.ID, nil, fail("%v", err))
				continue
			}
			s.reply(m.ID, json.RawMessage(initializeResult), nil)
		case m.Method == "shutdown" && isRequest:
			shutdown = true
			s.reply(m.ID, json.RawMessage("null"), nil)
		case m.Method == "textDocument/didOpen":
			s.didOpen(m.Params)
		case m.Method == "textDocument/didChange":
			s.didChange(m.Params)
		case m.Method == "textDocument/didClose":
			s.didClose(m.Params)
		case m.Method == "textDocument/formatting" && isRequest:
			s.startFormat(m.ID, m.Params)
		case m.Method == "$/cancelRequest":
			s.cancel(m.Params)
		case isRequest:
			s.reply(m.ID, nil, &rpcError{codeMethodNotFound, "method not found: " + m.Method})
		default:
			// A notification we do not know (initialized, configuration
			// changes, ...): the LSP says to ignore it.
		}
	}
}

// What the server can do: whole-file text sync, and formatting.
const initializeResult = `{"capabilities":{"textDocumentSync":{"openClose":true,"change":1},` +
	`"documentFormattingProvider":true},"serverInfo":{"name":"ilmek format-lsp"}}`

// initialize does what the editor's initialize request is for: learn what to
// run, when that was left to it.
func (s *server) initialize(params json.RawMessage) error {
	if s.setup == nil {
		return nil
	}
	opts, err := s.setup(params)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.setupErr = err
		return err
	}
	var stale func()
	if s.ready {
		stale = s.opts.Close // a repeated initialize: don't leak the first one's helpers
	}
	s.opts, s.ready, s.setupErr = opts, true, nil
	if stale != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			stale()
		}()
	}
	return nil
}

// options is what to run, or an error that says why it is not known.
func (s *server) options() (Options, *rpcError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.ready:
		return s.opts, nil
	case s.setupErr != nil:
		return Options{}, fail("the formatter could not be set up: %v", s.setupErr)
	}
	return Options{}, fail("the editor asked for a format before it sent initialize")
}

func (s *server) reply(id json.RawMessage, result json.RawMessage, e *rpcError) {
	body, err := json.Marshal(response{JSONRPC: "2.0", ID: id, Result: result, Error: e})
	if err != nil {
		fmt.Fprintf(stderr, "ilmek format-lsp: %v\n", err)
		return
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := framing.WriteMessage(s.out, body); err != nil {
		fmt.Fprintf(stderr, "ilmek format-lsp: writing to the editor: %v\n", err)
	}
}

func (s *server) didOpen(params json.RawMessage) {
	var p struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
			Text    string `json:"text"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(params, &p) != nil || p.TextDocument.URI == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextGen++
	s.docs[p.TextDocument.URI] = &document{
		text:    p.TextDocument.Text,
		version: p.TextDocument.Version,
		gen:     s.nextGen,
	}
	s.cancelURI(p.TextDocument.URI)
}

func (s *server) didChange(params json.RawMessage) {
	var p struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Range *json.RawMessage `json:"range"`
			Text  string           `json:"text"`
		} `json:"contentChanges"`
	}
	if json.Unmarshal(params, &p) != nil || len(p.ContentChanges) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.docs[p.TextDocument.URI]
	if d == nil {
		return // a change to a file we never heard of: the formatting request will say so
	}
	s.nextGen++
	d.gen = s.nextGen
	d.version = p.TextDocument.Version
	last := p.ContentChanges[len(p.ContentChanges)-1]
	// With whole-text sync every change is the whole text and only the last
	// one counts. A change with a range is not that.
	d.partial = last.Range != nil
	if !d.partial {
		d.text = last.Text
	}
	s.cancelURI(p.TextDocument.URI)
}

func (s *server) didClose(params json.RawMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, p.TextDocument.URI)
	s.cancelURI(p.TextDocument.URI)
}

// cancelURI cancels any in-flight formatting requests for uri because their
// output is already stale. Caller holds s.mu.
func (s *server) cancelURI(uri string) {
	for _, entry := range s.cancels {
		if entry.uri == uri {
			entry.cancel()
		}
	}
}

func canonicalID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return "s:" + s
		}
	}
	return "r:" + string(trimmed)
}

func (s *server) cancel(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry := s.cancels[canonicalID(p.ID)]; entry != nil {
		entry.cancel()
	}
}

// startFormat answers a formatting request. The formatter runs in its own
// goroutine, so that the server keeps reading: a cancel, or the editor
// exiting, must be heard while the formatter runs.
func (s *server) startFormat(id, params json.RawMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" {
		s.reply(id, nil, &rpcError{codeInvalidParams, "a formatting request without a file"})
		return
	}
	uri := p.TextDocument.URI

	s.mu.Lock()
	var snap document
	d := s.docs[uri]
	if d != nil {
		snap = *d
	}
	ctx, cancel := context.WithCancel(s.ctx)
	key := canonicalID(id)
	entry := &cancelEntry{uri: uri, cancel: cancel}
	s.cancels[key] = entry
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			if s.cancels[key] == entry {
				delete(s.cancels, key)
			}
			s.mu.Unlock()
			cancel()
		}()

		var edits []textEdit
		var rerr *rpcError
		if d == nil {
			rerr = fail("%s is not open in the formatter (the editor never sent it)", uri)
		} else {
			edits, rerr = s.format(ctx, uri, snap)
		}
		if d != nil && (rerr == nil || rerr.Code == codeCancelled) {
			// The edits are for the text the formatter saw. If the buffer
			// has moved on (or was closed/reopened, including when didChange
			// cancelled this in-flight format), say so and let the editor ask again.
			s.mu.Lock()
			cur := s.docs[uri]
			moved := cur != d || cur.gen != snap.gen || cur.version != snap.version || cur.partial != snap.partial
			s.mu.Unlock()
			if moved {
				rerr = &rpcError{codeContentChanged, "the file changed while it was being formatted"}
			}
		}
		if rerr != nil {
			if rerr.Code != codeContentChanged && rerr.Code != codeCancelled {
				fmt.Fprintf(stderr, "ilmek format-lsp: %s\n", rerr.Message)
			}
			s.reply(id, nil, rerr)
			return
		}
		result, err := json.Marshal(edits)
		if err != nil {
			s.reply(id, nil, fail("could not encode the edits: %v", err))
			return
		}
		s.reply(id, result, nil)
	}()
}

func fail(format string, args ...any) *rpcError {
	return &rpcError{codeRequestFailed, fmt.Sprintf(format, args...)}
}

// format runs the formatter on the text of one file and returns the edits
// that turn the text into its output. Whatever goes wrong is an error and
// no edits: the buffer is never changed by a failure.
func (s *server) format(ctx context.Context, uri string, doc document) ([]textEdit, *rpcError) {
	o, rerr := s.options()
	if rerr != nil {
		return nil, rerr
	}
	hostPath, err := fileURIPath(uri)
	if err != nil {
		return nil, fail("%v", err)
	}
	if !within(hostPath, o.Project) {
		return nil, fail("%s is outside the project (%s): this formatter handles one project per editor session", hostPath, o.Project)
	}
	base := path.Base(hostPath)
	rule, err := config.FormatterFor(o.Rules, base)
	if err != nil {
		return nil, fail("%v", err)
	}
	target, ok := o.Targets[rule.Container]
	if !ok {
		return nil, fail("no container %q is set up for %s", rule.Container, rule.Section)
	}
	if doc.partial {
		return nil, fail("the editor sent part of a change, and this formatter only understands whole files")
	}
	if hasLoneCR(doc.text) {
		return nil, fail("%s has a carriage return that is not part of a line ending: not supported", base)
	}

	ctrPath := target.Mapper.ToContainer(hostPath)

	// The commands run one after the other, each on the output of the one
	// before. Nothing is applied unless every one of them succeeds, and the
	// time limit is for the whole chain.
	timeout := rule.Timeout
	if timeout <= 0 {
		timeout = config.DefaultFormatTimeout
	}
	start := time.Now()
	deadline := start.Add(timeout)
	var took time.Duration
	text := []byte(doc.text)
	for i, step := range rule.Steps {
		name := path.Base(step[0])
		if len(rule.Steps) > 1 {
			name = fmt.Sprintf("%s (step %d of %d)", name, i+1, len(rule.Steps))
		}
		argv := make([]string, len(step))
		copyOf := ""
		for j, a := range step {
			argv[j] = strings.ReplaceAll(a, "{path}", ctrPath)
			if j > 0 && strings.Contains(a, "{file}") {
				copyOf = ctrPath // a command that edits a file in place: the helper makes the copy
			}
		}
		remaining := time.Until(deadline)
		if remaining < agent.MinRunTimeout { // less than the helper can be given
			return nil, fail("%s was not started: the %s for the whole format was used up", name, timeout)
		}

		stepStart := time.Now()
		stepCtx, stepCancel := context.WithDeadline(ctx, deadline)
		res, err := target.Runner.Run(stepCtx, Request{Argv: argv, Dir: target.Mapper.C, CopyOf: copyOf, Stdin: text, Timeout: remaining})
		stepCancel()
		took += time.Since(stepStart)
		switch {
		case ctx.Err() != nil: // the editor cancelled, or is gone
			return nil, &rpcError{codeCancelled, "cancelled"}
		case errors.Is(err, context.DeadlineExceeded):
			msg := fmt.Sprintf("%s did not finish within %s and was stopped", name, timeout)
			if x := excerpt(res.Stderr, target.Mapper, hostPath); x != "" {
				msg += ": " + x
			}
			return nil, fail("%s", msg)
		case err != nil:
			return nil, fail("%s: %v", name, err)
		case res.ExitCode != 0:
			msg := fmt.Sprintf("%s failed (exit %d)", name, res.ExitCode)
			if x := excerpt(res.Stderr, target.Mapper, hostPath); x != "" {
				msg += ": " + x
			}
			return nil, fail("%s", msg)
		case !utf8.Valid(res.Stdout):
			return nil, fail("%s printed output that is not valid UTF-8; the file was left alone", name)
		case hasLoneCR(string(res.Stdout)):
			return nil, fail("%s printed a lone carriage return; the file was left alone", name)
		case len(bytes.TrimSpace(res.Stdout)) == 0 && len(bytes.TrimSpace(text)) != 0:
			return nil, fail("%s printed nothing for a file that has text; the file was left alone (does it read its standard input?)", name)
		}
		if len(res.Stderr) > 0 {
			trace.Logf("%s said on stderr: %s", name, excerpt(res.Stderr, target.Mapper, hostPath))
		}
		text = res.Stdout
	}
	diffStart := time.Now()
	formatted := preserveCRLF(doc.text, string(text))
	var (
		edits    []linediff.Edit
		lspEdits []textEdit
	)
	if doc.text == formatted {
		lspEdits = []textEdit{}
	} else {
		oldLines := linediff.Lines(doc.text)
		edits = linediff.DiffLines(oldLines, linediff.Lines(formatted))
		lspEdits = textEditsFromLines(oldLines, edits)
	}
	trace.Logf("formatted %s in %s (%d command(s) %s, diff %s): %d edits", base,
		time.Since(start).Round(time.Millisecond), len(rule.Steps), took.Round(time.Millisecond),
		time.Since(diffStart).Round(time.Microsecond), len(edits))
	return lspEdits, nil
}

// excerpt is the start of a formatter's standard error as one short line for
// the editor's status line, with the container's paths made the host's, and
// the name formatters give their standard input made the file's.
func excerpt(raw []byte, m pathmap.Mapper, file string) string {
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
		if len(lines) == 3 {
			break
		}
	}
	text := strings.Join(lines, " | ")
	if m.C != "" && m.H != "" {
		text = strings.ReplaceAll(text, m.C+"/", m.H+"/")
	}
	text = strings.ReplaceAll(text, "<standard input>", file)
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + "…"
	}
	return text
}

// fileURIPath is the path in a file: URI, in internal slash form.
func fileURIPath(uri string) (string, error) {
	return fileURIPathWithFlavor(uri, hostpath.Native())
}

func fileURIPathWithFlavor(uri string, f hostpath.Flavor) (string, error) {
	p, err := f.ParseFileURI(uri)
	if err != nil {
		return "", fmt.Errorf("%q is not a file on this machine, so this formatter cannot format it", uri)
	}
	return p, nil
}

// within reports whether p (in slash form) is root or inside it, by whole path
// segments, using the host OS's path flavor (handling Windows drive paths and
// case-insensitive filesystems on Windows/macOS).
func within(p, root string) bool {
	return withinWithFlavor(p, root, hostpath.Native())
}

func withinWithFlavor(p, root string, f hostpath.Flavor) bool {
	if root == "" {
		return false
	}
	if f.IsWindows() && f.LooksLikeNativeAbs(root) {
		if slash, err := f.FromNative(root); err == nil {
			root = slash
		}
	}
	return f.HasPrefix(p, root)
}

// hasLoneCR reports whether text has a "\r" that is not followed by "\n".
// The LSP counts it as a line ending, and the line diff does not.
func hasLoneCR(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] == '\r' && (i+1 == len(text) || text[i+1] != '\n') {
			return true
		}
	}
	return false
}
