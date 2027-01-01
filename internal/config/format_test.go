package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, text string) Doc {
	t.Helper()
	doc, err := Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

const goodDoc = `
[box]
mount = "/ws/{name}"
lsps = ["gopls"]
format-timeout = "10s"

[box.format]
"*.go" = ["goimports"]
"*.py" = ["black", "-q", "--stdin-filename", "{path}", "-"]
Makefile = ["mkfmt"]

[other]
mount = "/src"
lsps = []

[other.format]
"*.md" = ["mdfmt"]
`

func TestFormatRulesFromDoc(t *testing.T) {
	rules, err := formatRulesFromDoc(mustParse(t, goodDoc), SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FormatRule{}
	for _, r := range rules {
		got[r.Pattern] = r
	}
	if len(got) != 4 {
		t.Fatalf("rules %+v", rules)
	}
	py := got["*.py"]
	if py.Container != "box" || py.Mount != "/ws/{name}" || py.Timeout != 10*time.Second ||
		!reflect.DeepEqual(py.Steps, [][]string{{"black", "-q", "--stdin-filename", "{path}", "-"}}) ||
		py.Source != SourceProject || py.Section != "[box.format]" {
		t.Errorf("*.py: %+v", py)
	}
	if got["Makefile"].Pattern != "Makefile" || got["Makefile"].Steps[0][0] != "mkfmt" {
		t.Errorf("a bare key: %+v", got["Makefile"])
	}
	md := got["*.md"]
	if md.Container != "other" || md.Mount != "/src" || md.Timeout != DefaultFormatTimeout {
		t.Errorf("*.md: %+v (the default timeout is %s)", md, DefaultFormatTimeout)
	}
	if got := got["*.py"].ResolveMount("/home/u/backend"); got != "/ws/backend" {
		t.Errorf("mount resolved to %q", got)
	}
}

func TestFormatRulesWithNamePlaceholderContainer(t *testing.T) {
	src := `
[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls"]

[{name}-dev.format]
"*.go" = ["goimports"]
`
	rules, err := formatRulesFromDoc(mustParse(t, src), SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].Container != "{name}-dev" || rules[0].Section != "[{name}-dev.format]" {
		t.Fatalf("rules %+v", rules)
	}
	got, err := rules[0].ResolveContainer("/home/u/backend")
	if err != nil || got != "backend-dev" {
		t.Errorf("ResolveContainer: got %q, err %v", got, err)
	}
}

// Format tables sit beside the routes without disturbing them.
func TestRoutesIgnoreFormatTables(t *testing.T) {
	routes, err := routesFromDoc(mustParse(t, goodDoc))
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes["gopls"].Container != "box" {
		t.Errorf("routes %+v", routes)
	}
}

func TestFormatRulesErrors(t *testing.T) {
	for _, tc := range []struct {
		name, doc, want string
	}{
		{"no section for the container", "[box.format]\n\"*.go\" = [\"goimports\"]\n", "needs a section [box]"},
		{"the container's section is the other form", "[box]\ncontainer = \"box\"\nmount = \"/ws\"\n[box.format]\n\"*.go\" = [\"x\"]\n", "needs a section [box]"},
		{"empty table", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n", "has no formatters"},
		{"empty pattern", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"\" = [\"x\"]\n", "the pattern is empty"},
		{"a path pattern", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"src/*.go\" = [\"x\"]\n", `no "/"`},
		{"a broken pattern", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"[a\" = [\"x\"]\n", "not a valid pattern"},
		{"a broken pattern after a mismatch", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"x[\" = [\"x\"]\n", "not a valid pattern"},
		{"not an array", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = \"goimports\"\n", "must be an array"},
		{"an empty command", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = []\n", "the command is empty"},
		{"an empty program name", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"\"]\n", "the command is empty"},
		{"the command itself is {file}", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"{file}\", \"x\"]\n", "the command itself cannot be {file}"},
		{"the same pattern in two containers", "[a]\nmount = \"/a\"\nlsps = []\n[a.format]\n\"*.go\" = [\"x\"]\n[b]\nmount = \"/b\"\nlsps = []\n[b.format]\n\"*.go\" = [\"y\"]\n", `pattern "*.go" is in both [a.format] and [b.format]`},
		{"the same pattern bare and quoted", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\nMakefile = [\"x\"]\n\"Makefile\" = [\"y\"]\n", `written twice`},
		{"a bad timeout", "[box]\nmount = \"/ws\"\nlsps = []\nformat-timeout = \"soon\"\n[box.format]\n\"*.go\" = [\"x\"]\n", "format-timeout"},
		{"a zero timeout", "[box]\nmount = \"/ws\"\nlsps = []\nformat-timeout = \"0s\"\n[box.format]\n\"*.go\" = [\"x\"]\n", "longer than zero"},
		{"a timeout under a millisecond", "[box]\nmount = \"/ws\"\nlsps = []\nformat-timeout = \"500us\"\n[box.format]\n\"*.go\" = [\"x\"]\n", "must be between 1ms and 10m0s"},
		{"a timeout over what the helper accepts", "[box]\nmount = \"/ws\"\nlsps = []\nformat-timeout = \"1000h\"\n[box.format]\n\"*.go\" = [\"x\"]\n", "must be between 1ms and 10m0s"},
		{"a negative timeout", "[box]\nmount = \"/ws\"\nlsps = []\nformat-timeout = \"-1s\"\n[box.format]\n\"*.go\" = [\"x\"]\n", "longer than zero"},
		{"a timeout with no format table", "[box]\nmount = \"/ws\"\nlsps = [\"gopls\"]\nformat-timeout = \"5s\"\n", "no [box.format] table"},
		{"a relative mount", "[box]\nmount = \"ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"x\"]\n", "absolute path"},
		{"a mount with control char", "[box]\nmount = \"/ws\\tbad\"\nlsps = []\n[box.format]\n\"*.go\" = [\"x\"]\n", "control characters"},
		{"formatter argv with NUL byte", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"gofmt\", \"a\\u0000b\"]\n", "NUL bytes"},
		{"formatter chain step with NUL byte", "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [[\"gofmt\"], [\"goimports\", \"\\u0000\"]]\n", "step 2: the command arguments must not contain NUL bytes"},
		{"a bad container name", "[bo x]\nmount = \"/ws\"\nlsps = []\n[bo x.format]\n\"*.go\" = [\"x\"]\n", "not a container name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := formatRulesFromDoc(mustParse(t, tc.doc), SourceProject)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// Writing the patterns of the timeout key in the other form is also caught by
// the route parser, not only by the format one.
func TestFormatTimeoutIsAKnownKeyOnlyOfTheBlockForm(t *testing.T) {
	_, err := routesFromDoc(mustParse(t, "[gopls]\ncontainer = \"box\"\nmount = \"/ws\"\nformat-timeout = \"5s\"\n"))
	if err == nil || !strings.Contains(err.Error(), "format-timeout") {
		t.Errorf("err %v", err)
	}
}

func rules(t *testing.T, doc string) []FormatRule {
	t.Helper()
	r, err := formatRulesFromDoc(mustParse(t, doc), SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFormatterFor(t *testing.T) {
	rs := rules(t, `
[box]
mount = "/ws"
lsps = []
[box.format]
"*.go" = ["goimports"]
"*.py" = ["black"]
"Makefile" = ["mkfmt"]
"v?.txt" = ["vfmt"]
"[A-C]*.md" = ["abc"]
`)
	for _, tc := range []struct{ file, want string }{
		{"main.go", "goimports"},
		{".go", "goimports"},
		{"a.b.go", "goimports"},
		{"x.py", "black"},
		{"Makefile", "mkfmt"},
		{"v1.txt", "vfmt"},
		{"Bar.md", "abc"},
	} {
		got, err := FormatterFor(rs, tc.file)
		if err != nil || got.Steps[0][0] != tc.want {
			t.Errorf("%s: %v, %v; want %s", tc.file, got.Steps, err, tc.want)
		}
	}
	// the pattern is case sensitive, matches a whole name, and never a path
	for _, file := range []string{"main.GO", "makefile", "main.go.bak", "Makefile2", "v10.txt", "bar.md"} {
		if _, err := FormatterFor(rs, file); err == nil {
			t.Errorf("%s was formatted", file)
		}
	}
}

func TestNoFormatterSaysWhatThereIs(t *testing.T) {
	rs := rules(t, "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"x\"]\n\"*.py\" = [\"y\"]\n")
	_, err := FormatterFor(rs, "notes.txt")
	var nf *NoFormatterError
	if !asNoFormatter(err, &nf) || nf.File != "notes.txt" ||
		!strings.Contains(err.Error(), `"*.go", "*.py"`) {
		t.Errorf("err %v", err)
	}
	_, err = FormatterFor(nil, "notes.txt")
	if err == nil || !strings.Contains(err.Error(), "no [container.format] table") {
		t.Errorf("with no rules: %v", err)
	}
}

func asNoFormatter(err error, target **NoFormatterError) bool {
	e, ok := err.(*NoFormatterError)
	if ok {
		*target = e
	}
	return ok
}

// Two patterns that both match a file are an error naming both, whichever
// order they were written in and whichever container they are for.
func TestOverlappingPatternsAreAnError(t *testing.T) {
	rs := rules(t, `
[a]
mount = "/a"
lsps = []
[a.format]
"*.go" = ["x"]
[b]
mount = "/b"
lsps = []
[b.format]
"*_test.go" = ["y"]
`)
	_, err := FormatterFor(rs, "x_test.go")
	if err == nil || !strings.Contains(err.Error(), `"*.go" in [a.format]`) || !strings.Contains(err.Error(), `"*_test.go" in [b.format]`) ||
		!strings.Contains(err.Error(), "x_test.go matches more than one formatter") {
		t.Errorf("err %v", err)
	}
	// a file only one of them matches is fine
	if got, err := FormatterFor(rs, "x.go"); err != nil || got.Container != "a" {
		t.Errorf("x.go: %+v, %v", got, err)
	}
}

// The files, as the loader reads them: the universal definitions, then the
// project's, which wins for a pattern both write.
func TestLoadFormatRules(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	proj := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	defs, _ := DefinitionsPath()
	write(defs, `
[universal]
mount = "/workspace/{name}"
lsps = []
[universal.format]
"*.go" = ["universal-go"]
"*.sh" = ["shfmt"]
`)

	// no project file: just the universal rules
	got, err := LoadFormatRules(proj)
	if err != nil || len(got) != 2 || got[0].Source != SourceUniversal {
		t.Fatalf("universal only: %+v, %v", got, err)
	}

	write(filepath.Join(proj, ProjectConfigFile), `
[box]
mount = "/ws"
lsps = ["gopls"]
[box.format]
"*.go" = ["goimports"]
"*.py" = ["black"]
`)
	got, err = LoadFormatRules(proj)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]FormatRule{}
	var order []string
	for _, r := range got {
		by[r.Pattern] = r
		order = append(order, r.Pattern)
	}
	if !reflect.DeepEqual(order, []string{"*.go", "*.py", "*.sh"}) {
		t.Errorf("patterns %v, want them sorted", order)
	}
	if r := by["*.go"]; r.Steps[0][0] != "goimports" || r.Source != SourceProject || r.Container != "box" {
		t.Errorf("the project must win for *.go: %+v", r)
	}
	if r := by["*.sh"]; r.Steps[0][0] != "shfmt" || r.Source != SourceUniversal || r.Container != UniversalKeyword {
		t.Errorf("*.sh: %+v", r)
	}

	// an empty project root: no project file at all
	if got, err := LoadFormatRules(""); err != nil || len(got) != 2 {
		t.Errorf("no project: %+v, %v", got, err)
	}
}

// A mistake anywhere in a file is reported, also by the reader of the
// formatters, and says which file.
func TestLoadFormatRulesNamesTheFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	proj := t.TempDir()
	bad := filepath.Join(proj, ProjectConfigFile)
	// a bad route (no mount), not a bad formatter
	if err := os.WriteFile(bad, []byte("[box]\nlsps = [\"gopls\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadFormatRules(proj)
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("err %v", err)
	}
	if err := os.WriteFile(bad, []byte("[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = LoadFormatRules(proj)
	if err == nil || !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "the command is empty") {
		t.Errorf("err %v", err)
	}
}
