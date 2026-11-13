package container

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Up and down both go through one compose call: the project name, the
// container name and the project root reach the compose file the same way,
// and only the subcommand differs.
func TestComposeCallsGetTheSameEnvironment(t *testing.T) {
	const name = "lsp-universal-backend-abc123"
	composeFiles := []string{"compose.yaml", "compose.git.yaml"}
	for _, tc := range []struct {
		verb        string
		run         func(Engine, string) error
		root        string
		wantSubcmd  string
		wantProject string
	}{
		{"up", func(e Engine, root string) error { return e.ComposeUp(composeFiles, name, root) },
			"/home/user/projects/backend", "-p " + name + " up -d", "backend"},
		// a trailing slash on the root must not leak into the basename
		{"down", func(e Engine, root string) error { return e.ComposeDown(composeFiles, name, root) },
			"/home/user/projects/backend/", "-p " + name + " down", "backend"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "podman")
			script := "#!/bin/sh\necho \"argv: $*\" >> \"$OUTFILE\"\nenv | grep LSP_ADAPTER_ >> \"$OUTFILE\"\nexit 0\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			outFile := filepath.Join(dir, "out.log")
			t.Setenv("OUTFILE", outFile)

			if err := tc.run(New(bin), tc.root); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(outFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"-f compose.yaml -f compose.git.yaml " + tc.wantSubcmd,
				"LSP_ADAPTER_PROJECT_NAME=" + tc.wantProject,
				"LSP_ADAPTER_CONTAINER_NAME=" + name,
				"LSP_ADAPTER_PROJECT_ROOT=" + tc.root,
				"LSP_ADAPTER_UID=" + strconv.Itoa(os.Getuid()),
				"LSP_ADAPTER_GID=" + strconv.Itoa(os.Getgid()),
			} {
				if !strings.Contains(string(got), want) {
					t.Errorf("missing %q in:\n%s", want, got)
				}
			}
		})
	}
}
