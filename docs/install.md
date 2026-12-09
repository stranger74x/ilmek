# Install

The short version is in the [README](../README.md). This page has the rest.

## Prebuilt binary

Download the static Linux binary for your architecture (`ilmek-linux-amd64` or
`ilmek-linux-arm64`) from the
[Releases](https://github.com/stranger74x/ilmek/releases) page (SHA-256
checksums are in `checksums.txt`), place it on your `PATH` (for example
`~/.local/bin/ilmek`), and make it executable:

```sh
chmod +x ~/.local/bin/ilmek
ilmek init
```

No Go toolchain is needed to install or run ilmek.

## Building the binary

With a Go of your own (1.24 or newer):

```sh
CGO_ENABLED=0 go install -trimpath -ldflags="-s -w" github.com/stranger74x/ilmek@latest
```

or from a local checkout:
`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/ilmek .`
With the dev container (see [Developing ilmek itself](development.md)): `make install`
(which also stamps the version, see [Which version is this?](development.md#which-version-is-this)).

(`-trimpath` and `-s -w` only make the file smaller and independent of the
build directory; the same commit built the same way gives the same binary,
which matters because the agent copy inside a container is named after the
binary's content.)

`~/.local/bin` needs to be on PATH (no wrappers - the one binary just
lives there).

The binary has to be **static** (no libc dependency): the very same file is
copied into containers to run as the agent (see [the agent](agent.md)), and
an image may have a different libc or none at all. That is what
`CGO_ENABLED=0` in the command above is for. Built with cgo enabled, the
binary can come out dynamically linked (the standard library's
`archive/tar` and `os/user` use cgo when it is on); the agent then cannot
start in such a container, and files are fetched with `podman cp` instead -
slower, with one line about it in the editor's log. `ldd
~/.local/bin/ilmek` should say "not a dynamic executable".

## The engine, and the compose tool

`init` writes its files for podman. For docker, run `ilmek init --engine
docker`: it writes `oci_engine = "docker"` and a docker flavour of
`universal-compose.yaml` (podman has `keep-id`, docker does not, so the docker
file runs the container as your own user and group id instead). `init` never
overwrites a file you have; once `config.toml` exists, plain `init` follows the
engine written in it.

`up` and `down` run `<engine> compose`. To use another compose tool, for example
`podman-compose` (whose `x-podman` setting the podman flavour of the compose
file uses), set `ILMEK_COMPOSE_BIN=podman-compose`; a command with
arguments is split at spaces. They give the compose file these variables to use:
`ILMEK_CONTAINER_NAME` (the container's name for this project),
`ILMEK_PROJECT_ROOT` (the project's directory on the host),
`ILMEK_PROJECT_NAME` (its last part), and `ILMEK_UID` and
`ILMEK_GID` (your user and group id, for engines without `keep-id`).
