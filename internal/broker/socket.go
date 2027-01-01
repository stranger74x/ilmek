package broker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"
)

// ErrAlreadyRunning is returned by Listen when an active broker is already
// accepting connections on the target socket path.
var ErrAlreadyRunning = errors.New("an ilmek broker is already listening on this socket")

// SocketExists reports whether a Unix domain socket currently exists at path.
func SocketExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return isRemovableSocket(info)
}

// Ping verifies that a live broker is accepting connections at sockPath.
func Ping(ctx context.Context, sockPath string) error {
	if sockPath == "" {
		return errors.New("broker socket path is empty")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return err
	}
	return conn.Close()
}

// Listen prepares the parent directory, checks for an already-running broker
// or stale socket file, and binds a Unix domain stream listener at sockPath.
func Listen(sockPath string) (net.Listener, error) {
	if sockPath == "" {
		var err error
		sockPath, err = DefaultSocketPath()
		if err != nil {
			return nil, err
		}
	}
	sockPath = filepath.Clean(sockPath)
	if err := prepareSocketDir(filepath.Dir(sockPath)); err != nil {
		return nil, err
	}

	if info, err := os.Lstat(sockPath); err == nil {
		// Probe whether a live broker is already listening before removing.
		if conn, dialErr := net.DialTimeout("unix", sockPath, 300*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("%w (%s)", ErrAlreadyRunning, sockPath)
		}
		if !isRemovableSocket(info) {
			return nil, fmt.Errorf("refusing to remove %s: exists and is not a socket", sockPath)
		}
		if err := os.Remove(sockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("removing stale socket %s: %w", sockPath, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("checking socket path %s: %w", sockPath, err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listening on %s: %w", sockPath, err)
	}
	if err := tightenSocketPerms(sockPath); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}
	return ln, nil
}
