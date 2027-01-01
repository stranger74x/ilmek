# Security

ilmek runs your language servers and formatters in containers, so that
the packages they pull in never run on your host. This file says what it
protects, what it does not, and what we recommend you do yourself.

The goal is practical, not absolute: general-purpose attacks (a poisoned
dependency looking for SSH keys or your home directory) should find nothing to
steal. A determined attacker with a container escape is out of scope.

## What we defend against

A tool or dependency **inside a container turns hostile**: a compromised
package, a language server that was updated with something nasty. From
ilmek's side, **everything the container says is untrusted**: the paths,
the file contents, the protocol messages.

## What ilmek does about it

- **The container only sees your project.** The template `setup` writes mounts
  the project and nothing else: no home directory, no SSH keys or agent, no
  engine socket. Git and SSH stay on the host.
- **`.git` is read-only in the container.** A hostile container can then
  neither damage your history (you can always roll back) nor plant a hook or a
  setting such as `core.fsmonitor` in `.git/config` that would run a command on
  your host the next time you use git there. It is one extra line, added by
  `up` only when the project has a `.git` (`universal-compose.git.yaml`). To
  check it works, run `touch .git/x` inside the container: it must fail with
  "Read-only file system".
- **Files fetched from the container cannot reach outside the cache.** The
  engine is never given a host path to write to, exactly one regular file is
  accepted, paths are checked so `..` cannot climb out, sizes are limited, and
  the cache directory is private to you (mode `0700` + owner check on Unix;
  per-user `%LOCALAPPDATA%\Temp` ACLs on Windows). See [Paths and messages](docs/paths.md) (the part about the container
  being untrusted).
- **The in-container helper is not trusted either.** The helper (`cmd/ilmek-agent`)
  is embedded in the host binary and streamed into the container on demand, but
  once inside the container it can be replaced by container software, so the
  shim bounds every wait and checks every answer. See
  [The agent and the cache](docs/agent.md).
- **A project's `.ilmek.toml` is checked.** A repository you did not
  write may contain one. Program names in it become files in your shims
  directory, so a name with a `/`, or the name `ilmek` itself, is
  refused.
- **Your home directory is never made a project by accident.** A `.git` in
  it is not a project marker (a stray `git init` or a dotfiles repository would
  otherwise make your whole home the project), and `ilmek up` refuses to
  use your home directory or `/` when nothing marks it, because `up` would mount
  it into a container. A `.ilmek.toml` you write there yourself is
  respected.
- **Sandboxed editors can talk to `ilmek broker` instead of the engine socket.**
  When an editor runs inside a sandbox (such as a hardened Flatpak or a
  container) without `flatpak-spawn` or `podman.sock`/`docker.sock`, the host
  can run `ilmek broker` on a private Unix domain socket (mode `0700` dir and
  `0600` socket on Unix; per-user `%LOCALAPPDATA%` ACLs on Windows). The broker
  exposes only four structured RPCs with hardcoded safe engine flags (`Exec`
  with `-i` and optional `-w` only, never `--privileged`, `--user`, `-v`, or
  `-e`; `FetchFile` streaming one bounded regular file or symlink target over
  the socket without writing to host paths; `InjectAgent` streaming only the
  broker's own embedded `ilmek-agent` binary into `/tmp`; and read-only
  `Inspect`). The broker never reads project `.ilmek.toml` files and never
  needs host/editor paths: URI rewriting and `matcache` writes stay inside the
  sandbox.

## What it does not protect against

Please read this part. It is the honest limit of the design.

- **The project is writable from the container.** That is on purpose: tools you
  add to the universal container (formatters, code generators) must be able to
  write. But a hostile container can therefore change any file in the project,
  and some of those files are run later, by you or your editor, **on the
  host**, or can make your editor or shell run something: build scripts, a
  `Makefile`, `.envrc`, editor settings (`.helix/`, `.vscode/`, `.zed/`),
  compose files, and `.ilmek.toml` itself. Because `.git` is read-only,
  the container cannot hide its changes from `git status` and `git diff` on
  the host. If something looked wrong during a session, **read them before you
  build or run anything.**
- **A `.ilmek.toml` from a repository you did not write decides where things
  run.** It names the container each program runs in and, for formatting, the
  commands to run there. So it can run commands in any container your engine
  can reach, if it guesses the container's name (it needs no list of names, it
  can just try). It cannot run anything on the host, and what a language server
  runs is fixed by the name your editor starts. Open the file before you use
  ilmek in a project you do not know: it is short, and easy to check. Look for
  container names that are not the project's own, and for commands that are not
  formatters.
- **It can read all of the project**, including secrets that sit in files
  there (a `.env`, a token in a config). Keep secrets out of project
  directories.
- **The project template shares a named cache volume across projects.** For
  fast rebuilds and package reuse, the default `compose.yaml` template mounts a
  shared `ilmek-dev-cache` volume at `/cache`. A compromised process in one
  container could poison cached artifacts read by another project sharing that
  volume. For untrusted repositories, remove `name: ilmek-dev-cache` from
  `compose.yaml` so Compose creates an isolated per-project cache volume.
- **The network is whatever your container has.** By default a container can
  reach the internet, so a hostile dependency could send your source out. If a
  tool does not need the network, you can turn it off in your compose file
  (`network_mode: none`). We have not tried this with every language server.
- **A container is not a virtual machine.** Container escapes exist. Use
  rootless podman, and keep the engine and your images up to date.
- **The language server can still answer the editor with bad edits or
  completions.** That is how any language server works. Look at what you
  accept.
- **The binary itself runs as you, on the host.** Build it yourself from source
  you have read, or from a release you trust.
- **Any process that can reach `broker.sock` can talk to any running container.**
  `ilmek broker` does not enforce a per-container allowlist or `argv` filter: a
  sandboxed process with access to `broker.sock` can `Exec` arbitrary `argv`,
  `InjectAgent`, or `FetchFile` against any running container reachable by the
  host engine if it knows or guesses the container name. It still cannot pass
  arbitrary engine flags, start/stop containers, or write to host paths.

## What we recommend for your own project container

This is a recommendation, not a rule. ilmek does not care how your
containers are made, and the universal container only takes the `.git` line
above. For a project's own container (its `compose.yaml`):

1. **Work on the host.** The container is a tool, not the place you live in.
   Do git, editing and builds on the host where you can, so nothing from the
   container needs your keys.
2. **Put nothing sensitive in.** No SSH keys or agent, no home directory, no
   engine socket (a container that can talk to the engine can do anything the
   engine can).
3. **Mount the files that decide how the container starts as read-only, on top
   of the project mount**: the compose file, the Containerfile and any scripts that
   start the container, `.ilmek.toml`, `.envrc`, the editor settings directories
   you use, and the whole `.git` (not just `.git/hooks`: a writable
   `.git/config` can point `core.hooksPath` somewhere else). Only list files
   that exist: a mount of a missing path fails to start, or the engine creates
   it empty in your project. This repository's own `compose.yaml` and
   [templates/default/project/](templates/README.md) show the pattern: they
   protect their compose files, Containerfile, `Makefile`, `justfile`, `.ilmek.toml`, and
   the whole `.git`.
4. **Read the `.ilmek.toml` of a repository you did not write** before
   you run `ilmek sync` or open it in the editor. It decides which
   program runs in which container.
