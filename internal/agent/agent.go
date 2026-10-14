// Package agent is the in-container half of file materialization: a tiny,
// stateless file server that lsp-adapter itself becomes when it is started
// under the name "lsp-adapter-agent-<hash>" inside a container.
//
// Why it exists: fetching a file with `podman cp` costs one engine process
// per file (~60 ms here, and the engine serializes part of that work, so
// parallel copies hardly help - a jump to a Go package with 45 files took
// ~2.8 s). The agent is started once per LSP session over `podman exec -i`
// and then answers requests over its stdin/stdout at the speed of a pipe:
// a file costs one round trip, not one process.
//
// Principles it follows, the same as the rest of this project:
//   - stateless: no files, no sockets, no daemon. It lives exactly as long
//     as its stdin: when the shim goes away (cleanly or not), the pipe
//     closes, the agent reads EOF and exits.
//   - no dependencies inside the container: it is the same static binary,
//     so it needs no shell, cat or tar - not even in a distroless image.
//   - untrusted by the host: the shim treats everything the agent says as
//     untrusted input (container software can replace the agent binary,
//     after all). It validates sizes and ids, bounds every wait, and only
//     ever writes to paths it computed itself - see package matcache.
//   - optional: if the agent cannot be started (read-only or noexec
//     container /tmp, different architecture, ...) or dies, the shim
//     quietly falls back to fetching through the engine.
//
// Wire protocol (all integers big endian), over the agent's stdio:
//
//	agent -> shim, once, at start:  the Hello line
//	shim -> agent, per request:     u32 id | u32 pathLen | path bytes
//	agent -> shim, per response:    u32 id | u8 status | u64 n | n bytes
//
// status 0: the n bytes are the file's content. status 1: the n bytes are
// an error message (the request failed, the agent is fine). Requests are
// answered strictly in order.
package agent

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// Hello is the first thing the agent writes. It identifies the
	// protocol, and its version: bump it with any wire change.
	Hello = "lsp-adapter-agent v1\n"

	// NamePrefix is what the injected binary's file name starts with; main
	// uses it to tell "run as the agent" from "run as a shim".
	NamePrefix = "lsp-adapter-agent-"

	// MaxFileBytes is the largest file the agent will send (and the shim
	// will accept).
	MaxFileBytes int64 = 64 << 20

	maxPathLen = 4096
	maxErrLen  = 1024

	statusOK  = 0
	statusErr = 1
)

// Main runs the agent on the process's own stdio and returns the exit code.
func Main() int {
	if self, err := os.Executable(); err == nil {
		pruneSuperseded(self)
	}
	if err := Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "lsp-adapter-agent: %v\n", err)
		return 1
	}
	return 0
}

// Serve answers requests from in on out until in reaches EOF.
func Serve(in io.Reader, out io.Writer) error {
	br := bufio.NewReader(in)
	bw := bufio.NewWriter(out)
	if _, err := bw.WriteString(Hello); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}

	for {
		var hdr [8]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if err == io.EOF {
				return nil // stdin closed: the shim is gone, so are we
			}
			return fmt.Errorf("reading request: %w", err)
		}
		id := binary.BigEndian.Uint32(hdr[0:4])
		pathLen := binary.BigEndian.Uint32(hdr[4:8])
		if pathLen == 0 || pathLen > maxPathLen {
			return fmt.Errorf("request %d: bad path length %d", id, pathLen)
		}
		path := make([]byte, pathLen)
		if _, err := io.ReadFull(br, path); err != nil {
			return fmt.Errorf("reading request %d: %w", id, err)
		}

		status, payload := byte(statusOK), []byte(nil)
		data, err := readRegularFile(string(path))
		if err != nil {
			status = statusErr
			msg := err.Error()
			if len(msg) > maxErrLen {
				msg = msg[:maxErrLen]
			}
			payload = []byte(msg)
		} else {
			payload = data
		}
		if err := writeResponse(bw, id, status, payload); err != nil {
			return err
		}
	}
}

