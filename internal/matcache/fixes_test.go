package matcache

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLimitedBufferCapsSize(t *testing.T) {
	b := &limitedBuffer{limit: 16}
	n, err := b.Write([]byte("0123456789"))
	if err != nil || n != 10 {
		t.Fatalf("first write: n=%d err=%v", n, err)
	}
	n, err = b.Write([]byte("abcdefghij"))
	if err != nil || n != 10 {
		t.Fatalf("second write: n=%d err=%v", n, err)
	}
	if got := b.String(); got != "0123456789abcdef" {
		t.Fatalf("got %q, want %q", got, "0123456789abcdef")
	}
}

func TestFetchEntryBoundsStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	// Emit 32 KiB on stderr and exit non-zero.
	script := "#!/bin/sh\n" +
		"head -c 32768 /dev/zero | tr '\\0' 'E' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := New(bin, "box")
	c.root = filepath.Join(dir, "cache", "box")
	defer c.Close()

	_, err := c.fetchEntry("/etc/hosts", filepath.Join(c.root, "etc", "hosts"))
	if err == nil {
		t.Fatal("expected error from failing engine")
	}
	if len(err.Error()) > maxStderrBytes+256 {
		t.Fatalf("error length %d exceeds bounded stderr limit %d", len(err.Error()), maxStderrBytes)
	}
	if !strings.Contains(err.Error(), "EEEE") {
		t.Fatalf("expected stderr excerpt in error, got %q", err.Error())
	}
}

func TestCacheCloseCancelsInFlightLaunchAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	started := filepath.Join(dir, "started")
	script := "#!/bin/sh\n" +
		"echo started > " + started + "\n" +
		"sleep 30\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ILMEK_NO_AGENT", "")
	c := New(bin, "box")
	c.agentArch = func() (string, error) { return "amd64", nil }
	c.agentBinary = func(string) ([]byte, error) { return []byte("fake-agent"), nil }
	c.StartAgent()

	// Wait briefly for the fake engine to start.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	closeStart := time.Now()
	c.Close()
	select {
	case <-c.agentReady:
	case <-time.After(3 * time.Second):
		t.Fatal("Close() did not cancel in-flight launchAgent()")
	}
	if elapsed := time.Since(closeStart); elapsed > 2*time.Second {
		t.Errorf("Close() took %v to cancel in-flight launchAgent()", elapsed)
	}
	if c.agent.Load() != nil {
		t.Error("expected nil agent after Close()")
	}
}

func TestCacheLaunchAgentBailsAfterClose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "podman")
	marker := filepath.Join(dir, "ran")
	script := "#!/bin/sh\necho ran > " + marker + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ILMEK_NO_AGENT", "")
	c := New(bin, "box")
	c.Close()
	c.StartAgent()
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("launchAgent ran engine after Close()")
	}
}

func TestFetchEntrySymlinkGracefulExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	dir := t.TempDir()
	tarFile := filepath.Join(dir, "link.tar")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/real/target.h",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tarFile, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(dir, "exited-cleanly")
	bin := filepath.Join(dir, "podman")
	// Write the tar archive, wait briefly as if unmounting, then write marker.
	// If fetchEntry SIGKILLs the process instead of letting it exit gracefully,
	// the marker will never be written.
	script := "#!/bin/sh\n" +
		"cat " + tarFile + "\n" +
		"sleep 0.05\n" +
		"echo ok > " + marker + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := New(bin, "box")
	c.root = filepath.Join(dir, "cache", "box")
	defer c.Close()

	target, err := c.fetchEntry("/usr/include/link", filepath.Join(c.root, "usr", "include", "link"))
	if err != nil {
		t.Fatalf("fetchEntry: %v", err)
	}
	if target != "/real/target.h" {
		t.Fatalf("target = %q, want /real/target.h", target)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected symlink fetch engine to exit cleanly (not SIGKILLed): %v", err)
	}
}
