package matcache

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stranger74x/ilmek/internal/broker"
)

func TestCacheFetchViaBroker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	writeTar := func(name string, hdr *tar.Header, body string) string {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	regTar := writeTar("reg.tar", &tar.Header{Name: "a.h", Typeflag: tar.TypeReg, Mode: 0o644, Size: 7}, "int x;\n")
	linkTar := writeTar("link.tar", &tar.Header{Name: "b.h", Typeflag: tar.TypeSymlink, Linkname: "a.h", Mode: 0o777}, "")

	fakeEngine := filepath.Join(tmp, "fake-podman")
	script := `#!/bin/sh
case "$2" in
  my-ctr:/usr/include/a.h) cat "` + regTar + `" ;;
  my-ctr:/usr/include/b.h) cat "` + linkTar + `" ;;
  *) echo "no such file" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(fakeEngine, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "mc-brk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "b.sock")

	ln, err := broker.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = (&broker.Server{EngineBin: fakeEngine}).Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// Client has no local engine binary, only the broker socket.
	c := NewWithBroker("/no/such/engine", sock, "my-ctr")

	local, err := c.EnsureLocal("/usr/include/b.h")
	if err != nil {
		t.Fatalf("EnsureLocal via broker symlink: %v", err)
	}
	got, err := os.ReadFile(local)
	if err != nil || string(got) != "int x;\n" {
		t.Fatalf("cached content = %q, %v; want %q", got, err, "int x;\n")
	}
	if _, err := c.EnsureLocal("/usr/include/missing.h"); err == nil {
		t.Fatal("EnsureLocal missing file succeeded")
	}
}
