# Install

For a fast end-to-end walkthrough after installing, see
[Quick Start](quickstart.md). This page covers prebuilt binaries, platform
notes, building from source, Docker/Compose configuration, and shell
completions.

## Prebuilt binary

Download the binary for your host from the
[Releases](https://github.com/stranger74x/ilmek/releases) page (SHA-256
checksums are in `checksums.txt`). No Go toolchain is needed to install or run
ilmek.

**Linux (`ilmek-linux-amd64`, `ilmek-linux-arm64`)**

Place the static binary on your `PATH` (for example `~/.local/bin/ilmek`), make
it executable, and initialize:

```sh
chmod +x ~/.local/bin/ilmek
ilmek setup
```

**Windows (`ilmek-windows-amd64.exe`, `ilmek-windows-arm64.exe`) — experimental**

Rename the binary to `ilmek.exe` and place it on your `PATH` (on the same NTFS
volume as `%LOCALAPPDATA%` so `ilmek sync` can create hardlink shims instead of
copies), then run `ilmek setup`:

- Config files live in `%APPDATA%\ilmek`.
- Shims (`<lsp>.exe`) live in `%LOCALAPPDATA%\ilmek\shims` (non-roaming), and
  the out-of-project file cache lives in `%TEMP%\ilmek-cache`.
- Release binaries are currently unsigned, so Windows SmartScreen or Defender
  may prompt on first run.
- If your editor runs **inside WSL**, use the Linux binary instead.

**macOS (`ilmek-darwin-arm64`, `ilmek-darwin-amd64`) — experimental**

Place the binary on your `PATH` as `ilmek`, make it executable, and run
`ilmek setup`. Config and shims live in `~/.config/ilmek` (or
`$XDG_CONFIG_HOME/ilmek` if `XDG_CONFIG_HOME` is set; same as Linux).
Because release binaries are not Apple-notarized, macOS Gatekeeper may
quarantine a browser download; clear it with
`xattr -d com.apple.quarantine /path/to/ilmek`.

## Building the binary

ilmek embeds compressed static Linux builds of its in-container agent
(`cmd/ilmek-agent`, for `amd64` and `arm64`), so building a full binary is a
two-stage build enabled by `-tags release`.

With the dev container (recommended; see [Developing ilmek itself](development.md)):

```sh
make dev-up
make install
```

(`make build` builds the embedded agents and `./ilmek`; `make install` also
copies it to `~/.local/bin/ilmek` and stamps the version, see
[Which version is this?](development.md#which-version-is-this).)

With a Go of your own (1.24 or newer) and `gzip`, from a local checkout:

```sh
mkdir -p internal/agent/embedded
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false \
    -ldflags="-s -w -buildid=" -o "/tmp/ilmek-agent-$arch" ./cmd/ilmek-agent
  gzip -n -9 -c "/tmp/ilmek-agent-$arch" > "internal/agent/embedded/ilmek-agent-linux-$arch.gz"
  rm -f "/tmp/ilmek-agent-$arch"
done
CGO_ENABLED=0 go build -tags release -trimpath -ldflags="-s -w" -o ~/.local/bin/ilmek .
```

Plain `go install github.com/stranger74x/ilmek@latest` or `go build` without
`-tags release` is **unsupported**: `go install` cannot run the agent build
stage, so the resulting binary has no embedded agents, warns on stderr, refuses
`format-lsp`, and falls back to slower `cp` for out-of-project fetches.

`~/.local/bin` needs to be on PATH (no wrappers - the one binary just
lives there).

The embedded agent binaries are always built **static** (`CGO_ENABLED=0`, no
libc dependency) so they run inside any Linux container image, including
distroless images. Building the host binary with `CGO_ENABLED=0` keeps it
self-contained as well.

## The engine, and the compose tool

`setup` writes its files for podman. For docker, run `ilmek setup --engine
docker`: it writes `oci_engine = "docker"`, updates the default
`CONTAINER_ENGINE` in the project template's `Makefile` and `justfile` to
`docker`, and on Linux writes a docker flavour of `universal-compose.yaml`
(podman has `keep-id`, docker does not, so the Linux docker file runs the
container as your own user and group id instead; macOS and Windows always use a
VM-friendly compose flavour). `setup` is a one-time bootstrap and never
overwrites existing files; once `~/.config/ilmek` is initialized, plain
`ilmek setup` is a no-op, while `ilmek setup --diff` and `--to` default to the
engine recorded in `config.toml` unless `--engine` is passed.

`up` and `down` run `<engine> compose`. To use another compose tool — for
example `podman-compose` (whose `x-podman` setting the Podman flavour of the
compose file uses) — set `ILMEK_COMPOSE_BIN=podman-compose` (a command with
arguments is split at spaces).

`up` and `down` pass these environment variables to the compose file:

| Variable | Value |
|---|---|
| `ILMEK_CONTAINER_NAME` | Deterministic container name for this project |
| `ILMEK_PROJECT_ROOT` | Project directory on the host |
| `ILMEK_PROJECT_NAME` | Basename of the project directory |
| `ILMEK_UNIVERSAL_IMAGE` | Locally built universal image tag |
| `ILMEK_UID`, `ILMEK_GID` | Host user and group ID (Unix only; for engines without `keep-id`) |

## Shell completions

`ilmek completion <shell>` prints completion scripts for `bash`, `zsh`, `fish`,
and `powershell` (including dynamic completion for `-t <template>`, `<lang>`
presets, and `ilmek help <topic>`):

```sh
# bash
ilmek completion bash > ~/.local/share/bash-completion/completions/ilmek

# zsh (ensure ~/.zfunc is in fpath before compinit)
mkdir -p ~/.zfunc && ilmek completion zsh > ~/.zfunc/_ilmek

# fish
ilmek completion fish > ~/.config/fish/completions/ilmek.fish
```

```powershell
# PowerShell (Windows PowerShell 5.1 or PowerShell 7+ — add to your $PROFILE)
ilmek completion powershell | Out-String | Invoke-Expression
```
