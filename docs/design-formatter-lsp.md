# Design note: formatters as a language server, project root from `initialize`

> **Historical design record (implemented).** For current user documentation,
> see [Formatting](formatting.md) and [Projects](projects.md).

Status: implemented. Every step of the order of work in section 6 exists: the
formatter LSP (`ilmek format-lsp`, with `internal/fmtlsp` and
`internal/linediff`), the project root from `initialize` (`internal/project`),
the formatters in the config (`[container.format]`, with chains and `{file}`,
in `internal/config`), the helper in the container that runs the commands
(`internal/agent`, with its launcher and supervisor), the lazy start of the
agent, `up` and `down` with the read-only `.git` and the project file, the
removal of command-line mode together with the project root variable (D2), and
`SECURITY.md`. The decisions below were agreed in discussion and tested in daily
use with Helix. Where something is only a proposed default, or still has to be
checked, it says so (see "Open questions").

Name: **ilmek** (Turkish for a stitch or a loop: it stitches the editor on
the host to the tools in the container). The project was renamed to `ilmek`
in one mechanical patch (binary, shims directory, config and cache
directories, `ILMEK_*` variables, the project file, the agent prefix, the
dev container).

## 1. Why

A shim can be called by an editor in two ways today: as a language server
(long running, speaks LSP), and as a command-line tool (a formatter reads
text on stdin and writes the result on stdout).

The command-line way has a hole that cannot be fixed from inside the tool: a
call carries no project information. Helix, for example, gives a formatter
only the text on stdin. So the shim guesses the project from an environment
variable set by `ilmek run`. That guess is wrong as soon as one editor
session touches two projects, and it is wrong silently, which breaks the
"fail loudly" rule. Everything in the tool depends on knowing the project
root, so this is its weakest point.

Goal: every call carries its own project information, so nothing is guessed.

## 2. Decisions

**D1. Remove command-line mode.** Shims are only for language servers.
Debug adapters (DAP) stay out of scope, as docs/limits.md already says.

**D2. The project root comes from `initialize`.** The shim reads the editor's
`initialize` request before it starts the server (it buffers the message and
replays it), and finds the project like this:

- start from the root the editor reports (`rootUri` or `workspaceFolders`);
- search upward for the nearest directory that has a `.ilmek.toml` or a
  `.git` (a file counts too: worktrees, submodules); that directory is the
  project root. The editor's root is a *language* root (for example the
  `go.mod` directory) and may be a subdirectory, so it is only the starting
  point. The nearest marker wins and nothing is merged: a monorepo has one
  file at its root, a submodule is a project of its own. A `.git` in the home
  directory or in `/` is not a marker (it would make the whole home directory
  the root and `up` would mount it); a `.ilmek.toml` anywhere is;
- no marker found: use the universal definitions, with the editor's root as the
  project root. `up` creates a project file there (D9);
- several workspace folders that resolve to different routes, a null root, or
  a folder added later that resolves differently: a loud error, because one
  server process lives in one container;
- the `ILMEK_PROJECT_ROOT` variable was first kept as an optional
  override, and was then removed (see "Removing the variable" below);
- `ilmek run` stays as it is for now. Whether it goes away later is
  open: the answer may just be "make your own shortcut", documented. Editors
  started in other ways (a Flatpak, a distrobox) are a reason not to hurry.

This also removes the "one project per editor session" limit, which even
Helix can hit by opening a file from another repository.

Choices made while building it (step 2), where the text above left room:

- folders "that resolve to different routes" are decided by their project
  directories: different projects are an error, even if they might route to
  the same container;
- a failed setup of `format-lsp` is the answer to `initialize`, not an exit
  at start, so the editor can show the message.

Removing the variable (done together with step 5). The override looked
harmless and was not. `ilmek run` set it, and a set variable forced
the project, so an editor started with `run` that opened a file of another
repository hit the one-project-per-session limit again: the very thing D2
was meant to remove. Its other users were command-line mode (no
`initialize`, removed by D1) and editors that send no folder. For those
there is no replacement that can work: the server's answer to `initialize`
must come before the editor sends a file, so the project cannot be learned
from the first file. The decision, then: no variable and no override; the
editor's own message is the only source, and an editor that sends no folder
gets an error that says to open a folder. `run` stays, only as a way to put
the shims first on the editor's PATH. (The variable `up` hands to compose,
with the same name, is another thing: a compose variable that `up` sets for
the bind mount, and that nothing else reads. Its name was kept, so that
existing compose files keep working; with the other variable gone it has one
meaning.)

