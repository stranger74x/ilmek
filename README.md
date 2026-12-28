# ilmek

*ilmek* (Turkish for a stitch or a loop) is a single static Go binary (~6 MB,
including the embedded Linux in-container agents for amd64 and arm64).
Your editor stays on the host; LSP servers and formatters run in containers.
Not devcontainers, not SSH-based remote dev — it stitches containerized
language servers to your host editor transparently via `podman exec` (or
`docker exec`), without ever leaving the host and with no plugin required for
editors with a built-in generic LSP client (minimal optional host companions
cover VS Code and Zed `format-lsp`). Works with any LSP-capable editor (Helix,
Neovim, Emacs, Zed, VS Code, Kate, etc.) on Linux, with experimental Windows
and macOS host support (containers are always Linux, `amd64` or `arm64`).

## Philosophy (and when not to use ilmek)

ilmek is built for a **lean host editor + CLI workflow**:

- **Good fit:** you want a fast, uncluttered editor on the host talking plain
  LSP (plus optional `format-lsp`) to lightweight containers built from plain
  `Containerfile` and `compose.yaml` files. Builds, tests, git, debugging, and
  automation stay in your shell where you already know the commands and have
  full scripting power—no proprietary wrapper, no headless IDE server inside the
  container, and sub-second startup.
- **Not the right tool if:** you rely on editor-specific GUI extensions running
  inside the container (VS Code sidebar panels, GUI test explorers, integrated
  debug UIs, or remote extension hosts). Because ilmek speaks only standard LSP
  with no in-container extension host, it deliberately does not provide those
  features; Dev Containers / VS Code Remote is the better fit for that workflow.

### Where ilmek sits (simplest to heaviest)

| Approach | Editor support | Multi-container LSPs | General LSPs (YAML, TOML, Bash) | Host isolation & startup |
|---|---|---|---|---|
| **Editor inside container** (bind-mounted TUI) | Static TUI only (ABI/plugin/terminfo friction; no GUI) | One container per editor instance | Must install into each project image | Mounts editor config/sockets; fast |
| **ilmek** (host editor + LSP shims) | Any LSP editor (zero plugins for generic LSP clients; thin companions for VS Code & Zed `format-lsp`) | Yes — route each LSP to its own container in one window | Baked once in `universal` container; never pollutes project images | Host editor, git, SSH, clipboard stay on host; sub-second |
| **Dev Containers** (remote IDE server) | Narrow; outside VS Code implementations vary and have quirks | Compose can start multiple services, but attaches to one `service` per window | Extensions often re-download tools into the writable layer on rebuild | Headless IDE server in container; heavier, slower startup |

Even if you don't want to hand-craft container setups, `ilmek setup` and
`ilmek init <lang...>` give you sensible defaults out of the box—while keeping
plain files underneath if you ever want full control.

## How it works

One binary behaves as two different things on the host depending on the name
it's invoked under (BusyBox-style argv[0] dispatch), and carries the small
in-container agent embedded inside it:

- Invoked as **`ilmek`**: the management commands (`setup`, `init`, `sync`,
  `up`, `down`, `status`, `doctor`, `run`, `clean`, `version`, `format-lsp`,
  `completion`, `help`).
- Invoked under **any other name** (e.g. `clangd`, `gopls`,
  `yaml-language-server`): **shim mode** — resolves routing for that name,
  starts the real language server inside the target container via
  `podman exec` / `docker exec`, and bridges its LSP messages to the editor,
  translating paths both ways (see [Paths and messages](docs/paths.md)).
- **Embedded in-container agent** (`ilmek-agent-<hash>`): a small static Linux
  helper (`cmd/ilmek-agent`, built for `amd64` and `arm64`) embedded inside
  `ilmek` (see [the agent](docs/agent.md)). You never run or install it
  yourself; a shim or `format-lsp` streams the matching architecture into the
  container on demand.

You tell ilmek which language server lives in which container, in a small
file (`~/.config/ilmek/definitions.toml` for everything, `.ilmek.toml` for one
project). The shims directory then holds one link per server, named like the
server, and the editor starts that link instead of the real server. Nothing
else in the editor changes.

Universal tools (`~/.config/ilmek/definitions.toml`):

```toml
[universal]
mount = "/workspaces/{name}"
lsps = [
  "yaml-language-server",
  "taplo",
]
```

Project-specific container (`<project-root>/.ilmek.toml`):

```toml
[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls", "golangci-lint-langserver"]
```

## Install

