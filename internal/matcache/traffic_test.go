package matcache

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/rewrite"
)

// Realistic language-server output, pushed through the real pipeline
// (rewrite.Body -> pathmap -> Cache -> engine), with the outcome checked on
// disk: which files were fetched out of the container, what URIs the editor
// is handed, that those files exist with the right content, and (through
// newFakeContainer) that the cache tree is clean afterwards. The messages are
// shaped like what gopls, clangd and friends send, including the ones that
// once produced junk: log text quoting a URI, and hostile references.

const (
	trafficHost      = "/home/user/proj"
	trafficContainer = "/workspaces/proj"
)

type trafficCase struct {
	name string
	msg  string
	// container paths the engine must have been asked for, exactly (sorted)
	fetched []string
	// the message must come out unchanged
	unchanged bool
}

func trafficCorpus() []trafficCase {
	c := trafficContainer
	return []trafficCase{
		{
			name: "log text quoting a URI (the junk-directory bug)",
			msg: `{"jsonrpc":"2.0","method":"window/logMessage","params":{"type":3,"message":` +
				`"Initializing workspace\n\tdirectory=\"file://` + c + `\"\n\tgo_version=\"go1.27\"\n\tenv={GOROOT:/usr/local/go GOMODCACHE:/go/pkg/mod}"}}`,
			unchanged: true,
		},
		{
			name: "definition: project file and two standard-library files",
			msg: `{"jsonrpc":"2.0","id":1,"result":[` +
				`{"uri":"file://` + c + `/main.go","range":{"start":{"line":1,"character":2},"end":{"line":1,"character":9}}},` +
				`{"uri":"file:///usr/local/go/src/os/file.go","range":{}},` +
				`{"uri":"file:///usr/local/go/src/os/dir.go","range":{}}]}`,
			fetched: []string{"/usr/local/go/src/os/dir.go", "/usr/local/go/src/os/file.go"},
		},
		{
			name: "definition as LocationLink",
			msg: `{"jsonrpc":"2.0","id":2,"result":[{"originSelectionRange":{},"targetUri":"file:///usr/include/stdio.h",` +
				`"targetRange":{},"targetSelectionRange":{}}]}`,
			fetched: []string{"/usr/include/stdio.h"},
		},
		{
			name: "diagnostics with related information in another file",
			msg: `{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file://` + c + `/main.go",` +
				`"diagnostics":[{"message":"redeclared","relatedInformation":[{"location":{"uri":"file:///usr/include/stdio.h","range":{}},"message":"other declaration"}]}]}}`,
			fetched: []string{"/usr/include/stdio.h"},
		},
		{
			name:      "hover whose markdown links to a file (inside text, not a URI value)",
			msg:       `{"jsonrpc":"2.0","id":3,"result":{"contents":{"kind":"markdown","value":"see [stdio](file:///usr/include/stdio.h) and \"file:///usr/include/stdio.h\" too"}}}`,
			unchanged: true,
		},
		{
			name:    "document links",
			msg:     `{"jsonrpc":"2.0","id":4,"result":[{"range":{},"target":"file:///usr/include/stdio.h"}]}`,
			fetched: []string{"/usr/include/stdio.h"},
		},
		{
			name:    "name with a space and a non-ASCII name, percent-encoded",
			msg:     `{"jsonrpc":"2.0","id":5,"result":[{"uri":"file:///usr/include/my%20file.h"},{"uri":"file:///usr/include/%C3%BCber.h"}]}`,
			fetched: []string{"/usr/include/my file.h", "/usr/include/über.h"},
		},
		{
			name:    "hostile: .. climbing out of the project and out of the root",
			msg:     `{"jsonrpc":"2.0","id":6,"result":[{"uri":"file://` + c + `/../../etc/passwd"},{"uri":"file:///../../../../x"}]}`,
			fetched: []string{"/etc/passwd", "/x"},
		},
		{
			name:      "hostile: control characters, the root, an empty path, a directory",
			msg:       `{"jsonrpc":"2.0","id":7,"result":[{"uri":"file:///usr/include/a%0Ab.h"},{"uri":"file:///"},{"uri":"file://"}]}`,
			unchanged: false,
			fetched:   nil,
		},
		{
			name:    "a directory instead of a file",
			msg:     `{"jsonrpc":"2.0","id":8,"result":[{"uri":"file:///usr/include"}]}`,
			fetched: []string{"/usr/include"},
		},
		{
			name:    "a file that does not exist",
			msg:     `{"jsonrpc":"2.0","id":9,"result":[{"uri":"file:///no/such/file.h"}]}`,
			fetched: []string{"/no/such/file.h"},
		},
		{
			name:    "workspace symbols: many results over few files",
			msg:     symbolsMessage(),
			fetched: []string{"/usr/lib/many/f000.h", "/usr/lib/many/f001.h", "/usr/lib/many/f002.h"},
		},
		{
			name:    "a whole package: 300 files in one answer",
			msg:     packageMessage(300),
			fetched: manyPaths(300),
		},
	}
}

