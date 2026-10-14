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
//   - no host/container UID or permission-bit mismatches: the file is
//     written by this process, so it is owned by the invoking (host) user,
//     and it's explicitly chmod'd to a predictable, readable mode
//   - the cache path is deterministic (container name + container path),
//     so revisiting the same file in the same or a later session always
//     resolves to the same host path - which is exactly the property an
//     editor's own document identity/deduplication logic wants
//
// Everything here treats the container as untrusted: the paths come from a
// language server, and the bytes come from a filesystem it can write to.
// So the engine is never given a host path to write to. `cp <ctr>:<path> -`
// streams a tar archive to this process, which accepts exactly one regular
// file from it (nothing else: not a directory, not a device, not a second
// entry, nothing over maxFileBytes; see tarfirst.go for why that reader is
// hand-rolled), and writes it itself, to a temporary
// file inside the cache root that is then renamed into place. The path is
// cleaned lexically first (".." can't climb out of the root, and "/" or a
// directory can't turn into "copy the whole container"), and checked to
// still be inside the root as a second line of defense.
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
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxFileBytes caps one materialized file. Source files and headers are
// small; the cap exists so a hostile container cannot fill the host's /tmp
// by pointing a "definition" at a huge file. A var so tests can lower it.
var maxFileBytes int64 = 64 << 20

// maxTotalBytes caps what one Cache (one LSP session) writes in total. /tmp
// is often RAM-backed (tmpfs), and a server can point at as many files as it
// likes, so the per-file limit alone would let it fill memory. A var so
// tests can lower it.
var maxTotalBytes int64 = 256 << 20

const (
	// maxSymlinkHops bounds how many symlinks in a row a fetch will follow.
	maxSymlinkHops = 8
	// defaultFailTTL is how long a failed path is remembered, so the same
	// bad reference doesn't spawn the engine again and again.
	defaultFailTTL = 30 * time.Second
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
// in-memory "already copied this session" set avoids asking the engine
// again for a file already seen - the on-disk copy alone doesn't track
// that, since it's meant to be trivially inspectable and clearable by hand.
type Cache struct {
	engineBin string
	container string
	root      string
	failTTL   time.Duration

	mu      sync.Mutex
	seen    map[string]bool
	failed  map[string]failure
	written int64 // bytes written by this Cache so far, counted against maxTotalBytes

	rootOnce sync.Once
	rootErr  error
}

type failure struct {
	err error
	at  time.Time
}

func New(engineBin, container string) *Cache {
	return &Cache{
		engineBin: engineBin,
		container: container,
		root:      Root(container),
		failTTL:   defaultFailTTL,
		seen:      map[string]bool{},
		failed:    map[string]failure{},
	}
}

// EnsureLocal returns the host path for containerPath, fetching it out of
// the container the first time it's asked for (per Cache instance) and
// just returning the already-known path on every subsequent call for the
// same path. A failed fetch is remembered for a short while and returns
// the same error without touching the engine again.
func (c *Cache) EnsureLocal(containerPath string) (string, error) {
	clean, err := cleanContainerPath(containerPath)
	if err != nil {
		return "", err
	}
	local := filepath.Join(c.root, filepath.FromSlash(clean))
	if !within(c.root, local) { // cannot happen after cleaning; kept as a tripwire
		return "", fmt.Errorf("refusing to materialize %q: outside the cache root", containerPath)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.seen[clean] {
		return local, nil
	}
	if f, ok := c.failed[clean]; ok && time.Since(f.at) < c.failTTL {
		return "", f.err
	}

	if err := c.fetchViaEngine(clean, local); err != nil {
		c.failed[clean] = failure{err: err, at: time.Now()}
		return "", err
	}
	delete(c.failed, clean)
	c.seen[clean] = true
	return local, nil
}

// cleanContainerPath validates and lexically cleans a container path that
// came from the language server: absolute, free of control characters
// (a real path has none; log text that got mistaken for one does), ".."
// resolved, and not the root itself.
func cleanContainerPath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("refusing to materialize %q: not an absolute path", p)
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return "", fmt.Errorf("refusing to materialize %q: contains a control character", p)
		}
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "", errors.New("refusing to materialize the container's root directory")
	}
	return clean, nil
}

