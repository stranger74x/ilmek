# ilmek Documentation Index

*ilmek* is a single static Go binary that bridges language servers and formatters
running inside Linux containers to your host editor over stdio (`podman exec` /
`docker exec`). Your editor, git, SSH keys, and shell stay on the host; no
plugin is required for editors with a built-in generic LSP client (thin optional
companions cover VS Code and Zed `format-lsp`).

## Mental model

One binary acts as two faces depending on `argv[0]`:

- **`ilmek <command>`**: manages config, templates, shims, and the universal
  container (`setup`, `init`, `sync`, `up`, `down`, `status`, `doctor`, `run`,
  `clean`, `version`, `format-lsp`, `completion`, `help`).
- **Any other name** (via a shim in `~/.config/ilmek/shims/`, e.g. `gopls`,
  `clangd`, `yaml-language-server`): resolves the project from the editor's
  LSP `initialize` request, runs the real language server in its container, and
  translates `file://` URIs in both directions.

An embedded static Linux helper (`ilmek-agent`) is streamed into containers on
demand to fetch out-of-project files (stdlib headers, dependencies) and run
formatters quickly.

## Quick start

```sh
# 1. One-time bootstrap (~/.config/ilmek/, templates, universal Containerfile, shims)
ilmek setup

# 2a. Universal container (YAML, JSON, TOML, Bash, Markdown, ...)
cd ~/projects/myapp
ilmek up
ilmek run helix .

# 2b. Project-specific dev container (Go, Python, Rust, TS, C++, ...)
cd ~/projects/myapp
ilmek init go python         # scaffolds Containerfile, compose, Makefile/justfile, .ilmek.toml
make dev-up                  # or: just dev-up
ilmek doctor                 # verify engine, compose, shims, and in-container binaries
ilmek run helix .
```

## Editor integration

ilmek core has no editor plugins or in-container extension host; it relies on
your editor launching the language server binary from `PATH` (with
`~/.config/ilmek/shims` first via `ilmek run <editor>`, or by pointing the
editor at the shim directly):

- **Editors that speak LSP directly over `PATH`** (Helix, Emacs `eglot`,
  Neovim `vim.lsp.config` / `nvim-lspconfig` without an auto-installer, Zed
  with system binaries): work out of the box with `ilmek run <editor>`.
- **Editors without a built-in generic LSP client** (such as VS Code): use the
  minimal `ilmek-vscode` companion (or another generic stdio LSP client pointed
  at the shims). Full language extensions that bundle their own LSP or hardcode
  build/test/DAP buttons are unsupported and may fail on OS or container
  mismatches.

See `ilmek help editors` for reference configs (Helix, Zed, VS Code, Neovim,
Emacs, Kate) and why ilmek favors generic LSP clients plus terminal task
runners over full language extensions. For formatting through containers,
configure your editor to attach `ilmek format-lsp` (see
`ilmek help formatting`).

## Troubleshooting (ilmek vs. container engine)

When something does not work, start with:

```sh
ilmek doctor                 # checks engine, compose, config, shims, and container binaries
ilmek status --all           # shows resolved routes, formatters, and container states (--json for scripts)
ILMEK_DEBUG=1 ilmek run ...  # traces routing, URI rewrites, and agent fetches on stderr
ilmek clean                  # clears cached out-of-project files (/tmp/ilmek-cache)
```

Common ilmek-side causes:

- **Shim not found / host LSP launched instead**: run `ilmek sync`, and launch
  your editor via `ilmek run <editor>` so the shims directory is first on `PATH`.
- **Binary missing in container**: `ilmek doctor` flags routed LSPs/formatters
  not on `PATH` inside a running container.
- **Wrong project detected**: check `ilmek status` — ilmek locates the project
  root by walking up to `.ilmek.toml` or `.git` (see `ilmek help projects`).
- **Stale jump-to-definition file**: run `ilmek clean` after upgrading
  dependencies inside a container.

Container daemon startup, rootless UID/GID mapping, SELinux/AppArmor volume
labels, and image registry/network errors are outside ilmek's layer — consult
your Podman or Docker documentation for engine-level issues.

## Documentation topics

Run `ilmek help <topic>` to read any guide offline (set `ILMEK_PAGER` or
`help_pager` in `config.toml` to open topics in a pager):

| Topic | What it covers |
|---|---|
| `index` | This quick start, mental model, and documentation map |
| `install` | Release binaries, Windows/macOS notes, Docker/compose, shell completions, building from source |
| `editors` | Generic LSP + terminal workflow, extension caveats, and Helix, Zed, VS Code, Neovim, Emacs, and Kate setup |
| `multi-container` | Routing multiple containers in `.ilmek.toml`, Compose profiles, and per-directory subprojects |
| `templates` | Universal `Containerfile`, project templates, language presets, `ilmek init`, and `--diff`/`--to` |
| `configuration` | `config.toml`, `definitions.toml`, `.ilmek.toml`, and validation rules |
| `projects` | How the project root is discovered and multi-project editors |
| `formatting` | Running containerized formatters via `ilmek format-lsp` |
| `paths` | Bidirectional `file://` URI translation and `initialize` rewriting |
| `agent` | The embedded in-container agent and out-of-project file cache |
| `shutdown` | Process lifecycle, grace periods, and clean teardown |
| `debugging` | `ilmek doctor`, `ILMEK_DEBUG` trace output, and inspecting live sessions |
| `limits` | Scope boundaries and what ilmek intentionally does not do |
