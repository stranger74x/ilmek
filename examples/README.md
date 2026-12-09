# Examples

Optional starting points for setting up containers to use with ilmek.
ilmek itself does not depend on any of these files — copy what is useful
and adapt it to your own workflow.

## `project-container/`

A ready-to-copy baseline for a **project-specific dev container** (the
alternative to the universal container when a project needs its own
toolchain, compiler, or pinned LSP versions).

What it includes:

- **`compose.yaml` + `compose.podman.yaml` / `compose.docker.yaml`**:
  mounts the project into `/workspaces/<dir-name>` and overlays the files
  that control how the container starts (`compose*.yaml`,
  `dev/Containerfile`, `Makefile`, `.ilmek.toml`, and `.git`) as
  **read-only** (see [SECURITY.md](../SECURITY.md)).
- **`Makefile`**: `make dev-build`, `make dev-up`, `make dev-down`,
  `make dev-rebuild`, `make dev-shell`. Uses `podman` by default
  (`CONTAINER_ENGINE=docker` switches to docker) and rebuilds the image
  only when `dev/Containerfile` changes.
- **`.ilmek.toml`**: uses `{name}` in both the container name
  (`[{name}-dev]`) and mount (`"/workspaces/{name}"`), matching the
  Makefile's `NAME := $(notdir $(CURDIR))` so you do not have to hardcode
  the project name.
- **`dev/Containerfile`**: minimal skeleton to fill in with your base
  image and language servers.

### Quick start

1. Copy the contents of `examples/project-container/` into your project
   root. (Your project directory name must be valid in an OCI container
   name: `[a-zA-Z0-9][a-zA-Z0-9_.-]*`; otherwise replace `{name}-dev` in
   `.ilmek.toml` and `DEV_CONTAINER` in `Makefile` with a literal name.)
2. Edit `dev/Containerfile` to install your toolchain and language
   servers.
3. Edit `.ilmek.toml` to list the language servers (and optional
   formatters) that live in the container.
4. Start the container and sync shims:

   ```sh
   make dev-up
   ilmek sync
   ilmek run hx .   # or your editor
   ```

Note: the `:Z` mount option in `compose.yaml` is for SELinux hosts
(Fedora, RHEL). Remove `:Z` if your host does not use SELinux, and remove
the `./.git` line if the project is not a git repository.
