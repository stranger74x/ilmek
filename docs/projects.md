# Projects

How ilmek discovers which project an editor is working on, handles multi-project
editors, and reports resolved routing.

## How the project is found

A shim **never uses the working directory** to guess the project (an editor's
cwd can drift after startup). Instead, it reads the editor's very first LSP
message (`initialize`), extracts the workspace root, resolves the project,
starts the server in the matching container, and forwards `initialize` through
the path rewriter (translating `file://` URIs and `rootPath`, and nulling
`processId`; see [Paths and messages](paths.md)).

Starting from the editor's workspace folder, ilmek walks upward to the **nearest
directory containing `.ilmek.toml` or `.git`** (a `.git` file for worktrees and
submodules counts too):

- **Nearest marker wins (no merging):** a monorepo uses one `.ilmek.toml` at its
  root; a git submodule is always treated as its own project (its `.git` file
  stops the upward walk, so it does not inherit the parent repository's
  `.ilmek.toml` — add a `.ilmek.toml` inside the submodule if it needs
  project-specific routes).
- **Home and `/` safety:** a `.git` in `$HOME` or `/` is **ignored** (so a
  dotfiles repo or stray `git init` never turns your entire home directory into
  a mounted project). An explicit `.ilmek.toml` in `$HOME` is still respected.
- **No marker above:** the folder is its own project using universal
  definitions. `ilmek up` refuses to mount `$HOME` or `/` this way unless you
  place a `.ilmek.toml` there intentionally.
- **Non-git projects with `ilmek up`:** when `ilmek up` runs in a directory with
  no marker, it creates a comment-only `.ilmek.toml` so editors find the exact
  same project root. `ilmek down` removes it if unmodified (if you add routes to
  it, `down` leaves it alone). In git repositories, `ilmek up` creates nothing.

`ilmek up`, `down`, `sync`, `status`, and `doctor` use the exact same discovery
starting from `--project` (default: current directory). The universal container
name is derived deterministically from the project root (`internal/naming`), so
`up`, `down`, and shims always agree without any external state or registry.

### Loud errors (no guessing)

If the project cannot be determined unambiguously, ilmek refuses to start and
returns an error:

- Multiple workspace folders belonging to different projects (one server lives
  in one container).
- A non-local folder URI.
- **Single-file mode (no workspace folder):** an editor that sends `initialize`
  with no folder gives ilmek no way to discover the project before answering
  `initialize`. Open a folder (the project root or any subdirectory inside it).

There is intentionally no environment variable or setting to override the
project root; the editor's `initialize` request is the single source of truth.

### Editors that manage more than one project

Because each language server learns its project from its own `initialize`
message, a single editor instance handling multiple projects works naturally:

1. Ensure the editor launches the shim rather than a host binary — either via
   `~/.config/ilmek/shims` first on its LSP `PATH`, or by configuring explicit
   absolute shim paths (`~/.config/ilmek/shims/gopls`).
2. Start the universal container for each project that needs it
   (`ilmek up --project DIR`). Each project gets its own container name.

## Working directory inside the container

Shims launch language servers with `podman exec -w <mount> ...` (or
`docker exec -w <mount> ...`), setting the working directory to the route's
`mount` path explicitly rather than relying on the image's `WORKDIR` or compose
defaults.

## Inspecting resolved routing (`ilmek status --json`)

`ilmek status [--project DIR] [--all] [--json]` inspects the resolved project
root, universal container, LSP routes, and formatters. Use `--json` for scripts
or editor integrations (such as `ilmek-vscode` or generating Zed configs):

- **Top-level fields:** `project`, `shims_dir`, `universal` (`container`,
  `state`, optional `pid`/`state_detail`, `running`), `routes` (array, never
  `null`), `formatters` (array, never `null`), optional `format_error`, and
  (when `--all` is omitted) optional `hidden_universal_routes`,
  `hidden_universal_broken_shims`, and `hidden_universal_formatters`.
- **`state`:** `"running"`, `"stopped"`, or `"unknown"` (with `state_detail`
  when the engine is unavailable); `pid` is included when `running` is `true`.
- **Each route:** `name`, `source` (`"project"` or `"universal"`), `container`,
  `resolved_container`, `mount`, container state fields, `shim` (`"ok"`,
  `"missing"`, or `"stale"`), and `shim_path`.
- **Each formatter:** `pattern`, `source`, `container`, `resolved_container`,
  container state fields, and `steps` (`string[][]`).
