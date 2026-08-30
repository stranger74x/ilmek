// Package matcache materializes individual files from a running container
// onto the host, on demand, at a predictable path - the replacement for
// exposing the whole container root via /proc/<pid>/root or an overlay
// merged directory.
//
// Rationale: an editor jumping to a definition outside the project mount
// (a stdlib header, a dependency's source) only ever needs to read a
// handful of small text files per session - there is no real need to make
// the *entire* container filesystem visible on the host just to serve
// that. Doing it per-file instead sidesteps every fragility that came with
// exposing the whole root:
//   - no /proc/<pid>/root magic-symlink dependency (no ptrace_scope
//     concerns, no risk of an editor's own path canonicalization silently
//     resolving it to something our prefix-matching no longer recognizes)
//   - no reliance on the container engine's storage backend internals
//     (GraphDriver.Data.MergedDir, which - confirmed empirically - is
//     often not even visible outside the engine's own mount namespace for
//     rootless podman)
//   - no host/container UID or permission-bit mismatches: `podman cp`
//     lands the file owned by the invoking (host) user, and it's
//     explicitly chmod'd to a predictable, readable mode
//   - the cache path is deterministic (container name + container path),
//     so revisiting the same file in the same or a later session always
//     resolves to the same host path - which is exactly the property an
//     editor's own document identity/deduplication logic wants
//
// Trade-off, stated plainly: a cached copy can go stale if the underlying
// file changes inside the container between visits (e.g. a dependency
// upgrade) - there's no mtime check, by design, since the visited files
// are small, this is a rare edge case for a single dev session, and a
// stale copy costs nothing beyond running `lsp-adapter clean` to force a
// fresh copy next time.
package matcache

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
)

// Root returns the deterministic cache directory for one container. Fixed
// under the OS temp dir, no state file, no registry - the same
// containerName always maps to the same root.
func Root(containerName string) string {
	return filepath.Join(os.TempDir(), "lsp-adapter-cache", containerName)
}

// CleanAll removes every cached file for every container - the entire
// /tmp/lsp-adapter-cache tree. There is no automatic eviction; this is the
// explicit, manual "I'm done for now" sweep.
func CleanAll() (path string, err error) {
	root := filepath.Join(os.TempDir(), "lsp-adapter-cache")
	if err := os.RemoveAll(root); err != nil {
		return root, err
	}
	return root, nil
}

// Cache materializes files from one specific container into its Root().
// One Cache is created per shim invocation (i.e. per LSP session) and its
// in-memory "already copied this session" set avoids re-shelling out to
// `podman cp` for a file already seen - the on-disk copy alone doesn't
// track that, since it's meant to be trivially inspectable and clearable
// by hand.
type Cache struct {
	engineBin string
	container string
	root      string

	mu   sync.Mutex
	seen map[string]bool
}

func New(engineBin, container string) *Cache {
	return &Cache{
		engineBin: engineBin,
		container: container,
		root:      Root(container),
		seen:      map[string]bool{},
	}
}

// EnsureLocal returns the host path for containerPath, copying it out of
// the container the first time it's asked for (per Cache instance) and
// just returning the already-known path on every subsequent call for the
// same path.
func (c *Cache) EnsureLocal(containerPath string) (string, error) {
	local := filepath.Join(c.root, containerPath)

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.seen[containerPath] {
		return local, nil
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return "", fmt.Errorf("creating cache dir for %s: %w", containerPath, err)
	}

	var stderr bytes.Buffer
	cmd := exec.Command(c.engineBin, "cp", c.container+":"+containerPath, local)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s cp %s:%s: %w: %s", c.engineBin, c.container, containerPath, err, stderr.String())
	}
	// Predictable, readable regardless of whatever mode bits the file had
	// inside the container - we only ever need read access to it.
	_ = os.Chmod(local, 0o644)

	c.seen[containerPath] = true
	return local, nil
}
