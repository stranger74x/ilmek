# lsp-adapter

A single static Go binary. Your editor stays on the host; LSP servers run
in containers. Not devcontainers, not SSH-based remote dev — it bridges
containerized language servers to your host editor transparently via
`podman exec`, without ever leaving the host and without requiring any
editor-specific plugin or support.

## How it works

One binary behaves as three different things depending on the name it's
invoked under (BusyBox-style argv[0] dispatch):

- Invoked as **`lsp-adapter`**: the management commands (`init`, `sync`,
  `up`, `down`, `status`, `run`, `clean`, `version`, `format-lsp`).
- Invoked under **any other name** (e.g. `clangd`, `gopls`,
  `yaml-language-server`): **shim mode** — resolves routing for that name,
  starts the real language server inside the target container via
  `podman exec`, and bridges its LSP messages to the editor, translating
  paths both ways - see below.
- Invoked as **`lsp-adapter-agent-<hash>`**: the in-container file agent
  (see "Fast fetching of out-of-project files" below). You never run this
  yourself; a shim copies the binary into the container under that name
  and starts it.

```
~/.config/lsp-adapter/
  config.toml              # oci_engine = "podman" (or "docker")
  definitions.toml         # universal LSP routing table
  universal-compose.yaml   # compose definition for the universal environment
  universal-compose.git.yaml  # adds .git read-only, when the project has one
  shims/
    clangd -> ../../../local/bin/lsp-adapter   (or wherever you installed it)
    gopls  -> ...
    yaml-language-server -> ...

<project-root>/.lsp-adapter.toml   # project-specific override (optional; `up` may plant a comment-only one)
```

`definitions.toml` and a project's `.lsp-adapter.toml` share the same
shape, and all three syntaxes below can be freely mixed:

```toml
# block form - the normal way to list the universal environment's LSPs:
# state the container+mount rule once, list every binary that follows it
[universal]
mount = "/workspaces/{name}"
lsps = [
  "yaml-language-server",
  "bash-language-server",
  "taplo",
]

# quick form - for a one-off entry, e.g. pointing at a different literal
# container managed by a project's own compose.yaml
clangd = "my-project-dev:/src"

# expanded form - one binary, spelled out - the escape hatch for a single
# entry that needs something the other two forms can't express
[gopls]
container = "universal"
mount = "/workspaces/{name}"
```

