package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The wire protocol (all integers big endian), over the agent's stdio:
//
//	agent -> shim, once, at start:  the Hello line
//	shim -> agent, per request:     u32 id | u8 kind | u32 bodyLen | body
//	agent -> shim, per response:    u32 id | u8 status | u64 n | n bytes
//
// Request kinds and their bodies:
//
//	kindFetch   the absolute path of a file. The response is its content.
//	kindRun     u32 timeoutMs | u32 dirLen | dir | u32 copyLen | copyOf | u32
//	            nArgs | nArgs x (u32 len | arg) | the command's standard input
//	            (the rest of the body). The response is the command's result
//	            (see encodeRunResult). With a copyOf (the absolute path of a
//	            file), the input is written to a temporary copy next to that
//	            file, "{file}" in the arguments is the copy's path, the command
//	            reads nothing, and the result's output is the copy as the
//	            command left it (see scratch.go).
//	kindCancel  u32 id of a run to stop. There is no response to it; the run it
//	            stops answers with status 1.
//
// Response statuses: statusOK, the work was done (a fetch: the n bytes are the
// file; a run: the command ran and exited, and the n bytes are its result);
// statusErr, the request failed and the agent is fine (the n bytes are a
// message); statusTimeout, a run was stopped for running over its time (the n
// bytes are a result with no exit code).
//
// Responses carry the id of their request and may come in any order: a fetch
// is answered at once, a command when it is done. Whatever is not understood is
// answered with statusErr, except broken framing, which ends the agent.
const (
	// Hello is the first thing the agent writes. It identifies the
	// protocol, and its version: bump it with any wire change.
	Hello = "lsp-adapter-agent v3\n"

	// NamePrefix is what the injected binary's file name starts with; main
	// uses it to tell "run as the agent" from "run as a shim".
	NamePrefix = "lsp-adapter-agent-"

	// MaxFileBytes is the largest file the agent will send (and the shim
	// will accept), and the most a command may be given or may print.
	MaxFileBytes int64 = 64 << 20
)

const (
	kindFetch  = 1
	kindRun    = 2
	kindCancel = 3

	statusOK      = 0
	statusErr     = 1
	statusTimeout = 2

	maxPathLen = 4096
	maxErrLen  = 1024

	// What a run request may hold: a command line of at most maxArgs
	// arguments, and a time limit of at most maxRunTimeout.
	maxArgs       = 256
	maxArgLen     = 64 << 10
	maxRunTimeout = 10 * time.Minute
	// maxBody is the largest request body: a command's input plus its command line.
	maxBody = MaxFileBytes + 2<<20

	// stderrKept is how much of a command's standard error is kept.
	stderrKept = 4 << 10
	// maxRunResult is the largest run result: stdout, a kept stderr, the header.
	maxRunResult = MaxFileBytes + stderrKept + 8
)

// The time a command may be given, for callers that want to check it before
// they ask: the wire counts milliseconds, so less than one is not a time limit
// at all, and the agent refuses what is over MaxRunTimeout.
const (
	MinRunTimeout = time.Millisecond
	MaxRunTimeout = maxRunTimeout
)

var errMalformed = errors.New("malformed request")

// runSpec is a decoded run request.
type runSpec struct {
	Timeout time.Duration
	Dir     string
	CopyOf  string // "": an ordinary run; else the file to make a temporary copy next to
	Argv    []string
	Stdin   []byte
}

func appendString(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}

// encodeRun is the body of a run request.
func encodeRun(r runSpec) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(r.Timeout.Milliseconds()))
	b = appendString(b, r.Dir)
	b = appendString(b, r.CopyOf)
	b = binary.BigEndian.AppendUint32(b, uint32(len(r.Argv)))
	for _, a := range r.Argv {
		b = appendString(b, a)
	}
	return append(b, r.Stdin...)
}

// cursor reads a request body; the first thing that does not fit is
// remembered, and everything after it reads as empty.
type cursor struct {
	b   []byte
	err error
}

