package agent

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// maxStderrKept bounds how much of the agent's stderr is remembered: enough
// to say why it failed to start ("exec format error", "no such file"),
// never unbounded.
const maxStderrKept = 512

// stderrTail keeps the first maxStderrKept bytes written to it.
type stderrTail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if room := maxStderrKept - len(t.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		t.buf = append(t.buf, p[:room]...)
	}
	return len(p), nil
}

func (t *stderrTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

// cmdProc adapts *exec.Cmd to process.
type cmdProc struct{ cmd *exec.Cmd }

func (p cmdProc) Kill() error { return p.cmd.Process.Kill() }
func (p cmdProc) Wait() error { return p.cmd.Wait() }

// Start launches cmd (which must run the agent, e.g. `podman exec -i
// <container> <agent binary>`), wires up its stdio and waits for the
// Hello. The start of the agent's stderr is kept to explain a failed start;
// the rest is discarded. On any failure the process is stopped and reaped
// before returning.
func Start(cmd *exec.Cmd) (*Client, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Client{proc: cmdProc{cmd}, in: stdin, out: bufio.NewReader(stdout)}

	timer := time.AfterFunc(StartTimeout, func() { _ = c.proc.Kill() })
	defer timer.Stop()
	hello := make([]byte, len(Hello))
	if _, err := io.ReadFull(c.out, hello); err != nil || string(hello) != Hello {
		_ = c.proc.Kill()
		_ = c.proc.Wait()
		if err == nil {
			err = fmt.Errorf("unexpected greeting %q", hello)
		}
		if msg := stderr.String(); msg != "" {
			return nil, fmt.Errorf("agent did not start: %w (%s)", err, msg)
		}
		return nil, fmt.Errorf("agent did not start: %w", err)
	}
	return c, nil
}

// Fetch asks the agent for the file at path (an absolute container path)
// and returns its content, at most maxBytes of it. A *FileError means the
// agent could not serve this file but is fine; any other error means the
// agent is broken (and from then on Fetch returns ErrDead): the caller
// should stop using it.
func (c *Client) Fetch(path string, maxBytes int64) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead.Load() {
		return nil, ErrDead
	}
	if len(path) == 0 || len(path) > maxPathLen {
		return nil, &FileError{Msg: fmt.Sprintf("bad path length %d", len(path))}
	}

	// Whatever goes wrong below, a stuck agent is killed after the
	// timeout, which unblocks the read.
	timer := time.AfterFunc(FetchTimeout, func() { _ = c.proc.Kill() })
	defer timer.Stop()

	data, err := c.roundTrip(path, maxBytes)
	if err != nil {
		if _, isFile := err.(*FileError); !isFile {
			c.dead.Store(true)
			_ = c.proc.Kill()
		}
		return nil, err
	}
	return data, nil
}

func (c *Client) roundTrip(path string, maxBytes int64) ([]byte, error) {
	id := c.nextID
	c.nextID++

	req := make([]byte, 8, 8+len(path))
	binary.BigEndian.PutUint32(req[0:4], id)
	binary.BigEndian.PutUint32(req[4:8], uint32(len(path)))
	req = append(req, path...)
	if _, err := c.in.Write(req); err != nil {
		return nil, fmt.Errorf("agent: sending request: %w", err)
	}

	var hdr [13]byte
	if _, err := io.ReadFull(c.out, hdr[:]); err != nil {
		return nil, fmt.Errorf("agent: reading response: %w", err)
	}
	gotID := binary.BigEndian.Uint32(hdr[0:4])
	status := hdr[4]
	n := binary.BigEndian.Uint64(hdr[5:13])
	if gotID != id {
		return nil, fmt.Errorf("agent: response %d to request %d", gotID, id)
	}

	limit := int64(maxErrLen)
	if status == statusOK {
		limit = maxBytes
	}
	if status != statusOK && status != statusErr {
		return nil, fmt.Errorf("agent: unknown status %d", status)
	}
	if n > uint64(limit) {
		return nil, fmt.Errorf("agent: response of %d bytes, over the %d byte limit", n, limit)
	}
	// Read progressively instead of allocating n up front: n is the
	// agent's claim, not yet the agent's delivery.
	payload, err := io.ReadAll(io.LimitReader(c.out, int64(n)))
	if err != nil {
		return nil, fmt.Errorf("agent: reading payload: %w", err)
	}
	if uint64(len(payload)) != n {
		return nil, fmt.Errorf("agent: short payload (%d of %d bytes)", len(payload), n)
	}
	if status == statusErr {
		return nil, &FileError{Msg: string(payload)}
	}
	return payload, nil
}

// Close stops the agent: closing its stdin is the whole shutdown protocol,
// and a process that doesn't exit within CloseGrace is killed. Safe to
// call more than once and from several goroutines; always reaps the
// process.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.dead.Store(true)

		_ = c.in.Close()
		done := make(chan struct{})
		go func() {
			_ = c.proc.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(CloseGrace):
			_ = c.proc.Kill()
			<-done
		}
	})
}
