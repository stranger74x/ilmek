package cli

const defaultRootConfig = `# lsp-adapter root config - ~/.config/lsp-adapter/config.toml

oci_engine = "podman"
`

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
# mount (/workspace/backend, /workspace/frontend, ...) inside the SAME
# shared universal container definition, instead of every project
# flattening to the same generic path. Purely a robustness nicety - drop
# it for a flat "/workspace" if you'd rather - but it costs nothing and
# gives editors that canonicalize file:// URIs one less way to get
# confused between projects.

[universal]
mount = "/workspace/{name}"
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
#   mount = "/workspace/{name}"
#
# All three forms can be freely mixed in one file. A project's own
# .lsp-adapter.toml (at its root) can define the same binary name, in
# any form, to override an entry for that project only.
`

const defaultUniversalCompose = `# lsp-adapter universal environment.
# ~/.config/lsp-adapter/universal-compose.yaml
#
# lsp-adapter runs this with -p <computed-name>, and injects three env
# vars you can reference here:
#   LSP_ADAPTER_CONTAINER_NAME  - the deterministic per-project container name
#   LSP_ADAPTER_PROJECT_ROOT    - the host project root to bind-mount
#   LSP_ADAPTER_PROJECT_NAME    - the project root's own basename
#
# LSP_ADAPTER_PROJECT_NAME must land at the same place definitions.toml's
# "{name}" placeholder resolves to (see that file's comments) - both sides
# are plain basename(project root), so they always agree without lsp-adapter
# having to reconcile them itself.
#
# init: true matters here specifically because of how lsp-adapter shuts a
# wedged LSP session down (see shim's escalation logic): its last-resort
# fallback runs pkill *inside* this container. Without a real init
# process as PID 1 to reap them, any such forcefully-terminated processes
# (or anything an LSP itself forks and abandons) can pile up as zombies -
# "sleep infinity" alone does not reap children.
#
# Ships as a plain, professional off-the-shelf image with no bespoke layer -
# swap the image for whatever bundles the LSPs listed in definitions.toml,
# and pick whatever user-namespace/user setup fits that image; lsp-adapter
# itself has no opinion on it beyond what's needed to make the mounts
# above line up.

services:
  universal:
    image: node:22-slim
    container_name: ${LSP_ADAPTER_CONTAINER_NAME}
    init: true
    working_dir: /workspace/${LSP_ADAPTER_PROJECT_NAME}
    volumes:
      - ${LSP_ADAPTER_PROJECT_ROOT}:/workspace/${LSP_ADAPTER_PROJECT_NAME}
    command: ["sleep", "infinity"]
`
