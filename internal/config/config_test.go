package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArrayParsingSingleLine(t *testing.T) {
	got, err := ParseArray(`["a", "b", "c"]`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("index %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestArrayParsingEmpty(t *testing.T) {
	got, err := ParseArray(`[]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty slice, got %v", got)
	}
}

func TestArrayParsingTrailingComma(t *testing.T) {
	got, err := ParseArray(`["a", "b",]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("got %v", got)
	}
}

func TestArrayParsingRejectsNonArray(t *testing.T) {
	if _, err := ParseArray(`"just a string"`); err == nil {
		t.Error("expected an error for a non-array value")
	}
}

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

func TestBlockFormSingleLine(t *testing.T) {
	src := `[universal]
mount = "/workspace/{name}"
lsps = ["yaml-language-server", "bash-language-server"]
`
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 2 {
		t.Fatalf("expected 2 routes, got %d: %+v", len(routes), routes)
	}
	want := Route{Container: "universal", Mount: "/workspace/{name}"}
	if routes["yaml-language-server"] != want {
		t.Errorf("got %+v, want %+v", routes["yaml-language-server"], want)
	}
	if routes["bash-language-server"] != want {
		t.Errorf("got %+v, want %+v", routes["bash-language-server"], want)
	}
}

func TestBlockFormLiteralContainerName(t *testing.T) {
	src := `[lsp-adapter-dev]
mount = "/workspaces/lsp-adapter"
lsps = ["gopls"]
`
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := Route{Container: "lsp-adapter-dev", Mount: "/workspaces/lsp-adapter"}
	if routes["gopls"] != want {
		t.Errorf("got %+v, want %+v", routes["gopls"], want)
	}
}

func TestBlockFormMissingMount(t *testing.T) {
	src := `[universal]
lsps = ["gopls"]
`
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routesFromDoc(doc); err == nil {
		t.Error("expected an error for a block section missing 'mount'")
	}
}

func TestAllThreeFormsMixed(t *testing.T) {
	src := "rust-analyzer = \"universal:/workspace\"\n\n" +
		"[universal]\n" +
		"mount = \"/workspace/{name}\"\n" +
		"lsps = [\"yaml-language-server\", \"bash-language-server\"]\n\n" +
		"[clangd]\n" +
		"container = \"my-project-dev\"\n" +
		"mount = \"/src\"\n"
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 4 {
		t.Fatalf("expected 4 routes, got %d: %+v", len(routes), routes)
	}
}

func TestResolveMountSubstitutesName(t *testing.T) {
	r := Route{Container: "universal", Mount: "/workspace/{name}"}
	got := r.ResolveMount("/home/user/projects/backend")
	if got != "/workspace/backend" {
		t.Errorf("got %q", got)
	}
}

func TestResolveMountTrailingSlashIgnored(t *testing.T) {
	r := Route{Container: "universal", Mount: "/workspace/{name}"}
	got := r.ResolveMount("/home/user/projects/backend/")
	if got != "/workspace/backend" {
		t.Errorf("got %q", got)
	}
}

func TestResolveMountNoPlaceholderUnchanged(t *testing.T) {
	r := Route{Container: "universal", Mount: "/workspace"}
	got := r.ResolveMount("/home/user/projects/backend")
	if got != "/workspace" {
		t.Errorf("got %q", got)
	}
}

func TestShorthandRoute(t *testing.T) {
	doc, err := Parse(strings.NewReader(`rust-analyzer = "universal:/workspace"`))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := routes["rust-analyzer"]
	if !ok {
		t.Fatal("expected rust-analyzer route")
	}
	want := Route{Container: "universal", Mount: "/workspace"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestShorthandLiteralContainerName(t *testing.T) {
	doc, err := Parse(strings.NewReader(`clangd = "my-project-dev:/src"`))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := Route{Container: "my-project-dev", Mount: "/src"}
	if routes["clangd"] != want {
		t.Errorf("got %+v, want %+v", routes["clangd"], want)
	}
}

func TestShorthandRejectsMissingColon(t *testing.T) {
	doc, _ := Parse(strings.NewReader(`clangd = "universal"`))
	if _, err := routesFromDoc(doc); err == nil {
		t.Error("expected an error for a shorthand value with no ':'")
	}
}

func TestShorthandRejectsRelativeMount(t *testing.T) {
	doc, _ := Parse(strings.NewReader(`clangd = "universal:workspace"`))
	if _, err := routesFromDoc(doc); err == nil {
		t.Error("expected an error for a non-absolute mount path")
	}
}

func TestExpandedFormSection(t *testing.T) {
	doc, err := Parse(strings.NewReader("[clangd]\ncontainer = \"universal\"\nmount = \"/workspace\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := Route{Container: "universal", Mount: "/workspace"}
	if routes["clangd"] != want {
		t.Errorf("got %+v, want %+v", routes["clangd"], want)
	}
}

func TestExpandedFormOverridesShorthandForSameName(t *testing.T) {
	src := "clangd = \"universal:/workspace\"\n\n[clangd]\ncontainer = \"my-project-dev\"\nmount = \"/src\"\n"
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := Route{Container: "my-project-dev", Mount: "/src"}
	if routes["clangd"] != want {
		t.Errorf("expanded form should win: got %+v, want %+v", routes["clangd"], want)
	}
}

func TestMixedShorthandAndSectionsForDifferentNames(t *testing.T) {
	src := "yaml-language-server = \"universal:/workspace\"\n\n[clangd]\ncontainer = \"my-project-dev\"\nmount = \"/src\"\n"
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 2 {
		t.Fatalf("expected 2 routes, got %d: %+v", len(routes), routes)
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
		for _, keys := range doc {
			for _, raw := range keys {
				_, _ = ParseArray(raw)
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
	write(filepath.Join(xdg, "lsp-adapter", "definitions.toml"), "zls = \"universal:/w\"\ngopls = \"universal:/w\"\n")
	write(filepath.Join(project, ProjectConfigFile), "clangd = \"dev:/src\"\ngopls = \"dev:/src\"\n")

	got, err := AllKnownBinaryNames(project)
	if err != nil || strings.Join(got, ",") != "clangd,gopls,zls" {
		t.Errorf("with a project: %v, %v", got, err)
	}
	got, err = AllKnownBinaryNames("") // `init`: no project yet
	if err != nil || strings.Join(got, ",") != "gopls,zls" {
		t.Errorf("without a project: %v, %v", got, err)
	}
}
