package broker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Client calls the 4 structured RPCs exposed by a host-side `ilmek broker`.
type Client struct {
	SocketPath string
}

// InspectResult is the answer to Inspect.
type InspectResult struct {
	Running bool
	Status  string
	PID     int
	Arch    string
}

// InjectResult is the answer to InjectAgent.
type InjectResult struct {
	Remote string
	Arch   string
}

// FetchResult is the answer to FetchFile.
type FetchResult struct {
	Kind       string // "file" or "symlink"
	Size       int64
	LinkTarget string
}

// ErrUnavailable is returned by Client when connecting to the broker socket
// fails (for example, `ilmek broker` is not running on the host).
var ErrUnavailable = errors.New("ilmek broker is not reachable")

func (c Client) dial(ctx context.Context) (net.Conn, error) {
	if c.SocketPath == "" {
		return nil, fmt.Errorf("%w: broker socket path is empty", ErrUnavailable)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("%w at %s: %w", ErrUnavailable, c.SocketPath, err)
	}
	return conn, nil
}

func responseErr(resp Response) error {
	if resp.EngineMissing {
		if resp.Error != "" {
			return fmt.Errorf("%w: %s", ErrEngineMissing, resp.Error)
		}
		return ErrEngineMissing
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return errors.New("broker returned an error without a message")
}

// wrapRPCError preserves context cancellation/deadline sentinels when a socket
// deadline or AfterFunc cancels an in-flight RPC (Go's net.Conn deadline
// surfaces os.ErrDeadlineExceeded rather than context.DeadlineExceeded).
func wrapRPCError(ctx context.Context, op string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("broker %s: %w: %w", op, ctxErr, err)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			return fmt.Errorf("broker %s: %w: %w", op, context.DeadlineExceeded, err)
		}
	}
	return fmt.Errorf("broker %s: %w", op, err)
}

// Inspect checks whether container is running and optionally retrieves its
// image architecture.
func (c Client) Inspect(ctx context.Context, container string, needArch bool) (InspectResult, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return InspectResult{}, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	req := Request{
		Version:   ProtocolVersion,
		Op:        OpInspect,
		Container: container,
		NeedArch:  needArch,
	}
	if err := writeJSON(conn, req); err != nil {
		return InspectResult{}, wrapRPCError(ctx, "inspect", err)
	}
	var resp Response
	if err := readJSON(conn, &resp); err != nil {
		return InspectResult{}, wrapRPCError(ctx, "inspect", err)
	}
	if !resp.OK {
		return InspectResult{}, responseErr(resp)
	}
	return InspectResult{
		Running: resp.Running,
		Status:  resp.Status,
		PID:     resp.PID,
		Arch:    resp.Arch,
	}, nil
}

// InjectAgent asks the host broker to detect container's architecture and
// stream its own embedded ilmek-agent binary into /tmp inside the container.
func (c Client) InjectAgent(ctx context.Context, container string) (InjectResult, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return InjectResult{}, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	req := Request{
		Version:   ProtocolVersion,
		Op:        OpInjectAgent,
		Container: container,
	}
	if err := writeJSON(conn, req); err != nil {
		return InjectResult{}, wrapRPCError(ctx, "inject_agent", err)
	}
	var resp Response
	if err := readJSON(conn, &resp); err != nil {
		return InjectResult{}, wrapRPCError(ctx, "inject_agent", err)
	}
	if !resp.OK {
		return InjectResult{}, responseErr(resp)
	}
	return InjectResult{Remote: resp.Remote, Arch: resp.Arch}, nil
}

// FetchFile asks the host broker to stream one regular file (or report a
// symlink target) from container:containerPath. When res.Kind == "file", the
// caller must close the returned body.
func (c Client) FetchFile(ctx context.Context, container, containerPath string, maxBytes int64) (FetchResult, io.ReadCloser, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return FetchResult{}, nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })

	req := Request{
		Version:   ProtocolVersion,
		Op:        OpFetchFile,
		Container: container,
		Path:      containerPath,
		MaxBytes:  maxBytes,
	}
	if err := writeJSON(conn, req); err != nil {
		stop()
		_ = conn.Close()
		return FetchResult{}, nil, wrapRPCError(ctx, "fetch_file", err)
	}
	var resp Response
	if err := readJSON(conn, &resp); err != nil {
		stop()
		_ = conn.Close()
		return FetchResult{}, nil, wrapRPCError(ctx, "fetch_file", err)
	}
	if !resp.OK {
		stop()
		_ = conn.Close()
		return FetchResult{}, nil, responseErr(resp)
	}
	res := FetchResult{
		Kind:       resp.Kind,
		Size:       resp.Size,
		LinkTarget: resp.LinkTarget,
	}
	if res.Kind != "file" {
		stop()
		_ = conn.Close()
		return res, nil, nil
	}
	if res.Size < 0 || (maxBytes > 0 && res.Size > maxBytes) {
		stop()
		_ = conn.Close()
		return FetchResult{}, nil, fmt.Errorf("broker fetch_file: invalid file size %d (max %d)", res.Size, maxBytes)
	}
	return res, &limitedConnReader{r: io.LimitReader(conn, res.Size), conn: conn, stop: stop}, nil
}

