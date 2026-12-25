# Multi-container setups

One of ilmek's main strengths is routing different language servers and
formatters to different containers inside the same editor window — for example,
a Go backend container, a Node/TypeScript container, and the `universal`
container for YAML, TOML, and Bash all running side by side without polluting a
single mega-image.

## Routing multiple containers in `.ilmek.toml`

Add one block per container in your project's `.ilmek.toml`. Each LSP binary
name must appear in at most one block; anything not listed falls back to
`~/.config/ilmek/definitions.toml` (typically `universal`).

```toml
# Primary Go container
[{name}-dev]
mount = "/workspaces/{name}"
lsps = ["gopls", "golangci-lint-langserver"]

[{name}-dev.format]
"*.go" = ["goimports"]

# Secondary Node/TypeScript container (e.g. a frontend or editor extension)
[{name}-web-dev]
mount = "/workspaces/{name}"
lsps = ["typescript-language-server"]

[{name}-web-dev.format]
"*.ts" = ["prettier", "--stdin-filepath", "{path}"]
```

Each container can use a different `mount` path if needed — ilmek translates
`file://` URIs independently per route (see [Configuration](configuration.md)).
You also only need to start the containers you are actually working in; a
stopped secondary container does not block LSPs in running containers.

## Two ways to organize Compose and task runners

How you organize `Containerfile`, `compose.yaml`, and `Makefile` (or
`justfile`) depends on whether your containers are **coupled services** of one
application or **independent subprojects** living in the same repository.

### 1. Coupled services: one root `compose.yaml` with profiles

Use a single root `compose.yaml` when containers belong to the same app — for
example, they share a Compose network, volumes, or `depends_on` relationships
(such as `api`, `worker`, and `db`).

Give optional or secondary dev services a Compose `profiles:` entry so starting
the default stack never builds or starts heavy extra toolchains unnecessarily:

```yaml
services:
  dev:
    image: ${DEV_IMAGE}
    container_name: ${DEV_CONTAINER}
    working_dir: ${DEV_DIR}
    volumes:
      - .:${DEV_DIR}:z

  web:
    profiles: ["web"]
    image: ${WEB_IMAGE}
    container_name: ${WEB_CONTAINER}
    working_dir: ${DEV_DIR}
    volumes:
      - .:${DEV_DIR}:z
```

Avoid numbering targets (`dev-shell2`, `NUMBER=2`) or creating combinatorial
targets for every subset of services. Name each service by its role:
`compose up -d dev` starts one service, and `compose --profile web up -d` adds
the `web` group.

### 2. Independent subprojects: per-directory `compose.yaml` and `Makefile`

Use separate, self-contained subdirectories when a repository holds distinct
components with different toolchains, build commands, and update cadences — for
example, a Go backend at the repo root and a TypeScript frontend in `web/`, or
a monorepo with three or more independent tools:

```text
my-repo/
  .ilmek.toml              # routes LSPs for all containers (optional single entry point)
  dev/Containerfile
  compose.yaml
  Makefile
  web/
    dev/Containerfile
    compose.yaml
    Makefile               # same targets: dev-up, dev-down, dev-shell, build, test
```

Why this works well:

- **Reuses `ilmek init` directly:** because each subdirectory uses the exact
  same layout as a standalone project, you can `cd web && ilmek init ts` and
  reuse your existing templates without adding any template complexity.
- **No target-name bloat:** each subproject keeps standard `dev-up`, `dev-down`,
  `dev-shell`, `build`, and `test` targets instead of prefixing every target in
  the root `Makefile`.
- **Fast rebuilds & clean isolation:** bumping a Go pin never rebuilds the Node
  image, contributors working on only one part never build the other, and
  splitting a subproject into its own repository later requires almost no work.

Run subproject targets from inside the directory or via `make -C`:

```sh
make -C web dev-up
make -C web test
```

If you still want short root-level commands without duplicating target bodies,
a two-line pattern forwarder in the root `Makefile` delegates everything:

```makefile
web-%:
	$(MAKE) -C web $*
```

#### Handling `.ilmek.toml`, mounts, and container names in a subdirectory

When you run `ilmek init` inside a subdirectory (`cd web && ilmek init ts`),
there are three template defaults to adjust before running `make -C web dev-up`:

1. **Remove the `./.git` mount line in `web/compose.yaml`:** the default
   template mounts `./.git:${DEV_DIR}/.git:ro,z`, which fails (or creates an
   empty `web/.git` directory) because `.git` lives at the repository root, not
   in `web/`. (If you mount the repo root below, point it at `../.git` instead.)
2. **Qualify the container and image names in `web/Makefile` / `web/justfile`:**
   by default `NAME` is the directory basename (`web`), which produces
   `web-dev` and `localhost/web-dev:local` and would collide with any other
   repository that also has a `web/` folder. Set a repo-qualified name such as
   `DEV_CONTAINER := my-repo-web-dev` and `DEV_IMAGE := localhost/my-repo-web-dev:local`.
3. **Pick how `.ilmek.toml` is organized** — remember that ilmek finds the
   project root by walking up to the **nearest** `.ilmek.toml` or `.git`, and
   **does not merge** nested `.ilmek.toml` files (see
   [Projects](projects.md#how-the-project-is-found)):

   - **One editor window at the repo root:** copy the subdirectory's route
     block into the root `.ilmek.toml` (using the container name from step 2,
     such as `{name}-web-dev`, and `mount = "/workspaces/{name}"`), delete
     `web/.ilmek.toml`, and update `web/compose.yaml` + `web/Makefile` so the
     container mounts the repo root (`..:${DEV_DIR}:z` with
     `DEV_DIR := /workspaces/my-repo`) and adjusts or removes the `./.ilmek.toml`
     and overlay mount lines to match the repo-root layout. Opening your editor
     at the repo root now routes every language to its matching container in
     one window.
   - **Separate editor windows per subproject:** keep `web/.ilmek.toml` in
     place (matching the container name from step 2) and open your editor
     inside `web/`. Each subdirectory acts as its own ilmek project.

## SELinux note: use `:z`, not `:Z`

On SELinux hosts (Fedora, RHEL, etc.), never use the private relabel flag `:Z`
when multiple containers mount the same repository at the same time — starting
the second container relabels the directory exclusively for itself and locks
the first container out with permission errors. Use the **shared** label `:z`
(and `:ro,z` for read-only overlays) on every container sharing the checkout,
or omit the label on hosts without SELinux. On Linux, `universal-compose.yaml`
and `universal-compose.git.yaml` use the Compose long-syntax equivalent
(`bind: { selinux: z }`), which is compatible with `:z` on project containers
and ignored on hosts without SELinux.

## Verifying a multi-container setup

After editing `.ilmek.toml` or adding a new container:

```sh
ilmek sync           # create shims for any newly added LSP names
ilmek status --all   # verify every LSP and formatter points at the expected container
ilmek doctor         # check that each running container actually has its routed binaries on PATH
```
