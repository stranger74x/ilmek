# Developing ilmek itself

`make help` lists the shortcuts. `make` always runs on the host. Go lives
only in the dev container, because the Go on a host can be another version, so
the Go commands (`make build`, `make test` before a commit, `make fmt` which
fixes what `make lint` reports as not formatted, `make lint`, `make vuln`,
`make fuzz`) run there for you through the container engine:
you never type `podman exec`, and what they write (the binary, formatted code)
lands in your checkout through the bind mount. The container must be running
(`make dev-up`); `make` says so when it is not. `make install` builds the
binary that way and copies it to `~/.local/bin`, all in one command, and
`make test-live` runs on the host against the container. Nothing is typed
inside the container; `make dev-shell` opens a shell there if you want to look
around.

This repo's own dev environment lives here too: `dev/Containerfile` (the image,
and the pin of every tool in it), `compose.yaml` with the file of your engine
(how it runs) and `.ilmek.toml` (which tools the editor reaches in it) - the
equivalent of a `.devcontainer/` for this specific repo, not a
general-purpose template (ilmek itself does not depend on any of it).

```sh
make dev-up        # build the image (cached), start the container
ilmek run editor
make dev-rebuild   # after a pin changed (yours, or a git pull / git am): new image, new container
```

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
(`user:` and the volume-permissions step), and hands compose the names it uses
(`DEV_IMAGE`, `DEV_CONTAINER`, `DEV_DIR`) from the top of the Makefile, so each
is written once. Run `compose` by hand without them and it stops with a message.
Changing a compose file needs the container recreated (`make dev-down`, then
`make dev-up`); `podman restart` does not apply it. `make dev-shell` opens a
shell in the container.

**Which engine.** The Makefile uses podman unless you say otherwise. To use
docker, set `CONTAINER_ENGINE` in your environment, the way you set any other
variable (`export CONTAINER_ENGINE=docker`, or `set -Ux CONTAINER_ENGINE docker`
in fish), or give it to one command (`make test CONTAINER_ENGINE=docker`). It is
a variable of your shell and not a file of the project, so there is nothing to
remember per checkout, and nothing the dev container could change from inside.
It only chooses the engine for the dev container: what ilmek uses for your
projects is `oci_engine` in its own `config.toml`. `make help` shows which
engine is set. For docker, `make dev-up` uses `compose.docker.yaml` on top of
`compose.yaml`: docker has no `keep-id`, so that file runs the container as your
own user id and first hands the cache volumes to it. It is checked with
`docker compose config` but never run on a docker engine; fix what your docker
disagrees with.

A few things worth knowing if you're trying to understand *why* it's
shaped this way, not just trying to use it:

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
- **golangci-lint is fetched as a release tarball**, not `go install`ed: lighter
  (no source tree plus every analyzer's own dependencies pulled in just to
  compile one binary), and it's golangci-lint's own documented preferred install
  method. The tarball is checked against a sha256 pinned in the Containerfile
  (one per architecture) before it is unpacked. It's also version-sensitive in
  its own particular way: it reads the standard library the way the container's
  Go compiled it, and can only read what it is new enough to know. When the Go in
  the container outruns it, it stops with a wall of `could not import` errors
  ending in `export data version N is greater than maximum supported version M`.
  Which Go it was built with does not tell you: v2.13.2 and v2.15.0 both say
  "built with go1.27.0", and against the same compiler one failed and the other
  worked. `make lint` recognizes the error and says so in words. The fix is to
  bump its pin: the version and the two checksums, copied from the release's
  `golangci-lint-<version>-checksums.txt`, in `dev/Containerfile`, then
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
  the container, so `HOME` can't resolve normally - pinned to `/tmp`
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

```
this checkout:  v0.2.0-dev-37-g1a2b3c4
installed:      v0.1.0  (/home/you/.local/bin/ilmek)
                ^ not the version of this checkout
```

The version comes from git tags. `v0.2.0` means exactly the commit that carries
that tag. `v0.2.0-dev-37-g1a2b3c4` means 37 commits after the tag `v0.2.0-dev`,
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

The number is 0.x while the project is unpublished: anything may change from
one version to the next. Tags live in the repository, not in patches, so they
are made there (`git tag -a v0.1.0 -m "..." <commit>`), and a tag is only on
a remote after `git push --tags`.
