# Configuration

This guide covers ilmek's config files, routing syntax, upgrading defaults,
precedence, and validation rules. For how ilmek decides which project a file
belongs to, see [Projects](projects.md).

## Directory layout

```text
~/.config/ilmek/
  config.toml                 # config_version, oci_engine ("podman"|"docker"), optional help_pager
  definitions.toml            # universal LSP & formatter routing table
  universal-compose.yaml      # compose definition for the universal container
  universal-compose.git.yaml  # mounts .git read-only when the project has one
  universal/
    Containerfile             # auto-built into localhost/ilmek-universal:local on `ilmek up`
  templates/
    default/                  # default template for `ilmek init` (add folders for `-t <name>`)
      template.toml           # optional description and post-init `next` hint
      project/                # baseline project files copied by `ilmek init`
      langs/                  # language presets composed by `ilmek init <lang...>`
  shims/
    clangd -> ~/.local/bin/ilmek
    gopls  -> ~/.local/bin/ilmek
    ...

<project-root>/.ilmek.toml    # optional project-specific routing override
```

*(On Linux and macOS, `$XDG_CONFIG_HOME/ilmek` overrides `~/.config/ilmek` when
`XDG_CONFIG_HOME` is set to an absolute path. On Windows, config lives in
`%APPDATA%\ilmek` and shims live in `%LOCALAPPDATA%\ilmek\shims`; see
[Install](install.md).)*

## Routing syntax (three forms)

`definitions.toml` and `.ilmek.toml` share the exact same format, and all three
forms can be freely mixed:

```toml
# 1. Block form (standard): declare container + mount once, list all LSPs
[universal]
mount = "/workspaces/{name}"
lsps = [
  "yaml-language-server",
  "bash-language-server",
  "taplo",
]

# 2. Quick form: one-off shorthand ("<container>:<mount>")
clangd = "my-project-dev:/src"

# 3. Expanded form: single binary spelled out explicitly
[gopls]
container = "universal"
mount = "/workspaces/{name}"
```

Block-form sections also accept an optional `format-timeout` (default `"5s"`)
and a companion `[<container>.format]` table for containerized formatters — see
[Formatting](formatting.md).

### The `{name}` placeholder

`{name}` in a `mount` or container name (such as `[{name}-dev]`,
`container = "{name}-dev"`, or `"{name}-dev:/workspaces/{name}"`) expands to
the project directory's basename at resolution time — giving each project a
distinct mount (`/workspaces/backend`, `/workspaces/frontend`) or container
(`backend-dev`, `frontend-dev`).

- For container names, `{name}` is substituted as-is (no slugging) and must
  match `[a-zA-Z0-9][a-zA-Z0-9_.-]*`, failing loudly otherwise.
- `{name}` is optional: plain paths like `/workspaces` and literal container
  names work too.
- `ilmek up` / `down` export `ILMEK_PROJECT_NAME` with the same value so
  `universal-compose.yaml` can match the bind-mount target automatically.

## Upgrading defaults and templates (`--diff` / `--tool` / `--to`)

`ilmek setup` is strictly a one-time bootstrap: once `~/.config/ilmek/` exists,
re-running `ilmek setup` is a no-op and never overwrites or resurrects deleted
files. `ilmek init` is likewise all-or-nothing: if any non-append file already
exists, it refuses without modifying anything.

To compare or adopt updated defaults when upgrading ilmek (or comparing a
project against your own customized templates):

| Command | What it does |
|---|---|
| `ilmek setup --diff [SCOPE...]` | Print a unified diff of `~/.config/ilmek/` against binary defaults (`core`, `templates`, or a relative path; pass `--engine` to compare the other engine) |
| `ilmek setup --tool "nvim -d" [SCOPE...]` | Interactively merge differing files (or set `ILMEK_DIFF_TOOL`) |
| `ilmek setup --to <dir> [SCOPE...]` | Export fresh defaults into a new/empty directory for `diff -ru` / `meld` or staging a template side-by-side |
| `ilmek init --diff [-t NAME] [LANG...]` | Diff the current project against `~/.config/ilmek/templates/<NAME>/` |
| `ilmek init --tool <cmd> [-t NAME] [LANG...]` | Interactively merge differing template files into the current project |
| `ilmek init --to <dir> [-t NAME] [LANG...]` | Export rendered template files to a new/empty directory |

**When to use `--diff` vs `--to`:** while `config_version` in `config.toml`
matches the binary, files align 1:1 so `--diff` / `--tool` works cleanly in
place. If a release bumps `config_version` (flagged by `ilmek doctor`), use
`ilmek setup --to <dir>` and compare directories to migrate cleanly.

## Universal container and read-only `.git`

By default, `ilmek up` builds `localhost/ilmek-universal:local` from
`~/.config/ilmek/universal/Containerfile` whenever that file changes (tracked
via the `ilmek.recipe` image label). Delete `universal/Containerfile` or point
`universal-compose.yaml` at your own image to skip auto-building.

The universal container mounts your project read-write so tools (formatters,
generators, caches) can write as needed, while mounting **`.git` read-only** via
`universal-compose.git.yaml` (layered automatically by `up`/`down` whenever the
project has a `.git`). This protects git history and prevents a compromised
container from planting `.git/hooks` or `.git/config` commands that would run on
your host. Verify it inside the container with `touch .git/x` (must fail).
Delete `universal-compose.git.yaml` if you want to disable this. For project
containers, see [Security](../SECURITY.md).

## Precedence and validation

- **Project overrides universal:** if a binary name appears in both
  `definitions.toml` and `.ilmek.toml`, `.ilmek.toml` wins regardless of form.
- **Within one file:** block/expanded form overrides quick form; declaring the
  same binary in two different sections of one file is an error.
- **Strict parser:** ilmek uses a small, strict parser (not full TOML): `#`
  comments, double-quoted strings, string arrays (including multiline), and
  arrays of string arrays (for formatter chains). Because bare numbers are not
  supported, `config_version` in `config.toml` must be a quoted string (e.g.
  `config_version = "1"`). Syntax errors (duplicate keys, duplicate sections,
  bad quoting) fail loudly with a line number; semantic validation errors
  (unknown keys with typo hints, non-absolute mounts or `/`, invalid container
  names) fail loudly naming the section and key.
- **Safe binary names:** because names become files in `shims/`, names
  containing path separators (`/` or `\`), whitespace, leading `-`,
  filename-reserved characters, or reserved names (`ilmek`, `ilmek.exe`,
  `ilmek-agent-...`, Windows device names) are refused.

## Shims are for language servers only

A shim only speaks LSP over stdio. Invoking a shim from a terminal or non-LSP
tool (e.g. `gopls version`) fails immediately without starting a container — run
CLI tools directly via `podman exec -it <container> <tool>`.

Formatters do not run through shims either; use
[`ilmek format-lsp`](formatting.md).

Shim mode does rewrite host paths passed on the language server's command line
(both standalone arguments and `--flag=<path>` values) using the same H/C/R
mapping described in [Paths and messages](paths.md) — so
`--compile-commands-dir=/home/you/proj/build` becomes `/workspace/build` inside
the container.

## Offline documentation (`ilmek help <topic>`)

All user-facing guides are embedded in the binary and matched to your installed
version (`ilmek help` lists all topics). By default, `ilmek help <topic>` writes
plain Markdown to stdout. To open topics in a pager when stdout is a TTY, set
`help_pager` in `~/.config/ilmek/config.toml` (or override with `ILMEK_PAGER`):

```toml
help_pager = "bat --paging=always"   # or "glow -p", "less", "nvim -R"
```

When stdout is piped or redirected, the pager is bypassed automatically.
