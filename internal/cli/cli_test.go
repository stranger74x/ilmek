package cli

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/config"
)

func TestParseProjectFlag(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	parse := func(args []string) (string, []string, error) {
		f := newFlags("test")
		project, err := f.parse(args)
		return project, f.Args(), err
	}

	tests := []struct {
		name        string
		args        []string
		wantProject string
		wantRest    []string
	}{
		{"no args defaults to cwd", nil, cwd, nil},
		{"flag before separator (the separator is consumed)", []string{"--project", "/p", "--", "ed"}, "/p", []string{"ed"}},
		{"flag only", []string{"--project", "/p"}, "/p", nil},
		{"= form", []string{"--project=/p", "ed"}, "/p", []string{"ed"}},
		{"no separator: parsing stops at the command", []string{"ed", "--project", "/x"}, cwd, []string{"ed", "--project", "/x"}},
		{
			"--project after separator belongs to the command",
			[]string{"--", "ed", "--project", "/x", "b"},
			cwd,
			[]string{"ed", "--project", "/x", "b"},
		},
		{
			"both: ours before, theirs after",
			[]string{"--project", "/p", "--", "ed", "--project", "/x"},
			"/p",
			[]string{"ed", "--project", "/x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project, rest, err := parse(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if project != tt.wantProject {
				t.Errorf("project = %q, want %q", project, tt.wantProject)
			}
			if len(rest) == 0 && len(tt.wantRest) == 0 {
				return // nil vs empty is not a difference worth asserting
			}
			if !reflect.DeepEqual(rest, tt.wantRest) {
				t.Errorf("rest = %#v, want %#v", rest, tt.wantRest)
			}
		})
	}

	// A mistake is reported, not guessed at.
	for name, args := range map[string][]string{
		"--project without a value": {"--project"},
		"a mistyped flag":           {"--proect", "/x"},
	} {
		if _, _, err := parse(args); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseProjectOnlyRejectsLeftovers(t *testing.T) {
	t.Chdir(t.TempDir())
	// a mistyped flag or a stray word must not silently fall back to cwd
	if _, err := parseProjectOnly("up", []string{"--proect", "/x"}); err == nil || !strings.Contains(err.Error(), "proect") {
		t.Fatalf("mistyped flag: err = %v, want an error naming it", err)
	}
	if _, err := parseProjectOnly("up", []string{"stray"}); err == nil || !strings.Contains(err.Error(), `"stray"`) {
		t.Fatalf("stray word: err = %v, want an unexpected-argument error", err)
	}
	if _, err := parseProjectOnly("up", []string{"--project", t.TempDir()}); err != nil {
		t.Fatalf("valid invocation rejected: %v", err)
	}
}

func TestNoArgs(t *testing.T) {
	if err := noArgs("clean", nil); err != nil {
		t.Fatal(err)
	}
	if err := noArgs("clean", []string{"x"}); err == nil {
		t.Fatal("expected an error for a stray argument")
	}
}

func statusFixture() statusInput {
	const self = "/bin/ilmek"
	states := map[string]string{
		"gopls": "ok",
		"bash":  "stale (run `ilmek sync`)",
		// no shim for taplo
	}
	return statusInput{
		Project:   "/home/u/proj",
		Universal: "ilmek-universal-proj-abcd1234",
		ShimsDir:  "/shims",
		Self:      self,
		Routes: []config.SourcedRoute{
			{Name: "bash", Source: config.SourceUniversal, Route: config.Route{Container: "universal", Mount: "/workspace/{name}"}},
			{Name: "gopls", Source: config.SourceProject, Route: config.Route{Container: "proj-dev", Mount: "/src"}},
			{Name: "taplo", Source: config.SourceUniversal, Route: config.Route{Container: "universal", Mount: "/workspace/{name}"}},
		},
		State: func(c string) string {
			if c == "proj-dev" {
				return "running (pid 7)"
			}
			return "stopped"
		},
		ShimState: func(name string) string {
			if s, ok := states[name]; ok {
				return s
			}
			return "missing (run `ilmek sync`)"
		},
	}
}

// statusRows indexes the table rows of out by their first column.
func statusRows(out string) map[string]string {
	rows := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			rows[f[0]] = line
		}
	}
	return rows
}

