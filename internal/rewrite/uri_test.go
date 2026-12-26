package rewrite

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/trace"
)

func TestBodyToContainer(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///home/user/proj/main.go","languageId":"go"}}}`)
	got := string(Body(body, m, ToContainer))
	want := `{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///workspace/main.go","languageId":"go"}}}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBodyToHostOutsideProject(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"uri":"file:///usr/include/stdio.h"}`)
	got := string(Body(body, m, ToHost))
	if !strings.Contains(got, "file:///proc/4242/root/usr/include/stdio.h") {
		t.Errorf("got %s", got)
	}
}

func TestBodyPercentEncodedSpace(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"uri":"file:///home/user/proj/my%20file.go"}`)
	got := string(Body(body, m, ToContainer))
	want := `{"uri":"file:///workspace/my%20file.go"}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBodyURIAdjacentToEscapedQuoteInJSON(t *testing.T) {
	// Regression test: a naive "stop at the next unescaped-looking quote"
	// scanner can be fooled by an escaped quote appearing right after the
	// URI (e.g. in a sibling field's value), truncating or corrupting the
	// rewrite. The URI itself here is ordinary, but it sits next to a
	// string value containing an escaped quote and an escaped backslash to
	// make sure boundary-finding for BOTH strings is escape-aware.
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"uri":"file:///home/user/proj/main.go","detail":"says \"hi\" via C:\\path"}`)
	got := string(Body(body, m, ToContainer))
	want := `{"uri":"file:///workspace/main.go","detail":"says \"hi\" via C:\\path"}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBodyURIContainingEscapedQuote(t *testing.T) {
	// A pathological but valid case: the file path itself contains a
	// double quote character, so the JSON string has an escaped quote
	// inside the URI value itself. Must not be treated as the string's end.
	m := pathmap.New(`/home/user/proj`, "/workspace", "/proc/4242/root")
	body := []byte(`{"uri":"file:///home/user/proj/weird\"name.go"}`)
	got := string(Body(body, m, ToContainer))
	want := `{"uri":"file:///workspace/weird\"name.go"}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBodyDoesNotRewriteMidStringOccurrence(t *testing.T) {
	// The whole reason matching is anchored on a preceding quote (`"file://`,
	// not a bare `file://` substring search) is to avoid mistaking prose
	// that merely mentions a file:// URI - e.g. inside hover/documentation
	// markdown - for an actual path field. A string that CONTAINS
	// "file://" partway through, rather than starting with it, must be
	// left completely untouched.
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"contents":{"kind":"markdown","value":"See file:///home/user/proj/example.go for reference"}}`)
	got := string(Body(body, m, ToContainer))
	if got != string(body) {
		t.Errorf("mid-string file:// mention was rewritten, want untouched:\ngot  %s\nwant %s", got, body)
	}
}

func TestBodyRoundTripThroughMaterializedCache(t *testing.T) {
	// End-to-end version of pathmap's own round-trip test, but exercised
	// through the actual JSON-RPC rewrite path (rewrite.Body), which is
	// what really runs in the shim: an incoming message references a file
	// outside the project (e.g. /usr/include/stdio.h), gets materialized
	// into the cache and rewritten to that cache path for the editor; a
	// later outgoing message referencing that exact cache path must
	// resolve back to the original container-native /usr/... path.
	m := pathmap.New("/home/user/proj", "/workspace", "/tmp/ilmek-cache/mycontainer")
	var materializedFor string
	m.Materialize = func(containerPath string) (string, error) {
		materializedFor = containerPath
		return "/tmp/ilmek-cache/mycontainer" + containerPath, nil
	}

	incoming := []byte(`{"uri":"file:///usr/include/stdio.h"}`)
	toEditor := Body(incoming, m, ToHost)
	wantToEditor := `{"uri":"file:///tmp/ilmek-cache/mycontainer/usr/include/stdio.h"}`
	if string(toEditor) != wantToEditor {
		t.Fatalf("incoming rewrite got %s, want %s", toEditor, wantToEditor)
	}
	if materializedFor != "/usr/include/stdio.h" {
		t.Fatalf("Materialize called with %q, want /usr/include/stdio.h", materializedFor)
	}

	// Editor later references that exact cached file back to the LSP
	// (e.g. hovering inside it) - must resolve to the real container path,
	// NOT stay as a /tmp path the container knows nothing about.
	outgoing := []byte(`{"uri":"file:///tmp/ilmek-cache/mycontainer/usr/include/stdio.h"}`)
	toContainer := Body(outgoing, m, ToContainer)
	wantToContainer := `{"uri":"file:///usr/include/stdio.h"}`
	if string(toContainer) != wantToContainer {
		t.Errorf("outgoing rewrite got %s, want %s", toContainer, wantToContainer)
	}
}

func TestBodyMultipleURIsAndUntouchedJSON(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"rootUri":"file:///home/user/proj","workspaceFolders":[{"uri":"file:///home/user/proj","name":"proj"}],"other":"file not a uri here"}`)
	got := string(Body(body, m, ToContainer))
	if strings.Count(got, "file:///workspace") != 2 {
		t.Errorf("expected two rewritten URIs, got %s", got)
	}
	if !strings.Contains(got, `"other":"file not a uri here"`) {
		t.Errorf("non-URI content was mangled: %s", got)
	}
}

