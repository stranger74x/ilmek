# Developing ilmek itself

`make help` lists all shortcuts. `make` always runs on the host while Go lives
inside this repository's own dev container, so every Go command (`make build`,
`make test`, `make fmt`, `make lint`, `make vuln`, `make fuzz`) runs in the
container automatically and writes results back through the bind mount.

## Quick commands

```sh
make dev-up        # build the dev image if needed, start the container
make test          # lint + go test -race (run before committing)
make install       # build embedded agents + ilmek, install to ~/.local/bin/ilmek
make test-live     # run host-side live tests against the running dev container
make dev-rebuild   # recreate image + container after changing a pin in dev/Containerfile
make dev-shell     # open a shell inside the dev container
```

`ilmek run <editor>` works against this repo using its own `.ilmek.toml`.
(This repo's `dev/Containerfile`, `compose*.yaml`, and `.ilmek.toml` are for
developing ilmek itself, not a general-purpose user template.)

## Dev container architecture

The image is built by `make dev-build` (which `dev-up` runs first), not by
compose: one build command for podman and docker, and compose providers differ
in when a `build:` section rebuilds. The build puts a fingerprint of
`dev/Containerfile` on the image as a label, and `dev-build` builds only when
the current fingerprint is not the one on the image; otherwise it says so in one
line, without asking the engine to go through every build step. A build that
runs shows nothing unless it fails. The tag moves to the new image and the old
one is left without a name, so `dev-build` removes it by the id it had before
the build (a prune would take other untagged images with it). One that a running
container still uses stays until the next `make dev-rebuild`, which removes the
container first. What the fingerprint does not see is the base image: its tag
(`golang:1.27.5-trixie`) is rebuilt upstream now and then; to pick that up,
`podman build --pull=newer --no-cache -f dev/Containerfile dev` by hand, once
in a while.

`compose.yaml` is the part common to podman and docker. `make dev-up` adds the
file of the engine, `compose.podman.yaml` (`keep-id`) or `compose.docker.yaml`
(`user:`), and hands compose the variables it uses
(`DEV_IMAGE`, `DEV_CONTAINER`, `DEV_DIR`, `DEV_UID`, `DEV_GID`) from the top of
the Makefile, so each is written once. Run `compose` by hand without them and it
stops with a message.
Changing a compose file needs the container recreated (`make dev-down`, then
`make dev-up`); `podman restart` does not apply it. `make dev-shell` opens a
shell in the container.

## Choosing Podman vs. Docker

The Makefile uses Podman by default. To use Docker, set `CONTAINER_ENGINE` in your environment, the way you set any other
variable (`export CONTAINER_ENGINE=docker`, or `set -Ux CONTAINER_ENGINE docker`
in fish), or give it to one command (`make test CONTAINER_ENGINE=docker`). It is
a variable of your shell and not a file of the project, so there is nothing to
remember per checkout, and nothing the dev container could change from inside.
It only chooses the engine for the dev container: what ilmek uses for your
projects is `oci_engine` in its own `config.toml`. `make help` shows which
engine is set (along with `COMPOSE_CMD` and `COMPOSE_OVERRIDE` for custom
compose tools or VM engines). For Docker (and other non-Podman engines),
`make dev-up` uses `compose.docker.yaml` on top of `compose.yaml`: docker has no
`keep-id`, so that file runs the container as your own user id
(`dev/Containerfile` pre-creates `/cache` with mode `1777` so the cache volume
is writable immediately). Ilmek's own dev container `compose.docker.yaml` is checked with `docker compose config` but never
run on a docker engine; fix what your docker disagrees with.

## Why it is shaped this way

A few design details worth knowing if you maintain or modify the dev container:

- **Every tool is pinned in `dev/Containerfile`, by version.** The Go tools
  are installed with `go install <tool>@<version>`. That builds each one from
  its own `go.mod`, so a bump of one can never move the dependencies of another
  (gopls once failed to compile here, with `undefined: packagepath.IsStdPackage`,
  when it shared one `go.mod` with another tool from the same `golang.org/x/tools`
  repository), and Go checks what it downloads against the public checksum
  database. Nothing floats, and a bump is one line in a diff. To change a tool,
  edit its version in the Containerfile and run `make dev-rebuild`.
- **The build context is `dev/`, which holds only the Containerfile.** A build
  sends its whole context directory to the engine. This build copies nothing from
  the repository, so the context is as small as it can be, and not the whole
  checkout with its `.git`. A test fails if anything else is added to `dev/`.
