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
// entry, nothing over maxFileBytes), and writes it itself, to a temporary
// file inside the cache root that is then renamed into place. The path is
// cleaned lexically first (".." can't climb out of the root, and "/" or a
// directory can't turn into "copy the whole container"), and checked to
// still be inside the root as a second line of defense.
//
// Speed: one engine process per file (~60 ms, and it doesn't parallelize
// well) adds up when a single jump returns dozens of files, so each LSP
// session also starts an in-container agent (package agent) and fetches
// through it; the engine path above is the fallback whenever the agent is
// unavailable or fails. Both paths enforce the same rules.
//
// Trade-off, stated plainly: a cached copy can go stale if the underlying
// file changes inside the container between visits (e.g. a dependency
// upgrade) - there's no mtime check, by design, since the visited files
// are small, this is a rare edge case for a single dev session, and a
// stale copy costs nothing beyond running `ilmek clean` to force a
// fresh copy next time.
package matcache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/broker"
	"github.com/stranger74x/ilmek/internal/hostpath"
	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/trace"
)

// maxFileBytes caps one materialized file. Source files and headers are
// small; the cap exists so a hostile container cannot fill the host's /tmp
// by pointing a "definition" at a huge file. A var so tests can lower it.
var maxFileBytes int64 = agent.MaxFileBytes

// maxTotalBytes caps what one Cache (one LSP session) writes in total. /tmp
// is often RAM-backed (tmpfs), and a server can point at as many files as it
// likes, so the per-file limit alone would let it fill memory. A var so
// tests can lower it.
var maxTotalBytes int64 = 256 << 20

// engineTimeout bounds one `cp` through the engine, start to last byte.
// The language server's output waits for the fetch, so a stuck engine (a
// paused container, a wedged daemon) must not be able to stall it for
// good; the agent's requests are bounded the same way. A var so tests can
// shorten it.
var engineTimeout = 30 * time.Second

const (
	// maxSymlinkHops bounds how many symlinks in a row a fetch will follow.
	maxSymlinkHops = 8
	// maxCachedFiles caps the number of materialized files per session so
	// 0-byte files cannot bypass maxTotalBytes and exhaust /tmp inodes.
	maxCachedFiles = 16384
	// maxFailedEntries caps the negative-cache map before pruning expired entries.
	maxFailedEntries = 1024
	// maxStderrBytes caps engine stderr captured on a failed `cp`.
	maxStderrBytes = 8 << 10
	// defaultFailTTL is how long a failed path is remembered, so the same
	// bad reference doesn't spawn the engine again and again.
	defaultFailTTL = 30 * time.Second
	// defaultAgentWait is how long the first fetch waits for an agent that
	// starts on demand. Starting one took 79 ms on the real setup (the
	// first time, with the binary copied in); the engine path costs about
	// 60 ms for one file, so a longer wait would never pay off.
	defaultAgentWait = 300 * time.Millisecond
)

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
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

// Root returns the deterministic cache directory for one container. Fixed
// under the OS temp dir, no state file, no registry - the same
// containerName always maps to the same root.
func Root(containerName string) string {
	return filepath.Join(os.TempDir(), "ilmek-cache", containerName)
}

// CleanAll removes every cached file for every container - the entire
// /tmp/ilmek-cache tree. There is no automatic eviction; this is the
// explicit, manual "I'm done for now" sweep.
func CleanAll() (path string, err error) {
	root := filepath.Join(os.TempDir(), "ilmek-cache")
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
	engineBin    string
	brokerSocket string
	container    string
	root         string
	flavor       hostpath.Flavor
	failTTL      time.Duration

	mu      sync.Mutex
	seen    map[string]bool
	failed  map[string]failure
	written int64 // bytes written by this Cache so far, counted against maxTotalBytes
	files   int   // files written by this Cache so far, counted against maxCachedFiles

	// In-container agent (see StartAgent). agentDir is where, inside the
	// container, the agent binary is put; agentBinary and agentArch override
	// the embedded agent lookup and engine arch detection in tests.
	agentDir    string
	agentBinary func(arch string) ([]byte, error)
	agentArch   func() (string, error)
	agent       atomic.Pointer[agent.Client]
	closing     atomic.Bool
	ctx         context.Context
	cancel      context.CancelFunc

	// Starting the agent only when a fetch first needs it (AgentOnDemand).
	// startOnce makes sure it is launched once; agentReady is closed when
	// that attempt is over, good or bad; agentWait is how long the first
	// fetch waits for it before using the engine instead.
	onDemand   atomic.Bool
	startOnce  sync.Once
	waitOnce   sync.Once
	agentReady chan struct{}
	agentWait  time.Duration
}

