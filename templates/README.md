# Templates

These files are embedded into the `ilmek` binary and extracted into
`~/.config/ilmek/` on `ilmek setup` (never overwriting files you have already
edited). Edit the copies in `~/.config/ilmek/` to customize your defaults or
add your own templates.

## Layout

- **`universal/Containerfile`** — extracted to `~/.config/ilmek/universal/Containerfile`.
  Installs the LSPs listed in the default `definitions.toml`
  (`yaml-language-server`, `bash-language-server` + `shellcheck`,
  `vscode-json-language-server`, `taplo`, `docker-language-server`). `ilmek up`
  builds `localhost/ilmek-universal:local` automatically whenever this file
  changes.
- **`templates/<name>/`** — each folder under `~/.config/ilmek/templates/` is a
  self-contained project template (`default/` is shipped by `ilmek setup`):
  - **`template.toml`** (optional) — template metadata:
    - `description`: shown by `ilmek init --list`
    - `next`: post-init hint printed after `ilmek init`
  - **`project/`** — files copied into your project directory by `ilmek init`.
    In `default/project/`:
    - `compose.yaml`, `compose.podman.yaml`, `compose.docker.yaml` (mounts a
      shared `ilmek-dev-cache` volume at `/cache` for faster rebuilds; remove
      `name: ilmek-dev-cache` in `compose.yaml` to isolate caches for untrusted
      repositories)
    - `Makefile` and `justfile` (both mounted read-only in `compose.yaml`; if
      you remove one from your project or template, remove its mount line in
      `compose.yaml` too; `ilmek setup --engine docker` sets their default
      `CONTAINER_ENGINE` to `docker`)
    - `.ilmek.toml` (using `{name}` for container and mount)
    - `dev/Containerfile` (Debian base with `{{PACKAGES}}` and
      `{{SNIPPET:containerfile}}` placeholders)
  - **`langs/<lang>/`** — additive language presets scoped to this template.
    `default/langs/` ships 10 baselines (`go`, `python`, `rust`, `ts`, `cpp`,
    `zig`, `lua`, `java`, `ruby`, `csharp`). Each folder can hold:
    - `lang.toml` — string-array keys (`lsps`, `packages`, or any custom list
      key your template uses)
    - `<name>.snippet` — one or more named text blocks (for example
      `Containerfile.snippet`, `volumes.snippet`, `justfile.snippet`)

## Usage

```sh
ilmek setup                       # one-time: extract config, templates, and shims
ilmek init --list                 # show available templates and languages (pass -t <name> for one template)
cd ~/projects/myapp
ilmek init go python              # scaffold from templates/default/ + sync shims
ilmek init -t work go             # scaffold from templates/work/ (--template)
make dev-up                       # or: just dev-up
ilmek run hx .                    # start your editor
```

## How placeholders work

Every file under `templates/<name>/project/` is rendered with simple,
purely-additive placeholder substitution (no control flow). Selected language
names are deduplicated and **sorted alphabetically** before rendering so
`ilmek init go python` and `ilmek init python go` produce byte-for-byte
identical files (maximizing Containerfile layer cache hits across projects and
keeping `ilmek init --diff` order-independent):

- **`{{LSPS}}`** — filled from `lsps = [...]` in each selected `lang.toml`
  (formatted as TOML array entries for `.ilmek.toml`).
- **`{{<KEY>}}`** (uppercase, e.g. `{{PACKAGES}}`) — filled from any other
  string-array key in `lang.toml` (deduplicated, sorted, space-joined, with a
  leading space prepended when non-empty so `git{{PACKAGES}}` needs no trailing
  space when empty).
- **`{{SNIPPET:<name>}}`** (case-insensitive, e.g. `{{SNIPPET:containerfile}}`)
  — filled from `<name>.snippet` files in the selected `langs/<lang>/` folders,
  joined with a blank line. When placed on its own line, leading indentation is
  preserved across multiline snippets (so YAML/TOML/Makefiles stay valid), and
  the line is omitted cleanly if no selected language provides that snippet.

### Append directives (optional line 1)

By default, `ilmek init` is **all-or-nothing**: if any non-append file already
exists in the target directory, `ilmek init` refuses without modifying anything
(preventing half-initialized setups or resurrecting deleted files).

To allow a template file (such as `.gitignore` or `.git/info/exclude`) to
append to an existing file instead of colliding, put one of these directives on
**line 1** of the template file (the directive line is stripped during
rendering):

- **`{{APPEND}}`** — if the target file is missing, create it; if it exists,
  append the rendered block (ensuring a leading newline if needed, and skipping
  if the trimmed block is already present). If the rendered content is empty
  (for example, no selected language defines that snippet), nothing is written.
- **`{{APPEND_IF_EXISTS}}`** — like `{{APPEND}}`, except if the target file
  does not exist (or an ancestor such as `.git` in a worktree is not a
  directory), skip it instead of creating it.

If a selected `lang.toml` key or `.snippet` file is not referenced by any
placeholder in `project/`, `ilmek init` prints a warning so typos are caught
immediately.

## Customizing & adding templates

- **Add a language preset** to the default template: create
  `~/.config/ilmek/templates/default/langs/<lang>/` with a `lang.toml` and any
  `<name>.snippet` files, then run `ilmek init <lang>`.
- **Add another template** (for example a prebuilt CI-image setup with no
  `Containerfile`, or a Fedora/Alpine base): create
  `~/.config/ilmek/templates/<name>/` with a `project/` folder (and optional
  `template.toml` and `langs/`), then run `ilmek init -t <name> [LANG...]`.

## Updating templates selectively (`--diff` / `--tool` / `--to`)

`ilmek setup` is strictly a one-time bootstrap: once `~/.config/ilmek/` is
initialized, re-running `ilmek setup` is a no-op and never overwrites or
resurrects files you deleted. `ilmek init` is likewise all-or-nothing: if any
non-append target file already exists, it refuses without modifying anything.

To review updated binary defaults, merge changes interactively, or export a
fresh copy for directory-level comparison / layout migration:

```sh
ilmek setup --diff                       # unified diff vs binary defaults (core + templates)
ilmek setup --diff core                  # diff only core runtime files (config, definitions, universal-compose)
ilmek setup --tool "nvim -d" core        # merge differing core files interactively
ilmek setup --to /tmp/ilmek-v2           # export all fresh binary defaults to a new directory
ilmek setup --to /tmp/v2-tmpls templates # export all built-in templates for `diff -ru`
ilmek setup --to ~/.config/ilmek/templates/default-v2 templates/default
                                         # stage the new default template side-by-side (`ilmek init -t default-v2`)
ilmek init --diff go python              # diff project vs templates/default/
ilmek init -t work --diff go             # diff project vs templates/work/
ilmek init --tool vimdiff go python      # merge selectively into this project
ilmek init --to /tmp/ref go python       # export rendered template to a new/empty directory
```

`ilmek doctor` checks `config_version` in `~/.config/ilmek/config.toml`: while
your version matches, use `ilmek setup --diff` / `--tool` to pick up in-place
updates to existing defaults; when a release bumps `config_version` for a
layout or schema change, `ilmek doctor` warns you to export fresh defaults with
`ilmek setup --to <dir>` and run a directory diff to migrate.
