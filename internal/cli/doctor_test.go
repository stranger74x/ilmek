package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorChecksEngineShimsAndInContainerBinaries(t *testing.T) {
	cfg := isolated(t)
	// Before setup -> fails.
	if code, out, _ := runCLI(t, "doctor", "--project", t.TempDir()); code == 0 || !strings.Contains(out, "ilmek setup") {
		t.Fatalf("doctor before setup: code %d, out %q", code, out)
	}

	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	proj := t.TempDir()
	toml := "[myapp-dev]\nmount = \"/workspaces/myapp\"\nlsps = [\"gopls\", \"golangci-lint-langserver\"]\n"
	if err := os.WriteFile(filepath.Join(proj, ".ilmek.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "sync", "--project", proj); code != 0 {
		t.Fatalf("sync: code %d: %s", code, errOut)
	}

	// Fake engine: responds to --version, compose version, inspect (running myapp-dev),
	// and exec (reports only the binaries listed in FAKE_PRESENT).
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "podman")
	script := `#!/bin/sh
case "$1" in
  --version) echo "podman version 5.0.0" ;;
  compose)   echo "podman-compose version 1.0.0" ;;
  image)     echo "deadbeef" ;;
  inspect)
    if [ "$4" = "myapp-dev" ]; then echo "4242"; else exit 1; fi ;;
  exec)
    for b in $FAKE_PRESENT; do echo "$b"; done ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("config_version = \"1\"\noci_engine = \""+fakeBin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: all binaries present -> exit 0 and config_version is ok.
	t.Setenv("FAKE_PRESENT", "gopls golangci-lint-langserver")
	code, out, errOut := runCLI(t, "doctor", "--project", proj)
	if code != 0 {
		t.Fatalf("doctor healthy: code %d, out:\n%s\nerr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "[info] ilmek ") ||
		!strings.Contains(out, "[ok]   config_version = 1") ||
		!strings.Contains(out, "container myapp-dev: running (PID 4242)") ||
		!strings.Contains(out, "all 2 routed binary(ies) found on PATH in myapp-dev") {
		t.Errorf("unexpected doctor healthy output:\n%s", out)
	}

	// Case 1b: missing config_version -> warns and suggests `ilmek setup --diff`.
	if err := os.WriteFile(rootCfg, []byte("oci_engine = \""+fakeBin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "doctor", "--project", proj)
	if code != 0 {
		t.Fatalf("doctor without config_version: code %d, out:\n%s\nerr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "has no config_version") || !strings.Contains(out, "ilmek setup --to") || !strings.Contains(out, "ilmek setup --diff") {
		t.Errorf("expected config_version warning in doctor output:\n%s", out)
	}

	// Case 2: one binary missing inside running container -> exit 1 with clear fail line.
	t.Setenv("FAKE_PRESENT", "gopls")
	code, out, _ = runCLI(t, "doctor", "--project", proj)
	if code == 0 {
		t.Fatalf("doctor should fail when routed binary is missing in running container:\n%s", out)
	}
	if !strings.Contains(out, "missing on PATH in myapp-dev: golangci-lint-langserver") {
		t.Errorf("doctor output did not name missing binary:\n%s", out)
	}
}