func TestStripProcessID(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"compact",
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":12345,"rootUri":"file:///home/u/p"}}`,
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":null,"rootUri":"file:///home/u/p"}}`},
		{"spaced",
			`{"params":{"processId": 12345 ,"rootUri":"x"}}`,
			`{"params":{"processId": null ,"rootUri":"x"}}`},
		{"already null",
			`{"params":{"processId":null,"rootUri":"x"}}`,
			`{"params":{"processId":null,"rootUri":"x"}}`},
		{"last field before close brace",
			`{"params":{"rootUri":"x","processId":999}}`,
			`{"params":{"rootUri":"x","processId":null}}`},
		{"no processId at all",
			`{"jsonrpc":"2.0","result":{}}`,
			`{"jsonrpc":"2.0","result":{}}`},
		{"newline/tab whitespace",
			"{\"params\":{\"processId\":\n\t12345,\"rootUri\":\"x\"}}",
			"{\"params\":{\"processId\":\n\tnull,\"rootUri\":\"x\"}}"},
		{"negative number",
			`{"params":{"processId":-1,"rootUri":"x"}}`,
			`{"params":{"processId":null,"rootUri":"x"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := string(StripProcessID([]byte(c.in), ToContainer))
			if got != c.want {
				t.Errorf("\n got:  %q\n want: %q", got, c.want)
			}
			unchanged := string(StripProcessID([]byte(c.in), ToHost))
			if unchanged != c.in {
				t.Errorf("ToHost mutated body:\n got:  %q\n want: %q", unchanged, c.in)
			}
		})
	}
}

func TestBodyStripsProcessIDOnlyOnFirstToContainerMessage(t *testing.T) {
	firstToContainerMessage = true
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")

	first := `{"jsonrpc":"2.0","method":"initialize","params":{"processId":12345,"rootUri":"file:///home/user/proj"}}`
	out := string(Body([]byte(first), m, ToContainer))
	if !strings.Contains(out, `"processId":null`) {
		t.Fatalf("first ToContainer message: processId not nulled: %s", out)
	}

	second := `{"jsonrpc":"2.0","method":"textDocument/hover","params":{"processId":99999}}`
	out2 := string(Body([]byte(second), m, ToContainer))
	if !strings.Contains(out2, `"processId":99999`) {
		t.Fatalf("second ToContainer message was mutated: %s", out2)
	}

	firstToContainerMessage = true
	hostMsg := `{"processId":123}`
	out3 := string(Body([]byte(hostMsg), m, ToHost))
	if out3 != hostMsg {
		t.Fatalf("ToHost mutated: got %q", out3)
	}
	if !firstToContainerMessage {
		t.Fatalf("ToHost call incorrectly consumed the first-message flag")
	}
}

func TestIsEscapedQuote(t *testing.T) {
	tests := []struct {
		body string
		at   int // index of the quote under test
		want bool
	}{
		{`:"x`, 1, false},  // plain opening quote
		{`\"x`, 1, true},   // \"  -> escaped
		{`\\"x`, 2, false}, // \\" -> escaped backslash, then a real quote
		{`\\\"x`, 3, true}, // \\\" -> escaped backslash, then an escaped quote
		{`"x`, 0, false},   // start of input
	}
	for _, tt := range tests {
		if got := isEscapedQuote([]byte(tt.body), tt.at); got != tt.want {
			t.Errorf("isEscapedQuote(%q, %d) = %v, want %v", tt.body, tt.at, got, tt.want)
		}
	}
}

