package cli

import (
	"fmt"
	"runtime"

	"github.com/stranger74x/ilmek/internal/config"
)

// rootConfig is the config.toml that setup writes for engine ("podman" or "docker").
func rootConfig(engine string) string {
	return fmt.Sprintf("# ilmek root config - ~/.config/ilmek/config.toml\n\nconfig_version = \"%d\"\noci_engine = %q\n", config.CurrentConfigVersion, engine)
}

const defaultDefinitions = `# ilmek universal LSP routing table.
# ~/.config/ilmek/definitions.toml
#
# BLOCK FORM - the normal way to list the universal environment's LSPs:
# state the container+mount rule once, then flatly list every binary name
# that follows it. The section name IS the container (so [universal]
# means "this project's auto-named universal container" - see
# 'ilmek up' - exactly like the "universal" keyword everywhere
# else; any other section name is a literal container, e.g. one managed
# by a project's own compose.yaml).
#
# "{name}" in mount or a container name (e.g. [{name}-dev]) is replaced
# with the project directory's own basename at resolution time, so every
# project gets a distinctly-named mount (/workspaces/backend,
# /workspaces/frontend, ...) or container (backend-dev, frontend-dev, ...)
# from the same template. For container names, the resolved value must
# still be a valid OCI container name (no slugging). Purely optional - a
# flat "/workspaces" or literal container name works too.

[universal]
mount = "/workspaces/{name}"
lsps = [
  "yaml-language-server",
  "bash-language-server",
  "taplo",
  "vscode-json-language-server",
  "docker-language-server",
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
# .ilmek.toml (at its root) can define the same binary name, in
# any form, to override an entry for that project only.
`

// universalCompose is the universal-compose.yaml that setup writes for engine
// ("podman" or "docker") on the current host OS.
func universalCompose(engine string) string {
	return universalComposeForOS(engine, runtime.GOOS)
}

func universalComposeForOS(engine, goos string) string {
	if goos != "linux" {
		return universalComposeHead + universalComposeVM
	}
	if engine == "docker" {
		return universalComposeHead + universalComposeDocker
	}
	return universalComposeHead + universalComposePodman
}

const universalComposeHead = `# ilmek universal environment.
# ~/.config/ilmek/universal-compose.yaml
#
# ilmek runs this with -p <computed-name>, and injects these env
# vars you can reference here:
#   ILMEK_CONTAINER_NAME  - the deterministic per-project container name
#   ILMEK_PROJECT_ROOT    - the host project root to bind-mount
#   ILMEK_PROJECT_NAME    - the project root's own basename
#   ILMEK_UNIVERSAL_IMAGE - the locally built universal image (localhost/ilmek-universal:local)
#   ILMEK_UID, _GID       - your user and group id
#
# ILMEK_PROJECT_NAME must land at the same place definitions.toml's
# "{name}" placeholder resolves to (see that file's comments) - both sides
# are plain basename(project root), so they always agree without ilmek
# having to reconcile them itself.
#
# The project is mounted read-write, so the tools you add here can write what
# they need (formatters, code generators, caches). Its .git is the exception:
# ilmek adds universal-compose.git.yaml (next to this file) on top of
# this one when the project has a .git, and that file mounts it read-only. A
# project without a .git starts without it.
#
# init: true is worth keeping: with "sleep infinity" as PID 1, nothing
# reaps orphaned children, so anything an LSP forks and abandons (or a
# process left behind when its podman exec client was killed - see
# docs/shutdown.md in the ilmek repository) can pile up as zombies. A real
# init process as PID 1 reaps them.
#
# Built automatically by 'ilmek up' from ~/.config/ilmek/universal/Containerfile
# whenever that file changes. To use your own prebuilt image instead, replace
# the image line below (and remove universal/Containerfile if you want).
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
    image: ${ILMEK_UNIVERSAL_IMAGE:-localhost/ilmek-universal:local}
    container_name: ${ILMEK_CONTAINER_NAME}
    init: true
    userns_mode: "keep-id"
    environment:
      HOME: /tmp
    working_dir: /workspaces/${ILMEK_PROJECT_NAME}
    volumes:
      - type: bind
        source: ${ILMEK_PROJECT_ROOT}
        target: /workspaces/${ILMEK_PROJECT_NAME}
        # Shared SELinux label (:z) so universal can share the checkout with
        # project containers on SELinux hosts (ignored on non-SELinux hosts).
        bind:
          selinux: z
    command: ["sleep", "infinity"]
`