Download the release binary for your host from the
[Releases](https://github.com/stranger74x/ilmek/releases) page, place it on
your `PATH` (for example `~/.local/bin/ilmek` on Linux/macOS, or `ilmek.exe`
on Windows), make it executable on Unix, and initialize the config directory:

```sh
chmod +x ~/.local/bin/ilmek
ilmek setup           # sets up config, templates, universal Containerfile + shims
```

### Platforms

Containers are always Linux (`amd64` or `arm64`).

| Host | Architectures | Status |
|---|---|---|
| Linux | `amd64`, `arm64` | Supported, tested |
| Windows | `amd64`, `arm64` | Experimental (built and unit-tested; needs real-machine smoke testing) |
| macOS | `amd64`, `arm64` | Experimental (built and unit-tested; needs real-machine smoke testing) |

Editors running **inside WSL** are Linux hosts: use the Linux binary with your
engine's WSL integration. See [Install](docs/install.md) for Windows/macOS
paths, SmartScreen/Gatekeeper notes, and building from source.

Building from source uses the dev container (`make dev-up && make install`;
see [Developing ilmek itself](docs/development.md) and [Install](docs/install.md)),
which compiles and embeds the Linux in-container agents first. Plain `go install`
or `go build` without `-tags release` is unsupported (it omits the embedded
agents; see [Install](docs/install.md)). Docker instead of podman and the compose
tool are covered in [Install](docs/install.md).

## Day to day

Universal container (for YAML, Bash, JSON, TOML, etc. — auto-built from
`~/.config/ilmek/universal/Containerfile` on `ilmek up`):

```sh
cd ~/projects/backend
ilmek up                     # build universal image if needed, start container
ilmek run editor             # start the editor with the shims first on its PATH
# ... work ...
ilmek down                   # stop the universal container for this project
```

Project-specific dev container (from `~/.config/ilmek/templates/`):

```sh
cd ~/projects/myapp
ilmek init go                # scaffold compose, Containerfile, Makefile/justfile, .ilmek.toml + sync shims
make dev-up                  # or: just dev-up
ilmek doctor                 # verify engine, compose, shims, and in-container LSP binaries
ilmek run editor
```

Upgrading defaults or templates selectively (`setup` is bootstrap-only once
initialized and never overwrites or resurrects deleted files):

```sh
ilmek setup --diff [core|templates]  # unified diff against the binary's defaults
ilmek setup --tool "nvim -d" core    # merge differing files interactively (or set ILMEK_DIFF_TOOL)
ilmek setup --to /tmp/ilmek-v2       # export fresh defaults to a dir (for dir-diff / layout migration)
ilmek init --diff go                 # diff this project against your ~/.config/ilmek/templates/
```

`run` execs straight into the editor process (not fork/wait) - no
ilmek process is left behind, nothing to leak. Only the editor's own
PATH gets `~/.config/ilmek/shims` prepended; your host PATH is never
touched. The `--` before the command is optional (`run helix .` and
`run -- helix .` are the same). `run` is a convenience and nothing more:
an editor that is started another way works the same, as long as it
launches the shim (see [Editors that manage more than one project](docs/projects.md#editors-that-manage-more-than-one-project)).
It does not tell the shims which project to use: each language server
learns that from the editor itself.

### Editor setup

- **Editors that launch LSPs directly from `PATH`** (Helix, Emacs `eglot`,
  Neovim `vim.lsp.config` / `nvim-lspconfig` without an auto-installer, Zed
  with system binaries) work out of the box with `ilmek run <editor>`.
- **Editors without a built-in generic LSP client** (such as VS Code) use the
  minimal `ilmek-vscode` companion (or another generic stdio LSP client pointed
  at the shims). Full language extensions that bundle their own LSP or hardcode
  build/test/DAP buttons are unsupported and may fail on OS/container
  mismatches.

See [Editor setup](docs/editors.md) (`ilmek help editors`) for reference
configs (Helix, Zed, VS Code, Neovim, Emacs, Kate) and
[Multi-container setups](docs/multi-container.md) (`ilmek help multi-container`)
for organizing repos with multiple dev containers.

## Documentation

All user-facing guides are also embedded inside the binary via `ilmek help <topic>`
(start with `ilmek help index`, or run `ilmek help` for the full topic list):

- [Documentation index](docs/index.md): quick start, mental model, editor integration, and offline topic map (`ilmek help index`).
- [Install](docs/install.md): docker, the compose tool, shell completions, a static binary.
- [Editor setup](docs/editors.md): generic LSP + terminal workflow, extension caveats, Helix, Zed, VS Code, Neovim, Emacs, and Kate (`ilmek help editors`).
- [Multi-container setups](docs/multi-container.md): routing multiple containers, Compose profiles, and per-directory subprojects (`ilmek help multi-container`).
- [Templates](templates/README.md): built-in universal Containerfile, project templates, and language presets (`ilmek init`).
- [Configuration](docs/configuration.md): the files, the three forms, what is checked.
- [Projects](docs/projects.md): how the project is found, editors with several projects.
- [Formatting](docs/formatting.md): formatting through a language server (`format-lsp`).
- [Paths and messages](docs/paths.md): how host and container paths are translated.
- [The agent and the cache](docs/agent.md): fetching files from outside the project.
- [Clean shutdown](docs/shutdown.md): what happens to processes when an editor goes away.
- [Debugging](docs/debugging.md): `ilmek doctor` and `ILMEK_DEBUG`, to inspect live sessions.
- [Developing ilmek itself](docs/development.md): the dev container, `make`, versions.
- [Testing](docs/testing.md): unit, fuzz and live tests.
- [Limits](docs/limits.md): what is not done, and why.
- [SECURITY.md](SECURITY.md): what ilmek protects and what it does not.
- [Design note](docs/design-formatter-lsp.md): how the formatter support was designed.
- [Design note: Windows and macOS](docs/design-cross-platform.md): the plan for hosts other than Linux.

Version 0.x: anything may change from one version to the next.

## License

Licensed under the [GNU General Public License v3.0 or later](LICENSE)
(`GPL-3.0-or-later`).