// materializeSpy counts Materialize calls so tests can assert that text
// which merely contains an escaped-quote-then-file:// sequence never
// reaches the container engine.
func materializeSpy(m *pathmap.Mapper) *[]string {
	var calls []string
	m.Materialize = func(p string) (string, error) {
		calls = append(calls, p)
		return "/cache" + p, nil
	}
	return &calls
}

func TestBodyEscapedQuoteBeforeFileSchemeIsNotAURI(t *testing.T) {
	// Regression test, shaped like a gopls window/logMessage: the text
	// quotes a file:// URI (an ESCAPED quote followed by file://) and goes
	// on for several more lines. The scanner used to take that escaped
	// quote for the start of a URI string and treat the whole rest of the
	// message text as a path - materializing garbage and corrupting the log.
	m := pathmap.New("/home/user/proj", "/workspace", "/cache")
	calls := materializeSpy(&m)
	body := []byte(`{"jsonrpc":"2.0","method":"window/logMessage","params":{"type":3,` +
		`"message":"Initializing workspace\n\tdirectory=\"file:///workspace\"\n` +
		`\tgo_version=\"go1.27\"\n\tenv={GOROOT:/usr/local/go GOMODCACHE:/go/pkg/mod}"}}`)

	for _, dir := range []Direction{ToHost, ToContainer} {
		got := Body(body, m, dir)
		if string(got) != string(body) {
			t.Errorf("dir %v: message text was modified:\ngot  %s\nwant %s", dir, got, body)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("Materialize called for non-URI text: %q", *calls)
	}
}

func TestBodyRewritesLocalhostFileURI(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/cache")

	in := `{"uri":"file://localhost/home/user/proj/main.go"}`
	want := `{"uri":"file://localhost/workspace/main.go"}`
	if got := string(Body([]byte(in), m, ToContainer)); got != want {
		t.Errorf("ToContainer:\ngot  %s\nwant %s", got, want)
	}

	back := `{"uri":"file://localhost/workspace/main.go"}`
	wantBack := `{"uri":"file://localhost/home/user/proj/main.go"}`
	if got := string(Body([]byte(back), m, ToHost)); got != wantBack {
		t.Errorf("ToHost:\ngot  %s\nwant %s", got, wantBack)
	}

	// Non-localhost authority is not a local path and must be left alone.
	remote := `{"uri":"file://otherhost/home/user/proj/main.go"}`
	if got := string(Body([]byte(remote), m, ToContainer)); got != remote {
		t.Errorf("remote authority was modified: %s", got)
	}
}

func TestBodyDocumentTextQuotingAURIIsLeftAlone(t *testing.T) {
	// Editor->LSP direction: a source file whose own string literal holds a
	// host-project file:// URI. Only the real "uri" field may be rewritten;
	// the document text (sent to the LSP verbatim) must not be touched.
	m := pathmap.New("/home/user/proj", "/workspace", "/cache")
	body := []byte(`{"textDocument":{"uri":"file:///home/user/proj/a.go",` +
		`"text":"u := \"file:///home/user/proj/b.go\"\n"}}`)
	got := string(Body(body, m, ToContainer))
	want := `{"textDocument":{"uri":"file:///workspace/a.go",` +
		`"text":"u := \"file:///home/user/proj/b.go\"\n"}}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBodyStringWithControlCharsIsNotAURI(t *testing.T) {
	// A string that does start with file:// but carries a raw newline is
	// prose, not a URI: pass it through, never materialize it.
	m := pathmap.New("/home/user/proj", "/workspace", "/cache")
	calls := materializeSpy(&m)
	body := []byte(`{"message":"file:///usr/include/stdio.h\nfailed to load"}`)
	if got := Body(body, m, ToHost); string(got) != string(body) {
		t.Errorf("got  %s\nwant %s", got, body)
	}
	if len(*calls) != 0 {
		t.Errorf("Materialize called: %q", *calls)
	}
}

func TestBodyPercentEncodedControlCharsAreNotPaths(t *testing.T) {
	// %0A decodes to a newline: such a URI is text, not a file. It must reach
	// neither Materialize nor be rewritten, in either direction.
	m := pathmap.New("/home/user/proj", "/workspace", "/cache")
	calls := materializeSpy(&m)
	for _, uri := range []string{
		`file:///usr/include/a%0Ab.h`,
		`file:///workspace/a%09b.go`,
		`file:///home/user/proj/a%00b.go`,
	} {
		body := []byte(`{"uri":"` + uri + `"}`)
		for _, dir := range []Direction{ToHost, ToContainer} {
			if got := Body(body, m, dir); string(got) != string(body) {
				t.Errorf("dir %v: %s was rewritten to %s", dir, body, got)
			}
		}
	}
	if len(*calls) != 0 {
		t.Errorf("Materialize called for non-paths: %q", *calls)
	}
}

