package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// DefaultCopyTimeout is how long putting the agent into a container may
// take (the engine's copy command), unless the Launcher says otherwise.
const DefaultCopyTimeout = 10 * time.Second

// Launcher starts the agent in a container: it runs this very binary
// inside it, under the name lsp-adapter-agent-<hash of the binary>, with
// `<engine> exec -i`. The name is content-addressed, so "is it already
// there" is just "does exec work": try it; if not, copy the binary in once
// (`cp`, which needs nothing in the container) and try again. Different
// versions never collide, and nothing has to be configured or cleaned up:
// the file lives in the container's writable layer and goes away with the
// container.
type Launcher struct {
	Engine    string // the container engine's binary
	Container string
	// Dir is where, inside the container, the binary is put. Empty: /tmp.
	Dir string
	// Self says which binary that is. Empty: this process's own.
	Self func() (string, error)
	// CopyTimeout bounds the copy into the container. Zero: DefaultCopyTimeout.
	CopyTimeout time.Duration
}

// Start launches the agent, putting the binary into the container first if
// it is not there. Every failure says why: the copy was refused (a read-only
// container), took too long, or the copied binary would not run (a noexec
// directory, another architecture).
func (l Launcher) Start() (*Client, error) {
	selfPath := l.Self
	if selfPath == nil {
		selfPath = os.Executable
	}
	self, err := selfPath()
	if err != nil {
		return nil, fmt.Errorf("locating this binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	sum, err := fileHash(self)
	if err != nil {
		return nil, fmt.Errorf("reading this binary: %w", err)
	}
	dir := l.Dir
	if dir == "" {
		dir = "/tmp"
	}
	remote := path.Join(dir, NamePrefix+sum)

	if cl, err := l.launch(remote); err == nil {
		return cl, nil
	}
	// Not there yet (the first time in this container) - put it there.
	if err := l.copyIn(self, remote); err != nil {
		return nil, err
	}
	cl, err := l.launch(remote)
	if err != nil {
		// e.g. a noexec directory or another architecture
		return nil, fmt.Errorf("running the copied agent: %w", err)
	}
	return cl, nil
}

func (l Launcher) launch(remote string) (*Client, error) {
	return Start(exec.Command(l.Engine, "exec", "-i", l.Container, remote)) //nolint:gosec // G204: the engine and container are the user's own config, remote is our own file name
}

func (l Launcher) copyIn(self, remote string) error {
	timeout := l.CopyTimeout
	if timeout <= 0 {
		timeout = DefaultCopyTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.Engine, "cp", self, l.Container+":"+remote) //nolint:gosec // G204: the user's own engine, copying this program into their own container
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("copying the agent into %s:%s: no answer within %v", l.Container, remote, timeout)
	}
	if err != nil {
		return fmt.Errorf("copying the agent into %s:%s: %w (%s)", l.Container, remote, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// fileHash returns a short, stable name component for the binary at p.
func fileHash(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // G304: p is this program's own file, named by os.Executable
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}