func (c *cursor) u32() uint32 {
	if c.err != nil || len(c.b) < 4 {
		c.err = errMalformed
		return 0
	}
	v := binary.BigEndian.Uint32(c.b)
	c.b = c.b[4:]
	return v
}

func (c *cursor) str(max int) string {
	n := c.u32()
	if c.err != nil || n > uint32(max) || int(n) > len(c.b) {
		c.err = errMalformed
		return ""
	}
	s := string(c.b[:n])
	c.b = c.b[n:]
	return s
}

// decodeRun reads the body of a run request, checking every limit.
func decodeRun(body []byte) (runSpec, error) {
	c := &cursor{b: body}
	ms := c.u32()
	dir := c.str(maxPathLen)
	copyOf := c.str(maxPathLen)
	n := c.u32()
	if c.err == nil && (n == 0 || n > maxArgs) {
		return runSpec{}, fmt.Errorf("%w: %d arguments (1 to %d are allowed)", errMalformed, n, maxArgs)
	}
	argv := make([]string, 0, n)
	for i := uint32(0); i < n && c.err == nil; i++ {
		argv = append(argv, c.str(maxArgLen))
	}
	if c.err != nil {
		return runSpec{}, fmt.Errorf("run request: %w", c.err)
	}
	timeout := time.Duration(ms) * time.Millisecond
	switch {
	case timeout < MinRunTimeout || timeout > MaxRunTimeout:
		return runSpec{}, fmt.Errorf("%w: a time limit of %v (from %v up to %v is allowed)", errMalformed, timeout, MinRunTimeout, MaxRunTimeout)
	case dir == "" || dir[0] != '/':
		return runSpec{}, fmt.Errorf("%w: the directory %q is not an absolute path", errMalformed, dir)
	case argv[0] == "":
		return runSpec{}, fmt.Errorf("%w: the command is empty", errMalformed)
	case copyOf != "" && copyOf[0] != '/':
		return runSpec{}, fmt.Errorf("%w: the file %q is not an absolute path", errMalformed, copyOf)
	case copyOf != "" && !anyArgHasFile(argv[1:]):
		return runSpec{}, fmt.Errorf("%w: a run on a copy of a file needs {file} in an argument", errMalformed)
	}
	return runSpec{Timeout: timeout, Dir: dir, CopyOf: copyOf, Argv: argv, Stdin: c.b}, nil
}

// encodeRunResult is the payload of a run response: i32 exit code | u32
// stdout length | stdout | stderr (the rest).
func encodeRunResult(exit int32, stdout, stderr []byte) []byte {
	b := binary.BigEndian.AppendUint32(make([]byte, 0, 8+len(stdout)+len(stderr)), uint32(exit))
	b = binary.BigEndian.AppendUint32(b, uint32(len(stdout)))
	b = append(b, stdout...)
	return append(b, stderr...)
}

// decodeRunResult is the other way. The lengths are the agent's claims, and
// are checked against what arrived.
func decodeRunResult(payload []byte) (exit int, stdout, stderr []byte, err error) {
	if len(payload) < 8 {
		return 0, nil, nil, fmt.Errorf("a run result of %d bytes", len(payload))
	}
	exit = int(int32(binary.BigEndian.Uint32(payload[0:4])))
	n := binary.BigEndian.Uint32(payload[4:8])
	rest := payload[8:]
	if uint64(n) > uint64(len(rest)) {
		return 0, nil, nil, fmt.Errorf("a run result with %d bytes of output in %d", n, len(rest))
	}
	return exit, rest[:n], rest[n:], nil
}

// filePlaceholder is where a command that works on a file in place is given
// the path of its temporary copy.
const filePlaceholder = "{file}"

func anyArgHasFile(args []string) bool {
	for _, a := range args {
		if strings.Contains(a, filePlaceholder) {
			return true
		}
	}
	return false
}
