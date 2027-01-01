package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/stranger74x/ilmek/internal/broker"
)

// DefaultCopyTimeout is how long putting the agent into a container (or
// inspecting its architecture) may take, unless the Launcher says otherwise.
const DefaultCopyTimeout = 10 * time.Second

// Launcher starts the agent in a container: it runs the static Linux agent
// binary inside it, under the name ilmek-agent-<hash of the binary>, with
// `<engine> exec -i`. The name is content-addressed, so "is it already there"
// is just "does exec work": try it; if not, stream the binary in once as a tar
// archive (`cp -`, which needs nothing in the container and sets mode 0755
// regardless of the host OS) and try again. Different versions never collide,
// and nothing has to be configured or cleaned up: the file lives in the
// container's writable layer and goes away with the container.
type Launcher struct {
	Engine       string // the container engine's binary
	BrokerSocket string // non-empty: inject and exec the agent via `ilmek broker`
	Container    string
	// Dir is where, inside the container, the binary is put. Empty: /tmp.
	Dir string
	// Binary returns the raw agent executable bytes for container arch
	// (e.g. "amd64", "arm64"). Nil uses EmbeddedBinary.
	Binary func(arch string) ([]byte, error)
	// Arch detects the container's architecture. Nil queries the engine.
	Arch func() (string, error)
	// CopyTimeout bounds inspect and copy into the container. Zero: DefaultCopyTimeout.
	CopyTimeout time.Duration
}

// Start launches the agent, putting the binary into the container first if
// it is not there. Every failure says why: no embedded agent, unsupported
// container architecture, copy refused (a read-only container), timeout, or
// the copied binary would not run (a noexec directory).
func (l Launcher) Start() (*Client, error) {
	return l.StartContext(context.Background())
}

