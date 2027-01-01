package broker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stranger74x/ilmek/internal/tarfirst"
)

const (
	defaultInspectTimeout = 10 * time.Second
	defaultCopyTimeout    = 10 * time.Second
	defaultFetchTimeout   = 30 * time.Second
	defaultExitGrace      = time.Second
	defaultDisconnectKill = 2 * time.Second
	headerReadTimeout     = 5 * time.Second
	defaultAgentPrefix    = "ilmek-agent-"
	agentContainerDir     = "/tmp"
	defaultMaxConcurrent  = 64
	maxStderrBytes        = 8 << 10
	maxPendingStdinBytes  = 4 << 20
)

// Server handles ilmek broker RPCs on a Unix domain socket using the host's
// local OCI engine (podman or docker). It never reads project configs or writes
// container files to host paths.
type Server struct {
	EngineBin string // "podman" (default) or "docker"

	// Agent injection hooks (wired to agent.EmbeddedHash / agent.EmbeddedBinary
	// by `ilmek broker`; tests can provide fake binaries).
	AgentPrefix string
	AgentHash   func(arch string) (string, error)
	AgentBinary func(arch string) ([]byte, error)

	InspectTimeout time.Duration
	CopyTimeout    time.Duration
	FetchTimeout   time.Duration
	MaxFileBytes   int64
	MaxConcurrent  int
}

func (s *Server) engineBin() string {
	if s.EngineBin == "" {
		return "podman"
	}
	return s.EngineBin
}

func (s *Server) agentPrefix() string {
	if s.AgentPrefix == "" {
		return defaultAgentPrefix
	}
	return s.AgentPrefix
}

func (s *Server) inspectTimeout() time.Duration {
	if s.InspectTimeout > 0 {
		return s.InspectTimeout
	}
	return defaultInspectTimeout
}

func (s *Server) copyTimeout() time.Duration {
	if s.CopyTimeout > 0 {
		return s.CopyTimeout
	}
	return defaultCopyTimeout
}

func (s *Server) fetchTimeout() time.Duration {
	if s.FetchTimeout > 0 {
		return s.FetchTimeout
	}
	return defaultFetchTimeout
}

func (s *Server) maxFileBytes() int64 {
	if s.MaxFileBytes > 0 {
		return s.MaxFileBytes
	}
	return DefaultMaxFileBytes
}

func (s *Server) maxConcurrent() int {
	if s.MaxConcurrent > 0 {
		return s.MaxConcurrent
	}
	return defaultMaxConcurrent
}

// Serve accepts connections on ln until ctx is cancelled or ln is closed,
// waiting for all active RPC handlers to finish before returning.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	var (
		mu     sync.Mutex
		conns  = map[net.Conn]struct{}{}
		wg     sync.WaitGroup
		closed bool
	)
	sem := make(chan struct{}, s.maxConcurrent())

	stopCh := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			mu.Lock()
			closed = true
			for c := range conns {
				_ = c.Close()
			}
			mu.Unlock()
			_ = ln.Close()
		case <-stopCh:
		}
	}()
	defer close(stopCh)

	var serveErr error
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			serveErr = err
			break
		}
		select {
		case sem <- struct{}{}:
		default:
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_ = writeJSON(conn, Response{OK: false, Error: "broker busy: too many concurrent connections"})
			_ = conn.Close()
			continue
		}
		mu.Lock()
		if closed {
			mu.Unlock()
			<-sem
			_ = conn.Close()
			break
		}
		conns[conn] = struct{}{}
		wg.Add(1)
		mu.Unlock()

		go func(c net.Conn) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				mu.Lock()
				delete(conns, c)
				mu.Unlock()
				_ = c.Close()
			}()
			s.handleConn(ctx, c)
		}(conn)
	}

	wg.Wait()
	return serveErr
}

func writeReply(parent context.Context, conn net.Conn, resp Response) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	return writeJSON(conn, resp)
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(headerReadTimeout))
	var req Request
	if err := readJSON(conn, &req); err != nil {
		_ = writeReply(ctx, conn, Response{OK: false, Error: fmt.Sprintf("invalid request: %v", err)})
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	if req.Version != ProtocolVersion {
		_ = writeReply(ctx, conn, Response{OK: false, Error: fmt.Sprintf("unsupported protocol version %d (want %d)", req.Version, ProtocolVersion)})
		return
	}
	if err := ValidateContainer(req.Container); err != nil {
		_ = writeReply(ctx, conn, Response{OK: false, Error: err.Error()})
		return
	}

	switch req.Op {
	case OpInspect:
		s.handleInspect(ctx, conn, req)
	case OpInjectAgent:
		s.handleInjectAgent(ctx, conn, req)
	case OpFetchFile:
		s.handleFetchFile(ctx, conn, req)
	case OpExec:
		s.handleExec(ctx, conn, req)
	default:
		_ = writeReply(ctx, conn, Response{OK: false, Error: fmt.Sprintf("unknown op %q", req.Op)})
	}
}