type limitedConnReader struct {
	r    io.Reader
	conn net.Conn
	stop func() bool
}

func (l *limitedConnReader) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedConnReader) Close() error {
	if l.stop != nil {
		l.stop()
	}
	return l.conn.Close()
}

// ExecStream is an active exec session tunneled through the host broker.
type ExecStream struct {
	conn net.Conn
	outR *io.PipeReader
	errR *io.PipeReader

	Stdin  io.WriteCloser
	Stdout io.Reader
	Stderr io.Reader

	wmu       sync.Mutex
	stdinOnce sync.Once
	closeOnce sync.Once

	done     chan struct{}
	exitCode int
	waitErr  error
}

// StartExec starts an interactive exec session in container via the broker.
func (c Client) StartExec(ctx context.Context, container, workdir string, argv []string) (*ExecStream, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })

	req := Request{
		Version:   ProtocolVersion,
		Op:        OpExec,
		Container: container,
		Workdir:   workdir,
		Argv:      argv,
	}
	if err := writeJSON(conn, req); err != nil {
		stop()
		_ = conn.Close()
		return nil, wrapRPCError(ctx, "exec", err)
	}
	var resp Response
	if err := readJSON(conn, &resp); err != nil {
		stop()
		_ = conn.Close()
		return nil, wrapRPCError(ctx, "exec", err)
	}
	stopped := stop()
	if !stopped || ctx.Err() != nil {
		_ = conn.Close()
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("broker exec: %w", err)
		}
		return nil, fmt.Errorf("broker exec: %w", context.Canceled)
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, responseErr(resp)
	}
	// Clear handshake deadline for the long-lived streaming session.
	_ = conn.SetDeadline(time.Time{})

	outR, outW := io.Pipe()
	errR, errW := io.Pipe()

	s := &ExecStream{
		conn:   conn,
		outR:   outR,
		errR:   errR,
		Stdout: outR,
		Stderr: errR,
		done:   make(chan struct{}),
	}
	s.Stdin = &execStdinWriter{stream: s}

	go s.readLoop(outW, errW)
	return s, nil
}

func (s *ExecStream) readLoop(outW, errW *io.PipeWriter) {
	defer close(s.done)
	defer outW.Close()
	defer errW.Close()
	defer s.conn.Close()

	for {
		typ, payload, err := readFrame(s.conn)
		if err != nil {
			s.exitCode = 1
			s.waitErr = fmt.Errorf("broker exec stream closed: %w", err)
			return
		}
		switch typ {
		case frameStdout:
			if len(payload) > 0 {
				if _, werr := outW.Write(payload); werr != nil {
					s.exitCode = 1
					s.waitErr = fmt.Errorf("broker exec stdout pipe closed: %w", werr)
					return
				}
			}
		case frameStderr:
			if len(payload) > 0 {
				if _, werr := errW.Write(payload); werr != nil {
					s.exitCode = 1
					s.waitErr = fmt.Errorf("broker exec stderr pipe closed: %w", werr)
					return
				}
			}
		case frameExit:
			code, msg, derr := decodeExitPayload(payload)
			if derr != nil {
				s.exitCode = 1
				s.waitErr = derr
				return
			}
			s.exitCode = code
			if msg != "" {
				s.waitErr = errors.New(msg)
			}
			return
		default:
			s.exitCode = 1
			s.waitErr = fmt.Errorf("broker exec: unexpected frame type %d", typ)
			return
		}
	}
}

// Terminate asks the broker to send SIGTERM to the remote engine process group.
func (s *ExecStream) Terminate() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return writeFrame(s.conn, frameSignal, []byte{sigTerm})
}

// Kill asks the broker to send SIGKILL to the remote engine process group and
// closes the socket if signaling fails.
func (s *ExecStream) Kill() error {
	s.wmu.Lock()
	err := writeFrame(s.conn, frameSignal, []byte{sigKill})
	s.wmu.Unlock()
	if err != nil {
		_ = s.Close()
	}
	return err
}

// Wait blocks until the remote process exits (or the broker connection drops)
// and returns the process exit code and any transport/wait error.
func (s *ExecStream) Wait() (int, error) {
	<-s.done
	return s.exitCode, s.waitErr
}

// Close closes the underlying broker connection and unblocks any unread
// Stdout/Stderr pipes so Wait never deadlocks.
func (s *ExecStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		err = s.conn.Close()
		_ = s.outR.Close()
		_ = s.errR.Close()
	})
	return err
}

type execStdinWriter struct {
	stream *ExecStream
}

func (w *execStdinWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > MaxStreamChunk {
			chunk = p[:MaxStreamChunk]
		}
		w.stream.wmu.Lock()
		err := writeFrame(w.stream.conn, frameStdin, chunk)
		w.stream.wmu.Unlock()
		if err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (w *execStdinWriter) Close() error {
	var err error
	w.stream.stdinOnce.Do(func() {
		w.stream.wmu.Lock()
		err = writeFrame(w.stream.conn, frameStdinEOF, nil)
		w.stream.wmu.Unlock()
	})
	return err
}