// A URI is only rewritten where the path mapping changes it. The rest keeps
// the spelling its sender gave it - clients and servers disagree about which
// characters to percent-encode, and either would get back a URI that is not
// what it sent.
func TestBodyKeepsSpellingOfTheUnchangedPart(t *testing.T) {
	m := pathmap.New("/home/u/My Projects", "/workspace/x", "/cache/c")
	cases := []struct {
		name, in, dir, want string
	}{
		{
			"parentheses stay literal next to an encoded space",
			`{"uri":"file:///home/u/My%20Projects/app/(auth)/a%20b.go"}`, "c",
			`{"uri":"file:///workspace/x/app/(auth)/a%20b.go"}`,
		},
		{
			"encoded brackets stay encoded, parentheses stay literal",
			`{"uri":"file:///workspace/x/(g)/%5Bid%5D.go"}`, "h",
			`{"uri":"file:///home/u/My%20Projects/(g)/%5Bid%5D.go"}`,
		},
		{
			"a stray percent sign is not turned into %25",
			`{"uri":"file:///workspace/x/100%.go"}`, "h",
			`{"uri":"file:///home/u/My%20Projects/100%.go"}`,
		},
		{
			"a new prefix that needs it is encoded even if the sender wrote no percent",
			`{"uri":"file:///workspace/x/a.go"}`, "h",
			`{"uri":"file:///home/u/My%20Projects/a.go"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := ToContainer
			if tc.dir == "h" {
				dir = ToHost
			}
			if got := string(Body([]byte(tc.in), m, dir)); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestBodyLeavesUntranslatedURIsByteIdentical(t *testing.T) {
	m := pathmap.New("/home/u/proj", "/workspace", "/cache/c")
	for _, in := range []string{
		`{"uri":"file:///usr/include/a%20b(c)&.h"}`, // not under H or R: nothing to translate
		`{"uri":"file:///usr\/include\/x.h"}`,       // JSON escapes the sender chose
		`{"uri":"file:///a%0Ab"}`,                   // not a path at all
	} {
		if got := string(Body([]byte(in), m, ToContainer)); got != in {
			t.Errorf("changed:\n in: %s\nout: %s", in, got)
		}
	}
}

func TestBodyRoundTripKeepsAnInProjectURI(t *testing.T) {
	m := pathmap.New("/home/u/proj", "/workspace/proj", "/cache/c")
	in := `{"uri":"file:///home/u/proj/src/(app)/%5Bid%5D/page%20x(1).tsx"}`
	back := Body(Body([]byte(in), m, ToContainer), m, ToHost)
	if string(back) != in {
		t.Errorf("round trip changed it:\n in: %s\nout: %s", in, back)
	}
}

// A message with nothing to translate is passed on as it is - not copied.
// Most of what flows through (completions, semantic tokens) is like that,
// and it can be large.
func TestBodyWithoutURIIsNotCopied(t *testing.T) {
	firstToContainerMessage = false
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"jsonrpc":"2.0","id":1,"result":{"items":[1,2,3]}}`)
	for _, dir := range []Direction{ToContainer, ToHost} {
		if got := Body(body, m, dir); &got[0] != &body[0] || len(got) != len(body) {
			t.Errorf("direction %d: the body was copied or changed: %s", dir, got)
		}
	}
	if n := testing.AllocsPerRun(100, func() { Body(body, m, ToHost) }); n != 0 {
		t.Errorf("%v allocations for a body with no URI, want 0", n)
	}
}

// The processId fix must not depend on the message holding a URI: skipping
// the scan for a body without one must not skip it too.
func TestProcessIDIsNulledWhenTheFirstMessageHasNoURI(t *testing.T) {
	firstToContainerMessage = true
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	body := []byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"processId":4242,"capabilities":{}}}`)
	want := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"processId":null,"capabilities":{}}}`
	if got := string(Body(body, m, ToContainer)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// The initialize request carries the project root twice: as rootUri, which
// the URI scan translates, and as rootPath, a plain path it cannot see. A
// server that reads rootPath (pyright does) must get the container's path.
func TestRootPathIsTranslatedInTheFirstMessage(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	for name, c := range map[string]struct{ in, want string }{
		"under the project":   {`"rootPath":"/home/user/proj"`, `"rootPath":"/workspace"`},
		"a sub directory":     {`"rootPath": "/home/user/proj/sub dir"`, `"rootPath": "/workspace/sub dir"`},
		"outside the project": {`"rootPath":"/somewhere/else"`, `"rootPath":"/somewhere/else"`},
		"null":                {`"rootPath":null`, `"rootPath":null`},
		"not there":           {`"rootUri":null`, `"rootUri":null`},
		"not a string":        {`"rootPath":5`, `"rootPath":5`},
		"cut off":             {`"rootPath":"/home/user/proj`, `"rootPath":"/home/user/proj`},
	} {
		firstToContainerMessage = true
		body := `{"method":"initialize","params":{"processId":7,` + c.in + `,"capabilities":{}}}`
		want := `{"method":"initialize","params":{"processId":null,` + c.want + `,"capabilities":{}}}`
		if got := string(Body([]byte(body), m, ToContainer)); got != want {
			t.Errorf("%s:\n got  %s\n want %s", name, got, want)
		}
	}
}

// Only the first message is the initialize request: a later one that happens
// to hold a "rootPath" key (a server's own setting, say) is none of our business.
func TestRootPathIsLeftAloneAfterTheFirstMessage(t *testing.T) {
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	firstToContainerMessage = false
	body := `{"method":"workspace/didChangeConfiguration","params":{"rootPath":"/home/user/proj"}}`
	if got := string(Body([]byte(body), m, ToContainer)); got != body {
		t.Errorf("changed a later message: %s", got)
	}
}

// With the trace on, every translation is told: what a path was and what it
// became is the first thing to look at when a jump goes to the wrong place.
func TestTraceShowsWhatWasRewritten(t *testing.T) {
	var buf bytes.Buffer
	oldOn, oldOut := trace.On, trace.Out
	t.Cleanup(func() { trace.On, trace.Out = oldOn, oldOut })
	trace.On, trace.Out = true, &buf

	firstToContainerMessage = true
	m := pathmap.New("/home/user/proj", "/workspace", "/proc/4242/root")
	Body([]byte(`{"method":"initialize","params":{"processId":7,"rootPath":"/home/user/proj","rootUri":"file:///home/user/proj"}}`), m, ToContainer)

	for _, want := range []string{
		`to-container "file:///home/user/proj" -> "file:///workspace"`,
		`initialize: rootPath "/home/user/proj" -> "/workspace"`,
		`initialize: processId 7 set to null`,
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the trace lacks %q; it is:\n%s", want, buf.String())
		}
	}
}