func TestPrintStatusDefaultListsOnlyProjectRoutes(t *testing.T) {
	var buf bytes.Buffer
	if err := printStatus(&buf, statusFixture()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		"project:   /home/u/proj",
		"universal: ilmek-universal-proj-abcd1234 (stopped)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing header line %q in:\n%s", want, out)
		}
	}
	rows := statusRows(out)
	gopls, ok := rows["gopls"]
	if !ok {
		t.Fatalf("no gopls row in:\n%s", out)
	}
	for _, w := range []string{"proj-dev", "/src", "running (pid 7)", "ok"} {
		if !strings.Contains(gopls, w) {
			t.Errorf("gopls row lacks %q: %q", w, gopls)
		}
	}
	if strings.Contains(out, "FROM") {
		t.Errorf("FROM column belongs to --all only:\n%s", out)
	}
	// universal rows are summarized, not listed - but their broken shims
	// (bash is stale, taplo missing) are still counted
	if _, listed := rows["bash"]; listed {
		t.Errorf("universal route listed without --all:\n%s", out)
	}
	if !strings.Contains(out, "+ 2 universal route(s) (--all to list); 2 shim(s) missing or stale - run `ilmek sync`") {
		t.Errorf("missing or wrong universal summary line:\n%s", out)
	}
}

func TestPrintStatusAllListsEveryRoute(t *testing.T) {
	in := statusFixture()
	in.All = true
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	rows := statusRows(out)
	checks := map[string][]string{
		"bash":  {"universal", "/workspace/proj", "stopped", "stale"},
		"gopls": {"project", "proj-dev", "/src", "running (pid 7)", "ok"},
		"taplo": {"universal", "/workspace/proj", "stopped", "missing"},
	}
	for name, wants := range checks {
		row, ok := rows[name]
		if !ok {
			t.Errorf("no row for %s in:\n%s", name, out)
			continue
		}
		for _, w := range wants {
			if !strings.Contains(row, w) {
				t.Errorf("%s row lacks %q: %q", name, w, row)
			}
		}
	}
	if strings.Contains(out, "--all to list") {
		t.Errorf("summary line makes no sense when everything is listed:\n%s", out)
	}
}

func TestPrintStatusSummaryHasNoSyncHintWhenHealthy(t *testing.T) {
	in := statusFixture()
	in.ShimState = func(string) string { return "ok" }
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "+ 2 universal route(s) (--all to list)\n") || strings.Contains(out, "missing or stale") {
		t.Errorf("unexpected summary:\n%s", out)
	}
}

