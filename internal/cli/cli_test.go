package cli

import (
	"reflect"
	"testing"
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
			if !reflect.DeepEqual(rest, tt.wantRest) {
				t.Errorf("rest = %#v, want %#v", rest, tt.wantRest)
			}
		})
	}

	if _, _, err := parseProjectFlag([]string{"--project"}); err == nil {
		t.Error("expected an error for --project without a value")
	}
}
