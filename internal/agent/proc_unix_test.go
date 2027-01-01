//go:build unix

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestClientCloseKillsProcessGroup(t *testing.T) {
	origGrace := CloseGrace
	CloseGrace = 100 * time.Millisecond
	t.Cleanup(func() { CloseGrace = origGrace })

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")
	script := filepath.Join(dir, "fake-agent.sh")
	// Print the Hello greeting, spawn a background grandchild that holds stdout
	// open, record its PID, and ignore stdin EOF so Close() must kill it.
	body := "#!/bin/sh\n" +
		"sleep 30 &\n" +
		"echo $! > " + pidFile + "\n" +
		"printf '" + Hello + "'\n" +
		"while true; do sleep 1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	cl, err := StartContext(context.Background(), exec.Command(script))
	if err != nil {
		t.Fatalf("StartContext: %v", err)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		cl.Close()
		t.Fatalf("reading grandchild pid: %v", err)
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || grandchildPID <= 0 {
		cl.Close()
		t.Fatalf("bad grandchild pid %q: %v", string(raw), err)
	}

	start := time.Now()
	cl.Close()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Close() took %v; grandchild holding stdout likely delayed Wait", elapsed)
	}

	// Give the kernel a brief moment to reap the killed grandchild.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(grandchildPID, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(grandchildPID, syscall.SIGKILL)
	t.Fatalf("grandchild process %d survived Client.Close()", grandchildPID)
}