**D3. Formatting is a language server too: one host-side LSP.** The editor
config has a single entry (one program name) that is added to every language
that needs it. It contains no project paths, so it is the same for every
project and every clone.

The formatter LSP, running on the host:

- advertises only document formatting, with full text sync;
- keeps each open buffer (didOpen, didChange, didClose), keyed by file;
- on a formatting request, picks the command by the file's name (see D5), has
  it run (D4), and turns the result into text edits with a line diff, using
  whole-line ranges, so there is no column or encoding arithmetic and the
  cursor does not jump;
- answers every request it does not know with "method not found", and
  handles shutdown and exit, so the editor never waits;
- turns problems into editor-visible errors: no pattern matches the file, the
  formatter fails (an excerpt of its stderr), the container is not running
  (with a hint), or the time limit passed. The buffer is never changed on an
  error;
- sends an empty edit list if the output equals the input.

Each format has a time limit: 5 seconds by default, and `format-timeout` in
the container's table changes it (see D5). Normal formatters take well under a
second, so the limit is there for a hung one: it kills the command and the
editor gets an error. The limit covers the formatter run only; planting and
starting the worker has its own, longer one (to settle when building).

Full text sync is enough for now: it is what a command-line formatter got on
stdin anyway. Incremental sync is a possible later improvement.

**D4. The in-container worker.** The host LSP plants this same binary in the
container, using the same injection as the agent (a hash-named file, copied
with `cp`), and runs it there with `exec -i`. It is not an LSP: a request
carries a command, its arguments, a working directory and input; the answer
is an exit code, stdout and stderr.

- It starts lazily, the first time a file whose name maps to that container is
  formatted. Containers that are not running are never touched.
- A format is then a local process start inside the container (milliseconds),
  not a `podman exec`.
- It ends with the session (stdin closes), like everything else, and kills
  its child on a time limit or a cancel. If it dies, it is restarted on the
  next request, with a short backoff.
- Failing to plant it is an error with the reason; there is no silent
  fallback. A container with a read-only or `noexec` `/tmp` needs a
  configurable directory.
- Paths and arguments are passed as separate values, never pasted into a
  shell string. A command that wants a shell says so explicitly.
- Settled: one in-container helper does both jobs, with two kinds of request
  (fetch a file, run a command). It is the same planted binary that the agent
  is today, so a container needs only one planted file per version. The
  formatter session and an LSP session each start their own helper; they do
  not share one.

**D5. Config and routing.** Formatters live inside the container's table,
next to `mount` and `lsps`, in a sub-table named `format`. Each line is a
filename pattern and the command for it:

    [universal]
    mount          = "/workspaces/{name}"
    lsps           = ["gopls", "clangd"]
    format-timeout = "5s"                      # optional, 5s by default

    [universal.format]
    "*.go"       = ["gofumpt"]
    "Dockerfile" = ["dockerfmt"]
    "*.py"       = ["black", "-q", "--stdin-filename", "{path}", "-"]
    "*.xyz"      = ["xyz-fmt", "{file}"]       # edits {file} in place

The syntax is illustrative in its details, but the shape is settled. Why this
shape and not an array of `{ target, command }` entries: it needs no inline
tables or arrays of tables, which the parser does not read and would be the
most error-prone thing to add (a chain needs only a list of arrays, below); the same pattern twice in one section is the
duplicate-key error the parser already gives; and it is valid TOML, so editors
highlight it.

- A pattern matches the file's name only (`*.go`, `Dockerfile`, `Makefile`),
  never a directory part; a pattern with `/` is a config error. Pattern keys
  must be quoted. The command is a list of arguments, never a shell string; a
  command that wants a shell says so (`["sh", "-c", "a | b"]`).