- **govulncheck** is one of the pinned tools. `make vuln` runs it on the source.
  It is not part of `make test`: it needs the network and reads a database that
  changes every day, so the same commit could pass today and fail tomorrow, and a
  gate before a commit has to give the same answer twice. It does not also scan a
  built binary: one built from this tree with this Go says the same thing. A
  binary scan is for release files, which can differ (another architecture,
  another Go), so it belongs to the release step.
- **golangci-lint is copied from its official multi-arch release image**
  (`FROM docker.io/golangci/golangci-lint:... AS golangci-lint`), not
  `go install`ed: lighter (no source tree plus every analyzer's own
  dependencies pulled in just to compile one binary), and multi-arch is handled
  natively by the container engine. It's also version-sensitive in
  its own particular way: it reads the standard library the way the container's
  Go compiled it, and can only read what it is new enough to know. When the Go in
  the container outruns it, it stops with a wall of `could not import` errors
  ending in `export data version N is greater than maximum supported version M`.
  Which Go it was built with does not tell you: v2.13.2 and v2.15.0 both say
  "built with go1.27.0", and against the same compiler one failed and the other
  worked. `make lint` recognizes the error and says so in words. The fix is to
  bump `GOLANGCI_LINT_VERSION` in `dev/Containerfile`, then run
  `make dev-rebuild`.
- **The tools are baked into the image**, in `/usr/local/bin`, owned by root.
  The download, the source and the build caches of each step are removed in the
  same `RUN` that made them (a later layer cannot delete what an earlier one
  holds), so none of it stays in the image. A pin that changes (a bump, a
  `git pull`, a newer Go) reaches the tools with `make dev-rebuild`; `make dev-up`
  builds too, but an already running container keeps its old image until it is
  recreated.
- **`userns_mode: "keep-id"`** (in `compose.podman.yaml`) is correct here specifically because
  the golang image runs as root by default; keep-id switches the
  container's own process to run as your host UID instead - not just a
  UID *mapping* change, it changes which identity the process itself
  runs as (overriding the image's default unless `--user` overrides it
  back). One side effect: that UID has no `/etc/passwd` entry inside
  the container, so `HOME` can't resolve normally - pinned to `/tmp/developer-home`
  in the Containerfile rather than left to whatever a shell falls back to (which turned out
  to be the project bind mount itself, landing a stray `.bash_history`
  inside it).
- **The compose files, `dev/Containerfile`, the
  `Makefile`, `.ilmek.toml`, and the whole `.git`** are mounted
  read-only, layered on top of the
  read-write project mount - a compromised or just-buggy process
  inside the container shouldn't be able to modify the very files that
  decide how it gets configured and started next time, or plant a git
  hook or setting that would run on your host. The Containerfile is on that list
  because it holds the pin of every tool: it cannot be edited from inside, so
  neither can the tools or their versions. Because of the read-only
  `.git`, **git is used on the host only**: that is how this project is
  meant to be worked on, so nothing in the container needs to commit.

## Which version is this?

`ilmek version` says which build you run. `make version` puts it next to
the checkout you are in, and `make install` ends with the same two lines, so a
forgotten install shows at once:

```text
this checkout:  v0.7.7-dev-12-g1a2b3c4
installed:      v0.7.6  (/home/you/.local/bin/ilmek)
                ^ not the version of this checkout
```

The version comes from git tags. `v0.7.7` means exactly the commit that carries
that tag. `v0.7.7-dev-12-g1a2b3c4` means 12 commits after the tag `v0.7.7-dev`,
at commit `1a2b3c4`; a `-dirty` at the end means files changed and not
committed yet. (The host works the version out and hands it to the dev
container, so a build is stamped right even if git inside the container
refuses the checkout.)

There are two kinds of tag, both made with `git tag -a` (annotated: they carry
a date and a message):

- `vX.Y.Z` marks a state we trust: the tests pass and it has been used daily
  for a while. It is the place to go back to if a big change goes wrong.
- `vX.Y.Z-dev` marks where the work towards the next such state begins. Every
  build after it says `vX.Y.Z-dev-N-g...`: "in the middle of the work towards
  X.Y.Z". When that work is finished and trusted, it gets the plain `vX.Y.Z`.

Version 0.x: anything may change from one version to the next. Tags live in the
repository, not in patches, so they are made there
(`git tag -a v0.7.7 -m "..." <commit>`), and a tag is only on a remote after
`git push --tags`.
