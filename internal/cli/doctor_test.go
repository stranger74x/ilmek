package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
    case "$*" in *myapp-dev*) echo "running 4242" ;; *) exit 1 ;; esac ;;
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

func TestDoctorCustomContainerInDefinitionsTomlAndSingleErrorCount(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	proj := t.TempDir()
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "podman")
	script := `#!/bin/sh
case "$1" in
  --version) echo "podman version 5.0.0" ;;
  compose)   echo "podman-compose version 1.0.0" ;;
  image)     echo "deadbeef" ;;
  inspect)
    case "$*" in *custom-dev*) echo "running 9999" ;; *) exit 1 ;; esac ;;
  exec)
    echo "my-custom-lsp" ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("config_version = \"1\"\noci_engine = \""+fakeBin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defsPath := filepath.Join(cfg, "ilmek", "definitions.toml")
	if err := os.WriteFile(defsPath, []byte("my-custom-lsp = \"custom-dev:/workspaces/custom\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "sync", "--project", proj); code != 0 {
		t.Fatalf("sync: code %d: %s", code, errOut)
	}
	code, out, errOut := runCLI(t, "doctor", "--project", proj)
	if code != 0 {
		t.Fatalf("doctor with custom container in definitions.toml: code %d, out:\n%s\nerr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "container custom-dev: running (PID 9999)") ||
		!strings.Contains(out, "all 1 routed binary(ies) found on PATH in custom-dev") {
		t.Errorf("expected doctor to check custom-dev, got:\n%s", out)
	}

	// Broken definitions.toml should only count as 1 issue, not 3.
	if err := os.WriteFile(defsPath, []byte("not valid toml line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "doctor", "--project", proj)
	if code == 0 || !strings.Contains(errOut, "doctor: 1 issue(s) found") {
		t.Fatalf("broken definitions.toml: code %d, errOut %q, want 1 issue(s)", code, errOut)
	}
}

func TestDoctorWarnsOnContainerProbeTimeout(t *testing.T) {
	cfg := isolated(t)
	if code, _, errOut := runCLI(t, "setup"); code != 0 {
		t.Fatalf("setup: code %d: %s", code, errOut)
	}
	proj := t.TempDir()
	toml := "[slowapp-dev]\nmount = \"/workspaces/slowapp\"\nlsps = [\"gopls\"]\n"
	if err := os.WriteFile(filepath.Join(proj, ".ilmek.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "sync", "--project", proj); code != 0 {
		t.Fatalf("sync: code %d: %s", code, errOut)
	}

	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "podman")
	script := `#!/bin/sh
case "$1" in
  --version) echo "podman version 5.0.0" ;;
  compose)   echo "podman-compose version 1.0.0" ;;
  image)     echo "deadbeef" ;;
  inspect)
    case "$*" in
      *slowapp-dev*) sleep 2 ;;
      *) exit 1 ;;
    esac ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rootCfg := filepath.Join(cfg, "ilmek", "config.toml")
	if err := os.WriteFile(rootCfg, []byte("config_version = \"1\"\noci_engine = \""+fakeBin+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origTimeout := doctorProbeTimeout
	doctorProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { doctorProbeTimeout = origTimeout })

	code, out, errOut := runCLI(t, "doctor", "--project", proj)
	if code != 0 {
		t.Fatalf("doctor timeout should warn not fail: code %d, out:\n%s\nerr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "[warn] container slowapp-dev: status check timed out") {
		t.Errorf("expected timeout warning for slowapp-dev, got:\n%s", out)
	}
	if strings.Contains(out, "container slowapp-dev: not running") {
		t.Errorf("timed-out container should not be reported as not running:\n%s", out)
	}
}
