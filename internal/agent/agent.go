// Package agent is the in-container helper: a tiny, stateless server that
// lsp-adapter itself becomes when it is started under the name
// "lsp-adapter-agent-<hash>" inside a container. It does two things for the
// host, over its stdin and stdout (the protocol is in protocol.go): it serves
// files, and it runs commands.
//
// Why it exists. Fetching a file with `podman cp` costs one engine process
// per file (~60 ms here, and the engine serializes part of that work, so
// parallel copies hardly help - a jump to a Go package with 45 files took
// ~2.8 s); running a command with `podman exec` costs one more (~115 ms on
// top of the command itself). The helper is started once, over `podman exec
// -i`, and then answers requests at the speed of a pipe: a file or a command
// costs one round trip, not one process.
//
// Principles it follows, the same as the rest of this project:
//   - stateless: no files, no sockets, no daemon. It lives exactly as long
//     as its stdin: when the shim goes away (cleanly or not), the pipe
//     closes, the agent reads EOF, stops every command it was running (the
//     whole process group of each) and exits.
//   - no dependencies inside the container: it is the same static binary,
//     so it needs no shell, cat or tar - not even in a distroless image.
//   - untrusted by the host: the shim treats everything the agent says as
//     untrusted input (container software can replace the agent binary,
//     after all). It validates sizes and ids, bounds every wait, and only
//     ever writes to paths it computed itself - see package matcache.
//   - bounded: a command has a time limit, may print at most MaxFileBytes,
//     and at most maxConcurrentRuns of them run at once.
package agent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// maxConcurrentRuns is how many commands run at the same time; a request for
// another waits (and so do the requests behind it) until one is done.
const maxConcurrentRuns = 4

// Main runs the agent on the process's own stdio and returns the exit code.
func Main() int {
	if self, err := os.Executable(); err == nil {
		pruneSuperseded(self)
	}
	sweepScratch()
	defer finishScratchList()
	if err := Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "lsp-adapter-agent: %v\n", err)
		return 1
	}
	return 0
}

// responder writes responses, one at a time: commands finish on their own
// goroutines.
type responder struct {
	mu sync.Mutex
	bw *bufio.Writer
}

func (r *responder) send(id uint32, status byte, payload []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return writeResponse(r.bw, id, status, payload)
}

// Serve answers requests from in on out until in reaches EOF.
func Serve(in io.Reader, out io.Writer) error {
	br := bufio.NewReader(in)
	resp := &responder{bw: bufio.NewWriter(out)}
	if _, err := resp.bw.WriteString(Hello); err != nil {
		return err
	}
	if err := resp.bw.Flush(); err != nil {
		return err
	}

	// Everything that runs belongs to ctx: when Serve returns, for whatever
	// reason, the commands are stopped and waited for.
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer func() {
		stop()
		running.Wait()
	}()
	var (
		runsMu sync.Mutex
		runs   = map[uint32]context.CancelFunc{} // the runs in flight, by request id
		slots  = make(chan struct{}, maxConcurrentRuns)
	)

	for {
		var hdr [9]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil // stdin closed: the shim is gone, so are we
			}
			return fmt.Errorf("reading request: %w", err)
		}
		id := binary.BigEndian.Uint32(hdr[0:4])
		kind := hdr[4]
		n := binary.BigEndian.Uint32(hdr[5:9])
		limit := uint32(maxBody)
		if kind == kindFetch {
			limit = maxPathLen
		}
		if n == 0 || n > limit {
			return fmt.Errorf("request %d: bad body length %d", id, n)
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			return fmt.Errorf("reading request %d: %w", id, err)
		}

		switch kind {
		case kindFetch:
			status, payload := byte(statusOK), []byte(nil)
			data, err := readRegularFile(string(body))
			if err != nil {
				status, payload = statusErr, errPayload(err)
			} else {
				payload = data
			}
			if err := resp.send(id, status, payload); err != nil {
				return err
			}

		case kindRun:
			spec, err := decodeRun(body)
			if err != nil {
				if err := resp.send(id, statusErr, errPayload(err)); err != nil {
					return err
				}
				continue
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return nil
			}
			runCtx, cancel := context.WithCancel(ctx)
			runsMu.Lock()
			runs[id] = cancel
			runsMu.Unlock()
			running.Add(1)
			go func() {
				defer running.Done()
				status, payload := runCommand(runCtx, spec)
				runsMu.Lock()
				delete(runs, id)
				runsMu.Unlock()
				cancel()
				<-slots // free before answering: a slow reader of answers must not stop new work
				if err := resp.send(id, status, payload); err != nil {
					stop() // the shim cannot be answered: nothing more is worth doing
				}
			}()

		case kindCancel:
			if len(body) != 4 {
				if err := resp.send(id, statusErr, []byte("a cancel request needs the id of a run")); err != nil {
					return err
				}
				continue
			}
			runsMu.Lock()
			cancel := runs[binary.BigEndian.Uint32(body)]
			runsMu.Unlock()
			if cancel != nil {
				cancel() // the run answers; the cancel itself has no answer
			}

		default:
			if err := resp.send(id, statusErr, []byte(fmt.Sprintf("unknown request kind %d", kind))); err != nil {
				return err
			}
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
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: opening what the host asked for is the helper's job; what it opened is checked next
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