func (s *Server) handleInspect(parent context.Context, conn net.Conn, req Request) {
	ctx, cancel := context.WithTimeout(parent, s.inspectTimeout())
	defer cancel()
	stop := context.AfterFunc(parent, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	out, engineMissing, err := s.runEngineOutput(ctx, "inspect", "--format", "{{.State.Status}} {{.State.Pid}} {{.Image}}", "--type", "container", req.Container)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error(), EngineMissing: engineMissing})
		return
	}
	status, pid, imgID, err := parseInspectFields(req.Container, out)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	var arch string
	if req.NeedArch && imgID != "" {
		archOut, engMiss, archErr := s.runEngineOutput(ctx, "image", "inspect", "--format", "{{.Architecture}}", imgID)
		if archErr != nil {
			_ = writeReply(parent, conn, Response{OK: false, Error: archErr.Error(), EngineMissing: engMiss})
			return
		}
		arch = normalizeArch(archOut)
	}
	_ = writeReply(parent, conn, Response{
		OK:      true,
		Running: status == "running" && pid > 0,
		Status:  status,
		PID:     pid,
		Arch:    arch,
	})
}

func parseInspectFields(containerName, raw string) (status string, pid int, imgID string, err error) {
	fields := strings.Fields(raw)
	switch len(fields) {
	case 3:
		status = fields[0]
		pid, err = strconv.Atoi(fields[1])
		if err != nil {
			return "", 0, "", fmt.Errorf("unexpected inspect output %q for container %s", strings.TrimSpace(raw), containerName)
		}
		imgID = fields[2]
		return status, pid, imgID, nil
	case 2:
		status = fields[0]
		pid, err = strconv.Atoi(fields[1])
		if err != nil {
			return "", 0, "", fmt.Errorf("unexpected inspect output %q for container %s", strings.TrimSpace(raw), containerName)
		}
		return status, pid, "", nil
	case 1:
		pid, err = strconv.Atoi(fields[0])
		if err != nil {
			return "", 0, "", fmt.Errorf("unexpected inspect output %q for container %s", strings.TrimSpace(raw), containerName)
		}
		if pid > 0 {
			return "running", pid, "", nil
		}
		return "exited", pid, "", nil
	default:
		return "", 0, "", fmt.Errorf("unexpected inspect output %q for container %s", strings.TrimSpace(raw), containerName)
	}
}

func (s *Server) handleInjectAgent(parent context.Context, conn net.Conn, req Request) {
	if s.AgentHash == nil || s.AgentBinary == nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: "broker was built without embedded agents"})
		return
	}
	ctx, cancel := context.WithTimeout(parent, s.copyTimeout())
	defer cancel()
	stop := context.AfterFunc(parent, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	imgID, engMiss, err := s.runEngineOutput(ctx, "inspect", "--format", "{{.Image}}", "--type", "container", req.Container)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("detecting container architecture: %v", err), EngineMissing: engMiss})
		return
	}
	if imgID == "" {
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("empty image id for container %s", req.Container)})
		return
	}
	archRaw, engMiss, err := s.runEngineOutput(ctx, "image", "inspect", "--format", "{{.Architecture}}", imgID)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("detecting container architecture: %v", err), EngineMissing: engMiss})
		return
	}
	arch := normalizeArch(archRaw)
	if arch == "" {
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("empty architecture for container %s (image %s)", req.Container, imgID)})
		return
	}

	hash, err := s.AgentHash(arch)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	bin, err := s.AgentBinary(arch)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}

	name := s.agentPrefix() + hash
	remote := path.Join(agentContainerDir, name)
	archive, err := newAgentTarReader(name, bin)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("packing agent archive: %v", err)})
		return
	}

	cmd := exec.CommandContext(ctx, s.engineBin(), "cp", "-", req.Container+":"+agentContainerDir) //nolint:gosec // G204: host broker runs configured OCI engine with validated container name
	cmd.Stdin = archive
	cmd.WaitDelay = time.Second
	out := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		if isEngineNotFound(err) {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%q not found", s.engineBin()), EngineMissing: true})
			return
		}
		if ctx.Err() != nil {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("copying agent into %s:%s: no answer within %v", req.Container, remote, s.copyTimeout())})
			return
		}
		// If another concurrent session is already executing the exact same content-addressed
		// binary, cp may report ETXTBSY; the binary is already in place.
		if !strings.Contains(strings.ToLower(out.String()), "text file busy") {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("copying agent into %s:%s: %v (%s)", req.Container, remote, err, strings.TrimSpace(out.String()))})
			return
		}
	}

	_ = writeReply(parent, conn, Response{OK: true, Remote: remote, Arch: arch})
}