type failure struct {
	err error
	at  time.Time
}

func New(engineBin, container string) *Cache {
	return NewWithBroker(engineBin, "", container)
}

// NewWithBroker creates a Cache that fetches files and launches the in-container
// agent through the host broker when brokerSocket is non-empty. All cached files
// are still written exclusively into this process's own local cache root.
func NewWithBroker(engineBin, brokerSocket, container string) *Cache {
	ctx, cancel := context.WithCancel(context.Background())
	return &Cache{
		engineBin:    engineBin,
		brokerSocket: brokerSocket,
		container:    container,
		root:         Root(container),
		flavor:       hostpath.Native(),
		failTTL:      defaultFailTTL,
		seen:         map[string]bool{},
		failed:       map[string]failure{},
		agentDir:     "/tmp",
		ctx:          ctx,
		cancel:       cancel,

		agentReady: make(chan struct{}),
		agentWait:  defaultAgentWait,
	}
}

// EnsureLocal returns the host path for containerPath, fetching it out of
// the container the first time it's asked for (per Cache instance) and
// just returning the already-known path on every subsequent call for the
// same path - as long as the copy is still on disk, else it is fetched
// again. A failed fetch is remembered for a short while and returns
// the same error without touching the engine again.
func (c *Cache) EnsureLocal(containerPath string) (string, error) {
	clean, err := cleanContainerPath(containerPath)
	if err != nil {
		return "", err
	}
	encoded := c.flavor.CacheEncode(clean)
	local := filepath.Join(c.root, filepath.FromSlash(encoded))
	if !within(c.root, local) { // cannot happen after cleaning; kept as a tripwire
		return "", fmt.Errorf("refusing to materialize %q: outside the cache root", containerPath)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.seen[clean] {
		if _, err := os.Stat(local); err == nil {
			return local, nil
		}
		delete(c.seen, clean) // gone since (`ilmek clean`, a tmp cleaner): fetch it again
	}
	if f, ok := c.failed[clean]; ok && time.Since(f.at) < c.failTTL {
		return "", f.err
	}
	if c.flavor.CaseInsensitive() {
		if err := checkCaseCollision(c.root, local); err != nil {
			fmt.Fprintf(os.Stderr, "ilmek: %v\n", err)
			c.recordFailure(clean, err)
			return "", err
		}
	}

	if err := c.fetch(clean, local); err != nil {
		c.recordFailure(clean, err)
		return "", err
	}
	delete(c.failed, clean)
	c.seen[clean] = true
	return local, nil
}

func (c *Cache) recordFailure(clean string, err error) {
	now := time.Now()
	if len(c.failed) >= maxFailedEntries {
		for k, f := range c.failed {
			if now.Sub(f.at) >= c.failTTL {
				delete(c.failed, k)
			}
		}
		// If all entries are still fresh, evict oldest entries to stay bounded.
		if len(c.failed) >= maxFailedEntries {
			for k := range c.failed {
				delete(c.failed, k)
				if len(c.failed) < maxFailedEntries/2 {
					break
				}
			}
		}
	}
	c.failed[clean] = failure{err: err, at: now}
}

// cleanContainerPath validates and lexically cleans a container path that
// came from the language server: absolute, free of control characters
// (a real path has none; log text that got mistaken for one does), ".."
// resolved, and not the root itself.
func cleanContainerPath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("refusing to materialize %q: not an absolute path", p)
	}
	if pathmap.HasControlChars(p) {
		return "", fmt.Errorf("refusing to materialize %q: contains a control character", p)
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

// checkCaseCollision checks whether any segment of local under root already
// exists on disk with different casing. On case-insensitive filesystems
// (Windows, default macOS), silently reusing that path would serve the wrong
// container file; failing loudly prevents silent corruption.
func checkCaseCollision(root, local string) error {
	rel, err := filepath.Rel(root, local)
	if err != nil {
		return nil //nolint:nilerr // local was already verified within(root, local)
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return nil //nolint:nilerr // directory does not exist yet: no collision possible below it
		}
		for _, e := range entries {
			if e.Name() != seg && strings.EqualFold(e.Name(), seg) {
				return fmt.Errorf("cache case collision: %q collides with existing %q on this case-insensitive filesystem", seg, e.Name())
			}
		}
		cur = filepath.Join(cur, seg)
	}
	return nil
}

