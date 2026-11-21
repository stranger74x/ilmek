# Developing ilmek itself

`make help` lists the shortcuts. `make` always runs on the host. Go lives
only in the dev container, because the Go on a host can be another version, so
the Go commands (`make build`, `make test` before a commit, `make fmt` which
fixes what `make test` reports as not formatted, `make lint`, `make vuln`,
`make fuzz`) run there for you through the container engine:
you never type `podman exec`, and what they write (the binary, formatted code)
lands in your checkout through the bind mount. The container must be running
(`make dev-up`); `make` says so when it is not. `make install` builds the
binary that way and copies it to `~/.local/bin`, all in one command, and
`make test-live` runs on the host against the container. Nothing is typed
inside the container; `make dev-shell` opens a shell there if you want to look
around.

This repo's own dev environment lives here too: `tools/Containerfile` (the
image, with the pins in `tools/*/go.mod` next to it), `compose.yaml` (how it
runs) and `.ilmek.toml` (which tools the editor reaches in it) - the
equivalent of a `.devcontainer/` for this specific repo, not a
general-purpose template (ilmek itself does not depend on any of it).

```sh
make dev-up        # build the image (cached), start the container
ilmek run editor
make dev-rebuild   # after a pin changed (yours, or a git pull / git am): new image, new container
```

The image is built by `make dev-build` (which `dev-up` runs first), not by
compose: one build command for podman and docker, and compose providers differ
in when a `build:` section rebuilds. The build puts a fingerprint of `tools/`
on the image as a label, and `dev-build` builds only when the current
fingerprint is not the one on the image; otherwise it says so in one line,
without asking the engine to go through every build step. A build that runs
shows nothing unless it fails. Nothing is pruned: a build of several stages
leaves an image per stage, and a rebuilt tag leaves the old image without a
name, so `dev-build` builds each stage of the Containerfile with a tag of its
own, builds the final image from their cache, and removes the stage tags by
name and the old image by its id. An old image that a running container still
uses stays until the next `make dev-rebuild` (which removes the container
first). Untagged images from builds made before this are not touched: `podman
images --filter dangling=true`, then `podman rmi <id>` for the ones that are
yours. What the fingerprint does not see is the base image: its tag
(`golang:1.27.4-trixie`) is rebuilt upstream now and then; to pick that up,
`podman build --pull=newer --no-cache` by hand, once in a while.

Changing `compose.yaml` needs the container recreated (`make dev-down`, then
`make dev-up`); `podman restart` does not apply it. `make dev-shell` opens a
shell in the container, for example to edit a pin with `go get -tool`.

**Which engine.** The Makefile uses podman unless you say otherwise. To use
docker, say it once for your copy of the repo:

```sh
make set-engine ENGINE=docker
```

This writes `Makefile.local` with one word in it (it is in `.gitignore`, so it
stays yours and is never committed), and every later `make` command uses
docker without you typing it. `make` reads that file as plain text, and only
`podman` or `docker` are accepted: the project is writable from the dev
container and the file is not in git, so anything else in it would be a way
to run a command on your host without git showing it. (Reading it this way
needs GNU make 4.2 or newer.) `make help` shows which engine is set. For docker, `make dev-up`
starts the dev container from `compose.docker.yaml` instead of
`compose.yaml`: docker has no `keep-id`, so that file runs the container as
your own user id and first hands the cache volumes to it. It is not tested
(written without a docker engine at hand); fix what your docker disagrees
with. Typing `ENGINE=...` on the command line still wins over the file.

A few things worth knowing if you're trying to understand *why* it's
shaped this way, not just trying to use it:

- **gopls lives in its own module** (`tools/gopls/go.mod`), separate
  from `tools/go.mod`'s other tools. gopls ships inside
  `golang.org/x/tools` with its own internal version coupling to that
  module; pinning it alongside another x/tools-family tool (goimports)
  in one shared go.mod let Go's minimum-version-selection resolve an
  internal x/tools version gopls's own source didn't actually build
  against - a real compile failure this hit once (`undefined:
  packagepath.IsStdPackage`, inside gopls's own analysis package).
- **govulncheck lives in its own module too** (`tools/govulncheck/go.mod`),
  for the same reason: one tool per module, so a bump of one can never move
  another's dependencies. Its own install page says `go install ...@latest`;
  here it is pinned like the others (`go get -tool`), so the version and the
  checksum of everything it is built from are in git. `make vuln` runs it on
  the source and on the built program. It is not part of `make test`: it
  needs the network and reads a database that changes every day, so the same
  commit could pass today and fail tomorrow, and a gate before a commit has
  to give the same answer twice.
- **golangci-lint is fetched as a release tarball**, not `go install`ed
  - lighter (no source tree plus every analyzer's own dependencies
  pulled into GOMODCACHE just to compile one binary), and it's
  golangci-lint's own documented preferred install method. It's also
  version-sensitive in its own particular way: it reads the standard library
  the way the container's Go compiled it, and can only read what it is new
  enough to know. When the Go in the container outruns it, it stops with a
  wall of `could not import` errors ending in `export data version N is greater
  than maximum supported version M`. Which Go it was built with does not tell
  you: v2.13.2 and v2.15.0 both say "built with go1.27.0", and against the same
  compiler one failed and the other worked. `make lint` recognizes the error
  and says so in words. The fix
  is to bump its pin: the version and the two checksums, copied from the
  release's `golangci-lint-<version>-checksums.txt`, in `tools/Containerfile`,
  then `make dev-rebuild`.
- **The tools are baked into the image.** `tools/Containerfile` builds each
  one in a stage of its own (`go install tool` for the three modules, the
  tarball for golangci-lint) and copies only the programs into the final
  image, so no source, download or build cache is left in it. They are in
  `/usr/local/bin`, owned by root: a process in the container cannot
  replace them. A pin that changes (a bump, a `git pull`, a newer Go) reaches
  the tools with `make dev-rebuild`; `make dev-up` builds too, but an
  already running container keeps its old image until it is recreated.
- **`userns_mode: "keep-id"`** is correct here specifically because
  the golang image runs as root by default; keep-id switches the
  container's own process to run as your host UID instead - not just a
  UID *mapping* change, it changes which identity the process itself
  runs as (overriding the image's default unless `--user` overrides it
  back). One side effect: that UID has no `/etc/passwd` entry inside
  the container, so `HOME` can't resolve normally - pinned to `/tmp`
  in the Containerfile rather than left to whatever a shell falls back to (which turned out
  to be the project bind mount itself, landing a stray `.bash_history`
  inside it).
- **`compose.yaml`, `tools/Containerfile`, the
  `Makefile`, `.ilmek.toml`, and the whole `.git`** are mounted
  read-only, layered on top of the
  read-write project mount - a compromised or just-buggy process
  inside the container shouldn't be able to modify the very files that
  decide how it gets configured and started next time, or plant a git
  hook or setting that would run on your host. Because of the read-only
  `.git`, **git is used on the host only**: that is how this project is
  meant to be worked on, so nothing in the container needs to commit.
  `tools/go.mod`, `tools/gopls/go.mod` and `tools/govulncheck/go.mod` are
  deliberately *not* locked down - those are meant to be edited from inside, via `go get -tool`.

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
