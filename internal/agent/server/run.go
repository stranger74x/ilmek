//go:build linux

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

// maxStdout is the most a command may print. A var so that tests can lower it.
var maxStdout = proto.MaxFileBytes

// runCommand runs a command the way a run request asks and returns the
// response for it: the status and the payload. A request with a copyOf is
// run on a temporary copy of the file (see scratch.go); anything else is
// runPlain.
func runCommand(ctx context.Context, spec proto.RunSpec) (byte, []byte) {
	if spec.CopyOf == "" {
		return runPlain(ctx, spec)
	}
	path, release, err := createScratch(spec.CopyOf, spec.Stdin)
	if err != nil {
		return proto.StatusErr, errPayload(err)
	}
	defer release()

	// The command is given the copy and reads nothing; what it prints on its
	// standard output is not the result, the copy is.
	argv := append([]string(nil), spec.Argv...)
	for i := 1; i < len(argv); i++ {
		argv[i] = strings.ReplaceAll(argv[i], proto.FilePlaceholder, path)
	}
	copySpec := spec
	copySpec.Argv, copySpec.Stdin = argv, nil
	status, exit, stderr, errPayloadBytes := runPlainExec(ctx, copySpec, false)
	if status != proto.StatusOK {
		return status, errPayloadBytes
	}
	if exit != 0 {
		return proto.StatusOK, proto.EncodeRunResult(int32(exit), nil, stderr)
	}
	data, err := readScratch(path)
	if err != nil {
		return proto.StatusErr, errPayload(fmt.Errorf("%s: %w", spec.Argv[0], err))
	}
	return proto.StatusOK, proto.EncodeRunResult(0, data, stderr)
}

func runPlain(ctx context.Context, spec proto.RunSpec) (byte, []byte) {
	status, _, _, payload := runPlainExec(ctx, spec, true)
	return status, payload
}

// runPlainExec runs the command of spec with its standard input. When
// captureStdout is true, payload is the encoded RunResult; when false (for
// {file} in-place runs whose stdout is ignored), stdout is discarded directly
// without buffering or encoding, and exit+stderr are returned.
//
// The command is started in a process group of its own, and the group is
// what is killed: when the time is up, when ctx ends (a cancel, or the agent
// going away), when it prints too much, and once more when it has exited, so
// that nothing it started outlives it.
func runPlainExec(ctx context.Context, spec proto.RunSpec, captureStdout bool) (status byte, exit int, stderrBytes []byte, payload []byte) {
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...) //nolint:gosec // G204: running the command the host asked for is what the helper is for
	cmd.Dir = spec.Dir
	if len(spec.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(spec.Stdin)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return proto.StatusErr, 0, nil, errPayload(err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return proto.StatusErr, 0, nil, errPayload(err)
	}
	var out *stdoutBuffer
	stdoutDst := io.Discard
	if captureStdout {
		out = &stdoutBuffer{max: int(maxStdout)}
		stdoutDst = out
	}
	errHead := &stderrHead{max: proto.StderrKept}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return proto.StatusErr, 0, nil, errPayload(err)
	}

	var ioWG sync.WaitGroup
	ioWG.Add(2)
	go func() {
		defer ioWG.Done()
		_, _ = io.Copy(stdoutDst, stdoutPipe)
	}()
	go func() {
		defer ioWG.Done()
		_, _ = io.Copy(errHead, stderrPipe)
	}()
	ioDone := make(chan struct{})
	go func() {
		ioWG.Wait()
		close(ioDone)
	}()

	// Killing the group is only allowed while the command has not been
	// reaped: after that its id could belong to anything else. All reason
	// flags (timedOut, stopped) and exited/reaped are guarded by mu so a late
	// timer or cancel can never overwrite a clean exit.
	var (
		mu       sync.Mutex
		exited   bool
		reaped   bool
		timedOut bool
		stopped  bool
	)
	pgid := cmd.Process.Pid
	killGroup := func() {
		mu.Lock()
		defer mu.Unlock()
		if !reaped {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}
	if out != nil {
		out.setOnOverflow(killGroup)
	}
	timer := time.AfterFunc(spec.Timeout, func() {
		mu.Lock()
		if !exited && !reaped {
			timedOut = true
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		mu.Unlock()
	})
	finished := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			mu.Lock()
			if !exited && !reaped {
				stopped = true
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
			mu.Unlock()
		case <-finished:
		}
	}()

	// Wait for the lead process to exit WITHOUT reaping it (WNOWAIT), so its
	// PID/PGID remains pinned by the zombie while we check for lingering output
	// holders and kill any surviving grandchildren in -pgid. If waitid(2) is
	// disallowed by a restricted seccomp profile (ENOSYS/EPERM), fall back to
	// cmd.Wait() directly.
	var heldOutput bool
	if waitErr := waitExitedNoReap(pgid); waitErr == nil {
		mu.Lock()
		exited = true
		mu.Unlock()
		timer.Stop()
		close(finished)

		select {
		case <-ioDone:
		case <-time.After(time.Second):
			heldOutput = true
		}

		// Whatever else the command started in its group dies with it, strictly
		// BEFORE cmd.Wait() reaps pgid.
		mu.Lock()
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		reaped = true
		mu.Unlock()

		// Ensure pipes close and copy goroutines finish before cmd.Wait() closes them.
		if heldOutput {
			select {
			case <-ioDone:
			case <-time.After(time.Second):
				_ = stdoutPipe.Close()
				_ = stderrPipe.Close()
				<-ioDone
			}
		}
		err = cmd.Wait()
	} else {
		// Fallback when waitid(2) is unavailable: wait for pipes and reap via cmd.Wait.
		select {
		case <-ioDone:
		case <-time.After(spec.Timeout + time.Second):
			heldOutput = true
			_ = stdoutPipe.Close()
			_ = stderrPipe.Close()
			<-ioDone
		}
		err = cmd.Wait()
		mu.Lock()
		exited = true
		reaped = true
		mu.Unlock()
		timer.Stop()
		close(finished)
	}

	mu.Lock()
	wasTimedOut := timedOut
	wasStopped := stopped
	mu.Unlock()

	switch {
	case wasTimedOut:
		return proto.StatusTimeout, -1, nil, proto.EncodeRunResult(-1, nil, errHead.bytes())
	case wasStopped:
		return proto.StatusErr, 0, nil, []byte("cancelled")
	case out != nil && out.overflowed():
		return proto.StatusErr, 0, nil, []byte(fmt.Sprintf("%s printed more than %d bytes", spec.Argv[0], maxStdout))
	case heldOutput || errors.Is(err, exec.ErrWaitDelay):
		return proto.StatusErr, 0, nil, []byte(spec.Argv[0] + " left a process running that kept its output open")
	}
	state := cmd.ProcessState
	if state == nil {
		return proto.StatusErr, 0, nil, errPayload(err)
	}
	exit = state.ExitCode()
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		exit = 128 + int(ws.Signal()) // as a shell says it
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return proto.StatusErr, 0, nil, errPayload(err)
	}
	stderrBytes = errHead.bytes()
	if !captureStdout {
		return proto.StatusOK, exit, stderrBytes, nil
	}
	return proto.StatusOK, exit, stderrBytes, proto.EncodeRunResult(int32(exit), out.bytes(), stderrBytes)
}