- Mode comes from the command, with no extra key. With neither placeholder
  the buffer goes to stdin and the result comes from stdout. `{path}` is the
  file's real path in the container, for tools that pick a language or config
  from the path (`--stdin-filepath {path}`). `{file}` is the path of a writable
  copy the helper makes next to the real file; the tool edits it in place, and
  the helper reads it back as the result (copy mode, see section 3).
- The working directory is the project root inside the container.
- Settled rules: the same pattern twice in one file is an error; a project
  entry beats a universal one; two containers claiming the same pattern in one
  effective config is an error. When different patterns match one file, that
  is an error naming both: no order (TOML does not give keys an order, and
  our parser keeps none) and no "longest" or "most specific" (character count
  and wildcard count both surprise). This is the safe start: every config that
  works under it works the same under any precedence rule added later, so a
  rule can be added when a real need appears without changing what a working
  config does. What it gives up is a general pattern plus an exception for one
  kind of file; for formatters, which are normally one per language, that is
  rare.
- **Chains.** Several formatters for one kind of file are a list of commands,
  one array each, in the order they run:
  `"*.ts" = [["eslint_d", "--stdin"], ["prettier", "--stdin-filepath", "{path}"]]`.
  One command stays the plain flat array; the first element tells which form it
  is, and a mixture is an error. Every command is a filter, text in and text
  out: each gets the output of the one before, and the last one's output is the
  result. They run one after the other, not at the same time. Any command that
  fails stops the whole format and nothing is applied, and the error names the
  command ("step 2 of 3"). `format-timeout` is for the whole chain, and each
  command is given what is left of it. `{path}` works in every command. A command
  with `{file}` is a filter too (section 3: the copy mode wraps an in-place tool
  as one), so it can sit anywhere in a chain. Why this shape: a list of commands
  in order is how tools people already use do it (conform.nvim's ordered list
  per filetype, treefmt's ordering, pre-commit hooks, CI steps), and an array
  of arrays is standard TOML, so editors and TOML linters still read the file.
  Rejected: a lone `"|"` element as a separator (a made-up token, and no way to
  pass a literal `|`); a shell string such as `sh -c "a | b"` (no fail-fast in
  a plain `sh`, and `{path}` pasted unquoted into a script); named formatters
  defined once and referenced by name (more concepts, more tables; it can be
  added later without breaking a working config, if repeating a command across
  patterns becomes a real burden).
- Parser impact is small: a section named `X.format` belongs to container `X`
  (so a container named `*.format` is rejected, and a container whose name has
  a dot is quoted as TOML says), keys are unquoted from their quotes, and the
  values are flat string arrays, which are already supported, or a list of
  them (an array closes at its last bracket, and nothing deeper is read).

**D6. The agent stays a materializer, one per session, started when needed.**
Most sessions never need one (a diagnostics-only linter, for example). The
agent starts when the first message contains a path outside the project, and
that message waits briefly (about 200-500 ms) for it before falling back to
`cp`. There is no shared host service or reference counting: it would add
election, exit races, version skew and detached-process logging to save a few
small processes. Revisit only if measurements show those processes matter.

**D7. Security model: control-plane files are read-only in containers.**

Rule: anything the host reads as configuration, or executes, or uses to start
the container, must not be writable from inside the container.

Because the project directory is a read-write bind mount, a compromised
process in the container (a malicious dependency, which is the case this
setup is built against) can write any file in it. Overlay these read-only:

- the whole `.git` directory. Writable `.git/config` lets a repo make a plain
  `git status` on the host run a command (`core.fsmonitor`) and makes hooks
  run from any directory (`core.hooksPath`), which bypasses a read-only
  `.git/hooks`. Tested with git 2.43;
- compose files and the scripts that start or sync the container;
- the project's `.ilmek.toml`: it decides what runs in which container;
- editor project settings (`.helix/`, `.vscode/`, `.zed/`) and `.envrc`,
  where used. They can define commands the editor or shell runs on the host
  (to verify per editor).

Overlays apply only inside the container; the host edits these files freely.

A read-only project as a whole is not workable: source-changing tools
(`go mod tidy`, generators, formatters run by hand), build outputs the host
needs (`make build` writes `./ilmek`), and tools that write into the
project (Rust `target/`, Node `node_modules`, Python caches, clangd's index).
The template that `setup` writes takes only the first, cheapest part of this:
`.git` read-only, project read-write. It lives in a second compose file that
`up`/`down` add only when the project has a `.git`, so a project without one
still starts. The rest stays a recommendation for a project's own container.
So the layers are:

1. control-plane files read-only (above);
2. artifact directories as named volumes mounted over those subdirectories
   (untrusted by nature, invisible to the host; ownership under rootless
   keep-id may need the `:U` option);
3. commands that change source or produce host-visible output run on purpose
   in a second, on-demand service with the same image and a writable mount.

ilmek works with any of this. It recommends the layout in `SECURITY.md`
(written: threat model, limits, recommendations), and `up` may later print or
generate the overlay lines. No trust database is planned.

**D8. Editors.** Helix first, and prove the whole flow there before anything
else. What was verified in the editors' docs:

- Helix: a `formatter` entry beats LSP formatting and only gets stdin/stdout,
  so the `formatter` entry is removed for languages that use the formatter
  LSP; for each request the first server in the list that supports it is
  used; `only-features` and `except-features` limit what a server does; one
  instance is started when several languages share a server.
- Neovim: one config can list several filetypes; by default a client is
  reused when its name and root directory match.
- VS Code: the extension starts the language client and decides how many
  sessions exist; of several formatters for a language the best-matching one
  is used, and the user picks a default formatter. A real extension is needed
  and is a later goal.
- Zed: servers are defined by an extension manifest (static); users order
  servers per language with `language_servers`. Not verified: whether a
  server can be defined by settings alone.

Sessions may or may not be shared between languages, depending on the editor
(the LSP standard does not decide it). The design does not depend on it: a
session routes by file, so one session for three languages and three sessions
work the same.

Editors that can only call an external formatter command are not supported for
formatting for now; they get a clear message. A command that prints the
editor-side snippet (Helix `languages.toml`, Neovim Lua, Zed JSON) from the
config is an idea for later.

**D9. The project file: `up` and `down`.** `up`, `down`, `sync` and `status`
find the project with the same rule as the shim (D2), starting from `--project`
or the current directory, so a command run in a subdirectory and the editor
agree on the project and so on the container's name. A project with a `.git`
or a `.ilmek.toml` needs nothing more, and `up` writes nothing. Only for
a directory with no marker at all, `up` writes a `.ilmek.toml` after the
container started (a failed `up` leaves nothing behind), never over an existing
file. It holds only a comment, whose first line is a marker: an empty project
file means "the universal definitions apply here". `down` deletes the file only
if it still is exactly what `up` wrote, after the container stopped. A changed
file that still has the marker line is left and `down` says so; a file without
it (the user's own) is neither touched nor mentioned. This does not help when
the editor sends no root at all: that case is a loud error (D2). Chosen over
writing the marker into `.git/info/exclude`: that edits the repository's own
metadata (a worktree keeps it elsewhere), while this needs no write in a git
project at all.

**D10. Diagnostics (linters) are out of scope.** Not worth it: formatting
replaced command-line mode, while diagnostics replace nothing and need a
parser for every linter's output, a dozen settings, position conversion,
cancellation and clearing of old results. They already work through ordinary
routes: `efm-langserver` (Helix's docs configure it with
`only-features = ["diagnostics", "format"]`), a linter's own LSP mode, or a
dedicated server such as `golangci-lint-langserver`. A recipe in docs/formatting.md is
the support. If it is ever built, the smallest honest version is: lint on save
only, one file, whole-line ranges, a regex with named groups for gcc-like
output, a severity map, old results cleared on every run, no project-wide
mode. A later `[X.lint]` table next to `[X.format]` would break nothing.

## 3. Copy mode (`{file}`)

Copy mode is the command containing `{file}` (see D5): the in-place tool is
wrapped so that it looks like every other command, text in and text out. The
container-side helper does it, in one request (the run request has a
"copy of" field; the agent protocol is v3).

Where the copy goes decides how reliable the format is. Tools find their
configuration (`.prettierrc`, `pyproject.toml`, a nested `.editorconfig`, a
nested `go.mod`) and apply path rules by walking up from the file they are
given, so the copy must be where the real file is. The first idea here was a
scratch directory at the project root; it was dropped, because a nested config
would not be found and the tool would behave differently on the copy than on
the real file, without a word. The copy is therefore a hidden file **next to the
real one**, which is also what conform.nvim does for formatters without a stdin
mode (its default name is `.conform.$RANDOM.$FILENAME`).

- Name: `.ilmek-tmp-<32 hex digits>-<name of the file>`. A fixed prefix
  so that a project that uses the tool can list `.ilmek-tmp-*` in its
  `.gitignore` (the dash keeps it from matching `.ilmek.toml`); a random
  part so that concurrent formats of one file never meet; the file's own name
  last so the extension is kept. Not kept: an exact name, so rules keyed on
  `Dockerfile` or `Makefile` do not match, which is documented.
- Created exclusively, without following links, and readable by its owner only
  (it may be an unsaved buffer). Read back only if it is
  still a plain file (a command that swapped it for a link is told so, and the
  link is not followed), within the size limit. The tool's own standard output
  is ignored.
- No fallback to another directory. Where the copy cannot be made (a read-only
  mount, a missing directory), the format fails with the reason. Predictable
  beats best-effort: a copy in `/tmp` would not find the project's config and the
  result would differ without a word. The universal template mounts the
  project read-write, so this only concerns a project's own container that
  mounts it read-only.
- Removed after every run however it ended (success, failure, timeout, cancel).
  Each copy is noted before it is made, in a list in the container's `/tmp`
  (one note per copy under a directory named for the helper's process id).
  A helper that starts sweeps the notes of helpers that are gone, removing
  only a plain file with the prefix, and leaves a running helper's copies
  alone. Failing to write a note does not fail the format.
- The host does not fill `{file}` in: only the helper knows the copy's path.
  `{path}` is still the real file's path, filled in by the host.
- What cannot be helped: a tool that leaves backup files next to its target,
  and the few milliseconds in which the copy exists (a file watcher can see
  it; a `.gitignore` line keeps git from showing it).

## 4. Not changing, not doing

- no daemon, no shared agent service;
- no Windows or macOS for now;
- no linters or diagnostics (D10);
- no incremental sync, no range formatting, for now;
- debug adapters stay out of scope.

## 5. Open questions

Settled in discussion and no longer open: the overlap and override rules, the
config shape (D5, with chains), the time limit (5 s, for the whole chain), writing
our own line diff, one helper for both jobs (D4), `run` staying for now, `up`
and `down` (D9), diagnostics out of scope (D10).

Settled by testing, in daily use with Helix: the cost of the helper (the first
format 222 ms, the next ones 1-2 ms, against 135 ms for a `podman exec`; the
agent starts in 72-79 ms, on demand), that a killed editor client leaves no
helper behind, and that a build in the dev container works with `.git` mounted
read-only.

Still open:

- how Helix's own request timeout compares with ours (not verified);
- how Helix behaves when a file of another project is formatted (the formatter
  serves one project per process and answers with an error; the reaction of the
  editor is not verified);
- not verified in the editors, and not documented for that reason: how Neovim
  picks the client that formats; whether a VS Code extension can ship a default
  formatter for a language; whether Zed accepts a server defined only in
  settings; Emacs;
- named-volume ownership under rootless keep-id (the `:U` option), only needed
  if artifact directories as volumes are ever recommended (`SECURITY.md` does
  not);
- whether anyone still runs a non-formatter command-line tool through shims
  (likely not);
- whether `run` goes away later: decided, it stays (it is the only way to
  need no editor configuration at all).

## 6. Order of work

1. Prototype in Helix: one formatter, `stdout` mode, one container. This
   proves the flow (text sync, diff, cursor, errors, timing) before the rest.
2. Root from `initialize` (D2). `run` becomes optional.
3. The formatter LSP and the worker (D3, D4, D5), with live tests: a format
   round trip, a stopped container, a killed worker, a failing formatter.
   (Done, including `{file}`; two patterns matching one file is an error, with
   no precedence rule: the safe start, since it can be relaxed later without
   changing what any working config does.)
4. Lazy agent start (D6).
5. Remove command-line mode, update the README. (Done right after step 2,
   together with removing the project root variable; see D2.)
6. `up` and `down`, the editor snippets and the security documentation.

Each step is its own patch with tests, as before. The rename to the final
name happens once, separately.
