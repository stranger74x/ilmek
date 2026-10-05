package cli

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"lsp-adapter/internal/config"
)

func TestParseProjectFlag(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	tests := []struct {
		name        string
		args        []string
		wantProject string
		wantRest    []string
	}{
		{"no args defaults to cwd", nil, cwd, []string{}},
		{"flag before separator", []string{"--project", "/p", "--", "ed"}, "/p", []string{"--", "ed"}},
		{"flag only", []string{"--project", "/p"}, "/p", []string{}},
		{"= form", []string{"--project=/p", "ed"}, "/p", []string{"ed"}},
		{"no separator: parsing stops at the command", []string{"ed", "--project", "/x"}, cwd, []string{"ed", "--project", "/x"}},
		{
			"--project after separator belongs to the command",
			[]string{"--", "ed", "--project", "/x", "b"},
			cwd,
			[]string{"--", "ed", "--project", "/x", "b"},
		},
		{
			"both: ours before, theirs after",
			[]string{"--project", "/p", "--", "ed", "--project", "/x"},
			"/p",
			[]string{"--", "ed", "--project", "/x"},
		},
		{"unknown flag is left for the caller", []string{"--proect", "/x"}, cwd, []string{"--proect", "/x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project, rest, err := parseProjectFlag(tt.args)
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

	if _, _, err := parseProjectFlag([]string{"--project"}); err == nil {
		t.Error("expected an error for --project without a value")
	}
}

func TestParseProjectOnlyRejectsLeftovers(t *testing.T) {
	t.Chdir(t.TempDir())
	// a mistyped flag must not silently fall back to cwd
	_, err := parseProjectOnly("up", []string{"--proect", "/x"})
	if err == nil || !strings.Contains(err.Error(), `"--proect"`) {
		t.Fatalf("err = %v, want unexpected-argument error naming --proect", err)
	}
	if _, err := parseProjectOnly("up", []string{"--project", "/p"}); err != nil {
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

func TestPrintStatus(t *testing.T) {
	const self = "/bin/lsp-adapter"
	links := map[string]string{
		"/shims/gopls": self,
		"/shims/bash":  "/old/place/lsp-adapter",
		// no link for taplo
	}
	in := statusInput{
		Project:   "/home/u/proj",
		Universal: "lsp-universal-proj-abcd1234",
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
		Readlink: func(p string) (string, error) {
			if v, ok := links[p]; ok {
				return v, nil
			}
			return "", os.ErrNotExist
		},
	}
	var buf bytes.Buffer
	if err := printStatus(&buf, in); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		"project:   /home/u/proj",
		"universal: lsp-universal-proj-abcd1234 (stopped)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing header line %q in:\n%s", want, out)
		}
	}
	rows := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			rows[f[0]] = line
		}
	}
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
}

func TestPrintStatusNoRoutes(t *testing.T) {
	var buf bytes.Buffer
	err := printStatus(&buf, statusInput{
		Project: "/p", Universal: "u", State: func(string) string { return "stopped" },
		Readlink: func(string) (string, error) { return "", errors.New("unused") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "no routes defined") {
		t.Errorf("unexpected output:\n%s", buf.String())
	}
}

func TestVersionStringShape(t *testing.T) {
	if v := versionString(); !strings.HasPrefix(v, "lsp-adapter ") {
		t.Errorf("versionString() = %q", v)
	}
}
