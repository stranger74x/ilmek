package rewrite

import (
	"strings"
	"testing"

	"lsp-adapter/internal/pathmap"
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
	m := pathmap.New("/home/user/proj", "/workspace", "/tmp/lsp-adapter-cache/mycontainer")
	var materializedFor string
	m.Materialize = func(containerPath string) (string, error) {
		materializedFor = containerPath
		return "/tmp/lsp-adapter-cache/mycontainer" + containerPath, nil
	}

	incoming := []byte(`{"uri":"file:///usr/include/stdio.h"}`)
	toEditor := Body(incoming, m, ToHost)
	wantToEditor := `{"uri":"file:///tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h"}`
	if string(toEditor) != wantToEditor {
		t.Fatalf("incoming rewrite got %s, want %s", toEditor, wantToEditor)
	}
	if materializedFor != "/usr/include/stdio.h" {
		t.Fatalf("Materialize called with %q, want /usr/include/stdio.h", materializedFor)
	}

	// Editor later references that exact cached file back to the LSP
	// (e.g. hovering inside it) - must resolve to the real container path,
	// NOT stay as a /tmp path the container knows nothing about.
	outgoing := []byte(`{"uri":"file:///tmp/lsp-adapter-cache/mycontainer/usr/include/stdio.h"}`)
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