// fetch gets src (already clean) into local: through the agent when there
// is one, otherwise (or when the agent can't deliver) through the engine.
// An agent that fails at the transport level is dropped for the rest of
// the session; one that merely can't serve this file is asked no more
// about it - the engine gets the final word, so the two paths can never
// disagree about whether a file is readable.
func (c *Cache) fetch(src, local string) (err error) {
	start, via := time.Now(), "engine"
	defer func() {
		if trace.On {
			res := "ok"
			if err != nil {
				res = err.Error()
			}
			trace.Logf("fetch %s via %s in %v: %s", src, via, time.Since(start).Round(time.Microsecond), res)
		}
	}()
	if cl := c.agentForFetch(); cl != nil {
		data, aerr := cl.Fetch(src, maxFileBytes)
		if aerr == nil {
			via = "agent"
			return c.store(local, bytes.NewReader(data), int64(len(data)))
		}
		trace.Logf("the agent could not serve %s (%v), asking the engine", src, aerr)
		var fileErr *agent.FileError
		if !errors.As(aerr, &fileErr) && c.agent.CompareAndSwap(cl, nil) {
			trace.Logf("the agent is dropped: its answer was not a file error")
			go cl.Close()
		}
	}
	return c.fetchViaEngine(src, local)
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
	if c.brokerSocket != "" {
		return c.fetchEntryViaBroker(src, local)
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineTimeout)
	defer cancel()
	timedOut := func() error {
		return fmt.Errorf("%s cp %s:%s: no answer within %v", c.engineBin, c.container, src, engineTimeout)
	}
	cmd := exec.CommandContext(ctx, c.engineBin, "cp", c.container+":"+src, "-") //nolint:gosec // G204: the user's own engine, asked for one file of their own container
	cmd.WaitDelay = time.Second
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("starting %s cp: %w", c.engineBin, err)
	}
	graceful := false
	cleanup := func() {
		if graceful {
			_, _ = waitOrKill(cmd, exitGrace)
			return
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}

	entry, nextErr := readTarEntry(stdout)
	if nextErr != nil {
		// Nothing usable on stdout: report why the engine failed. An engine
		// that failed is leaving, and its exit status and stderr say why. One
		// that printed something that is not an archive may stay running,
		// with nobody reading its pipe: it gets exitGrace to go, then it is
		// stopped, or this fetch (and the language server's output, which
		// waits for it) would last until the time limit.
		killed, waitErr := waitOrKill(cmd, exitGrace)
		if ctx.Err() != nil {
			return "", timedOut()
		}
		if waitErr != nil && !killed { // when it was killed here, how it ended says nothing
			return "", fmt.Errorf("%s cp %s:%s: %w: %s", c.engineBin, c.container, src, waitErr, strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("%s cp %s:%s: no archive entry: %w", c.engineBin, c.container, src, nextErr)
	}
	defer cleanup()

	switch entry.typeflag {
	case '0': // regular file; stdout is now positioned at its content
		if entry.size > maxFileBytes {
			return "", fmt.Errorf("%s:%s is %d bytes, over the %d byte limit", c.container, src, entry.size, maxFileBytes)
		}
		err := c.store(local, entry.body, entry.size)
		if err != nil && ctx.Err() != nil {
			err = timedOut()
		}
		if err == nil {
			// File was read in full; only the tiny tar EOF trailer remains, so let
			// the engine unmount/exit cleanly instead of SIGKILLing it mid-teardown.
			_, _ = io.CopyN(io.Discard, stdout, 2048)
			graceful = true
		}
		return "", err
	case '2': // symlink
		target := entry.linkname
		if target == "" {
			return "", fmt.Errorf("%s:%s: empty symlink target", c.container, src)
		}
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(src), target)
		}
		// Symlink entry has no body; only the tiny tar EOF trailer remains,
		// so let the engine unmount/exit cleanly instead of SIGKILLing it.
		_, _ = io.CopyN(io.Discard, stdout, 2048)
		graceful = true
		return target, nil
	default:
		return "", fmt.Errorf("%s:%s is not a regular file", c.container, src)
	}
}