`{name}` in a `mount` value is replaced with the project directory's own
basename at resolution time - so the same universal container definition
gives every project a distinctly-named mount
(`/workspaces/backend`, `/workspaces/frontend`, ...) instead of every
project flattening to the same generic path. It's optional (a plain
`/workspaces` works too) and mainly worth it for `[universal]`'s block -
a project-specific container's compose.yaml usually already has one
fixed, known bind target, so there's rarely a reason to templatize it
there. `lsp-adapter up`/`down` inject a matching `LSP_ADAPTER_PROJECT_NAME`
env var (see `universal-compose.yaml`'s comments) so the compose file's
own bind-mount target can use the exact same value.

The universal container mounts the project read-write, so the tools you add to
it can write what they need (formatters, generators, caches). Only the
project's **`.git`** is mounted read-only. Two reasons: if anything in the
container goes wrong your history is safe and you can roll back, and a
writable `.git/config` or `.git/hooks` is a way for code in the container to
get a command run on your host the next time you use git there. The idea of
the project is that a container is a tool, not the place you live in: you
work, with git too, on the host.

The read-only `.git` lives in its own small file,
`universal-compose.git.yaml`, which `up` (and `down`) add on top of
`universal-compose.yaml` only when the project has a `.git`. So a project
without one still starts, and `up` says in one line what it decided. To
check that it works, try `touch .git/x` inside the container: it must fail.
If you do not want this, delete the file. A project's own container (its
`compose.yaml`) is yours to decide; protecting it is only a recommendation
(see `SECURITY.md`; this repo's own dev container is one example).

If a name is defined in more than one form, the more explicit one wins
(block/expanded over quick form). The same name in two different sections
of one file is an error (there is no order between sections to decide it).
If the same binary name is defined in both `definitions.toml` and a
project's `.lsp-adapter.toml`, **the project-specific entry overrides the
universal one** (regardless of which form either uses).

These files are read by a small parser of our own, not a full TOML one:
`#` comments, double-quoted strings and arrays of them (also spread over
several lines). A key set twice, a section opened twice, a value that is
not exactly one double-quoted string (an unterminated quote, single quotes,
a bare word), numbers or anything else it does not understand is an error
with the line number, never a guess. The same goes for a key it does not
know (`moutn`), a `mount` that is not an absolute path (or is just `/`), and
a container name that is not a valid one.

A program name becomes a file in the shims directory, and a project's
`.lsp-adapter.toml` may come from a repository you did not write, so names
are checked: no `/` (a name like `../../.local/bin/git` would make `sync`
plant a link outside the shims directory), and not `lsp-adapter` or
`lsp-adapter-agent-...`, which the binary answers to itself.

## Install

```sh
make dev-up           # once: the dev container, with Go in it (see "Developing lsp-adapter itself")
make install          # builds there, copies the binary to ~/.local/bin
lsp-adapter init      # sets up the config dir + shims for everything in definitions.toml
```

Without the dev container, with a Go of your own (1.24 or newer):
`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/lsp-adapter .`
(`make install` also stamps the version, see "Which version is this?").

`init` writes its files for podman. For docker, run `lsp-adapter init --engine
docker`: it writes `oci_engine = "docker"` and a docker flavour of
`universal-compose.yaml` (podman has `keep-id`, docker does not, so the docker
file runs the container as your own user and group id instead). `init` never
overwrites a file you have; once `config.toml` exists, plain `init` follows the
engine written in it.

`up` and `down` run `<engine> compose`. To use another compose tool, for example
`podman-compose` (whose `x-podman` setting the podman flavour of the compose
file uses), set `LSP_ADAPTER_COMPOSE_BIN=podman-compose`; a command with
arguments is split at spaces. They give the compose file these variables to use:
`LSP_ADAPTER_CONTAINER_NAME` (the container's name for this project),
`LSP_ADAPTER_PROJECT_ROOT` (the project's directory on the host),
`LSP_ADAPTER_PROJECT_NAME` (its last part), and `LSP_ADAPTER_UID` and
`LSP_ADAPTER_GID` (your user and group id, for engines without `keep-id`).

(`make help` lists the shortcuts. `make` always runs on the host. Go lives
only in the dev container, because the Go on a host can be another version, so
the Go commands (`make build`, `make test` before a commit, `make fmt` which
fixes what `make test` reports as not formatted, `make lint`, `make vuln`,
`make test-full`, `make fuzz`) run there for you through the container engine:
you never type `podman exec`, and what they write (the binary, formatted code)
lands in your checkout through the bind mount. The container must be running
(`make dev-up`); `make` says so when it is not. `make install` builds the
binary that way and copies it to `~/.local/bin`, all in one command, and
`make test-live` runs on the host against the container. Nothing is typed
inside the container; `make dev-shell` opens a shell there if you want to look
around.)

(`-trimpath` and `-s -w` only make the file smaller and independent of the
build directory; the same commit built the same way gives the same binary,
which matters because the agent copy inside a container is named after the
binary's content.)

`~/.local/bin` needs to be on PATH (no wrappers - the one binary just
lives there).

The binary has to be **static** (no libc dependency): the very same file is
copied into containers to run as the agent (see "Fast fetching ..."), and
an image may have a different libc or none at all. That is what
`CGO_ENABLED=0` in the command above is for. Built with cgo enabled, the
binary can come out dynamically linked (the standard library's
`archive/tar` and `os/user` use cgo when it is on); the agent then cannot
start in such a container, and files are fetched with `podman cp` instead -
slower, with one line about it in the editor's log. `ldd
~/.local/bin/lsp-adapter` should say "not a dynamic executable".

### Which version is this?

`lsp-adapter version` says which build you run. `make version` puts it next to
the checkout you are in, and `make install` ends with the same two lines, so a
forgotten install shows at once:

```
this checkout:  v0.2.0-dev-37-g1a2b3c4
installed:      v0.1.0  (/home/you/.local/bin/lsp-adapter)
                ^ not the version of this checkout
```

The version comes from git tags. `v0.2.0` means exactly the commit that carries
that tag. `v0.2.0-dev-37-g1a2b3c4` means 37 commits after the tag `v0.2.0-dev`,
at commit `1a2b3c4`; a `-dirty` at the end means files changed and not
committed yet. (The host works the version out and hands it to the dev
container, so a build is stamped right even if git inside the container
refuses the checkout.)

There are two kinds of tag, both made with `git tag -a` (annotated: they carry
a date and a message):

- `vX.Y.Z` marks a state we trust: the tests pass and it has been used daily
  for a while. It is the place to go back to if a big change goes wrong.
- `vX.Y.Z-dev` marks where the work towards the next such state begins. Every
  build after it says `vX.Y.Z-dev-N-g...`: "in the middle of the work towards
  X.Y.Z". When that work is finished and trusted, it gets the plain `vX.Y.Z`.

The number is 0.x while the project is unpublished: anything may change from
one version to the next. Tags live in the repository, not in patches, so they
are made there (`git tag -a v0.1.0 -m "..." <commit>`), and a tag is only on
a remote after `git push --tags`.

## Day to day

```sh
cd ~/projects/backend
lsp-adapter up                     # start the universal container for this project (manual)
lsp-adapter run editor             # start the editor with the shims first on its PATH
# ... work ...
lsp-adapter down                   # stop the universal container for this project (manual)
```

`run` execs straight into the editor process (not fork/wait) - no
lsp-adapter process is left behind, nothing to leak. Only the editor's own
PATH gets `~/.config/lsp-adapter/shims` prepended; your host PATH is never
touched. The `--` before the command is optional (`run helix .` and
`run -- helix .` are the same). `run` is a convenience and nothing more:
an editor that is started another way works the same, as long as it
launches the shim (see "Editors that manage more than one project" below).
It does not tell the shims which project to use: each language server
learns that from the editor itself.

## How the project is found

The shim **never reads the project from the working directory**: an
editor's cwd can change after startup (a file picker opening a file
elsewhere). For a language server, the editor says where it was opened in
its first message, `initialize`. The shim reads that message before it
starts the server, and then gives it to the server unchanged.

The project is the nearest directory, at or above the editor's folder, that
has a `.lsp-adapter.toml` or a `.git`. So an editor opened on a language root
(the `go.mod` directory) inside a bigger project still finds the project, and
a git project needs no file of ours at all. Some details:

- The nearest marker wins and nothing is merged. A monorepo needs one
  `.lsp-adapter.toml` at its root. A git submodule is a project of its own and
  does not see its parent's file; give it its own if it needs one.
- A `.git` in your home directory or in `/` is **not** a marker (a dotfiles
  repository, a stray `git init`). Otherwise your whole home directory would
  become the project, and `up` would mount it into a container. A
  `.lsp-adapter.toml` in home still counts, since someone wrote it on purpose.
- A folder with no marker above it is its own project, and the universal
  definitions apply. The exception is `lsp-adapter up`: it refuses to make your
  home directory or `/` a project that way, because the whole folder would be
  mounted into the container. Go into a project directory, or put a
  `.lsp-adapter.toml` in that folder yourself if you really mean it.

`lsp-adapter up`, `down`, `sync` and `status` find the project the same way,
starting from `--project` (the current directory by default; it must be an
existing directory, checked before anything is started, except for `down`,
which can still stop the container of a project you have deleted). So running `up`
in a subdirectory of a repository starts the container of the repository, the
one the editor's shim will look for. `up` says which project it chose and why,
for example `project: /home/you/proj (.git in /home/you/proj)`.

For a directory with **no marker at all** (not a git project), `up` creates a
`.lsp-adapter.toml` that holds only a short comment, so the editor finds the
same project. `down` removes it again, but only while it is exactly what `up`
wrote: if you added routes to it, it stays, and `down` says so. A file you
wrote yourself is never touched or mentioned. In a git project `up` creates
nothing, so git never sees a new file.

What cannot be decided is an error, said in words, and nothing is started:
the editor opened folders of different projects (one server runs in one
container), it sent no folder at all, or a folder that is not on this
machine.

There is no environment variable and no setting for the project: the
editor's `initialize` message is the only source. One thing follows from
that. An editor that starts a server with **no folder** (a single file with
no folder around it, in an editor's single-file mode) sends nothing to find
the project from, and the answer is the error above. There is no way to
find out later: the server's answer to `initialize` has to come before the
editor sends any file, so the shim cannot learn the project from the first
file. Open a folder (the project, or a directory inside it).

The universal container's name is derived deterministically from the
project root (`internal/naming`), so whatever name `up`/`down` compute and
whatever name the shim looks up are always identical - no separate
registry needed.

### Editors that manage more than one project

A language server learns its folder from its own `initialize` message, so
an editor that serves several projects from one process works without any
environment variable: each server it starts says which folder it is for.
What the editor setup still has to do:

- make sure the editor launches the shim rather than the real binary:
  either have `~/.config/lsp-adapter/shims` first on the `PATH` the LSP
  process is started with, or configure the server's command as the shim's
  absolute path (`~/.config/lsp-adapter/shims/gopls`) - shims dispatch on
  the file name, so either works;
- run `lsp-adapter up --project DIR` for each project that routes to the
  universal container (the container name is derived from the root, so
  each project has its own).

## Bidirectional path resolution (the H/C/R model)

- **H** = the host project root (found from the editor's `initialize` message, see above)
- **C** = where the project root is bound to inside the container (the
  `mount` field)
- **R** = a **predictable host cache directory** for anything outside the
  project: `/tmp/lsp-adapter-cache/<container-name>/<in-container-path>`

When a definition points outside the project (a stdlib header, a
dependency's source), rather than exposing the container's *entire*
filesystem to the host, **only that one file** gets fetched out of the
container into the cache, and the editor is handed that host path. This
sidesteps every headache that comes with trying to expose a whole
container root: no ptrace/`/proc` permission concerns, no host/container
ownership or permission-bit mismatches (the file is written by lsp-adapter
itself, so it is owned by the host user, and chmod'd to a predictable
`0644`), no symlink-canonicalization risk (the cached copy is a real,
ordinary file). Revisiting the same file resolves to the same host path
every time - no registry needed, the path is derived structurally as
`cache-root + in-container-path` (`internal/matcache`).

**The container is untrusted here.** The paths come from a language
server and the bytes from a filesystem it can write to, so a compromised
one must not be able to use the cache to touch the host:

- The engine is never given a host path to write to. `podman cp
  <container>:<path> -` streams a tar archive to lsp-adapter, which accepts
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
- `/tmp` is often RAM-backed, so the cache is bounded: 64 MiB per file and
  256 MiB written per session (a server can point at as many files as it
  likes). The cache directory is created private (`0700`), and lsp-adapter
  refuses to use one that is a symlink or belongs to another user - the
  name is predictable and `/tmp` is shared. `lsp-adapter clean` clears it.
- The wait is bounded too: a `podman cp` that has not delivered the file
  within 30 seconds is stopped, because the language server's output waits
  for the fetch and a stuck engine must not stall it for good.

A copy that has disappeared since (`lsp-adapter clean` run while an
editor is open, or something else emptying `/tmp`) is fetched again the
next time it is asked for, so a long-lived session never hands the editor
a path with no file behind it.

**Deliberate limitation**: the cache is never invalidated (no mtime
check) - if a file inside the container changes mid-session (e.g. a
dependency upgrade), the cached copy can go stale. Kept intentionally
simple given the files involved are small (headers/source text) and this
is a rare edge case within a single dev session - `lsp-adapter clean`
handles it manually (see below).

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
reader refuses header lines over 8 KiB and messages over 256 MiB: one end
of the pipe is a language server in a container, which is not trusted, and
the body is read as it arrives rather than allocated from the announced
length.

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
`internal/rewrite`'s `StripProcessID` and the flag guarding it in `Body`
(a plain package variable, on purpose: every session is its own OS process,
see "Not done" below, so there is no other session to share it with).

## Fast fetching of out-of-project files (the in-container agent)

Fetching a file with `podman cp` costs one engine process per file: about
60 ms here, and the engine serializes part of that work, so running
copies in parallel barely helps (measured: 45 files took 2.9 s one by
one, 0.9 s with 8 in parallel). A single "go to definition" on a Go
package import returns one location per file of the package, so jumping
to `os` meant a ~3 s wait - and the whole language server's output
stream waits with it.

So an LSP session starts a small **agent inside the container** the first
time it needs a file from outside the project (a session that stays inside
the project, a linter for example, never starts one), and fetches files
through it: a round trip over a pipe instead of a
process per file (45 files: a few milliseconds of work, plus one pipe
hop each). The agent is this same static binary, started as
`podman exec -i <container> /tmp/lsp-adapter-agent-<hash>`, and it keeps
to the project's principles:

- **Started by the first fetch.** That fetch waits up to 300 ms for the
  agent (starting one took 79 ms here) and then uses `podman cp` instead,
  so the first jump is never held up by a slow start; later fetches never
  wait and use the agent as soon as it is there.
- **Stateless.** No sockets, no daemon, no pid files, nothing to discover.
  The complete list of what lsp-adapter leaves behind is the cache
  directory on the host (`lsp-adapter clean`) and, in the container, that
  one injected file. The agent process itself lives exactly as long as its
  stdin: when the shim exits - cleanly, or killed - the pipe closes,
  the agent reads EOF and exits. One agent per session; nothing is shared
  between sessions, so there is nothing to discover, to go stale, or to
  clean up.
- **Nothing to install in the container.** It is a static binary: no
  shell, `cat` or `tar` needed, so it works in a distroless image too.
  The first session in a container copies the binary in (`podman cp`, which
  needs nothing there) to `/tmp/lsp-adapter-agent-<first 12 hex digits of
  the binary's SHA-256>`; every later session just runs it. The name is
  content-addressed, so versions never collide and "is it already
  there?" is simply "does exec work?". That file (3-5 MB, depending on build flags) sits in the
  container's writable layer and goes away with the container. Every
  rebuild would add another one, so an agent removes the copies of older
  builds next to it when it starts (only files named exactly like an
  injected copy, and only older ones; a still-running older agent is
  unaffected, its next session just injects it again).
- **Optional, with a fallback that is always there.** It starts in the
  background, so for the first few hundred milliseconds of a session (and
  whenever it can't start: read-only or `noexec` `/tmp`, another
  architecture, ...) fetches go through `podman cp` as described above. If
  it dies or misbehaves it is dropped for the rest of the session. If it
  can't serve a file, the engine is asked before giving up, so the two
  can never disagree about what is readable. When it can't start at all,
  one line saying why goes to stderr (your editor's log for that language
  server), so the loss of the speed-up is never silent.
  `LSP_ADAPTER_NO_AGENT=1` turns it off (quietly, on purpose).
- **Untrusted by the host.** The container can replace the agent binary,
  so the shim trusts nothing the agent says: every wait is bounded (a
  wedged agent can't stall the language server's output), response ids
  and sizes are checked, and the shim only ever writes to cache paths it
  computed itself, under the same rules as the engine path (see above).

The protocol is small (`internal/agent/protocol.go`): a request is
`id | kind | length | body`, a response `id | status | length | bytes`.
The agent does two kinds of work: it serves a file, and it runs a command (a
command line, a directory, a time limit and the input go in; the exit code,
stdout and stderr come out). Answers are matched to requests by id, so one
slow command does not hold up another request. A command that runs over its
time is killed together with everything it started, and when the agent's
stdin closes it stops whatever it was running, so nothing is left behind in
the container. An LSP session starts an agent when it first fetches a file; the
formatter server starts one per container for the commands it runs.

## Cache cleanup

```sh
lsp-adapter clean   # removes all of /tmp/lsp-adapter-cache, across every project/container
```

No automatic eviction (a reboot clears `/tmp` anyway, but you don't have
to wait for one) - run it once whenever a dev session wraps up.

## Working directory

`podman exec -w <mount> ...` starts the LSP inside the container already
at the project root (`mount`, from the routing entry) - we don't rely on
the container image's own default `working_dir` or on the compose file
happening to be set correctly.

## Shims are for language servers only

A shim serves one thing: a language server, talking LSP with an editor. A
start whose input is not an LSP session (a person at a terminal, a tool that
runs `gopls version`) is refused at once with a message, and nothing is
started. To run a tool by hand, run it in its container (`podman exec -it
CONTAINER tool`).

Formatters are not run through shims. An editor that can only run a command
on the host (and pipe the buffer through it) gets no help from a shim; use
`lsp-adapter format-lsp` below, which looks like a language server to the
editor.

One thing shim mode does with the server's own command line: it rewrites
any argument that's a host path (or a `--flag=<path>` value) to its
container-side equivalent, using the same H/C/R mapping described above - so
a server started with `--compile-commands-dir=/home/you/proj/build` sees
`/workspace/build` inside the container.

## Formatting through a language server

`lsp-adapter format-lsp` is a small language server that only formats. You
tell the editor to use it for formatting; when you format a file, it sends the
text to the formatter inside the container and gives the editor back only the
lines that changed, so the cursor stays where it was. The design is in
`docs/design-formatter-lsp.md`.

Which formatter runs is in the project's config (`.lsp-adapter.toml`, or the
universal `definitions.toml`), next to the container it runs in. You do not
make a second block: you add a table named after the container's block, with
`.format` at the end, right under it.

```toml
[my-project-dev]
mount = "/workspaces/my-project"
lsps = ["gopls"]
format-timeout = "10s"            # optional; the default is 5s

[my-project-dev.format]
"*.go" = ["goimports"]
"*.py" = ["black", "-q", "--stdin-filename", "{path}", "-"]
```

- The key is a pattern for the file's **name** (not its directory): `*`, `?`
  and `[a-z]` work, `**` does not. A key with a `/` in it is an error.
- The command is a list, never a shell string. It reads the text on standard
  input and prints the result on standard output. `{path}` in an argument is
  the file's path inside the container. It runs in the project's directory
  inside the container.
- **Several commands in a row** (a chain) are a list of commands, one array
  each, in the order they run:

  ```toml
  "*.ts" = [["eslint_d", "--fix-to-stdout", "--stdin"], ["prettier", "--stdin-filepath", "{path}"]]
  ```

  Each command gets the output of the one before as its input, and the last
  one's output is what the editor gets. It is not a shell pipe: each command
  runs to the end before the next starts, so a slow first command is not
  hidden, and a failing one is never missed. If any command fails (exit code,
  not UTF-8, prints nothing for a file that has text), the whole format stops,
  your file is left alone, and the message names which command it was ("step 2
  of 3"). `format-timeout` is for the whole chain, not for each command, and
  `{path}` works in every command. Write the commands over several lines if
  they get long (trailing commas and `#` comments are fine). One command stays
  the plain array above, and a mixture of the two forms is an error.
- If two patterns match one file, that is an error naming both: there is no
  order, and no "more specific" to guess from. A file that no pattern matches
  is an error too.
- A project entry replaces a universal one with the very same pattern.
- A container with formatters and no language servers is written
  `lsps = []`. The table needs the block form (`mount` and `lsps`).
- **A tool that only edits a file in place** (it has no standard-input mode)
  has `{file}` in an argument:

  ```toml
  "*.xyz" = ["xyz-fmt", "-i", "{file}"]
  ```

  The helper in the container writes the text to format into a temporary copy
  **next to the real file**, runs the tool on the copy, reads the copy back as
  the tool's output, and deletes it. So it is one more command like the others,
  and it can be anywhere in a chain. Details that make it predictable:

  - The copy is in the same directory as the file, so the tool finds its config
    exactly as it would for the real file (it walks up from there). Its name is
    `.lsp-adapter-tmp-<random>-<name of the file>`: a fixed prefix, a random part
    so that two formats never meet, and the file's own name at the end so the
    extension is kept. Put `.lsp-adapter-tmp-*` in your project's `.gitignore`
    (it never matches `.lsp-adapter.toml`), so that a `git status` at the very
    moment of a format does not show it.
  - The tool is given the copy's path where `{file}` is, reads nothing on its
    standard input, and what it prints on its standard output is ignored. Its
    exit code and standard error are used as for any command.
  - The copy is readable by its owner only (mode 600), since it can hold an
    unsaved buffer with something in it that is not on disk anywhere else.
  - There is no fallback. If the directory is not writable (a read-only
    mount), the format fails and says so, because a copy in `/tmp` would not
    find your project's config and the result would differ without a word.
  - The copy is removed however the command ends: success, failure, timeout,
    cancel. If the helper itself is killed in between, the next helper that
    starts in that container removes the leftover (only files with that prefix
    that it made itself).
  - The real file is never touched. A name-based rule such as `Dockerfile` or
    `Makefile` will not match the copy's name; a tool that has an option for
    that (`--stdin-filepath {path}`) is better used with standard input. A tool
    that also writes backup files next to its target (`file.orig`) will leave
    them: turn that off in its options.

`lsp-adapter status` shows which formatters are in use for the project
(`--all` adds the universal ones): the pattern, the container and whether it is
running, and the command (a chain is shown with `|` between its commands).
If the formatters cannot be read, it shows the
config error in full, and says none are in use until it is fixed. A misspelled
key in a config file is named with a guess, for example `unknown key "lsp"
... did you mean "lsps"?`.

The editor needs one entry, with no arguments (Helix):

```toml
[language-server.lsp-format]
command = "lsp-adapter"
args = ["format-lsp"]

[[language]]
name = "go"
language-servers = ["lsp-format", "gopls"]
auto-format = true
```

If `languages.toml` already has a `[[language]]` entry for go, change that one
instead of adding a second. A `formatter = ...` line for the language must go:
Helix uses it instead of any language server.

How it runs: the first format in a container puts a small helper in it (the
same binary as the agent above) and starts it, not before. Later formats cost
one round trip through a pipe instead of one `podman exec` each. If the helper
cannot be put there (a read-only container, a `noexec` `/tmp`) you get the
reason as the error: there is no quiet, slower fallback. If it dies, the next
format starts another. A formatter that runs over its time is killed together
with everything it started, and so is one that is still running when the
editor goes away.

When something goes wrong, the file is left alone and the editor gets a
message: the formatter failed (the start of what it printed on stderr), it took
too long, no pattern (or two) matched the file, the file is outside the
project, or the container is not running. With `LSP_ADAPTER_DEBUG=1` the Helix
log (`:log-open`, then search for `format-lsp`) shows how long each format
took.

Limits: one project per editor session, as for shims; and one run of the
formatter per request, so a very slow formatter holds up only its own file.

## Zombie processes / clean shutdown - how much is actually guaranteed?

A plain "forward a signal + Wait()" isn't enough: if the LSP server
doesn't react to its stdin closing or to SIGTERM, `cmd.Wait()` can block
forever (this was the deadlock risk in an earlier Rust attempt at this
same design). The current mechanism escalates in stages:

1. The editor closes stdin (or the shim receives SIGINT, SIGTERM or SIGHUP, which a terminal sends when its window closes), or the
   server's output ends because it exited or crashed → a 5-second grace
   period starts. In the last case the shim exits at once with the
   server's exit code, without waiting for the editor (whose pipe stays
   open, and cannot be interrupted): the editor learns the server is gone
   from the shim's exit, never from a pipe that quietly stays open.
2. If the LSP hasn't exited on its own by then: SIGTERM to the local
   process group, wait 2 more seconds.
3. Still not exited: SIGKILL the process group (uncatchable). This is
   deliberately the last automatic step - see below for why.

`internal/shim/shim_test.go` simulates a "wedged" process that ignores
SIGTERM and never reacts to stdin closing, and verifies the whole chain
completes without deadlocking.

**If the editor shuts down cleanly** (follows the LSP shutdown/exit
protocol, or sends the shim SIGTERM, SIGINT or SIGHUP): the chain above runs in full,
the local `podman exec` process is cleaned up within a few seconds, and
in practice the in-container process along with it - closing its stdin
pipe is enough for essentially every real LSP server to notice and exit on
its own.

**If the editor crashes abruptly** (without directly SIGKILLing the
shim): the write end of the pipe the shim reads stdin from closes along
with the editor, and the kernel delivers that to the shim as EOF - which
triggers the exact same chain as an ordinary "editor closed stdin." No
signal needed. If the server happens to be writing at that moment, the
shim's own write to the dead editor fails; that is caught (SIGPIPE is not
allowed to kill the shim on the spot, which would skip this whole chain)
and starts the same countdown.

**The real limit**: killing the local `podman exec` client is not
guaranteed to also kill the *remote* process it was attached to inside
the container (that depends on how the engine implements exec sessions),
so in the rare case where closing the connection doesn't make the
in-container process exit on its own, it can be left running. An
in-container `pkill <binary-name>` was considered and deliberately not
added: container images vary in whether they even have `pkill`/`pgrep`
installed (a plain Fedora image doesn't), and reaching it from the host
instead would mean matching by name across the *entire host*, which
could just as easily signal an unrelated process from a different
project's container sharing the same LSP name - a worse failure mode
than the orphan it would be fixing. The durable fix for a lingering
in-container process (this or any other cause, including a direct
`SIGKILL` to the shim itself - see below) is simply running
`lsp-adapter down`: stopping the whole container kills every process
inside it together, so the next `down` always guarantees cleanup
regardless of how something got left running.

Separately: if the shim process itself receives a direct `SIGKILL`
(e.g. a session teardown that force-kills the whole process tree), no
process can trap its own SIGKILL and run cleanup code - that's a
fundamental kernel constraint no single-process design gets around. In
that case the local `podman exec` process gets reparented to init; since
its stdin pipe's write end closed along with the shim, the LSP usually
still sees EOF and exits on its own the same way it would for a clean
shutdown. `lsp-adapter down` remains the recourse in the rare case it
doesn't. An external watchdog process could close this gap entirely for
long-running environments, but wasn't judged necessary for this
project's scope.

`run` already uses `exec()`, so it never lingers in the background
itself.

## Looking inside: `LSP_ADAPTER_DEBUG`

When something behaves oddly - a jump lands on the wrong file, a server
exits, a path looks wrong - start the editor with the switch on:

```sh
LSP_ADAPTER_DEBUG=1 lsp-adapter run hx
```

Every shim then writes one line for each thing it does to its stderr, which
Helix keeps in its log (`:log-open` opens it). The lines start with
`lsp-adapter[<program>] debug:`, so `grep 'debug:'` finds them:

- what the shim was set up with (container, project, mount) and the exact
  command it ran;
- each path it rewrote, in both directions, and the two fixes to the
  `initialize` request (`processId`, `rootPath`);
- each file it fetched out of the container, whether the agent or the
  engine did it, and how long it took;
- how the session ended: which side ended first, and the server's exit code
  (137 means it was killed).

Only paths and commands are written, never the contents of messages or files.
With the switch off (the default) it costs one check of a boolean.

## Testing

```sh
make test       # before a commit: gofmt, go vet, golangci-lint, and the tests with -race
make lint       # only the static analysis
make test-full  # the same tests with all of their output
```

(All of them run in the dev container, see "Developing lsp-adapter itself".
With a Go of your own, `go test ./...` runs the same tests.)

Unit tests cover `internal/pathmap`, `internal/rewrite`, `internal/framing`,
`internal/naming`, `internal/project` (finding the project from the editor's
root), `internal/fmtlsp` and `internal/linediff` (the formatter server and the
edits it sends, including a full round trip over real pipes), `internal/matcache` (including the agent being injected
and used, falling back and shutting down, against a fake engine),
`internal/agent` (the protocol, and a client facing silent, lying and
oversized agents), `internal/container`,
`internal/config`, `internal/cli` (argument parsing, `status` layout), and
`internal/shim` - the riskiest parts (path
translation, message reframing, refusing what is not an LSP session,
argument rewriting, deadlock/escalation handling) are what's covered most
thoroughly.

Some tests check how the tool behaves, not just single functions, so that a
bug does not have to be spotted by eye. Every `matcache` test also checks
the cache directory when it ends: no odd file names, no empty or
world-readable directories, no leftover temp files, nothing written outside
the cache. A set of realistic language-server messages (log text quoting a
URI, definitions, diagnostics, hostile references, 300-file answers) runs
through the whole pipeline. The parsers that read untrusted or
hand-written input have fuzz tests, which run their seed cases in every
`go test` and can be run longer on demand:

```sh
go test -run '^$' -fuzz '^FuzzBody$' -fuzztime=60s ./internal/rewrite
go test -run '^$' -fuzz '^FuzzReadTarEntry$' -fuzztime=60s ./internal/matcache
go test -run '^$' -fuzz '^FuzzParse$' -fuzztime=60s ./internal/config
go test -run '^$' -fuzz '^FuzzParseFormatSteps$' -fuzztime=60s ./internal/config
go test -run '^$' -fuzz '^FuzzDecodeRun$' -fuzztime=60s ./internal/agent
go test -run '^$' -fuzz '^FuzzDecodeRunResult$' -fuzztime=60s ./internal/agent
go test -run '^$' -fuzz '^FuzzReadMessage$' -fuzztime=60s ./internal/framing
go test -run '^$' -fuzz '^FuzzDiff$' -fuzztime=60s ./internal/linediff
```

(`make fuzz` finds and runs every fuzz test, so a new one is never forgotten.
The name is anchored with `^` and `$` because `-fuzz` takes a pattern, and one
that matches two tests, as `FuzzParse` also matches `FuzzParseFormatSteps`,
makes `go test` refuse to run. `FuzzDecodeRunResult` matters most: it reads what
the helper in the container sends back, and the container is not trusted.)

For the agent: it and the plain `podman cp` path must agree on every kind of
file (empty, binary, 3 MB, symlinks, loops, directories, pipes), no agent
process may outlive its session - even when the shim is killed outright -
and only LSP sessions may start one.

There are also **live tests** that run the real code against a real
container instead of stand-ins. They are skipped unless you ask for them, so
a normal `go test` never touches your containers. One command, run on the
host (the output is filtered to stay short; the `live:` lines are the
measurements):

```sh
make test-live
```

It builds the tests and the binary they inject into the container, in the dev
container through the engine, then runs them on the host against that same
container. To test another container: `make test-live TARGET=<name>`. A
failing test shows its reason and the command exits with an error. `ENGINE`
(default `podman`, see "Which engine" below) is the only other setting; the
dev container's name and mount path are fixed at the top of the Makefile and
match `compose.yaml`.

They check that the real `podman cp ... -` output is read correctly (files,
symlinks, directories, missing files), that the agent can be injected and
started in that container, that it returns exactly what `cat` returns, how
much faster it is than `cp`, that it is gone after the session, and that the
cache stays clean. If the agent cannot run there, the test says why.

One more test runs the built `lsp-adapter` the way an editor does, under a
program's name and over pipes to a real `podman exec`, with `cat` as the
"language server" (it hands every message back). It checks the two ends of
a session that the other tests can only imitate: the server is killed while
the editor stays connected (the shim must exit, with a failing code, so the
editor is told), and the editor closes (the shim and server must end). Either
way no server or agent may be left in the container. The server runs in a
directory of its own, made for the test and removed afterwards, which is how
the test finds its own process and never touches anything else.

Set `LSP_ADAPTER_LIVE_DIR` to fetch another directory of the container, and
`LSP_ADAPTER_LIVE_ENGINE` to use another engine.

## Developing lsp-adapter itself

This repo's own dev environment lives here too: `tools/Containerfile` (the
image, with the pins in `tools/*/go.mod` next to it), `compose.yaml` (how it
runs) and `.lsp-adapter.toml` (which tools the editor reaches in it) - the
equivalent of a `.devcontainer/` for this specific repo, not a
general-purpose template (lsp-adapter itself stays agnostic about
image/tooling choices - see above).

```sh
make dev-up        # build the image (cached), start the container
lsp-adapter run editor
make dev-rebuild   # after a pin changed (yours, or a git pull / git am): new image, new container
```

The image is built by `make dev-build` (which `dev-up` runs first), not by
compose: one build command for podman and docker, and compose providers
differ in when a `build:` section rebuilds. The build puts a fingerprint of
`tools/` on the image as a label, and `dev-build` builds only when the
current fingerprint is not the one on the image; otherwise it says so in one
line, without asking the engine to go through every build step. A build that
runs shows nothing unless it fails. Nothing is pruned: a build of several
stages leaves an image per stage, and a rebuilt tag leaves the old image
without a name, so `dev-build` builds each stage of the Containerfile with a
tag of its own, builds the final image from their cache, and removes the stage
tags by name and the old image by its id. An old image that a running
container still uses stays until the next `make dev-rebuild` (which removes the
container first). Untagged images from builds made before this are not touched:
`podman images --filter dangling=true`, then `podman rmi <id>` for the ones
that are yours. What the fingerprint does not see is
the base image: its tag (`golang:1.27.4-trixie`) is rebuilt upstream now and
then; to pick that up, `podman build --pull=newer --no-cache` by hand, once in a while.

Changing `compose.yaml` needs the container recreated (`make dev-down`, then
`make dev-up`); `podman restart` does not apply it. `make dev-shell` opens a
shell in the container, for example to edit a pin with `go get -tool`.

**Which engine.** The Makefile uses podman unless you say otherwise. To use
docker, say it once for your copy of the repo:

```sh
make set-engine ENGINE=docker
```

This writes `Makefile.local` with one word in it (it is in `.gitignore`, so it
stays yours and is never committed), and every later `make` command uses
docker without you typing it. `make` reads that file as plain text, and only
`podman` or `docker` are accepted: the project is writable from the dev
container and the file is not in git, so anything else in it would be a way
to run a command on your host without git showing it. (Reading it this way
needs GNU make 4.2 or newer.) `make help` shows which engine is set. For docker, `make dev-up`
starts the dev container from `compose.docker.yaml` instead of
`compose.yaml`: docker has no `keep-id`, so that file runs the container as
your own user id and first hands the cache volumes to it. It is not tested
(written without a docker engine at hand); fix what your docker disagrees
with. Typing `ENGINE=...` on the command line still wins over the file.

A few things worth knowing if you're trying to understand *why* it's
shaped this way, not just trying to use it:

- **gopls lives in its own module** (`tools/gopls/go.mod`), separate
  from `tools/go.mod`'s other tools. gopls ships inside
  `golang.org/x/tools` with its own internal version coupling to that
  module; pinning it alongside another x/tools-family tool (goimports)
  in one shared go.mod let Go's minimum-version-selection resolve an
  internal x/tools version gopls's own source didn't actually build
  against - a real compile failure this hit once (`undefined:
  packagepath.IsStdPackage`, inside gopls's own analysis package).
- **govulncheck lives in its own module too** (`tools/govulncheck/go.mod`),
  for the same reason: one tool per module, so a bump of one can never move
  another's dependencies. Its own install page says `go install ...@latest`;
  here it is pinned like the others (`go get -tool`), so the version and the
  checksum of everything it is built from are in git. `make vuln` runs it on
  the source and on the built program. It is not part of `make test`: it
  needs the network and reads a database that changes every day, so the same
  commit could pass today and fail tomorrow, and a gate before a commit has
  to give the same answer twice.
- **golangci-lint is fetched as a release tarball**, not `go install`ed
  - lighter (no source tree plus every analyzer's own dependencies
  pulled into GOMODCACHE just to compile one binary), and it's
  golangci-lint's own documented preferred install method. It's also
  version-sensitive in its own particular way: it reads the standard library
  the way the container's Go compiled it, and can only read what it is new
  enough to know. When the Go in the container outruns it, it stops with a
  wall of `could not import` errors ending in `export data version N is greater
  than maximum supported version M`. Which Go it was built with does not tell
  you: v2.13.2 and v2.15.0 both say "built with go1.27.0", and against the same
  compiler one failed and the other worked. `make lint` recognizes the error
  and says so in words. The fix
  is to bump its pin: the version and the two checksums, copied from the
  release's `golangci-lint-<version>-checksums.txt`, in `tools/Containerfile`,
  then `make dev-rebuild`.
- **The tools are baked into the image.** `tools/Containerfile` builds each
  one in a stage of its own (`go install tool` for the three modules, the
  tarball for golangci-lint) and copies only the programs into the final
  image, so no source, download or build cache is left in it. They are in
  `/usr/local/bin`, owned by root: a process in the container cannot
  replace them. A pin that changes (a bump, a `git pull`, a newer Go) reaches
  the tools with `make dev-rebuild`; `make dev-up` builds too, but an
  already running container keeps its old image until it is recreated.
  (Before, the container synced the tools into a volume at every start,
  with two scripts and a fingerprint; an image does the same with less to
  maintain.)
- **`userns_mode: "keep-id"`** is correct here specifically because
  the golang image runs as root by default; keep-id switches the
  container's own process to run as your host UID instead - not just a
  UID *mapping* change, it changes which identity the process itself
  runs as (overriding the image's default unless `--user` overrides it
  back). One side effect: that UID has no `/etc/passwd` entry inside
  the container, so `HOME` can't resolve normally - pinned to `/tmp`
  in the Containerfile rather than left to whatever a shell falls back to (which turned out
  to be the project bind mount itself, landing a stray `.bash_history`
  inside it).
- **`compose.yaml`, `tools/Containerfile`, the
  `Makefile`, `.lsp-adapter.toml`, and the whole `.git`** are mounted
  read-only, layered on top of the
  read-write project mount - a compromised or just-buggy process
  inside the container shouldn't be able to modify the very files that
  decide how it gets configured and started next time, or plant a git
  hook or setting that would run on your host. Because of the read-only
  `.git`, **git is used on the host only**: that is how this project is
  meant to be worked on, so nothing in the container needs to commit.
  `tools/go.mod`, `tools/gopls/go.mod` and `tools/govulncheck/go.mod` are
  deliberately *not* locked down - those are meant to be edited from inside, via `go get -tool`.

## Not done / deliberately left out

- **No Windows or macOS**, for now. The tool leans on Linux (`/tmp`, process
  groups, a static binary copied into a Linux container).
- **No diagnostics or linters** (`format-lsp` only formats), and no
  incremental sync or range formatting: a buffer is sent whole.

- **No daemon, no long-lived broker - decided, not postponed.** Every
  session (every shim, every agent) is its own OS process that starts and
  ends with the editor's request. A daemon would be a real source of power
  (things shared between sessions), but it would also make us responsible
  for much that the operating system now does for free: cleaning up when a
  session ends or crashes, keeping sessions apart, having no state that can
  go stale, and keeping a running daemon and freshly built shims in step.
  The simple model is the choice, so new features are built inside it.
- No env-var expansion in `definitions.toml`/`.lsp-adapter.toml` beyond
  what's documented above.
- Docker support exists in the code path (`oci_engine = "docker"`) and
  has a template (`init --engine docker`), but has only actually been tested
  with podman.
- The `Content-Type` header is dropped when a message is re-framed (only
  `Content-Length` is written); in practice no implementation sends
  anything but UTF-8.
- The agent is only used for LSP sessions on a Linux container with an
  executable `/tmp`; anywhere else the (slower) `podman cp` path is the
  whole story. It has only been exercised against a fake engine and real
  pipes, not against every container runtime.
- A foreign (outside-project) reference to a *directory* is refused (only
  regular files are materialized), so an editor asked to open one just
  gets the cache path back with no file behind it.
- **DAP (debugging) is out of scope**, deliberately. Unlike LSP,
  a debugger's `launch`/`attach` configuration is an arbitrary,
  debugger-specific JSON blob with no structural anchor equivalent to
  `file://`, so the URI-rewriting approach above doesn't carry over
  cleanly. Every debugger this project would plausibly route to (dlv,
  gdb, lldb, pdb) already has a complete, independent interactive CLI -
  `podman exec -it <container> dlv debug ./cmd/x` gets the full
  debugging experience with zero protocol translation needed. Kept
  outside lsp-adapter's scope on purpose, not a gap waiting to be
  filled.
- Argument rewriting only handles paths that are host-rooted and passed to
  the shim directly (as a whole argument, or as a `--flag=<path>` value).
  It can't help a path that never reaches the container at all, such as a
  host path inside a configuration file the server reads.
