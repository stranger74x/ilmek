package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// This is a "copy it anywhere and run it" tool, so it must be static: a cgo
// package anywhere in the dependency graph turns a plain `go build` into a
// dynamically linked binary that needs a matching libc wherever it runs (and
// does not start at all in Alpine or distroless images). This nearly
// happened - archive/tar imports os/user - so it is checked, not just
// documented.
func TestBinaryStaysCgoFree(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not found")
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{if .CgoFiles}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go list failed: %v", err)
	}
	if pkgs := strings.Fields(string(out)); len(pkgs) > 0 {
		t.Errorf("cgo packages in the dependency graph: %v\n"+
			"A plain `go build` would produce a dynamically linked binary, which cannot be relied on to run in other environments (container images, other distros).\n"+
			"Find out who imports them with: go mod why -m <module>, or go list -deps -f '{{.ImportPath}}: {{.Imports}}' . | grep <pkg>",
			pkgs)
	}
}