// errPayload is an error as the payload of a StatusErr response.
func errPayload(err error) []byte {
	msg := err.Error()
	if len(msg) > proto.MaxErrLen {
		msg = msg[:proto.MaxErrLen]
	}
	return []byte(msg)
}

// waitExitedNoReap waits for pid to exit without reaping it (Linux waitid with
// WEXITED|WNOWAIT) so its PID/PGID cannot be recycled before we signal -pgid.
func waitExitedNoReap(pid int) error {
	const (
		pPID    = 1
		wExited = 0x00000004
		wNoWait = 0x01000000
	)
	var siginfo [16]uint64
	for {
		_, _, errno := syscall.Syscall6(
			syscall.SYS_WAITID,
			pPID,
			uintptr(pid),
			uintptr(unsafe.Pointer(&siginfo[0])), //nolint:gosec // G103: Linux waitid(2) 8-byte aligned siginfo_t buffer
			wExited|wNoWait,
			0,
			0,
		)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return errno
		}
		return nil
	}
}

// stdoutBuffer collects what a command prints, up to max bytes; one byte
// more stops the command.
type stdoutBuffer struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	max        int
	onOverflow func()
	over       bool
}

func (b *stdoutBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len()+len(p) > b.max {
		b.over = true
		if b.onOverflow != nil {
			b.onOverflow()
		}
		return 0, errors.New("output over the limit")
	}
	return b.buf.Write(p)
}

// setOnOverflow sets what is done when the command prints too much. It can be
// called while the command is already printing; if it already overflowed, f is
// invoked immediately.
func (b *stdoutBuffer) setOnOverflow(f func()) {
	b.mu.Lock()
	b.onOverflow = f
	alreadyOver := b.over
	b.mu.Unlock()
	if alreadyOver && f != nil {
		f()
	}
}

func (b *stdoutBuffer) overflowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

func (b *stdoutBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Bytes()
}

// stderrHead keeps the start of what a command says on standard error and
// drops the rest, without ever failing: a command that talks a lot is not
// an error.
type stderrHead struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (h *stderrHead) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room := h.max - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (h *stderrHead) bytes() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]byte(nil), h.buf...)
}
