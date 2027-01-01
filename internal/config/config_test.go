package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArrayParsingRejectsMissingComma(t *testing.T) {
	// Regression test: two entries with a missing comma between them
	// (a real bug hit in practice, e.g. inserting a new line into an
	// existing multi-line array by hand and forgetting the comma) used
	// to silently merge into one garbage element
	// (`marksman" "vscode-json-language-server`) instead of erroring -
	// which then got used, unnoticed, as an actual shim/route name.
	_, err := ParseArray(`["yaml-language-server", "marksman" "vscode-json-language-server"]`)
	if err == nil {
		t.Fatal("expected an error for two entries with a missing comma between them")
	}
	if !strings.Contains(err.Error(), "missing a comma") {
		t.Errorf("expected error to hint at the missing comma, got: %v", err)
	}
}

func TestBlockFormRejectsMissingCommaInLsps(t *testing.T) {
	// Same bug, exercised through the actual multi-line block-form path
	// (routesFromDoc -> ParseArray) rather than calling ParseArray
	// directly - this is the exact shape that produced the bad shim.
	src := "[universal]\nmount = \"/workspace\"\nlsps = [\n" +
		"  \"yaml-language-server\",\n" +
		"  \"marksman\"\n" +
		"  \"vscode-json-language-server\",\n" +
		"]\n"
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routesFromDoc(doc); err == nil {
		t.Fatal("expected an error for the missing comma, got none")
	}
}

func TestParseMultiLineArray(t *testing.T) {
	src := `[universal]
mount = "/workspace"
lsps = [
  "yaml-language-server",
  "bash-language-server",
  "taplo",
]
`
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := doc.Get("universal", "lsps")
	if !ok {
		t.Fatal("expected 'lsps' key")
	}
	names, err := ParseArray(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"yaml-language-server", "bash-language-server", "taplo"}
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("index %d: got %q, want %q", i, names[i], want[i])
		}
	}
}

func TestParseUnterminatedArrayErrors(t *testing.T) {
	src := "lsps = [\n  \"a\",\n"
	if _, err := Parse(strings.NewReader(src)); err == nil {
		t.Error("expected an error for an unterminated array")
	}
}

