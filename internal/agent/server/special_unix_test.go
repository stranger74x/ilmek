//go:build linux

package server

import (
	"bytes"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

func TestServeNeverBlocksOnSpecialFiles(t *testing.T) {
	// A container can plant a FIFO and point a URI at it. Opening one for
	// reading blocks until a writer appears, which used to wedge the agent
	// (and, until the shim's timeout killed it, the whole output stream).
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("cannot create a FIFO here: %v", err)
	}
	sock := filepath.Join(dir, "sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot create a unix socket here: %v", err)
	}
	defer l.Close()

	var in, out bytes.Buffer
	in.Write(request(1, fifo))
	in.Write(request(2, sock))
	in.Write(request(3, "/dev/null")) // a character device
	in.Write(request(4, writeFile(t, dir, "regular.txt", "still served")))

	done := make(chan error, 1)
	go func() { done <- Serve(&in, &out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve blocked on a special file")
	}

	out.Next(len(proto.Hello))
	for id := uint32(1); id <= 3; id++ {
		if gotID, status, payload := readResponse(t, &out); gotID != id || status != proto.StatusErr {
			t.Errorf("request %d: id %d status %d payload %q, want an error", id, gotID, status, payload)
		}
	}
	if _, status, payload := readResponse(t, &out); status != proto.StatusOK || string(payload) != "still served" {
		t.Errorf("a regular file after the special ones: status %d payload %q", status, payload)
	}
}