func (c *Cache) fetchEntryViaBroker(src, local string) (symlinkTarget string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTimeout)
	defer cancel()
	res, body, err := broker.Client{SocketPath: c.brokerSocket}.FetchFile(ctx, c.container, src, maxFileBytes)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("broker fetch %s:%s: no answer within %v", c.container, src, engineTimeout)
		}
		return "", err
	}
	if body != nil {
		defer body.Close()
	}
	switch res.Kind {
	case "file":
		if res.Size < 0 || res.Size > maxFileBytes {
			return "", fmt.Errorf("%s:%s is %d bytes, over the %d byte limit", c.container, src, res.Size, maxFileBytes)
		}
		if err := c.store(local, body, res.Size); err != nil {
			if ctx.Err() != nil {
				return "", fmt.Errorf("broker fetch %s:%s: no answer within %v", c.container, src, engineTimeout)
			}
			return "", err
		}
		return "", nil
	case "symlink":
		if res.LinkTarget == "" {
			return "", fmt.Errorf("%s:%s: empty symlink target", c.container, src)
		}
		return res.LinkTarget, nil
	default:
		return "", fmt.Errorf("%s:%s is not a regular file", c.container, src)
	}
}

// exitGrace is how long an engine whose output could not be read gets to
// exit on its own. A var so tests can shorten it.
var exitGrace = time.Second

// waitOrKill waits for cmd to exit, for at most grace, and kills it if it has
// not. It returns whether it had to kill the process, and what Wait returned.
// The process is always reaped.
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

// writeAtomic writes exactly size bytes from r to local through a temporary
// file in the same directory, so a reader never sees a partial file and a
// failed transfer leaves nothing behind. Directories are only created here,
// once there is data to put in them.
func writeAtomic(local string, r io.Reader, size int64) (err error) {
	dir := filepath.Dir(local)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating cache dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".ilmek-part-*")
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
	// Predictable, readable regardless of whatever mode bits the file had
	// inside the container - we only ever need read access to it.
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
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
	if c.files >= maxCachedFiles {
		return fmt.Errorf("the %d-file cache limit of this session is used up; `ilmek clean` clears %s",
			maxCachedFiles, filepath.Dir(c.root))
	}
	if c.written+size > maxTotalBytes {
		return fmt.Errorf("the %d MiB cache budget of this session is used up; `ilmek clean` clears %s",
			maxTotalBytes>>20, filepath.Dir(c.root))
	}
	if err := writeAtomic(local, r, size); err != nil {
		return err
	}
	c.written += size
	c.files++
	return nil
}

// ensureRoot verifies on every store (cache miss) that the cache's top
// directory is a real directory private to this user (see preparePrivateDir).
// Re-checking on every miss ensures a mid-session `ilmek clean` or /tmp sweep
// cannot leave subsequent writes going through an unchecked symlink.
func (c *Cache) ensureRoot() error {
	if c.root == "" {
		return errors.New("empty cache root")
	}
	top := filepath.Dir(c.root)
	if filepath.Clean(top) == filepath.Clean(os.TempDir()) {
		return fmt.Errorf("refusing to use temp root %s as private cache directory (invalid container name %q)", top, c.container)
	}
	if info, err := os.Lstat(top); err == nil && info.IsDir() && ownedByCurrentUser(info) && info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	return preparePrivateDir(top)
}

// preparePrivateDir makes dir (the cache's top directory, a predictable
// name in a shared /tmp) a real directory - not a symlink - owned by the
// current user and closed to everyone else. Without that, on a shared
// machine another user could pre-create the name and read the copies of
// container files, or redirect where they are written. Nothing below it
// can be reached by others once it is 0700.
func preparePrivateDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil { //nolint:gosec // G301: the parent is a shared directory such as /tmp that others must be able to pass through
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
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
		return os.Chmod(dir, 0o700) //nolint:gosec // G302: a directory, and 0700 is what makes it private
	}
	return nil
}

