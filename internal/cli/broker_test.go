package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrokerFailsBeforeBindingWhenEngineMissing(t *testing.T) {
	isolated(t)

	sockPath := filepath.Join(t.TempDir(), "broker.sock")
	code, _, errOut := runCLI(t, "broker", "--socket", sockPath, "--engine", "nonexistent-oci-engine-xyz")
	if code == 0 {
		t.Fatalf("expected broker to fail when engine binary is not on PATH")
	}
	if !strings.Contains(errOut, "--engine") || !strings.Contains(errOut, "config.toml") {
		t.Errorf("expected actionable error mentioning --engine and config.toml, got: %s", errOut)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Errorf("broker should not create socket %s when engine binary is missing (stat err=%v)", sockPath, err)
	}
}
