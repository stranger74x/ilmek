# Paths and messages

How a host path becomes a container path and back, and how the messages carry it.

## Bidirectional path resolution (the H/C/R model)

- **H** = the host project root (found from the editor's `initialize` message, see [Projects](projects.md))
- **C** = where the project root is bound to inside the container (the
  `mount` field)
- **R** = a **predictable host cache directory** for anything outside the
  project: `<tempdir>/ilmek-cache/<container-name>/<in-container-path>` (where
  `<tempdir>` is `os.TempDir()` — `/tmp` on Linux, `$TMPDIR` on macOS,
  `%LOCALAPPDATA%\Temp` on Windows)

When a definition points outside the project (a stdlib header, a
dependency's source), rather than exposing the container's *entire*
filesystem to the host, **only that one file** gets fetched out of the
container into the cache, and the editor is handed that host path. This
sidesteps every headache that comes with trying to expose a whole
container root: no ptrace/`/proc` permission concerns, no host/container
ownership or permission-bit mismatches (the file is written by ilmek
itself, so it is owned by the host user, and chmod'd to a predictable
`0644`), no symlink-canonicalization risk (the cached copy is a real,
ordinary file). Revisiting the same file resolves to the same host path
every time - no registry needed, the path is derived structurally as
`cache-root + in-container-path` (`internal/matcache`).

**The container is untrusted here.** The paths come from a language
server and the bytes from a filesystem it can write to, so a compromised
one must not be able to use the cache to touch the host:

- The engine is never given a host path to write to. `podman cp
  <container>:<path> -` streams a tar archive to ilmek, which accepts
  exactly one regular file from it (not a directory, not a device, not a
  second entry, at most 64 MiB), writes it to a temporary file inside the
  cache root and renames it into place. A symlink as the source is followed
  (a few hops) the way a reader inside the container would.
- Paths are resolved lexically before anything else (`..` cannot climb out
  of the project or the cache root, in either the project mapping or the
  cache), `/` and non-absolute paths are refused, and so is anything with a
  control character in it - a real path has none; log text mistaken for one
  does. The result is checked to still be inside the cache root.
- Nothing is created under the cache root until there is data to put in it,
  so a bad reference leaves no empty directories behind, and a failed path
  is remembered for 30 seconds instead of spawning the engine again.
- `/tmp` is often RAM-backed, so the cache is bounded: 64 MiB per file,
  256 MiB written per session, and at most 16,384 cached files per session (a
  server can point at as many files as it likes). The cache directory is created
  private (`0700` on Unix; per-user temp dir on Windows), and ilmek refuses to
  use one that is a symlink or belongs to another user - the name is predictable
  and `/tmp` is shared. `ilmek clean` clears it.
- The wait is bounded too: a `podman cp` that has not delivered the file
  within 30 seconds is stopped, because the language server's output waits
  for the fetch and a stuck engine must not stall it for good.

A copy that has disappeared since (`ilmek clean` run while an
editor is open, or something else emptying `/tmp`) is fetched again the
next time it is asked for, so a long-lived session never hands the editor
a path with no file behind it.

**Deliberate limitation**: the cache is never invalidated (no mtime
check) - if a file inside the container changes mid-session (e.g. a
dependency upgrade), the cached copy can go stale. Kept intentionally
simple given the files involved are small (headers/source text) and this
is a rare edge case within a single dev session - `ilmek clean`
handles it manually (see [Cache cleanup](agent.md#cache-cleanup)).

Outgoing (editor→LSP): a path rooted at R (something the editor was
previously handed from the cache) is stripped back to its container-native
form. A path rooted at H is rewritten to C. Incoming (LSP→editor): a path
rooted at C is rewritten to H; anything else (outside the project) gets
materialized and rewritten to its cache path. All matching is
path-segment-aware (`/workspace` never matches `/workspace2`) - see
`internal/pathmap`; the materialize hook lives in `internal/matcache`.

## How the messages are rewritten

Rewriting looks for `file://` URIs directly in the raw message body
(`internal/rewrite`) instead of doing a full JSON parse - but not via a
naive regex/quote search either: JSON string boundaries are scanned
escape-aware (an escaped quote/backslash in a neighboring field can't
split the string in the wrong place), the matched literal is
decoded/encoded with `encoding/json` (every JSON escape rule applied
correctly), and a match only fires when a JSON string starts EXACTLY with
`"file://` - so a stray mention of "file://..." in the middle of hover or
documentation text is never mistaken for a path and rewritten. That quote
has to be a real opening quote: the tail of an escaped quote (`\"file://`,
as in a server's log line `directory="file:///x"` or in a source file's own
string literal) is skipped, and a string carrying a raw control character
(newline, tab, NUL) is never treated as a URI - a real one cannot.
Content-Length is recomputed after every rewrite (`internal/framing`). The
reader refuses header lines over 8 KiB, more than 32 headers, and messages over
256 MiB: one end of the pipe is a language server in a container, which is not
trusted, and the body is read as it arrives rather than allocated from the
announced length.

Only the part of a path that the mapping replaces is written fresh. The
rest of the URI keeps the spelling its sender gave it (clients and servers
disagree about which characters to percent-encode, so `(` stays `(` and
`%5B` stays `%5B`), and a URI with nothing to translate keeps its exact
bytes.

Full JSON parse + remarshal was deliberately not adopted: LSP message IDs
(the `id` field) must survive request/response correlation exactly, but
generic JSON decoding (into `interface{}`) turns every number into
`float64` - a silent precision-loss risk for integer IDs above 2^53. It
also scrambles map key order on remarshal. The anchor+escape-aware
approach above already closes off the actual risk a full parse would catch
(false-positive URI matches), and only touches messages that actually
contain `file://` rather than every message - so this was the practical
choice.

The same message body pass also handles two fixes unrelated to URIs. Both
apply to a session's first editor→LSP message (the `initialize` request).
One is `rootPath`, the old plain-path twin of `rootUri` that some servers
still read (Helix sends it for pyright, by its own comment): it is not a
URI, so the scan above cannot see it, and it is translated to the
container's path like the rest. The other: its
`processId` field is rewritten to `null`. Several Node-based LSP servers
poll that PID as a liveness check on their client; since the editor's PID
doesn't exist in the container's PID namespace, the check always fails
and the server silently exits within seconds, mistaking itself for
orphaned. `null` disables that check entirely (the shim already owns the
process's lifecycle), and only needs doing once per session - see
`internal/rewrite`'s `StripProcessID` and the per-session guard in
`Rewriter.Body`.