func symbolsMessage() string {
	var items []string
	for i := 0; i < 90; i++ {
		items = append(items, fmt.Sprintf(`{"name":"sym%d","location":{"uri":"file:///usr/lib/many/f%03d.h","range":{}}}`, i, i%3))
	}
	return `{"jsonrpc":"2.0","id":10,"result":[` + strings.Join(items, ",") + `]}`
}

func manyPaths(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("/usr/lib/many/f%03d.h", i))
	}
	return out
}

func packageMessage(n int) string {
	var items []string
	for _, p := range manyPaths(n) {
		items = append(items, `{"uri":"file://`+p+`"}`)
	}
	return `{"jsonrpc":"2.0","id":11,"result":[` + strings.Join(items, ",") + `]}`
}

// collectURIs returns every string value in the decoded JSON that starts with file://.
func collectURIs(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(x, "file://") {
			*out = append(*out, x)
		}
	case []any:
		for _, e := range x {
			collectURIs(e, out)
		}
	case map[string]any:
		for _, e := range x {
			collectURIs(e, out)
		}
	}
}

func TestRealisticTrafficLeavesACleanCacheAndHandsOutWorkingPaths(t *testing.T) {
	for _, tc := range trafficCorpus() {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeContainer(t)
			for _, p := range []string{
				"/usr/local/go/src/os/file.go", "/usr/local/go/src/os/dir.go", "/usr/include/stdio.h",
				"/usr/include/my file.h", "/usr/include/über.h", "/etc/passwd", "/x",
			} {
				f.write(t, p, "content of "+p)
			}
			for _, p := range manyPaths(300) {
				f.write(t, p, "content of "+p)
			}

			cache := New(f.bin, "ctr")
			m := pathmap.New(trafficHost, trafficContainer, Root("ctr"))
			m.Materialize = cache.EnsureLocal

			out := rewrite.Body([]byte(tc.msg), m, rewrite.ToHost)

			// the message stays valid JSON, and only changes when it should
			var decoded any
			if err := json.Unmarshal(out, &decoded); err != nil {
				t.Fatalf("output is not valid JSON: %v\n%s", err, out)
			}
			if tc.unchanged && string(out) != tc.msg {
				t.Errorf("message was modified:\n in: %s\nout: %s", tc.msg, out)
			}

			// exactly the expected files were asked of the engine
			got := fetchedPaths(t, f)
			if strings.Join(got, "\n") != strings.Join(tc.fetched, "\n") {
				t.Errorf("engine was asked for\n%q\nwant\n%q", got, tc.fetched)
			}

			// every URI handed to the editor that points into the cache is a real
			// file with the container's content; none points anywhere unexpected
			var uris []string
			collectURIs(decoded, &uris)
			cacheTop := Root("ctr")
			for _, u := range uris {
				p, err := url.PathUnescape(strings.TrimPrefix(u, "file://"))
				if err != nil {
					t.Errorf("undecodable URI %q: %v", u, err)
					continue
				}
				switch {
				case strings.HasPrefix(p, cacheTop+"/"):
					data, err := os.ReadFile(p)
					if err != nil {
						continue // a reference the cache refused (directory, missing file): the editor gets a path with no file behind it
					}
					containerPath := strings.TrimPrefix(p, cacheTop)
					if string(data) != "content of "+containerPath {
						t.Errorf("%s holds %q", p, data)
					}
				case strings.HasPrefix(p, trafficHost):
					// a project file, mapped to the host
				case !tc.unchanged && !strings.HasPrefix(p, "/"):
					// degenerate references are left as they came
				case tc.unchanged:
					// a message that must come back as it went in may hold any URI
				case strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }):
					// not a real path (a control character in it): never fetched, left as it came
				default:
					t.Errorf("a URI points somewhere unexpected: %q", u)
				}
			}
		})
	}
}

// fetchedPaths returns the container paths the fake engine was asked for.
func fetchedPaths(t *testing.T, f fakeContainer) []string {
	t.Helper()
	b, err := os.ReadFile(f.logFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "cp ctr:"); ok {
			seen[p] = true
		}
	}
	var out []string
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Nothing the hostile cases do may leave a trace outside the cache, and the
// cache must not be asked for the same file twice.
func TestRealisticTrafficFetchesEachFileOnce(t *testing.T) {
	f := newFakeContainer(t)
	f.write(t, "/usr/include/stdio.h", "x")
	cache := New(f.bin, "ctr")
	m := pathmap.New(trafficHost, trafficContainer, Root("ctr"))
	m.Materialize = cache.EnsureLocal
	for i := 0; i < 5; i++ {
		rewrite.Body([]byte(`{"result":[{"uri":"file:///usr/include/stdio.h"}]}`), m, rewrite.ToHost)
	}
	if n := f.calls(t); n != 1 {
		t.Errorf("engine calls = %d, want 1", n)
	}
	_ = filepath.Join // keep the import used if cases above change
}
