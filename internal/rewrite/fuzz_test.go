package rewrite

import (
	"bytes"
	"encoding/json"
	"testing"

	"lsp-adapter/internal/pathmap"
)

// FuzzBody feeds the URI rewriter arbitrary bytes - it parses whatever a
// language server sends, so it must never panic, must leave messages that
// contain no file:// alone, and must keep valid JSON valid.
// Run it for longer with: go test -fuzz=FuzzBody ./internal/rewrite
func FuzzBody(f *testing.F) {
	for _, seed := range []string{
		`{"uri":"file:///workspace/a.go"}`,
		`{"uri":"file:///usr/include/stdio.h","range":{}}`,
		`{"message":"directory=\"file:///workspace\"\n\tgo_version=x"}`,
		`{"text":"u := \"file:///home/user/proj/b.go\"\n"}`,
		`{"uri":"file:///workspace/../../etc/passwd"}`,
		`{"uri":"file:///workspace/%E2%82%AC.go","uris":["file:///a","file:///b"]}`,
		`"file://`,
		`{"a":"\\"file:///x"}`,
		`[]`,
		``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m := pathmap.New("/home/user/proj", "/workspace", "/cache")
		m.Materialize = func(p string) (string, error) { return "/cache" + p, nil }
		out := Body(data, m, ToHost)
		if !bytes.Contains(data, []byte("file://")) && !bytes.Equal(out, data) {
			t.Fatalf("a message without file:// was changed:\n in: %q\nout: %q", data, out)
		}
		if json.Valid(data) && !json.Valid(out) {
			t.Fatalf("valid JSON became invalid:\n in: %q\nout: %q", data, out)
		}
	})
}