// StartAgent starts, in the background, the in-container agent used to
// fetch files fast. It never blocks and never fails loudly: until the agent
// is up (a few hundred milliseconds into the session), and whenever it
// can't be started, fetches simply go through the engine. Set
// ILMEK_NO_AGENT to any value to turn it off.
//
// Starting it means running this very binary inside the container, under
// the name ilmek-agent-<hash of the binary>, via `exec -i`. The name
// is content-addressed, so "is it already there" is just "does exec work":
// try it; if not, copy the binary in once (`cp`, which needs nothing in the
// container) and try again. Different versions never collide, and nothing
// has to be configured or cleaned up - the file lives in the container's
// writable layer and goes away with the container. The process itself holds
// no state and exits when the pipe to it closes (see Close).
func (c *Cache) StartAgent() {
	c.launchAgent()
}

// AgentOnDemand is StartAgent for sessions that may never need it: nothing
// is started now, and the agent is started by the first fetch that has to
// leave the project (a stdlib header, a dependency's source). That first
// fetch waits a short while for it (defaultAgentWait) and then uses the
// engine; later fetches never wait. A session that only works inside the
// project - a linter, say - never starts an agent at all.
// ILMEK_NO_AGENT turns it off here too.
func (c *Cache) AgentOnDemand() {
	if os.Getenv("ILMEK_NO_AGENT") != "" {
		return
	}
	c.onDemand.Store(true)
}

// agentForFetch is the agent a fetch should use, or nil for the engine. With
// AgentOnDemand, the first call starts the agent and waits for it, a little.
func (c *Cache) agentForFetch() *agent.Client {
	if cl := c.agent.Load(); cl != nil {
		return cl
	}
	if !c.onDemand.Load() || c.closing.Load() {
		return nil
	}
	c.launchAgent()
	c.waitOnce.Do(func() {
		select {
		case <-c.agentReady:
		case <-time.After(c.agentWait):
			trace.Logf("the agent was not up after %v, the first fetch goes through the engine", c.agentWait)
		}
	})
	return c.agent.Load()
}

// launchAgent starts the agent in the background, once.
func (c *Cache) launchAgent() {
	if os.Getenv("ILMEK_NO_AGENT") != "" || c.closing.Load() {
		return
	}
	c.startOnce.Do(func() {
		go func() {
			defer close(c.agentReady)
			if c.closing.Load() {
				return
			}
			start := time.Now()
			cl, err := c.startAgent()
			if err != nil {
				if c.closing.Load() {
					return
				}
				// Fetching still works through the engine, just slower - but a
				// feature whose point is speed must not turn itself off silently.
				// stderr is the editor's log for this language server.
				if c.brokerSocket != "" {
					fmt.Fprintf(os.Stderr, "ilmek: in-container agent unavailable, fetching files through broker instead (slower): %v\n", err)
				} else {
					fmt.Fprintf(os.Stderr, "ilmek: in-container agent unavailable, fetching files through %s cp instead (slower): %v\n", c.engineBin, err)
				}
				return
			}
			trace.Logf("the agent started in %v", time.Since(start).Round(time.Millisecond))
			c.agent.Store(cl)
			if c.closing.Load() { // Close ran while we were starting up
				if c.agent.CompareAndSwap(cl, nil) {
					cl.Close()
				}
			}
		}()
	})
}

// SetAgentBinary overrides the embedded agent binary lookup (for tests).
func (c *Cache) SetAgentBinary(fn func(arch string) ([]byte, error)) {
	c.agentBinary = fn
}

func (c *Cache) startAgent() (*agent.Client, error) {
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return agent.Launcher{
		Engine:       c.engineBin,
		BrokerSocket: c.brokerSocket,
		Container:    c.container,
		Dir:          c.agentDir,
		Binary:       c.agentBinary,
		Arch:         c.agentArch,
	}.StartContext(ctx)
}

// Close stops the agent, if one is running or still starting. Call it when
// the session ends; it is quick (the agent exits as soon as its stdin
// closes, and is killed after a short grace period if it does not).
func (c *Cache) Close() {
	c.closing.Store(true)
	if c.cancel != nil {
		c.cancel()
	}
	if cl := c.agent.Swap(nil); cl != nil {
		cl.Close()
		trace.Logf("the agent stopped")
	}
}