// within reports whether p is strictly inside root.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// fetchViaEngine fetches src (already clean) through the engine's
// `cp <ctr>:<src> -` tar stream and writes it to local, following symlinks
// (a few hops at most) the way a reader inside the container would.
func (c *Cache) fetchViaEngine(src, local string) error {
	for hop := 0; hop <= maxSymlinkHops; hop++ {
		target, err := c.fetchEntry(src, local)
		if err != nil {
			return err
		}
		if target == "" {
			return nil
		}
		if src, err = cleanContainerPath(target); err != nil {
			return err
		}
	}
	return fmt.Errorf("%s: too many levels of symbolic links", src)
}

// fetchEntry reads only the FIRST entry of the tar stream. A regular file
// is written to local; a symlink is reported back as its (absolute,
// uncleaned) target for the caller to chase; anything else is an error.
// The engine process is always stopped and reaped before returning, so
// reading a directory never means copying it.
func (c *Cache) fetchEntry(src, local string) (symlinkTarget string, err error) {
	cmd := exec.Command(c.engineBin, "cp", c.container+":"+src, "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("starting %s cp: %w", c.engineBin, err)
	}
	stop := func() { // we have what we need (or have given up): don't wait for the rest
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}

	entry, nextErr := readTarEntry(stdout)
	if nextErr != nil {
		// Nothing usable on stdout: report why the engine failed.
		if waitErr := cmd.Wait(); waitErr != nil {
			return "", fmt.Errorf("%s cp %s:%s: %w: %s", c.engineBin, c.container, src, waitErr, strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("%s cp %s:%s: no archive entry: %v", c.engineBin, c.container, src, nextErr)
	}
	defer stop()

	switch entry.typeflag {
	case '0': // regular file; stdout is now positioned at its content
		if entry.size > maxFileBytes {
			return "", fmt.Errorf("%s:%s is %d bytes, over the %d byte limit", c.container, src, entry.size, maxFileBytes)
		}
		return "", c.store(local, stdout, entry.size)
	case '2': // symlink
		target := entry.linkname
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(src), target)
		}
		return target, nil
	default:
		return "", fmt.Errorf("%s:%s is not a regular file", c.container, src)
	}
}

// writeAtomic writes exactly size bytes from r to local through a temporary
// file in the same directory, so a reader never sees a partial file and a
// failed transfer leaves nothing behind. Directories are only created here,
// once there is data to put in them.
func writeAtomic(local string, r io.Reader, size int64) (err error) {
	dir := filepath.Dir(local)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating cache dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".lsp-adapter-part-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	n, err := io.Copy(tmp, io.LimitReader(r, size))
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Predictable, readable regardless of whatever mode bits the file had
	// inside the container - we only ever need read access to it.
	if err = os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), local)
}

// store writes size bytes from r to local - inside a private cache
// directory and within this Cache's total budget.
func (c *Cache) store(local string, r io.Reader, size int64) error {
	if err := c.ensureRoot(); err != nil {
		return err
	}
	if c.written+size > maxTotalBytes {
		return fmt.Errorf("the %d MiB cache budget of this session is used up; `lsp-adapter clean` clears %s",
			maxTotalBytes>>20, filepath.Dir(c.root))
	}
	if err := writeAtomic(local, r, size); err != nil {
		return err
	}
	c.written += size
	return nil
}

// ensureRoot checks, once per Cache, that the cache's top directory is
// private to this user (see preparePrivateDir).
func (c *Cache) ensureRoot() error {
	c.rootOnce.Do(func() { c.rootErr = preparePrivateDir(filepath.Dir(c.root)) })
	return c.rootErr
}

// preparePrivateDir makes dir (the cache's top directory, a predictable
// name in a shared /tmp) a real directory - not a symlink - owned by the
// current user and closed to everyone else. Without that, on a shared
// machine another user could pre-create the name and read the copies of
// container files, or redirect where they are written. Nothing below it
// can be reached by others once it is 0700.
func preparePrivateDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(dir) // Lstat: a symlink must not pass for a directory
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to cache in %s: it is not a plain directory (a symlink?)", dir)
	}
	if !ownedByCurrentUser(info) {
		return fmt.Errorf("refusing to cache in %s: it belongs to another user", dir)
	}
	if info.Mode().Perm()&0o077 != 0 { // e.g. left over from an older version (0755)
		return os.Chmod(dir, 0o700)
	}
	return nil
}