func (s *Server) handleFetchFile(parent context.Context, conn net.Conn, req Request) {
	cleanPath, err := ValidateFetchPath(req.Path)
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	if req.MaxBytes < 0 {
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("invalid max_bytes %d", req.MaxBytes)})
		return
	}
	limit := s.maxFileBytes()
	if req.MaxBytes > 0 && req.MaxBytes < limit {
		limit = req.MaxBytes
	}

	timeout := s.fetchTimeout()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	stop := context.AfterFunc(parent, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	cmd := exec.CommandContext(ctx, s.engineBin(), "cp", req.Container+":"+cleanPath, "-") //nolint:gosec // G204: host broker runs configured OCI engine with validated container and path
	cmd.WaitDelay = time.Second
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	if err := cmd.Start(); err != nil {
		_ = writeReply(parent, conn, Response{
			OK:            false,
			Error:         fmt.Sprintf("starting %s cp: %v", s.engineBin(), err),
			EngineMissing: isEngineNotFound(err),
		})
		return
	}

	graceful := false
	cleanup := func() {
		if graceful {
			_, _ = waitOrKill(cmd, defaultExitGrace)
			return
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}

	entry, nextErr := tarfirst.Read(stdout)
	if nextErr != nil {
		killed, waitErr := waitOrKill(cmd, defaultExitGrace)
		if ctx.Err() != nil {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%s cp %s:%s: no answer within %v", s.engineBin(), req.Container, cleanPath, timeout)})
			return
		}
		if waitErr != nil && !killed {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%s cp %s:%s: %v: %s", s.engineBin(), req.Container, cleanPath, waitErr, strings.TrimSpace(stderr.String()))})
			return
		}
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%s cp %s:%s: no archive entry: %v", s.engineBin(), req.Container, cleanPath, nextErr)})
		return
	}
	defer cleanup()

	switch entry.Typeflag {
	case '0': // regular file
		if entry.Size > limit {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%s:%s is %d bytes, over the %d byte limit", req.Container, cleanPath, entry.Size, limit)})
			return
		}
		if err := writeReply(parent, conn, Response{OK: true, Kind: "file", Size: entry.Size}); err != nil {
			return
		}
		if dl, ok := ctx.Deadline(); ok {
			_ = conn.SetWriteDeadline(dl)
		}
		n, copyErr := io.CopyN(conn, entry.Body, entry.Size)
		if copyErr == nil && n == entry.Size {
			_, _ = io.CopyN(io.Discard, stdout, 2048)
			graceful = true
		}
	case '2': // symlink
		target := entry.Linkname
		if target == "" {
			_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%s:%s: empty symlink target", req.Container, cleanPath)})
			return
		}
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(cleanPath), target)
		}
		if err := writeReply(parent, conn, Response{OK: true, Kind: "symlink", LinkTarget: target}); err == nil {
			_, _ = io.CopyN(io.Discard, stdout, 2048)
			graceful = true
		}
	default:
		_ = writeReply(parent, conn, Response{OK: false, Error: fmt.Sprintf("%s:%s is not a regular file", req.Container, cleanPath)})
	}
}

