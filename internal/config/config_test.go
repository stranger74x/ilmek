package config

import (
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
