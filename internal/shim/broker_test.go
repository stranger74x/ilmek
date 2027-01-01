package shim

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/broker"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/pathmap"
)

func TestProxyExecViaBroker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	tmp := t.TempDir()
	fakeEngine := filepath.Join(tmp, "fake-podman")
	// Fake engine acts as an echo LSP server that rewrites nothing itself,
	// letting us verify H -> C -> H rewriting over the broker transport.
	script := `#!/bin/sh
if [ "$1" = "inspect" ]; then
  echo "running 999 img"
  exit 0
fi
# exec -i -w /work -- ctr fake-lsp ...
cat
`
	if err := os.WriteFile(fakeEngine, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "sh-brk-")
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

	// Capture os.Stdout while proxyExec runs.
	origStdout := os.Stdout
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wOut
	defer func() { os.Stdout = origStdout }()

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootUri":"file:///host/proj"}}`
	inMsg := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	mapper := pathmap.New("/host/proj", "/workspaces/proj", filepath.Join(tmp, "cache"))
	engine := container.NewBroker(sock)

	code, err := proxyExec(bufio.NewReader(strings.NewReader(inMsg)), engine, "my-ctr", "fake-lsp", nil, mapper, nil)
	_ = wOut.Close()
	os.Stdout = origStdout

	var out bytes.Buffer
	_, _ = out.ReadFrom(rOut)
	_ = rOut.Close()

	if err != nil || code != 0 {
		t.Fatalf("proxyExec via broker = (%d, %v)", code, err)
	}
	// The fake server echoed the rewritten container URI back, and the shim
	// rewrote it back to the host URI.
	if !strings.Contains(out.String(), `"file:///host/proj"`) {
		t.Fatalf("output missing rewritten host URI: %q", out.String())
	}
}
