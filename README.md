# ilmek

*ilmek* (Turkish for a stitch or a loop) stitches containerized language servers
and formatters to your host editor over stdio (`podman exec` / `docker exec`).
Your editor, git, SSH keys, and shell stay on the host; toolchains and LSP
servers stay isolated in Linux containers.

It ships as a single static Go binary (~6 MB, with embedded Linux in-container
agents for `amd64` and `arm64`) and requires **no plugin** for editors with a
built-in generic LSP client (Helix, Neovim, Emacs, Kate, and Zed for regular
LSPs). Minimal optional host companions cover VS Code (`ilmek-vscode`) and Zed
formatting (`ilmek-zed`).

## Quick start

Download a binary from
[Releases](https://github.com/stranger74x/ilmek/releases), put it on your
`PATH`, and run:

```sh
ilmek setup                  # one-time: config, templates, universal Containerfile, shims

# Universal container (YAML, JSON, TOML, Bash, Docker/Compose — no per-project config needed)
cd ~/projects/myapp
ilmek up
ilmek run hx .               # replace hx with nvim, emacs, zed, etc.

# Or scaffold a project-specific dev container (Go, Python, Rust, TS, C++, ...)
ilmek init go
make dev-up                  # or: just dev-up
ilmek doctor                 # verify engine, shims, and in-container LSPs
ilmek run hx .
```

See the **[Quick Start](docs/quickstart.md)** for the full walkthrough,
**[Install](docs/install.md)** for Docker / Windows / macOS / building from
source, and **[Editor setup](docs/editors.md)** for Helix, Zed, VS Code,
Neovim, Emacs, and Kate.

## How it works

One binary acts as two faces depending on the name it is invoked under
(`argv[0]` dispatch):

- **`ilmek <command>`**: manages config, templates, shims, and the universal
  container (`setup`, `init`, `sync`, `up`, `down`, `status`, `doctor`, `run`,
  `clean`, `format-lsp`, `completion`, `help`).
- **Any other name** (`gopls`, `clangd`, `yaml-language-server`, ...): **shim
  mode** — reads the project folder from the editor's LSP `initialize` request,
  starts the real server inside the target container via `podman exec` /
  `docker exec`, and translates `file://` URIs in both directions (see
  [Paths and messages](docs/paths.md)).
- **Embedded in-container agent**: a small static Linux helper embedded inside
  `ilmek` and streamed into containers on demand for fast out-of-project file
  fetches and `format-lsp` execution (see [The agent and the cache](docs/agent.md)).

You declare which container owns which language servers in
`~/.config/ilmek/definitions.toml` (global / universal) and optional
`<project-root>/.ilmek.toml` (per-project overrides):

```toml
# ~/.config/ilmek/definitions.toml
[universal]
mount = "/workspaces/{name}"
lsps = ["yaml-language-server", "taplo"]
```

```toml
# <project-root>/.ilmek.toml
[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls", "golangci-lint-langserver"]
```

`ilmek run <editor>` prepends `~/.config/ilmek/shims` to the editor's `PATH`
and `exec`s directly into the editor (your shell `PATH` is never modified). GUI
editors can also point directly at shim paths instead of using `ilmek run` (see
[Editor setup](docs/editors.md)).

## When to use ilmek (and when not to)

ilmek is built for a **lean host editor + CLI workflow**:

- **Good fit:** you want a fast host editor talking standard LSP (plus optional
  `format-lsp`) to lightweight containers built from plain `Containerfile` and
  `compose.yaml` files. Builds, tests, git, and debugging stay in your shell
  (`Makefile`, `justfile`, scripts) with sub-second startup and no headless IDE
  server in the container.
- **Not the right tool if:** you rely on editor-specific GUI extensions running
  inside the container (VS Code sidebar panels, GUI test explorers, integrated
  debug UIs, or remote extension hosts). Because ilmek speaks only standard LSP
  with no in-container extension host, Dev Containers / VS Code Remote is a
  better fit for that workflow.

| Approach | Editor support | Multi-container LSPs | General LSPs (YAML, TOML, Bash) | Host isolation & startup |
|---|---|---|---|---|
| **Editor inside container** (bind-mounted TUI) | Static TUI only (ABI/terminfo friction; no GUI) | One container per editor instance | Must install into each project image | Mounts editor config/sockets; fast |
| **ilmek** (host editor + LSP shims) | Any LSP editor (zero plugins for generic LSP clients; thin companions for VS Code & Zed `format-lsp`) | Yes — route each LSP to its own container in one window | Baked once in `universal` container; never pollutes project images | Host editor, git, SSH, clipboard stay on host; sub-second |
| **Dev Containers** (remote IDE server) | Narrow; outside VS Code implementations vary | Compose can start multiple services, but attaches to one `service` per window | Extensions often re-download tools into the writable layer on rebuild | Headless IDE server in container; heavier, slower startup |

## Platforms

Containers are always Linux (`amd64` or `arm64`).

| Host | Architectures | Status |
|---|---|---|
| Linux | `amd64`, `arm64` | Supported, tested |
| Windows | `amd64`, `arm64` | Experimental (built and unit-tested; needs real-machine smoke testing) |
| macOS | `amd64`, `arm64` | Experimental (built and unit-tested; needs real-machine smoke testing) |

Editors running **inside WSL** are Linux hosts — use the Linux binary with your
engine's WSL integration. See [Install](docs/install.md) for platform details
and building from source (note: plain `go install` is unsupported because it
omits the embedded agents).

## Documentation

All user-facing guides are also embedded in the binary via `ilmek help <topic>`
(run `ilmek help` for the full list).

### Getting started

- [Quick Start](docs/quickstart.md) — step-by-step from install to a working LSP (`ilmek help quickstart`).
- [Install](docs/install.md) — release binaries, Windows/macOS notes, Docker/compose, shell completions, and building from source (`ilmek help install`).
- [Editor setup](docs/editors.md) — Helix, Zed, VS Code, Neovim, Emacs, and Kate configs (`ilmek help editors`).
- [Documentation index](docs/index.md) — mental model and offline topic map (`ilmek help index`).

### Guides & reference

- [Configuration](docs/configuration.md) — `config.toml`, `definitions.toml`, `.ilmek.toml`, upgrading defaults (`--diff`/`--to`), and validation (`ilmek help configuration`).
- [Templates](templates/README.md) — universal `Containerfile`, project templates, language presets, and `ilmek init` (`ilmek help templates`).
- [Multi-container setups](docs/multi-container.md) — routing multiple containers, Compose profiles, and subprojects (`ilmek help multi-container`).
- [Formatting](docs/formatting.md) — containerized formatters through `ilmek format-lsp` (`ilmek help formatting`).
- [Projects](docs/projects.md) — project root discovery, multi-project editors, and `ilmek status --json` (`ilmek help projects`).
- [Troubleshooting & debugging](docs/debugging.md) — `ilmek doctor`, common fixes, and `ILMEK_DEBUG=1` (`ilmek help debugging`).

### Architecture, internals & scope

- [Paths and messages](docs/paths.md) — bidirectional `file://` URI translation and `initialize` rewriting (`ilmek help paths`).
- [The agent and the cache](docs/agent.md) — embedded in-container agent and out-of-project file cache (`ilmek help agent`).
- [Clean shutdown](docs/shutdown.md) — process lifecycle, escalation, and teardown guarantees (`ilmek help shutdown`).
- [Limits](docs/limits.md) — scope boundaries and what ilmek intentionally does not do (`ilmek help limits`).
- [Security](SECURITY.md) — threat model, what ilmek defends against, and container hardening recommendations.

### Contributing & design notes

- [Developing ilmek itself](docs/development.md) — the dev container, `make` targets, and versioning.
- [Testing](docs/testing.md) — unit, fuzz, and live container tests.
- [Design note: format-lsp & project discovery](docs/design-formatter-lsp.md) — historical design record (implemented).
- [Design note: Windows and macOS](docs/design-cross-platform.md) — historical design record (implemented).

Version 0.x: anything may change from one version to the next.

## License

Licensed under the [GNU General Public License v3.0 or later](LICENSE)
(`GPL-3.0-or-later`).
