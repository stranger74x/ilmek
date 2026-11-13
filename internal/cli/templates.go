package cli

// rootConfig is the config.toml that init writes for engine ("podman" or "docker").
func rootConfig(engine string) string {
	return "# lsp-adapter root config - ~/.config/lsp-adapter/config.toml\n\noci_engine = \"" + engine + "\"\n"
}

const defaultDefinitions = `# lsp-adapter universal LSP routing table.
# ~/.config/lsp-adapter/definitions.toml
#
# BLOCK FORM - the normal way to list the universal environment's LSPs:
# state the container+mount rule once, then flatly list every binary name
# that follows it. The section name IS the container (so [universal]
# means "this project's auto-named universal container" - see
# 'lsp-adapter up' - exactly like the "universal" keyword everywhere
# else; any other section name is a literal container, e.g. one managed
# by a project's own compose.yaml).
#
# "{name}" in mount is replaced with the project directory's own
# basename at resolution time, so every project gets a distinctly-named
# mount (/workspaces/backend, /workspaces/frontend, ...) inside the SAME
# shared universal container definition, instead of every project
# flattening to the same generic path. Purely a robustness nicety - drop
# it for a flat "/workspaces" if you'd rather - but it costs nothing and
# gives editors that canonicalize file:// URIs one less way to get
# confused between projects.

[universal]
mount = "/workspaces/{name}"
lsps = [
  "yaml-language-server",
  "bash-language-server",
  "taplo",
  "vscode-json-language-server",
]

# QUICK FORM - for a one-off entry that doesn't belong in the block
# above (e.g. it points at a different, literal container name managed
# by a project's own compose.yaml):
#
#   clangd = "my-project-dev:/src"
#
# EXPANDED FORM - one binary, spelled out - the escape hatch for a
# single entry that needs something the other two forms can't express
# without inventing new punctuation:
#
#   [rust-analyzer]
#   container = "universal"
#   mount = "/workspaces/{name}"
#
# All three forms can be freely mixed in one file. A project's own
# .lsp-adapter.toml (at its root) can define the same binary name, in
# any form, to override an entry for that project only.
`

// universalCompose is the universal-compose.yaml that init writes for engine
// ("podman" or "docker"): the same head, then the engine's own flavour.
func universalCompose(engine string) string {
	if engine == "docker" {
		return universalComposeHead + universalComposeDocker
	}
	return universalComposeHead + universalComposePodman
}

const universalComposeHead = `# lsp-adapter universal environment.
# ~/.config/lsp-adapter/universal-compose.yaml
#
# lsp-adapter runs this with -p <computed-name>, and injects these env
# vars you can reference here:
#   LSP_ADAPTER_CONTAINER_NAME  - the deterministic per-project container name
#   LSP_ADAPTER_PROJECT_ROOT    - the host project root to bind-mount
#   LSP_ADAPTER_PROJECT_NAME    - the project root's own basename
#   LSP_ADAPTER_UID, _GID       - your user and group id
#
# LSP_ADAPTER_PROJECT_NAME must land at the same place definitions.toml's
# "{name}" placeholder resolves to (see that file's comments) - both sides
# are plain basename(project root), so they always agree without lsp-adapter
# having to reconcile them itself.
#
# The project is mounted read-write, so the tools you add here can write what
# they need (formatters, code generators, caches). Its .git is the exception:
# lsp-adapter adds universal-compose.git.yaml (next to this file) on top of
# this one when the project has a .git, and that file mounts it read-only. A
# project without a .git starts without it.
#
# init: true is worth keeping: with "sleep infinity" as PID 1, nothing
# reaps orphaned children, so anything an LSP forks and abandons (or a
# process left behind when its podman exec client was killed - see the
# README's section on clean shutdown) can pile up as zombies. A real
# init process as PID 1 reaps them.
#
# Ships as a plain, professional off-the-shelf image with no bespoke layer -
# swap the image for whatever bundles the LSPs listed in definitions.toml;
# lsp-adapter itself has no opinion on it beyond what's needed to make the
# mounts above line up.
`

const universalComposePodman = `#
# This is the podman flavour. userns_mode: keep-id runs the container as your
# own user id, so it reads your files as you. x-podman in_pod: false stops
# podman-compose from putting the container in a pod (keep-id does not work
# with that). Your user id has no entry in the image's /etc/passwd, so HOME is
# pinned to /tmp instead of being left unresolved.

x-podman:
  in_pod: false

services:
  universal:
    image: node:22-slim
    container_name: ${LSP_ADAPTER_CONTAINER_NAME}
    init: true
    userns_mode: "keep-id"
    environment:
      HOME: /tmp
    working_dir: /workspaces/${LSP_ADAPTER_PROJECT_NAME}
    volumes:
      - ${LSP_ADAPTER_PROJECT_ROOT}:/workspaces/${LSP_ADAPTER_PROJECT_NAME}
    command: ["sleep", "infinity"]
`

const universalComposeDocker = `#
# This is the docker flavour. docker has no keep-id, so the container is run
# as your own user and group id instead (lsp-adapter injects them as
# LSP_ADAPTER_UID and LSP_ADAPTER_GID). Your user id has no entry in the
# image's /etc/passwd, so HOME is pinned to /tmp instead of being left
# unresolved.

services:
  universal:
    image: node:22-slim
    container_name: ${LSP_ADAPTER_CONTAINER_NAME}
    init: true
    user: "${LSP_ADAPTER_UID}:${LSP_ADAPTER_GID}"
    environment:
      HOME: /tmp
    working_dir: /workspaces/${LSP_ADAPTER_PROJECT_NAME}
    volumes:
      - ${LSP_ADAPTER_PROJECT_ROOT}:/workspaces/${LSP_ADAPTER_PROJECT_NAME}
    command: ["sleep", "infinity"]
`

// universalComposeGit is universal-compose.git.yaml, the same for every engine.
const universalComposeGit = `# lsp-adapter: the read-only .git of the universal container.
# ~/.config/lsp-adapter/universal-compose.git.yaml
#
# lsp-adapter adds this file on top of universal-compose.yaml (a second -f),
# only when the project has a .git. A project without one starts without it:
# a mount of a path that does not exist would make the container fail to
# start, or have the engine create an empty .git inside your project.
#
# It mounts .git read-only, for two reasons: whatever goes wrong in the
# container, your history is safe and you can roll back; and a writable
# .git/config or .git/hooks is a way for code in the container to get a command
# run on your HOST the next time you use git there. Work with git on the host.
#
# It uses the same variables as universal-compose.yaml. If you change the
# project's mount path there, change it here too.

services:
  universal:
    volumes:
      - ${LSP_ADAPTER_PROJECT_ROOT}/.git:/workspaces/${LSP_ADAPTER_PROJECT_NAME}/.git:ro
`

// plantedProjectFile is what `lsp-adapter up` writes as .lsp-adapter.toml in a
// directory with neither that file nor a .git above it. Its first line is the
// marker `down` looks for, and `down` removes the file only while it is
// exactly this text.
const plantedProjectFile = plantedProjectFileMarker + `
# so that this directory is found as the project. "lsp-adapter down" removes
# this file again if you have not changed it. If you want routes of your own
# for this project, add them below (see the README); then it stays.
`

const plantedProjectFileMarker = `# Created by "lsp-adapter up"`