func (s *Server) handleExec(parent context.Context, conn net.Conn, req Request) {
	if err := ValidateWorkdir(req.Workdir); err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	if err := ValidateArgv(req.Argv); err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}

	// Hardcoded safe flag set: never --privileged, --user, -v, or arbitrary -e.
	args := make([]string, 0, 5+len(req.Argv))
	args = append(args, "exec", "-i")
	if req.Workdir != "" {
		args = append(args, "-w", req.Workdir)
	}
	args = append(args, "--", req.Container)
	args = append(args, req.Argv...)

	cmd := exec.Command(s.engineBin(), args...) //nolint:gosec // G204: host broker runs configured OCI engine with strictly validated structured args
	prepareCmd(cmd)
	cmdStdin, err := cmd.StdinPipe()
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	cmdStdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	cmdStderr, err := cmd.StderrPipe()
	if err != nil {
		_ = writeReply(parent, conn, Response{OK: false, Error: err.Error()})
		return
	}
	if err := cmd.Start(); err != nil {
		_ = writeReply(parent, conn, Response{
			OK:            false,
			Error:         fmt.Sprintf("starting %s exec: %v", s.engineBin(), err),
			EngineMissing: isEngineNotFound(err),
		})
		return
	}
	child := attachChild(cmd.Process)
	defer child.Close()

	if err := writeReply(parent, conn, Response{OK: true}); err != nil {
		child.Kill()
		_ = cmd.Wait()
		return
	}
	_ = conn.SetWriteDeadline(time.Time{})

	var (
		writeMu   sync.Mutex
		procMu    sync.Mutex
		exited    bool
		stdinOnce sync.Once
	)
	closeStdin := func() {
		stdinOnce.Do(func() { _ = cmdStdin.Close() })
	}
	sendFrame := func(typ byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeFrame(conn, typ, payload)
	}

	// Terminate child if parent context cancels, escalating to SIGKILL after grace.
	execDone := make(chan struct{})
	escalateOnce := sync.Once{}
	escalate := func() {
		escalateOnce.Do(func() {
			closeStdin()
			procMu.Lock()
			alreadyExited := exited
			if !alreadyExited {
				child.Terminate()
			}
			procMu.Unlock()
			if !alreadyExited {
				go func() {
					timer := time.NewTimer(defaultDisconnectKill)
					defer timer.Stop()
					select {
					case <-execDone:
					case <-timer.C:
						procMu.Lock()
						if !exited {
							child.Kill()
						}
						procMu.Unlock()
					}
				}()
			}
		})
	}
	go func() {
		select {
		case <-parent.Done():
			escalate()
		case <-execDone:
		}
	}()

	// Dedicated byte-bounded stdin queue so a full kernel pipe to a wedged
	// container process does not block readFrame from receiving frameStdinEOF
	// or frameSignal on typical LSP traffic, while still capping memory.
	stdinQ := newStdinQueue(maxPendingStdinBytes)
	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		defer closeStdin()
		for {
			chunk, ok := stdinQ.pop()
			if !ok {
				return
			}
			if err := writeAll(cmdStdin, chunk); err != nil {
				stdinQ.discard()
				return
			}
		}
	}()

	// Client -> command stdin/signals.
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		defer stdinQ.close()
		stdinClosed := false
		for {
			typ, payload, err := readFrame(conn)
			if err != nil {
				// Client disconnected unexpectedly: terminate the host child so no
				// orphaned engine exec process remains.
				escalate()
				return
			}
			switch typ {
			case frameStdin:
				if !stdinClosed && len(payload) > 0 {
					if !stdinQ.push(payload, execDone) {
						select {
						case <-execDone:
							return
						default:
							stdinClosed = true
						}
					}
				}
			case frameStdinEOF:
				stdinClosed = true
				stdinQ.close()
			case frameSignal:
				if len(payload) == 1 {
					procMu.Lock()
					if !exited {
						switch payload[0] {
						case sigTerm:
							child.Terminate()
						case sigKill:
							child.Kill()
						}
					}
					procMu.Unlock()
				}
			}
		}
	}()

	// Command stdout/stderr -> client.
	var outWG sync.WaitGroup
	pumpOut := func(r io.Reader, typ byte) {
		defer outWG.Done()
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if werr := sendFrame(typ, buf[:n]); werr != nil {
					escalate()
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	outWG.Add(2)
	go pumpOut(cmdStdout, frameStdout)
	go pumpOut(cmdStderr, frameStderr)

	outWG.Wait()
	waitErr := cmd.Wait()
	procMu.Lock()
	exited = true
	procMu.Unlock()
	close(execDone)

	code, isExit := exitCodeFromError(waitErr)
	var errMsg string
	if waitErr != nil && !isExit {
		errMsg = waitErr.Error()
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = sendFrame(frameExit, encodeExitPayload(code, errMsg))
	_ = conn.Close()
	<-inDone
	<-stdinDone
}

func (s *Server) runEngineOutput(ctx context.Context, args ...string) (out string, engineMissing bool, err error) {
	cmd := exec.CommandContext(ctx, s.engineBin(), args...) //nolint:gosec // G204: host broker runs configured OCI engine
	cmd.WaitDelay = time.Second
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	raw, err := cmd.Output()
	if err != nil {
		if isEngineNotFound(err) {
			return "", true, fmt.Errorf("%q is not installed, or not in the PATH of the broker", s.engineBin())
		}
		if ctx.Err() != nil {
			return "", false, fmt.Errorf("%s %s: %w", s.engineBin(), strings.Join(args, " "), ctx.Err())
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", false, fmt.Errorf("%s %s: %w: %s", s.engineBin(), strings.Join(args, " "), err, msg)
		}
		return "", false, fmt.Errorf("%s %s: %w", s.engineBin(), strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(raw)), false, nil
}

func isEngineNotFound(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

type limitedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if rem := b.limit - b.buf.Len(); rem > 0 {
		if len(p) < rem {
			rem = len(p)
		}
		b.buf.Write(p[:rem])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// stdinQueue is a byte-bounded FIFO of stdin chunks between readFrame and the
// child stdin writer. Bounding by bytes (rather than chunk count) allows many
// small LSP messages to buffer without stalling frameSignal/frameStdinEOF reads
// while still preventing unbounded memory growth on large streams.
type stdinQueue struct {
	limit   int
	mu      sync.Mutex
	chunks  [][]byte
	head    int
	pending int
	closed  bool
	dataCh  chan struct{}
	spaceCh chan struct{}
}

func newStdinQueue(limit int) *stdinQueue {
	return &stdinQueue{
		limit:   limit,
		dataCh:  make(chan struct{}, 1),
		spaceCh: make(chan struct{}, 1),
	}
}

func (q *stdinQueue) push(chunk []byte, done <-chan struct{}) bool {
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return false
		}
		if q.pending == 0 || q.pending+len(chunk) <= q.limit {
			q.chunks = append(q.chunks, chunk)
			q.pending += len(chunk)
			q.mu.Unlock()
			select {
			case q.dataCh <- struct{}{}:
			default:
			}
			return true
		}
		q.mu.Unlock()
		select {
		case <-q.spaceCh:
		case <-done:
			return false
		}
	}
}

func (q *stdinQueue) pop() ([]byte, bool) {
	for {
		q.mu.Lock()
		if q.head < len(q.chunks) {
			chunk := q.chunks[q.head]
			q.chunks[q.head] = nil
			q.head++
			q.pending -= len(chunk)
			if q.head == len(q.chunks) {
				q.chunks = q.chunks[:0]
				q.head = 0
			} else if q.head >= 64 && q.head*2 >= len(q.chunks) {
				remaining := copy(q.chunks, q.chunks[q.head:])
				for i := remaining; i < len(q.chunks); i++ {
					q.chunks[i] = nil
				}
				q.chunks = q.chunks[:remaining]
				q.head = 0
			}
			q.mu.Unlock()
			select {
			case q.spaceCh <- struct{}{}:
			default:
			}
			return chunk, true
		}
		if q.closed {
			q.mu.Unlock()
			return nil, false
		}
		q.mu.Unlock()
		<-q.dataCh
	}
}

func (q *stdinQueue) close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		select {
		case q.dataCh <- struct{}{}:
		default:
		}
		select {
		case q.spaceCh <- struct{}{}:
		default:
		}
	}
	q.mu.Unlock()
}

func (q *stdinQueue) discard() {
	q.mu.Lock()
	q.closed = true
	for i := q.head; i < len(q.chunks); i++ {
		q.chunks[i] = nil
	}
	q.chunks = nil
	q.head = 0
	q.pending = 0
	select {
	case q.dataCh <- struct{}{}:
	default:
	}
	select {
	case q.spaceCh <- struct{}{}:
	default:
	}
	q.mu.Unlock()
}

func waitOrKill(cmd *exec.Cmd, grace time.Duration) (killed bool, err error) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return false, err
	case <-time.After(grace):
		_ = cmd.Process.Kill()
		return true, <-done
	}
}

func newAgentTarReader(name string, bin []byte) (io.Reader, error) {
	var hdrBuf bytes.Buffer
	tw := tar.NewWriter(&hdrBuf)
	hdr := &tar.Header{
		Name:     name,
		Typeflag: tar.TypeReg,
		Mode:     0o755,
		Size:     int64(len(bin)),
		ModTime:  time.Now(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return nil, err
	}
	pad := (512 - (len(bin) % 512)) % 512
	trailer := make([]byte, pad+1024)
	return io.MultiReader(bytes.NewReader(hdrBuf.Bytes()), bytes.NewReader(bin), bytes.NewReader(trailer)), nil
}