func TestPrintStatusNoProjectRoutes(t *testing.T) {
	in := statusFixture()
	in.Routes = in.Routes[:1] // only the universal "bash" route
	in.ShimState = func(string) string { return "ok" }
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "no project-specific routes") || !strings.Contains(out, "+ 1 universal route(s)") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestPrintStatusNoRoutesAtAll(t *testing.T) {
	var buf bytes.Buffer
	err := printStatus(&buf, statusInput{
		Project: "/p", Universal: "u", State: func(string) string { return "stopped" },
		ShimState: func(string) string { return "missing (run `ilmek sync`)" },
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "no project-specific routes") || strings.Contains(out, "universal route") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestVersionStringShape(t *testing.T) {
	if v := versionString(); !strings.HasPrefix(v, "ilmek ") {
		t.Errorf("versionString() = %q", v)
	}
}

func TestEditorEnv(t *testing.T) {
	const shims = "/home/u/.config/ilmek/shims"
	tests := []struct {
		name string
		env  []string
		want []string
	}{
		{
			"adds PATH when missing",
			[]string{"HOME=/home/u"},
			[]string{"HOME=/home/u", "PATH=" + shims},
		},
		{
			"puts the shims in front of PATH",
			[]string{"PATH=/usr/bin:/bin", "HOME=/home/u"},
			[]string{"PATH=" + shims + ":/usr/bin:/bin", "HOME=/home/u"},
		},
		{
			"does not repeat the shims dir when nested",
			[]string{"PATH=" + shims},
			[]string{"PATH=" + shims},
		},
		{
			"does not repeat it in front of more",
			[]string{"PATH=" + shims + ":/usr/bin"},
			[]string{"PATH=" + shims + ":/usr/bin"},
		},
		{
			"a similar directory name is not the shims dir",
			[]string{"PATH=" + shims + "-old:/bin"},
			[]string{"PATH=" + shims + ":" + shims + "-old:/bin"},
		},
		{
			"leaves other variables alone, including an old project variable",
			[]string{"ILMEK_PROJECT_ROOT=/old", "PATH=/bin"},
			[]string{"ILMEK_PROJECT_ROOT=/old", "PATH=" + shims + ":/bin"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := editorEnv(tt.env, shims); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("editorEnv() =\n  %q\nwant\n  %q", got, tt.want)
			}
		})
	}
}

// run takes no --project any more, and says so instead of trying to run a
// program of that name.
func TestRunNoLongerTakesProject(t *testing.T) {
	for _, args := range [][]string{{"--project", "/p", "hx"}, {"--", "--project=/p", "hx"}} {
		err := cmdRun(args)
		if err == nil || !strings.Contains(err.Error(), "no longer takes --project") {
			t.Errorf("run %q: err %v", args, err)
		}
	}
	if err := cmdRun(nil); err == nil || !strings.Contains(err.Error(), "usage: ilmek run") {
		t.Errorf("no editor: err %v", err)
	}
}

func TestHelpGoesToStdout(t *testing.T) {
	// `ilmek help | grep run` must work, so asked-for help is on
	// stdout; a mistake (no command, unknown command) stays on stderr.
	capture := func(f **os.File, run func() int) (string, int) {
		t.Helper()
		orig := *f
		defer func() { *f = orig }()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		*f = w
		code := run()
		w.Close()
		var buf bytes.Buffer
		buf.ReadFrom(r)
		return buf.String(), code
	}

	out, code := capture(&os.Stdout, func() int { return Run([]string{"help"}) })
	if code != 0 || !strings.Contains(out, "ilmek run") {
		t.Errorf("help: code %d, stdout %q", code, out)
	}
	for _, args := range [][]string{nil, {"nonsense"}} {
		var code int
		out, _ = capture(&os.Stdout, func() int {
			_, code = capture(&os.Stderr, func() int { return Run(args) })
			return code
		})
		if code != 1 || out != "" {
			t.Errorf("Run(%q): code %d, stdout %q (want 1 and nothing)", args, code, out)
		}
	}
}

func TestWriteIfMissingNeverOverwrites(t *testing.T) {
	path := t.TempDir() + "/f.toml"
	if err := writeIfMissing(path, "default\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeIfMissing(path, "default\n"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "mine\n" {
		t.Errorf("file now %q", got)
	}
}

// A version stamped at build time (a release tag) is what the binary says it
// is, not the commit hash the toolchain recorded.
func TestStampedVersionWins(t *testing.T) {
	old := stampedVersion
	t.Cleanup(func() { stampedVersion = old })
	stampedVersion = "v1.2.3"
	if v := versionString(); !strings.HasPrefix(v, "ilmek v1.2.3 (") {
		t.Errorf("versionString() = %q", v)
	}
	v := versionString()
	if agent.HasEmbedded() {
		if !strings.Contains(v, "agents: amd64, arm64") {
			t.Errorf("release versionString() = %q, want embedded agents listed", v)
		}
	} else {
		if !strings.Contains(v, "NO embedded agents") {
			t.Errorf("non-release versionString() = %q, want unsupported build notice", v)
		}
	}
}

func formatRule(pattern, source, container string, argv ...string) config.FormatRule {
	return config.FormatRule{
		Route:   config.Route{Container: container, Mount: "/workspaces/{name}"},
		Pattern: pattern, Steps: [][]string{argv}, Source: source, Section: "[" + container + ".format]",
	}
}

func TestPrintStatusListsTheProjectFormatters(t *testing.T) {
	in := statusFixture()
	in.Formats = []config.FormatRule{
		formatRule("*.go", config.SourceProject, "proj-dev", "goimports"),
		formatRule("*.py", config.SourceProject, "universal", "black", "-q", "--stdin-filename", "{path}", "-"),
		formatRule("*.md", config.SourceUniversal, "universal", "prettier", "--stdin-filepath", "a b.md"),
	}
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	rows := statusRows(out)
	if r := rows["*.go"]; !strings.Contains(r, "proj-dev") || !strings.Contains(r, "running (pid 7)") || !strings.HasSuffix(strings.TrimSpace(r), "goimports") {
		t.Errorf("the go row: %q", r)
	}
	// universal is shown with the project's own container state, not "universal"
	if r := rows["*.py"]; !strings.Contains(r, "stopped") || !strings.Contains(r, "black -q --stdin-filename {path} -") {
		t.Errorf("the python row: %q", r)
	}
	if _, listed := rows["*.md"]; listed {
		t.Error("a universal formatter is listed without --all")
	}
	if !strings.Contains(out, "+ 1 universal formatter(s) (--all to list)") {
		t.Errorf("no hidden-count line:\n%s", out)
	}

	in.All = true
	buf.Reset()
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	if r := statusRows(buf.String())["*.md"]; !strings.Contains(r, config.SourceUniversal) || !strings.Contains(r, `prettier --stdin-filepath "a b.md"`) {
		t.Errorf("--all: the markdown row: %q", r)
	}
}

func TestPrintStatusSaysWhenThereAreNoFormatters(t *testing.T) {
	var buf bytes.Buffer
	if err := printStatus(&buf, statusFixture()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "no project-specific formatters") {
		t.Errorf("status:\n%s", buf.String())
	}
}

// A formatter config that is wrong is shown in full, and the routes above it
// are still shown: status is where you look for what is wrong.
func TestPrintStatusShowsAFormatterConfigError(t *testing.T) {
	in := statusFixture()
	in.FormatErr = errors.New("/home/u/proj/.ilmek.toml: [proj-dev.format]: pattern \"*.go\" is written twice")
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"formatters: CONFIG ERROR", `pattern "*.go" is written twice`, "gopls"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
}

func TestCommandLineQuotesWhatNeedsIt(t *testing.T) {
	if got := commandLine([]string{"prettier", "--x", "a b", "", `q"q`}); got != `prettier --x "a b" "" "q\"q"` {
		t.Errorf("got %s", got)
	}
}

// A chain is shown as the commands joined by " | ", each as it is written.
func TestPrintStatusShowsAChainOfCommands(t *testing.T) {
	in := statusFixture()
	chain := formatRule("*.ts", config.SourceProject, "universal", "x")
	chain.Steps = [][]string{{"eslint_d", "--stdin"}, {"prettier", "--stdin-filepath", "{path}"}}
	in.Formats = []config.FormatRule{chain}
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	if r := statusRows(buf.String())["*.ts"]; !strings.HasSuffix(strings.TrimSpace(r), "eslint_d --stdin | prettier --stdin-filepath {path}") {
		t.Errorf("the row: %q", r)
	}
}

func TestStatusJSONHelpers(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"ok", "ok"},
		{"missing (run `ilmek sync`)", "missing"},
		{"stale (run `ilmek sync`)", "stale"},
		{"custom", "custom"},
	} {
		if got := shimStatusCode(tc.in); got != tc.want {
			t.Errorf("shimStatusCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, tc := range []struct {
		raw  string
		want containerStatus
	}{
		{"running", containerStatus{State: "running"}},
		{"running (pid 7)", containerStatus{State: "running"}},
		{"stopped", containerStatus{State: "stopped"}},
		{"unknown", containerStatus{State: "unknown"}},
		{"unknown: container engine not found", containerStatus{State: "unknown", Detail: "container engine not found"}},
	} {
		in := statusInput{State: func(string) string { return tc.raw }}
		if got := containerStatusOf(in, "c"); got != tc.want {
			t.Errorf("containerStatusOf(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}