// StartContext is Start bounded by ctx.
func (l Launcher) StartContext(ctx context.Context) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l.BrokerSocket != "" {
		return l.startViaBrokerContext(ctx)
	}
	dir := l.Dir
	if dir == "" {
		dir = "/tmp"
	}

	// Fast warm-start path for release builds: skip both container arch inspects
	// AND gzip decompression by trying the host-arch agent binary first if it is
	// already cached in the container.
	if l.Binary == nil {
		if !HasEmbedded() {
			return nil, ErrNoEmbeddedAgent
		}
		if l.Arch == nil {
			if hash, err := EmbeddedHash(runtime.GOARCH); err == nil {
				remote := path.Join(dir, NamePrefix+hash)
				if cl, err := l.launchContext(ctx, remote); err == nil {
					return cl, nil
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
		}
	}

	var arch string
	var err error
	if l.Arch != nil {
		arch, err = l.Arch()
	} else {
		arch, err = l.detectArchContext(ctx)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("detecting container architecture: %w", err)
	}

	var (
		bin  []byte
		name string
	)
	if l.Binary == nil {
		hash, err := EmbeddedHash(arch)
		if err != nil {
			return nil, err
		}
		name = NamePrefix + hash
	} else {
		bin, err = l.Binary(arch)
		if err != nil {
			return nil, err
		}
		name = NamePrefix + bytesHash(bin)
	}
	remote := path.Join(dir, name)

	cl, err := l.launchContext(ctx, remote)
	if err == nil {
		return cl, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if isTextFileBusy(err) {
		// Another session may be extracting the exact same file right now;
		// retry once before attempting a concurrent copyIn.
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if cl, err = l.launchContext(ctx, remote); err == nil {
			return cl, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	// Not there yet (the first time in this container) - decompress lazily if
	// using embedded agents and stream it in.
	if bin == nil {
		bin, err = EmbeddedBinary(arch)
		if err != nil {
			return nil, err
		}
	}
	if err := l.copyInContext(ctx, bin, dir, name); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	cl, err = l.launchContext(ctx, remote)
	if err != nil && ctx.Err() == nil && isTextFileBusy(err) {
		// Another session may have been extracting the exact same file at the
		// same moment; one brief retry avoids a transient ETXTBSY.
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		cl, err = l.launchContext(ctx, remote)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// e.g. a noexec directory
		return nil, fmt.Errorf("running the copied agent: %w", err)
	}
	return cl, nil
}

func isTextFileBusy(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "text file busy")
}

func (l Launcher) timeout() time.Duration {
	if l.CopyTimeout > 0 {
		return l.CopyTimeout
	}
	return DefaultCopyTimeout
}

func (l Launcher) detectArchContext(parent context.Context) (string, error) {
	imgID, err := l.inspectContext(parent, "inspect", "--format", "{{.Image}}", l.Container)
	if err != nil {
		return "", err
	}
	if imgID == "" {
		return "", fmt.Errorf("empty image id for container %s", l.Container)
	}
	arch, err := l.inspectContext(parent, "image", "inspect", "--format", "{{.Architecture}}", imgID)
	if err != nil {
		return "", err
	}
	arch = normalizeArch(arch)
	if arch == "" {
		return "", fmt.Errorf("empty architecture for container %s (image %s)", l.Container, imgID)
	}
	return arch, nil
}

func (l Launcher) inspectContext(parent context.Context, args ...string) (string, error) {
	timeout := l.timeout()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.Engine, args...) //nolint:gosec // G204: querying the user's own engine about their own container
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if parent.Err() != nil {
		return "", parent.Err()
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s %s: no answer within %v", l.Engine, strings.Join(args, " "), timeout)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%s %s: %w (%s)", l.Engine, strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", l.Engine, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (l Launcher) launchContext(ctx context.Context, remote string) (*Client, error) {
	return StartContext(ctx, exec.Command(l.Engine, "exec", "-i", l.Container, remote)) //nolint:gosec // G204: the engine and container are the user's own config, remote is our own file name
}

type brokerProc struct {
	stream *broker.ExecStream
}

func (p brokerProc) Kill() error {
	err := p.stream.Kill()
	_ = p.stream.Close()
	return err
}
func (p brokerProc) Wait() error {
	_, err := p.stream.Wait()
	return err
}

func (l Launcher) startViaBrokerContext(ctx context.Context) (*Client, error) {
	// Fast warm-start: if this binary carries embedded agents, try launching
	// the host-arch agent directly over broker Exec without an extra InjectAgent RPC.
	// The broker always injects into /tmp.
	if l.Binary == nil && l.Arch == nil && HasEmbedded() {
		if hash, err := EmbeddedHash(runtime.GOARCH); err == nil {
			remote := path.Join("/tmp", NamePrefix+hash)
			if cl, err := l.launchViaBrokerContext(ctx, remote); err == nil {
				return cl, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}

	injectCtx, cancel := context.WithTimeout(ctx, l.timeout())
	res, err := broker.Client{SocketPath: l.BrokerSocket}.InjectAgent(injectCtx, l.Container)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}

	cl, err := l.launchViaBrokerContext(ctx, res.Remote)
	if err != nil && ctx.Err() == nil && isTextFileBusy(err) {
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		cl, err = l.launchViaBrokerContext(ctx, res.Remote)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("running the copied agent: %w", err)
	}
	return cl, nil
}

func (l Launcher) launchViaBrokerContext(ctx context.Context, remote string) (*Client, error) {
	stream, err := broker.Client{SocketPath: l.BrokerSocket}.StartExec(ctx, l.Container, "", []string{remote})
	if err != nil {
		return nil, err
	}
	return startStream(ctx, brokerProc{stream: stream}, stream.Stdin, stream.Stdout, stream.Stderr)
}

func (l Launcher) copyInContext(parent context.Context, bin []byte, dir, name string) error {
	archive, err := newAgentTarReader(name, bin)
	if err != nil {
		return fmt.Errorf("packing the agent archive: %w", err)
	}
	remote := path.Join(dir, name)
	timeout := l.timeout()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.Engine, "cp", "-", l.Container+":"+dir) //nolint:gosec // G204: the user's own engine, streaming the embedded agent into their own container
	cmd.Stdin = archive
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if parent.Err() != nil {
		return parent.Err()
	}
	if ctx.Err() != nil {
		return fmt.Errorf("copying the agent into %s:%s: no answer within %v", l.Container, remote, timeout)
	}
	if err != nil {
		return fmt.Errorf("copying the agent into %s:%s: %w (%s)", l.Container, remote, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// newAgentTarReader streams a single-entry tar archive containing name (mode
// 0755, current mtime) directly from bin without copying the full ~3 MiB
// binary into a second buffer.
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
	// tar pads file content to a 512-byte boundary, followed by two 512-byte
	// zero blocks as EOF marker.
	pad := (512 - (len(bin) % 512)) % 512
	trailer := make([]byte, pad+1024)
	return io.MultiReader(bytes.NewReader(hdrBuf.Bytes()), bytes.NewReader(bin), bytes.NewReader(trailer)), nil
}

// bytesHash returns a short, stable name component for the agent binary.
func bytesHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}