// readRegularFile reads path as a reader inside the container would
// (following symlinks), but only if it is a regular file within the size
// cap - never a directory, device, socket or pipe - and without ever
// blocking on one.
func readRegularFile(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%s: not an absolute path", path)
	}
	// O_NONBLOCK: opening a FIFO (or a tty) for reading blocks until the
	// other side shows up, and a container can plant one and point the shim
	// at it. So open without blocking and look at what it is afterwards
	// (fstat on the open descriptor, which can't be swapped under us); the
	// flag has no effect on regular files.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	if info.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%s: %d bytes, over the %d byte limit", path, info.Size(), MaxFileBytes)
	}
	// Read through a limit rather than trusting Stat: the file may be
	// growing, and the response header needs the exact length.
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxFileBytes {
		return nil, fmt.Errorf("%s: over the %d byte limit", path, MaxFileBytes)
	}
	return data, nil
}

func writeResponse(bw *bufio.Writer, id uint32, status byte, payload []byte) error {
	var hdr [13]byte
	binary.BigEndian.PutUint32(hdr[0:4], id)
	hdr[4] = status
	binary.BigEndian.PutUint64(hdr[5:13], uint64(len(payload)))
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := bw.Write(payload); err != nil {
		return err
	}
	return bw.Flush()
}

// FileError is a request the agent answered with an error: this file
// could not be served, but the agent itself is healthy.
type FileError struct{ Msg string }

func (e *FileError) Error() string { return e.Msg }

// Timeouts, vars so tests can shorten them.
var (
	// StartTimeout bounds the wait for the agent's Hello.
	StartTimeout = 5 * time.Second
	// FetchTimeout bounds one request/response round trip. A wedged (or
	// hostile) agent must not be able to stall the language server's
	// output stream.
	FetchTimeout = 10 * time.Second
	// CloseGrace is how long Close waits for the agent to exit on its own
	// after its stdin closes before killing it.
	CloseGrace = time.Second
)

// process is what a Client needs from the started agent process (see
// cmdProc in client.go for the *exec.Cmd adapter).
type process interface {
	Kill() error
	Wait() error
}

// Client talks to a started agent. Requests are serialized.
type Client struct {
	proc process
	in   io.WriteCloser
	out  *bufio.Reader

	mu     sync.Mutex // serializes requests; guards nextID
	nextID uint32

	// dead is atomic, not under mu: Close must be able to mark it (and
	// then kill a stuck agent) while a Fetch is blocked holding mu.
	dead atomic.Bool

	closeOnce sync.Once
}

// ErrDead is returned by Fetch once the agent has failed or been closed.
var ErrDead = errors.New("agent is not running")

// pruneSuperseded removes the copies of the agent that older builds left
// next to self. The shim injects the binary under a name derived from its
// content, so every rebuild adds a file (about 4 MB) to the container's
// /tmp; without this a development container collects them. Only files
// named exactly like an injected agent (prefix + 12 hex digits) and older
// than self are touched, and nothing is touched unless self itself is
// named like one. Deleting a copy that is still running is safe (the
// process keeps its inode); a later session of that older build simply
// injects it again. Errors are ignored: this is housekeeping.
func pruneSuperseded(self string) {
	if !isAgentFileName(filepath.Base(self)) {
		return
	}
	selfInfo, err := os.Stat(self)
	if err != nil {
		return
	}
	dir := filepath.Dir(self)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == filepath.Base(self) || !isAgentFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(selfInfo.ModTime()) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// isAgentFileName reports whether name is NamePrefix followed by exactly
// twelve lowercase hex digits - the shape of every injected copy.
func isAgentFileName(name string) bool {
	rest, ok := strings.CutPrefix(name, NamePrefix)
	if !ok || len(rest) != 12 {
		return false
	}
	for _, c := range rest {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
