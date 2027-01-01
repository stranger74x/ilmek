# Quick Start

Get containerized language servers running in your host editor in a few minutes.

## Prerequisites

- **Podman** (default) or **Docker**, with Compose support (`podman compose` / `docker compose`).
- Any LSP-capable editor on the host (Helix, Neovim, Emacs, Zed, VS Code, Kate, etc.).

## 1. Install and bootstrap

Download the prebuilt binary for your platform from
[Releases](https://github.com/stranger74x/ilmek/releases), place it on your
`PATH` (for example `~/.local/bin/ilmek` on Linux/macOS, or `ilmek.exe` on
Windows), and run `ilmek setup` once:

```sh
chmod +x ~/.local/bin/ilmek
ilmek setup                  # Podman (default)
# ilmek setup --engine docker  # Docker
```

`ilmek setup` creates `~/.config/ilmek/` with default configuration, project
templates, the universal `Containerfile`, and the `shims/` directory. For
Windows/macOS notes, shell completions, or building from source, see
[Install](install.md).

## 2. Start a container and open your editor

Pick whichever workflow fits your project — or use both together (ilmek routes
each language server to its matching container in the same editor window).

### Option A: Universal container (YAML, JSON, TOML, Bash, Docker/Compose)

Zero per-project config required. `ilmek up` automatically builds the universal
image from `~/.config/ilmek/universal/Containerfile` on first run (and whenever
that file changes):

```sh
cd ~/projects/myapp
ilmek up                     # start the universal container for this project
ilmek run hx .               # launch your editor with ilmek shims on PATH
# ... edit ...
ilmek down                   # stop the universal container when done
```

Replace `hx` with your editor (`nvim`, `emacs`, `zed`, etc.).

### Option B: Project-specific dev container (Go, Python, Rust, TS, C++, ...)

Scaffold a ready-to-use `dev/Containerfile`, `compose.yaml`, `Makefile` /
`justfile`, and `.ilmek.toml` from ilmek's built-in templates:

```sh
ilmek init --list            # see available templates and language presets

cd ~/projects/myapp
git init                     # compose.yaml mounts ./.git read-only (remove that line if not using git)
ilmek init go                # or combine presets: ilmek init go python
make dev-up                  # or: just dev-up
ilmek doctor                 # verify engine, shims, and in-container LSP binaries
ilmek run hx .               # launch your editor
```

`ilmek init` automatically runs `ilmek sync` to create shims for the project's
language servers. When you later edit `.ilmek.toml` or `definitions.toml` by
hand, run `ilmek sync` again to update shims.

## 3. Editor notes

- **Terminal editors (Helix, Neovim, Emacs):** `ilmek run <editor>` prepends
  `~/.config/ilmek/shims` to that editor's `PATH` without touching your shell
  `PATH`.
- **Desktop-launched GUI editors (Zed, Kate, VS Code):** single-instance GUI
  editors can ignore `PATH` from `ilmek run` if a window is already open. Use
  explicit shim paths (Zed, Kate) or the minimal `ilmek-vscode` companion (VS
  Code). See [Editor setup](editors.md) for copy-paste configs.

## Day-to-day command cheat sheet

| Command | Purpose |
|---|---|
| `ilmek setup` | One-time bootstrap of `~/.config/ilmek/` and shims |
| `ilmek init <lang...>` | Scaffold project dev container files and `.ilmek.toml` |
| `ilmek up` / `ilmek down` | Start or stop the universal container for this project |
| `ilmek sync` | Create shims for all declared LSPs in global + project config |
| `ilmek run <editor> ...` | Launch an editor with `~/.config/ilmek/shims` first on `PATH` |
| `ilmek status [--all]` | Show resolved project root, containers, LSP routes, and formatters |
| `ilmek doctor` | Check engine, compose, config, shims, and in-container binaries |
| `ilmek clean` | Clear cached out-of-project files (`<tempdir>/ilmek-cache`, e.g. `/tmp/ilmek-cache`) |
| `ilmek help [topic]` | Read offline documentation right in your terminal |

## Next steps

- [Editor setup](editors.md) — Helix, Zed, VS Code, Neovim, Emacs, and Kate configs.
- [Configuration](configuration.md) — `.ilmek.toml`, `definitions.toml`, and upgrading defaults with `--diff`.
- [Formatting](formatting.md) — run containerized formatters through `ilmek format-lsp`.
- [Multi-container setups](multi-container.md) — route multiple containers in one repository.
- [Troubleshooting & debugging](debugging.md) — `ilmek doctor`, common fixes, and `ILMEK_DEBUG=1`.
