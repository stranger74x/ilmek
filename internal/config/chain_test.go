package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseArrays(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want [][]string
		err  string // a piece of the error; empty means no error
	}{
		"two commands":                       {`[["a"], ["b", "c"]]`, [][]string{{"a"}, {"b", "c"}}, ""},
		"one command in a list":              {`[["a", "x"]]`, [][]string{{"a", "x"}}, ""},
		"a trailing comma":                   {`[["a"], ["b"],]`, [][]string{{"a"}, {"b"}}, ""},
		"commas and brackets inside strings": {`[["a,b", "]"], ["[", "c"]]`, [][]string{{"a,b", "]"}, {"[", "c"}}, ""},
		"an escaped quote":                   {`[["say \"hi\", ok"], ["b"]]`, [][]string{{`say "hi", ok`}, {"b"}}, ""},
		"an empty command":                   {`[["a"], []]`, [][]string{{"a"}, nil}, ""},
		"nothing":                            {`[]`, nil, ""},
		"a string among arrays":              {`[["a"], "b"]`, nil, "inside the list"},
		"no comma between":                   {`[["a"] ["b"]]`, nil, "bad array element"},
		"not an array":                       {`"a"`, nil, "expected a list of arrays"},
		"nested too deep":                    {`[[["a"]]]`, nil, "bad array element"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseArrays(tc.raw)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error %v, want one with %q (got %v)", err, tc.err, got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestIsArrayOfArrays(t *testing.T) {
	for raw, want := range map[string]bool{
		`[["a"]]`: true, `[ ["a"], ["b"]]`: true, `[[]]`: true,
		`["a"]`: false, `["a", ["b"]]`: false, `[]`: false, `"a"`: false,
	} {
		if got := IsArrayOfArrays(raw); got != want {
			t.Errorf("IsArrayOfArrays(%s) = %v, want %v", raw, got, want)
		}
	}
}

// An array closes at its last bracket, so a list of arrays can be spread over
// several lines like a flat one.
func TestParseReadsAListOfArraysOverSeveralLines(t *testing.T) {
	doc, err := Parse(strings.NewReader(`[box]
mount = "/w"
lsps = []

[box.format]
"*.ts" = [
  ["eslint_d", "--stdin"],   # first
  ["prettier", "--stdin-filepath", "{path}"],
]
"*.go" = ["goimports"]
`))
	if err != nil {
		t.Fatal(err)
	}
	rules, err := formatRulesFromDoc(doc, SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]FormatRule{}
	for _, r := range rules {
		by[r.Pattern] = r
	}
	want := [][]string{{"eslint_d", "--stdin"}, {"prettier", "--stdin-filepath", "{path}"}}
	if got := by["*.ts"].Steps; !reflect.DeepEqual(got, want) {
		t.Errorf("*.ts steps %q, want %q", got, want)
	}
	if got := by["*.go"].Steps; !reflect.DeepEqual(got, [][]string{{"goimports"}}) {
		t.Errorf("*.go steps %q: a plain command must stay one step", got)
	}
}

func TestParseFormatSteps(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want [][]string
		err  string
	}{
		"one command":               {`["goimports"]`, [][]string{{"goimports"}}, ""},
		"one command with args":     {`["black", "-q", "-"]`, [][]string{{"black", "-q", "-"}}, ""},
		"a chain":                   {`[["goimports"], ["gofmt", "-s"]]`, [][]string{{"goimports"}, {"gofmt", "-s"}}, ""},
		"a chain of one":            {`[["goimports"]]`, [][]string{{"goimports"}}, ""},
		"nothing":                   {`[]`, nil, "the command is empty"},
		"an empty first command":    {`[[]]`, nil, "the command is empty"},
		"an empty second command":   {`[["a"], []]`, nil, "step 2: the command is empty"},
		"an empty name":             {`[["a"], [""]]`, nil, "step 2: the command is empty"},
		"strings and arrays":        {`["a", ["b"]]`, nil, "cannot be mixed"},
		"arrays and strings":        {`[["a"], "b"]`, nil, "the commands must be a list of arrays"},
		"a string, then arrays":     {`["a", ["b"], ["c"]]`, nil, "cannot be mixed"},
		"a bare string":             {`"goimports"`, nil, "the command must be an array"},
		"{file} in step 2":          {`[["a"], ["b", "-i", "{file}"]]`, [][]string{{"a"}, {"b", "-i", "{file}"}}, ""},
		"{file} in a single one":    {`["b", "{file}"]`, [][]string{{"b", "{file}"}}, ""},
		"{file} inside an argument": {`["b", "--out={file}"]`, [][]string{{"b", "--out={file}"}}, ""},
		"{file} as the command":     {`[["a"], ["{file}"]]`, nil, "step 2: the command itself cannot be {file}"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseFormatSteps(tc.raw)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error %v, want one with %q (got %q)", err, tc.err, got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// FuzzParseFormatSteps feeds the reader of a formatter's commands anything. It
// must never panic, and what it accepts must be commands that can be run.
func FuzzParseFormatSteps(f *testing.F) {
	for _, seed := range []string{
		`["goimports"]`, `[["goimports"], ["gofmt", "-s"]]`, `[]`, `[[]]`, `["a", ["b"]]`, `[["a"] ["b"]]`,
		`[["a,b", "]"], ["[", "c"]]`, `[["say \"hi\""]]`, `[[["deep"]]]`, "[\n[\"a\"],\n]", `["b", "{file}"]`, `[["{file}"]]`, ``, `"x"`, `[`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		_ = IsArrayOfArrays(raw)
		_, _ = ParseArrays(raw)
		steps, err := parseFormatSteps(raw)
		if err != nil {
			return
		}
		if len(steps) == 0 {
			t.Fatalf("accepted %q with no command", raw)
		}
		for i, argv := range steps {
			if len(argv) == 0 || argv[0] == "" || strings.Contains(argv[0], "{file}") {
				t.Fatalf("accepted %q: command %d is %q", raw, i+1, argv)
			}
		}
	})
}
