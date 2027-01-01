// Package broker implements a host-side Unix domain socket broker and client
// transport for ilmek. It exposes a strict 4-RPC structured surface (Inspect,
// InjectAgent, FetchFile, Exec) with hardcoded safe OCI engine flags so
// sandboxed editors can use ilmek without access to podman.sock, docker.sock,
// or flatpak-spawn.
package broker

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// ProtocolVersion is the current wire protocol version.
const ProtocolVersion = 1

// Supported RPC operations.
const (
	OpInspect     = "inspect"
	OpInjectAgent = "inject_agent"
	OpFetchFile   = "fetch_file"
	OpExec        = "exec"
)

// Protocol bounds.
const (
	MaxHeaderBytes      = 64 << 10 // 64 KiB for JSON request/response headers
	MaxStreamChunk      = 64 << 10 // 64 KiB per binary stream frame
	MaxArgvCount        = 1024
	MaxArgvBytes        = 64 << 10
	MaxContainerLen     = 128
	MaxPathLen          = 4096
	DefaultMaxFileBytes = 16 << 20 // matches agent.MaxFileBytes
)

// Binary stream frame tags (used after the initial JSON handshake in Exec).
const (
	// Client -> Server
	frameStdin    byte = 1
	frameStdinEOF byte = 2
	frameSignal   byte = 3

	// Server -> Client
	frameStdout byte = 1
	frameStderr byte = 2
	frameExit   byte = 4
)

// Signal codes carried in frameSignal (1-byte payload).
const (
	sigTerm byte = 1
	sigKill byte = 2
)

// ErrEngineMissing is returned by the broker client when the host broker
// reports that its configured OCI engine binary could not be found.
var ErrEngineMissing = errors.New("container engine not found on broker host")

// Request is the JSON envelope sent by the client at the start of every RPC.
type Request struct {
	Version   int      `json:"version"`
	Op        string   `json:"op"`
	Container string   `json:"container"`
	NeedArch  bool     `json:"need_arch,omitempty"`
	Path      string   `json:"path,omitempty"`
	MaxBytes  int64    `json:"max_bytes,omitempty"`
	Workdir   string   `json:"workdir,omitempty"`
	Argv      []string `json:"argv,omitempty"`
}

// Response is the JSON envelope sent by the broker in reply to a Request.
type Response struct {
	OK            bool   `json:"ok"`
	Error         string `json:"error,omitempty"`
	EngineMissing bool   `json:"engine_missing,omitempty"`

	// Inspect fields
	Running bool   `json:"running,omitempty"`
	Status  string `json:"status,omitempty"`
	PID     int    `json:"pid,omitempty"`
	Arch    string `json:"arch,omitempty"`

	// InjectAgent fields
	Remote string `json:"remote,omitempty"`

	// FetchFile fields ("file" followed by Size raw bytes, or "symlink")
	Kind       string `json:"kind,omitempty"`
	Size       int64  `json:"size,omitempty"`
	LinkTarget string `json:"link_target,omitempty"`
}

// ValidateContainer checks that name is a valid OCI container name:
// [a-zA-Z0-9][a-zA-Z0-9_.-]*, bounded to MaxContainerLen bytes.
func ValidateContainer(name string) error {
	if name == "" {
		return errors.New("container name is empty")
	}
	if len(name) > MaxContainerLen {
		return fmt.Errorf("container name too long (%d bytes, max %d)", len(name), MaxContainerLen)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || (c != '_' && c != '.' && c != '-')) {
			return fmt.Errorf("invalid container name %q", name)
		}
	}
	return nil
}

// ValidateWorkdir checks that dir is either empty or an absolute POSIX path
// with no control characters.
func ValidateWorkdir(dir string) error {
	if dir == "" {
		return nil
	}
	if len(dir) > MaxPathLen {
		return fmt.Errorf("workdir too long (%d bytes, max %d)", len(dir), MaxPathLen)
	}
	if !strings.HasPrefix(dir, "/") {
		return fmt.Errorf("workdir %q must be an absolute path", dir)
	}
	if hasControlChars(dir) {
		return fmt.Errorf("workdir %q contains control characters", dir)
	}
	return nil
}

// ValidateArgv checks that argv is non-empty, bounded, and free of NUL bytes.
func ValidateArgv(argv []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("argv must not be empty")
	}
	if len(argv) > MaxArgvCount {
		return fmt.Errorf("too many arguments (%d, max %d)", len(argv), MaxArgvCount)
	}
	total := 0
	for i, a := range argv {
		if strings.IndexByte(a, 0) >= 0 {
			return fmt.Errorf("argv[%d] contains NUL byte", i)
		}
		total += len(a)
		if total > MaxArgvBytes {
			return fmt.Errorf("argv exceeds %d byte limit", MaxArgvBytes)
		}
	}
	return nil
}

// ValidateFetchPath validates and lexically cleans a container path for
// FetchFile.
func ValidateFetchPath(p string) (string, error) {
	if len(p) == 0 || len(p) > MaxPathLen {
		return "", fmt.Errorf("invalid path length %d", len(p))
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("refusing to fetch %q: not an absolute path", p)
	}
	if hasControlChars(p) {
		return "", fmt.Errorf("refusing to fetch %q: contains a control character", p)
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "", errors.New("refusing to fetch the container's root directory")
	}
	return clean, nil
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func writeJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > MaxHeaderBytes {
		return fmt.Errorf("JSON header size %d out of range (1..%d)", len(data), MaxHeaderBytes)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(data))) //nolint:gosec // G115: len(data) is bounded by MaxHeaderBytes (64 KiB)
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	return writeAll(w, data)
}

func readJSON(r io.Reader, dst any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > MaxHeaderBytes {
		return fmt.Errorf("JSON header size %d out of range (1..%d)", n, MaxHeaderBytes)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(buf))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decoding JSON header: %w", err)
	}
	// Reject trailing tokens.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing data in JSON header")
	}
	return nil
}

func writeFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxStreamChunk {
		return fmt.Errorf("stream frame size %d exceeds %d", len(payload), MaxStreamChunk)
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload))) //nolint:gosec // G115: len(payload) is bounded by MaxStreamChunk (64 KiB)
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	return writeAll(w, payload)
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	typ := hdr[0]
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > MaxStreamChunk {
		return 0, nil, fmt.Errorf("stream frame size %d exceeds %d", n, MaxStreamChunk)
	}
	if n == 0 {
		return typ, nil, nil
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return typ, buf, nil
}

func encodeExitPayload(code int, errMsg string) []byte {
	const maxErr = 4096
	if len(errMsg) > maxErr {
		errMsg = errMsg[:maxErr]
	}
	buf := make([]byte, 4+len(errMsg))
	binary.BigEndian.PutUint32(buf[0:4], uint32(int32(code))) //nolint:gosec // G115: exit codes are small signed integers encoded as 32-bit two's complement
	copy(buf[4:], errMsg)
	return buf
}

func decodeExitPayload(payload []byte) (int, string, error) {
	if len(payload) < 4 {
		return 1, "", fmt.Errorf("truncated exit frame (%d bytes)", len(payload))
	}
	code := int(int32(binary.BigEndian.Uint32(payload[0:4]))) //nolint:gosec // G115: intentional reinterpretation of 32-bit two's complement exit code
	return code, string(payload[4:]), nil
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

func normalizeArch(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "amd64", "x86_64":
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	default:
		return strings.ToLower(strings.TrimSpace(s))
	}
}
