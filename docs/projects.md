# Projects

How ilmek finds the project an editor is working on, and what it does with it.

## How the project is found

The shim **never reads the project from the working directory**: an
editor's cwd can change after startup (a file picker opening a file
elsewhere). For a language server, the editor says where it was opened in
its first message, `initialize`. The shim reads that message before it
starts the server, and then gives it to the server unchanged.

The project is the nearest directory, at or above the editor's folder, that
has a `.ilmek.toml` or a `.git`. So an editor opened on a language root
(the `go.mod` directory) inside a bigger project still finds the project, and
a git project needs no file of ours at all. Some details:

- The nearest marker wins and nothing is merged. A monorepo needs one
  `.ilmek.toml` at its root. A git submodule is a project of its own and
  does not see its parent's file; give it its own if it needs one.
- A `.git` in your home directory or in `/` is **not** a marker (a dotfiles
  repository, a stray `git init`). Otherwise your whole home directory would
  become the project, and `up` would mount it into a container. A
  `.ilmek.toml` in home still counts, since someone wrote it on purpose.
- A folder with no marker above it is its own project, and the universal
  definitions apply. The exception is `ilmek up`: it refuses to make your
  home directory or `/` a project that way, because the whole folder would be
  mounted into the container. Go into a project directory, or put a
  `.ilmek.toml` in that folder yourself if you really mean it.

`ilmek up`, `down`, `sync`, `status`, and `doctor` find the project the same way,
starting from `--project` (the current directory by default; it must be an
existing directory, checked before anything is started, except for `down`,
which can still stop the container of a project you have deleted). So running `up`
in a subdirectory of a repository starts the container of the repository, the
one the editor's shim will look for. `up` says which project it chose and why,
for example `project: /home/you/proj (.git in /home/you/proj)`.

For a directory with **no marker at all** (not a git project), `up` creates a
`.ilmek.toml` that holds only a short comment, so the editor finds the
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
  either have `~/.config/ilmek/shims` first on the `PATH` the LSP
  process is started with, or configure the server's command as the shim's
  absolute path (`~/.config/ilmek/shims/gopls`) - shims dispatch on
  the file name, so either works;
- run `ilmek up --project DIR` for each project that routes to the
  universal container (the container name is derived from the root, so
  each project has its own).

## Working directory

`podman exec -w <mount> ...` starts the LSP inside the container already
at the project root (`mount`, from the routing entry) - we don't rely on
the container image's own default `working_dir` or on the compose file
happening to be set correctly.

## Inspecting resolved routing (`ilmek status --json`)

`ilmek status [--project DIR] [--all] [--json]` reports the resolved project
root, universal container, LSP routes, and formatters. Pass `--json` for
machine-readable output (scripts or generic LSP launchers):

- Top-level fields: `project`, `shims_dir`, `universal` (`container`, `state`,
  optional `pid`/`state_detail`, `running`), `routes` (array, never `null`),
  `formatters` (array, never `null`), optional `format_error`, and when `--all`
  is omitted, optional `hidden_universal_routes`,
  `hidden_universal_broken_shims`, and `hidden_universal_formatters` counts.
- `state` is one of `"running"`, `"stopped"`, or `"unknown"` (with
  `state_detail`, e.g. when the container engine is missing); `pid` is included
  when `running` is `true`.
- Each route includes `name`, `source` (`"project"` or `"universal"`),
  `container` (config/display name, which may be `"universal"`),
  `resolved_container` (the concrete OCI container name), `mount`, container
  state fields, `shim` (`"ok"`, `"missing"`, or `"stale"`), and `shim_path`.
- Each formatter includes `pattern`, `source`, `container`,
  `resolved_container`, container state fields, and `steps` (`string[][]`).