const universalComposeDocker = `#
# This is the docker flavour. docker has no keep-id, so the container is run
# as your own user and group id instead (ilmek injects them as
# ILMEK_UID and ILMEK_GID). Your user id has no entry in the image's /etc/passwd,
# so HOME is pinned to /tmp instead of being left unresolved.

services:
  universal:
    image: ${ILMEK_UNIVERSAL_IMAGE:-localhost/ilmek-universal:local}
    container_name: ${ILMEK_CONTAINER_NAME}
    init: true
    user: "${ILMEK_UID}:${ILMEK_GID}"
    environment:
      HOME: /tmp
    working_dir: /workspaces/${ILMEK_PROJECT_NAME}
    volumes:
      - type: bind
        source: ${ILMEK_PROJECT_ROOT}
        target: /workspaces/${ILMEK_PROJECT_NAME}
        # Shared SELinux label (:z) so universal can share the checkout with
        # project containers on SELinux hosts (ignored on non-SELinux hosts).
        bind:
          selinux: z
    command: ["sleep", "infinity"]
`

const universalComposeVM = `#
# This is the Windows/macOS flavour (VM-backed engines such as Docker Desktop
# and podman machine). File ownership across the bind mount is handled by the
# engine's VM layer, so neither keep-id nor host UID/GID mapping is set here.
# Experimental: verify bind-mount permissions and .git read-only behavior on
# your engine setup.

services:
  universal:
    image: ${ILMEK_UNIVERSAL_IMAGE:-localhost/ilmek-universal:local}
    container_name: ${ILMEK_CONTAINER_NAME}
    init: true
    environment:
      HOME: /tmp
    working_dir: /workspaces/${ILMEK_PROJECT_NAME}
    volumes:
      - type: bind
        source: ${ILMEK_PROJECT_ROOT}
        target: /workspaces/${ILMEK_PROJECT_NAME}
    command: ["sleep", "infinity"]
`

// universalComposeGit is universal-compose.git.yaml for the current host OS.
func universalComposeGit() string {
	return universalComposeGitForOS(runtime.GOOS)
}

func universalComposeGitForOS(goos string) string {
	if goos == "linux" {
		return universalComposeGitHead + universalComposeGitLinux
	}
	return universalComposeGitHead + universalComposeGitVM
}

const universalComposeGitHead = `# ilmek: the read-only .git of the universal container.
# ~/.config/ilmek/universal-compose.git.yaml
#
# ilmek adds this file on top of universal-compose.yaml (a second -f),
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
      - type: bind
        source: ${ILMEK_PROJECT_ROOT}/.git
        target: /workspaces/${ILMEK_PROJECT_NAME}/.git
        read_only: true
`

const universalComposeGitLinux = `        bind:
          selinux: z
`

const universalComposeGitVM = ""

// plantedProjectFile is what `ilmek up` writes as .ilmek.toml in a
// directory with neither that file nor a .git above it. Its first line is the
// marker `down` looks for, and `down` removes the file only while it is
// exactly this text.
const plantedProjectFile = plantedProjectFileMarker + `
# so that this directory is found as the project. "ilmek down" removes
# this file again if you have not changed it. If you want routes of your own
# for this project, add them below (see docs/configuration.md in the ilmek repository); then it stays.
`

const plantedProjectFileMarker = `# Created by "ilmek up"`