func TestParseCommentsAfterValues(t *testing.T) {
	// Regression test: a "# comment" after a value used to end up inside
	// the value (scalars) or make the array unreadable (arrays), even
	// though the format's own documentation shows such comments.
	doc, err := Parse(strings.NewReader(`
[universal] # the shared container
mount = "/workspace/{name}"   # where the project lands
note = "keep # inside quotes"
lsps = ["a", "b"]             # two of them
more = [
  # a comment on its own line
  "c",  # and one after an element
  "d",
]
`))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := doc.Get("universal", "mount"); got != "/workspace/{name}" {
		t.Errorf("mount = %q", got)
	}
	if got, _ := doc.Get("universal", "note"); got != "keep # inside quotes" {
		t.Errorf("note = %q", got)
	}
	for key, want := range map[string][]string{"lsps": {"a", "b"}, "more": {"c", "d"}} {
		raw, _ := doc.Get("universal", key)
		got, err := ParseArray(raw)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestSameLspInTwoSectionsIsAnError(t *testing.T) {
	// Regression test: which section won used to depend on Go's random
	// map order, so the same file could route to a different container
	// from one run to the next.
	doc, err := Parse(strings.NewReader(`
[one]
mount = "/a"
lsps = ["marksman", "taplo"]

[two]
mount = "/b"
lsps = ["marksman"]
`))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		_, err := routesFromDoc(doc)
		if err == nil {
			t.Fatal("expected an error: marksman is in two sections")
		}
		if msg := err.Error(); !strings.Contains(msg, `"marksman"`) ||
			!strings.Contains(msg, "[one]") || !strings.Contains(msg, "[two]") {
			t.Fatalf("error should name the binary and both sections, got: %v", err)
		}
	}
}

func TestSameLspTwiceInOneSectionIsFine(t *testing.T) {
	doc, err := Parse(strings.NewReader("[one]\nmount = \"/a\"\nlsps = [\"x\", \"x\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	if routes["x"].Container != "one" {
		t.Errorf("got %+v", routes["x"])
	}
}

func TestExpandedSectionClashesWithBlockEntry(t *testing.T) {
	doc, err := Parse(strings.NewReader(`
[gopls]
container = "universal"
mount = "/w"

[dev]
mount = "/src"
lsps = ["gopls"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routesFromDoc(doc); err == nil {
		t.Fatal("expected an error: gopls is defined by [gopls] and by [dev]")
	}
}

func TestArrayElementsMayContainCommasAndBrackets(t *testing.T) {
	doc, err := Parse(strings.NewReader(`
[s]
one = ["a,b", "c"]
many = [
  "x]y",   # a ] inside a string is not the end
  "p # q",
  "z",
]
`))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string][]string{
		"one":  {"a,b", "c"},
		"many": {"x]y", "p # q", "z"},
	} {
		raw, _ := doc.Get("s", key)
		got, err := ParseArray(raw)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestParseRejectsWhatItWouldMisread(t *testing.T) {
	for name, src := range map[string]string{
		"key set twice":        "[s]\nmount = \"/a\"\nmount = \"/b\"\n",
		"top-level key twice":  "clangd = \"a:/x\"\nclangd = \"b:/y\"\n",
		"section twice":        "[s]\nmount = \"/a\"\n[s]\nlsps = [\"x\"]\n",
		"array of tables":      "[[s]]\nmount = \"/a\"\n",
		"empty section name":   "[]\nmount = \"/a\"\n",
		"unterminated array":   "[s]\nlsps = [\"a\",\n",
		"section header junk":  "[s] x\n",
		"line without a value": "[s]\nmount\n",
		// A value must be exactly one double-quoted string: these used to
		// be taken as they were, quote characters and all, into a route.
		"unterminated string":   "[s]\nmount = \"/workspace\n",
		"single-quoted string":  "[s]\nmount = '/workspace'\n",
		"bare word":             "[s]\nmount = /workspace\n",
		"text after the string": "[s]\nmount = \"/workspace\" junk\n",
	} {
		if _, err := Parse(strings.NewReader(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// FuzzParse: config files are hand-edited, so Parse and ParseArray must turn
// any text into a result or an error - never a panic or a hang.
// Run it for longer with: go test -fuzz=FuzzParse ./internal/config
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"",
		"# only a comment\n",
		"clangd = \"my-dev:/src\"\n",
		"[universal]\nmount = \"/w/{name}\"\nlsps = [\"a\", \"b\"]  # two\n",
		"[s]\nlsps = [\n  \"a,b\",\n  \"x]y\",\n]\n",
		"[s]\nlsps = [\"unterminated\n",
		"[[s]]\n",
		"k = \"\\\"\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		doc, err := Parse(strings.NewReader(src))
		if err != nil {
			return
		}
		for _, keys := range doc.sections {
			for _, v := range keys {
				_, _ = ParseArray(v.Raw)
			}
		}
		_, _ = routesFromDoc(doc)
	})
}

func TestEscapedQuoteDoesNotEndTheString(t *testing.T) {
	doc, err := Parse(strings.NewReader("k = \"say \\\"hi\\\" # not a comment\"  # a comment\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := doc.Get("", "k"); got != `say "hi" # not a comment` {
		t.Errorf("k = %q", got)
	}
}

func TestAllKnownBinaryNamesIsSortedAndMergesBothTables(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	project := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(xdg, "ilmek", "definitions.toml"), "zls = \"universal:/w\"\ngopls = \"universal:/w\"\n")
	write(filepath.Join(project, ProjectConfigFile), "clangd = \"dev:/src\"\ngopls = \"dev:/src\"\n")

	got, err := AllKnownBinaryNames(project)
	if err != nil || strings.Join(got, ",") != "clangd,gopls,zls" {
		t.Errorf("with a project: %v, %v", got, err)
	}
	got, err = AllKnownBinaryNames("") // `setup`: no project yet
	if err != nil || strings.Join(got, ",") != "gopls,zls" {
		t.Errorf("without a project: %v, %v", got, err)
	}
}

func TestParseArray(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    []string
		wantErr bool
	}{
		{`["a", "b", "c"]`, []string{"a", "b", "c"}, false},
		{`[]`, nil, false},
		{`["a", "b",]`, []string{"a", "b"}, false}, // trailing comma
		{`"just a string"`, nil, true},
	} {
		got, err := ParseArray(tc.in)
		if (err != nil) != tc.wantErr || strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("ParseArray(%s) = %q, %v; want %q, error=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

// The three ways to write a route (shorthand, block, expanded) and how they
// combine, as the text of a config file and the routes it must give. A nil
// want means the file must be rejected.
func TestRoutesFromConfigText(t *testing.T) {
	universalW := Route{Container: "universal", Mount: "/workspace"}
	devSrc := Route{Container: "my-project-dev", Mount: "/src"}
	for name, tc := range map[string]struct {
		src  string
		want map[string]Route
	}{
		"shorthand": {`rust-analyzer = "universal:/workspace"`,
			map[string]Route{"rust-analyzer": universalW}},
		"shorthand, literal container": {`clangd = "my-project-dev:/src"`,
			map[string]Route{"clangd": devSrc}},
		"shorthand without a colon":        {`clangd = "universal"`, nil},
		"shorthand with a relative mount":  {`clangd = "universal:workspace"`, nil},
		"shorthand with the root as mount": {`clangd = "universal:/"`, nil},
		"single-quoted element":            {"[universal]\nmount = \"/w\"\nlsps = ['gopls']\n", nil},
		"text after the array":             {"[universal]\nmount = \"/w\"\nlsps = [\"gopls\"] junk\n", nil},
		"shorthand with a bad container":   {`clangd = "my container:/src"`, nil},
		"block with a relative mount":      {"[universal]\nmount = \"workspace\"\nlsps = [\"gopls\"]\n", nil},
		"block with an unknown key":        {"[universal]\nmount = \"/w\"\nlsps = [\"gopls\"]\nmoutn = \"/x\"\n", nil},
		"expanded with an unknown key":     {"[clangd]\ncontainer = \"universal\"\nmount = \"/w\"\nmoutn = \"/x\"\n", nil},
		"expanded with an array container": {"[clangd]\ncontainer = [\"a\"]\nmount = \"/w\"\n", nil},
		// Names become files in the shims directory (see checkBinaryName).
		"name that climbs out of the shims dir": {"[universal]\nmount = \"/w\"\nlsps = [\"../../.local/bin/git\"]\n", nil},
		"shorthand name with a slash":           {`"a/b" = "universal:/w"`, nil},
		"section name with a slash":             {"[../evil]\ncontainer = \"universal\"\nmount = \"/w\"\n", nil},
		"empty name":                            {"[universal]\nmount = \"/w\"\nlsps = [\"\"]\n", nil},
		"the CLI's own name":                    {"[universal]\nmount = \"/w\"\nlsps = [\"ilmek\"]\n", nil},
		"the agent's name":                      {"[universal]\nmount = \"/w\"\nlsps = [\"ilmek-agent-0123456789ab\"]\n", nil},
		"block: the section is the container": {"[universal]\nmount = \"/workspace/{name}\"\nlsps = [\"yaml-language-server\", \"bash-language-server\"]\n",
			map[string]Route{
				"yaml-language-server": {Container: "universal", Mount: "/workspace/{name}"},
				"bash-language-server": {Container: "universal", Mount: "/workspace/{name}"},
			}},
		"block, literal container name": {"[ilmek-dev]\nmount = \"/workspaces/ilmek\"\nlsps = [\"gopls\"]\n",
			map[string]Route{"gopls": {Container: "ilmek-dev", Mount: "/workspaces/ilmek"}}},
		"block, {name} in container name": {"[{name}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n",
			map[string]Route{"gopls": {Container: "{name}-dev", Mount: "/workspaces/{name}"}}},
		"expanded, {name} in container name": {"[gopls]\ncontainer = \"{name}-dev\"\nmount = \"/workspaces/{name}\"\n",
			map[string]Route{"gopls": {Container: "{name}-dev", Mount: "/workspaces/{name}"}}},
		"shorthand, {name} in container name": {`gopls = "{name}-dev:/workspaces/{name}"`,
			map[string]Route{"gopls": {Container: "{name}-dev", Mount: "/workspaces/{name}"}}},
		"block, bad leading dash with {name}": {"[-{name}]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n", nil},
		"block, unknown placeholder":          {"[{other}-dev]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n", nil},
		"block, space after {name}":           {"[{name} dev]\nmount = \"/workspaces/{name}\"\nlsps = [\"gopls\"]\n", nil},
		"block without a mount":               {"[universal]\nlsps = [\"gopls\"]\n", nil},
		"expanded": {"[clangd]\ncontainer = \"universal\"\nmount = \"/workspace\"\n",
			map[string]Route{"clangd": universalW}},
		"expanded wins over shorthand for the same name": {
			"clangd = \"universal:/workspace\"\n\n[clangd]\ncontainer = \"my-project-dev\"\nmount = \"/src\"\n",
			map[string]Route{"clangd": devSrc}},
		"all three forms together": {
			"rust-analyzer = \"universal:/workspace\"\n\n[universal]\nmount = \"/w/{name}\"\nlsps = [\"a\", \"b\"]\n\n[clangd]\ncontainer = \"my-project-dev\"\nmount = \"/src\"\n",
			map[string]Route{
				"rust-analyzer": universalW,
				"a":             {Container: "universal", Mount: "/w/{name}"},
				"b":             {Container: "universal", Mount: "/w/{name}"},
				"clangd":        devSrc,
			}},
	} {
		t.Run(name, func(t *testing.T) {
			doc, err := Parse(strings.NewReader(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			got, err := routesFromDoc(doc)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("accepted: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			for k, w := range tc.want {
				if got[k] != w {
					t.Errorf("%s: got %+v, want %+v", k, got[k], w)
				}
			}
		})
	}
}

func TestResolveMount(t *testing.T) {
	for _, tc := range []struct{ mount, root, want string }{
		{"/workspace/{name}", "/home/user/projects/backend", "/workspace/backend"},
		{"/workspace/{name}", "/home/user/projects/backend/", "/workspace/backend"}, // trailing slash
		{"/workspace", "/home/user/projects/backend", "/workspace"},                 // no placeholder
	} {
		if got := (Route{Container: "universal", Mount: tc.mount}).ResolveMount(tc.root); got != tc.want {
			t.Errorf("ResolveMount(%q, %q) = %q, want %q", tc.mount, tc.root, got, tc.want)
		}
	}
}

func TestResolveContainer(t *testing.T) {
	for _, tc := range []struct {
		container, root, want string
		wantErr               bool
	}{
		{"{name}-dev", "/home/user/projects/backend", "backend-dev", false},
		{"{name}-dev", "/home/user/projects/backend/", "backend-dev", false}, // trailing slash
		{"dev-{name}", "/home/user/projects/.hidden", "dev-.hidden", false},  // dot allowed after first char
		{"{name}", "/home/user/projects/my_app.1", "my_app.1", false},
		{"literal-box", "/home/user/projects/my project", "literal-box", false}, // no placeholder
		{"universal", "/home/user/projects/my project", "universal", false},
		{"{name}-dev", "/home/user/projects/my project", "", true}, // space in dir name
		{"{name}-dev", "/home/user/projects/.hidden", "", true},    // leading dot
		{"{name}-dev", "/home/user/projects/-bad", "", true},       // leading dash
		{"{name}-dev", "/home/user/projects/app@2", "", true},      // disallowed char
		{"{name}-dev", "/", "", true},                              // root dir basename is "/"
	} {
		got, err := (Route{Container: tc.container, Mount: "/w"}).ResolveContainer(tc.root)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ResolveContainer(%q, %q) = %q, want error", tc.container, tc.root, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ResolveContainer(%q, %q): unexpected error: %v", tc.container, tc.root, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ResolveContainer(%q, %q) = %q, want %q", tc.container, tc.root, got, tc.want)
		}
	}
}

// A misspelled setting must fail loudly, not leave the default in force.
func TestLoadRootRejectsWhatItWouldIgnore(t *testing.T) {
	for name, src := range map[string]string{
		"misspelled key":     "oci_engin = \"docker\"\n",
		"unexpected section": "[engine]\noci_engine = \"docker\"\n",
	} {
		dir := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", dir)
		if err := os.MkdirAll(filepath.Join(dir, "ilmek"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ilmek", "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if root, err := LoadRoot(); err == nil {
			t.Errorf("%s: accepted, engine %q", name, root.OCIEngine)
		}
	}
}

// A misspelled key names what it was probably meant to be. The mistake that
// prompted this: `lsp` for `lsps` is read as the single-binary form, and the
// error used to say only "expected container, mount".
func TestUnknownKeyErrorsSayWhatWasProbablyMeant(t *testing.T) {
	for name, tc := range map[string]struct {
		src      string
		wantAll  []string
		wantNone []string
	}{
		"lsp for lsps": {
			"[universal]\nmount = \"/w\"\nlsp = [\"gopls\"]\n",
			[]string{`unknown key "lsp"`, `did you mean "lsps"?`, "container, mount", "lsps"}, nil},
		"moutn for mount, in a block": {
			"[universal]\nmount = \"/w\"\nlsps = [\"gopls\"]\nmoutn = \"/x\"\n",
			[]string{`unknown key "moutn"`, `did you mean "mount"?`}, nil},
		"contaner for container": {
			"[clangd]\ncontaner = \"universal\"\nmount = \"/w\"\n",
			[]string{`did you mean "container"?`}, nil},
		"nothing close": {
			"[clangd]\ncontainer = \"universal\"\nmount = \"/w\"\nbanana = \"x\"\n",
			[]string{`unknown key "banana"`}, []string{"did you mean"}},
	} {
		t.Run(name, func(t *testing.T) {
			doc, err := Parse(strings.NewReader(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			_, err = routesFromDoc(doc)
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range tc.wantAll {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			for _, w := range tc.wantNone {
				if strings.Contains(err.Error(), w) {
					t.Errorf("error %q has %q", err, w)
				}
			}
		})
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"lsp", "lsps", 1}, {"moutn", "mount", 2}, {"mount", "mount", 0}, {"abc", "", 3}, {"kitten", "sitting", 3},
	} {
		if got := editDistance(tc.a, tc.b); got != tc.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParserHardeningAndTypeSeparation(t *testing.T) {
	// Quoted key containing '=' parses cleanly.
	doc, err := Parse(strings.NewReader("[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"a=b.txt\" = [\"fmt\"]\n"))
	if err != nil {
		t.Fatalf("quoted key with '=': %v", err)
	}
	rules, err := formatRulesFromDoc(doc, SourceProject)
	if err != nil || len(rules) != 1 || rules[0].Pattern != "a=b.txt" {
		t.Fatalf("formatRulesFromDoc = %+v, %v", rules, err)
	}

	// Interior brackets in section headers and empty keys are rejected.
	for _, bad := range []string{
		"[a] [b]\nmount = \"/ws\"\n",
		" = \"universal:/ws\"\n",
		"[box]\nlsps = [\"a\", \"b\n",
		"[box]\nlsps = [\n\"a\rb\"\n]\n",
	} {
		if _, err := Parse(strings.NewReader(bad)); err == nil {
			t.Errorf("Parse accepted invalid input %q", bad)
		}
	}

	// String vs array confusion is caught in both directions.
	if _, err := routesFromDoc(mustParseDoc(t, "[box]\nmount = \"/ws\"\nlsps = \"[\\\"gopls\\\"]\"\n")); err == nil {
		t.Error("routesFromDoc accepted quoted string as lsps array")
	}
	if _, err := formatRulesFromDoc(mustParseDoc(t, "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = \"[\\\"gofmt\\\"]\"\n"), SourceProject); err == nil {
		t.Error("formatRulesFromDoc accepted quoted string as formatter command array")
	}
	if _, err := formatRulesFromDoc(mustParseDoc(t, "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n'*.go' = [\"gofmt\"]\n"), SourceProject); err == nil {
		t.Error("formatRulesFromDoc accepted single-quoted pattern key")
	}
	if _, err := formatRulesFromDoc(mustParseDoc(t, "[box]\nmount = \"/ws\"\nlsps = []\n[box.format]\n\"*.go\" = [\"{path}\"]\n"), SourceProject); err == nil {
		t.Error("formatRulesFromDoc accepted {path} as argv[0]")
	}
	if _, err := ParseArray(`[,,,]`); err == nil {
		t.Error("ParseArray accepted empty interior commas")
	}
	if _, err := ParseArray(`["a", , "b"]`); err == nil {
		t.Error("ParseArray accepted double comma")
	}
	if err := checkMount("/.."); err == nil {
		t.Error("checkMount accepted /..")
	}
	for _, badMount := range []string{"/ws\nfoo", "/ws\tfoo", "/ws\x00foo", "/ws\x7ffoo"} {
		if err := checkMount(badMount); err == nil {
			t.Errorf("checkMount accepted control char in %q", badMount)
		}
	}
	if _, err := routesFromDoc(mustParseDoc(t, "[box]\nmount = \"/ws\\nfoo\"\nlsps = [\"gopls\"]\n")); err == nil {
		t.Error("routesFromDoc accepted mount with control character")
	}
}

func mustParseDoc(t *testing.T, src string) Doc {
	t.Helper()
	d, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return d
}