func TestBodyUnchangedURIDoesNotCopy(t *testing.T) {
	firstToContainerMessage = false
	m := pathmap.New("/home/user/proj", "/workspace", "/tmp/cache")
	body := []byte(`{"uri":"file:///other/place.go","note":"\"file:///home/user/proj/a.go\""}`)
	got := Body(body, m, ToContainer)
	if &got[0] != &body[0] {
		t.Errorf("expected unchanged body to be returned without copying")
	}
}

func BenchmarkBodyRewriteManyURIs(b *testing.B) {
	firstToContainerMessage = false
	m := pathmap.New("/home/user/proj", "/workspace", "/tmp/cache")
	var buf bytes.Buffer
	buf.WriteString(`{"result":[`)
	for i := 0; i < 100; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"uri":"file:///workspace/pkg/sub/file.go","range":{"start":{"line":1,"character":0}}}`)
	}
	buf.WriteString(`]}`)
	body := buf.Bytes()
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Body(body, m, ToHost)
	}
}

func BenchmarkRewriterManyURIs(b *testing.B) {
	m := pathmap.New("/home/user/proj", "/workspace", "/tmp/cache")
	rw := NewRewriter(m)
	var buf bytes.Buffer
	buf.WriteString(`{"result":[`)
	for i := 0; i < 100; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"uri":"file:///workspace/pkg/sub/file.go","range":{"start":{"line":1,"character":0}}}`)
	}
	buf.WriteString(`]}`)
	body := buf.Bytes()
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rw.Body(body, ToHost)
	}
}
