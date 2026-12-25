# Configuration

What ilmek reads, and what it checks. Which project a file belongs to is in
[Projects](projects.md).

## The files and the three forms

```
~/.config/ilmek/
  config.toml                 # config_version, oci_engine ("podman"|"docker"), optional help_pager
  definitions.toml            # universal LSP routing table
  universal-compose.yaml      # compose definition for the universal environment
  universal-compose.git.yaml  # adds .git read-only, when the project has one
  universal/
    Containerfile             # auto-built into localhost/ilmek-universal:local on `ilmek up`
  templates/
    default/                  # default template used by `ilmek init` (add more folders for `-t <name>`)
      template.toml           # optional description and post-init `next` hint
      project/                # baseline project files copied by `ilmek init`
      langs/                  # language presets composed by `ilmek init <lang...>`
  shims/
    clangd -> ../../../local/bin/ilmek   (or wherever you installed it)
    gopls  -> ...
    yaml-language-server -> ...

<project-root>/.ilmek.toml   # project-specific override (optional; `up` may plant a comment-only one)
```

`definitions.toml` and a project's `.ilmek.toml` share the same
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

`{name}` in a `mount` or container name (for example `[{name}-dev]`,
`container = "{name}-dev"`, or `"{name}-dev:/workspaces/{name}"`) is replaced
with the project directory's own basename at resolution time - so the same
definition gives every project a distinctly-named mount (`/workspaces/backend`,
`/workspaces/frontend`, ...) or container (`backend-dev`, `frontend-dev`, ...).
For a container name, the resolved value is used as-is (no slugging) and must
still be a valid OCI container name (`[a-zA-Z0-9][a-zA-Z0-9_.-]*`), failing
loudly if the directory's name does not fit. `{name}` is optional (a plain
`/workspaces` or literal container name works too). `ilmek up`/`down` inject a
matching `ILMEK_PROJECT_NAME` env var (see `universal-compose.yaml`'s comments)
so the compose file's own bind-mount target can use the exact same value.

## Updating config and templates selectively (`--diff` / `--tool` / `--to`)

`ilmek setup` is strictly a one-time bootstrap: once `~/.config/ilmek/` is
initialized, re-running `ilmek setup` does nothing and never overwrites or
resurrects files you deleted. `ilmek init` is likewise all-or-nothing: if any
non-append target file already exists, it refuses without touching anything.
When a newer version of ilmek ships updated defaults—or when you refine
your own `~/.config/ilmek/templates/` and want to compare an existing project
against them—use `--diff`, `--tool <cmd>` (or `ILMEK_DIFF_TOOL`), or `--to <dir>`:

- `ilmek setup --diff [SCOPE...]` renders the binary's embedded defaults into a
  temporary directory and prints a unified diff against `~/.config/ilmek/` (pass
  `core`, `templates`, or a relative path such as `universal-compose.yaml` to
  narrow the diff; pass `--engine docker` or `--engine podman` to compare
  against the other engine's defaults).
- `ilmek setup --to <dir> [SCOPE...]` exports the binary's fresh defaults into a
  new or empty directory without touching `~/.config/ilmek/` or shims—ideal for
  directory-level diffs (`diff -ru`, `meld`) or staging a redesigned template
  side-by-side (e.g. `ilmek setup --to ~/.config/ilmek/templates/default-v2 templates/default`).
- `ilmek init --diff [-t NAME] [LANG...]` renders what `ilmek init` would write
  from your current `~/.config/ilmek/templates/<NAME>/` and diffs it against the
  project directory.
- `ilmek init --to <dir> [-t NAME] [LANG...]` exports the rendered template into
  a new or empty directory without touching the current project or shims—useful
  for directory-level diffs or adopting parts of a template into an existing
  repository.
- Passing `--tool <cmd>` (for example `--tool "nvim -d"` or `--tool vimdiff`)
  or setting `ILMEK_DIFF_TOOL` launches that tool interactively as
  `<cmd> <your-file> <temp-reference>` for each differing file, then removes
  the temporary directory when done.

When deciding between `--diff` and `--to`: while `config_version` in
`config.toml` matches the binary's version, file paths align 1:1 so
`ilmek setup --diff` / `--tool` is enough to review and merge updated defaults
in place. When a release bumps `config_version` (flagged by `ilmek doctor`),
the layout or schema changed — export fresh defaults with
`ilmek setup --to <dir>` and compare directories (`diff -ru`, `meld`, etc.) to
migrate cleanly.

## The universal container, and `.git` read-only

By default, `ilmek up` builds `localhost/ilmek-universal:local` from
`~/.config/ilmek/universal/Containerfile` whenever that file changes (tracked
by the `ilmek.recipe` image label). If you delete `universal/Containerfile` or
point `universal-compose.yaml` at your own prebuilt image, auto-build is
skipped.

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
(see [SECURITY.md](../SECURITY.md); this repo's own dev container is one example).

## Which entry wins, and what is checked

If a name is defined in more than one form, the more explicit one wins
(block/expanded over quick form). The same name in two different sections
of one file is an error (there is no order between sections to decide it).
If the same binary name is defined in both `definitions.toml` and a
project's `.ilmek.toml`, **the project-specific entry overrides the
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
`.ilmek.toml` may come from a repository you did not write, so names
are checked: no `/` (a name like `../../.local/bin/git` would make `sync`
plant a link outside the shims directory), and not `ilmek` or
`ilmek-agent-...`, which the binary answers to itself.

## Shims are for language servers only

A shim serves one thing: a language server, talking LSP with an editor. A
start whose input is not an LSP session (a person at a terminal, a tool that
runs `gopls version`) is refused at once with a message, and nothing is
started. To run a tool by hand, run it in its container (`podman exec -it
CONTAINER tool`).

Formatters are not run through shims. An editor that can only run a command
on the host (and pipe the buffer through it) gets no help from a shim; use
[`ilmek format-lsp`](formatting.md), which looks like a language server to the
editor.

One thing shim mode does with the server's own command line: it rewrites
any argument that's a host path (or a `--flag=<path>` value) to its
container-side equivalent, using the same H/C/R mapping described in [Paths and messages](paths.md) - so
a server started with `--compile-commands-dir=/home/you/proj/build` sees
`/workspace/build` inside the container.

## Built-in documentation (`ilmek help <topic>`)

User-facing docs are embedded inside the `ilmek` binary so they are always
available offline and matched to your installed version (`ilmek help` lists
all topics; `ilmek help formatting` prints this guide's formatting topic).

By default, `ilmek help <topic>` writes plain Markdown to stdout. To view
topics in an alternate-screen pager or Markdown renderer when stdout is a TTY,
set `help_pager` in `~/.config/ilmek/config.toml` (or override it with
`ILMEK_PAGER`):

```toml
help_pager = "bat --paging=always"   # or "glow -p", "less", "nvim -R"
```

When stdout is redirected or piped (not a TTY), the pager is bypassed and raw
Markdown is written to stdout.
