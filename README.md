# ilmek

A single static Go binary. Your editor stays on the host; LSP servers run
in containers. Not devcontainers, not SSH-based remote dev — it bridges
containerized language servers to your host editor transparently via
`podman exec`, without ever leaving the host and without requiring any
editor-specific plugin or support.

## How it works

One binary behaves as three different things depending on the name it's
invoked under (BusyBox-style argv[0] dispatch):

- Invoked as **`ilmek`**: the management commands (`init`, `sync`,
  `up`, `down`, `status`, `run`, `clean`, `version`, `format-lsp`).
- Invoked under **any other name** (e.g. `clangd`, `gopls`,
  `yaml-language-server`): **shim mode** — resolves routing for that name,
  starts the real language server inside the target container via
  `podman exec`, and bridges its LSP messages to the editor, translating
  paths both ways (see [Paths and messages](docs/paths.md)).
- Invoked as **`ilmek-agent-<hash>`**: the in-container file agent
  (see [the agent](docs/agent.md)). You never run this
  yourself; a shim copies the binary into the container under that name
  and starts it.

You tell ilmek which language server lives in which container, in a small
file (`definitions.toml` for everything, `.ilmek.toml` for one project). The
shims directory then holds one link per server, named like the server, and
the editor starts that link instead of the real server. Nothing else in the
editor changes.

```toml
[universal]
mount = "/workspaces/{name}"
lsps = [
  "yaml-language-server",
  "taplo",
]
```

## Install

```sh
make dev-up           # once: the dev container, with Go in it
make install          # builds there, copies the binary to ~/.local/bin
ilmek init            # sets up the config dir + shims for everything in definitions.toml
```

Without the dev container, with a Go of your own (1.24 or newer):
`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/ilmek .`
`~/.local/bin` needs to be on your PATH. Docker instead of podman, the
compose tool, and why the binary must be static: [Install](docs/install.md).

## Day to day

```sh
cd ~/projects/backend
ilmek up                     # start the universal container for this project (manual)
ilmek run editor             # start the editor with the shims first on its PATH
# ... work ...
ilmek down                   # stop the universal container for this project (manual)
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

## Documentation

- [Install](docs/install.md): docker, the compose tool, a static binary.
- [Configuration](docs/configuration.md): the files, the three forms, what is checked.
- [Projects](docs/projects.md): how the project is found, editors with several projects.
- [Formatting](docs/formatting.md): formatting through a language server (`format-lsp`).
- [Paths and messages](docs/paths.md): how host and container paths are translated.
- [The agent and the cache](docs/agent.md): fetching files from outside the project.
- [Clean shutdown](docs/shutdown.md): what happens to processes when an editor goes away.
- [Debugging](docs/debugging.md): `ILMEK_DEBUG`, to see the messages.
- [Developing ilmek itself](docs/development.md): the dev container, `make`, versions.
- [Testing](docs/testing.md): unit, fuzz and live tests.
- [Limits](docs/limits.md): what is not done, and why.
- [SECURITY.md](SECURITY.md): what ilmek protects and what it does not.
- [Design note](docs/design-formatter-lsp.md): how the formatter support was designed.

Version 0.x: anything may change from one version to the next.
