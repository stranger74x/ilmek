# Templates

These files are embedded into the `ilmek` binary and extracted into
`~/.config/ilmek/` on `ilmek setup` (never overwriting files you have already
edited). Edit the copies in `~/.config/ilmek/` to customize your defaults or
add your own templates.

## Layout

- **`universal/Containerfile`** — extracted to `~/.config/ilmek/universal/Containerfile`.
  Installs the LSPs listed in the default `definitions.toml`
  (`yaml-language-server`, `bash-language-server` + `shellcheck`,
  `vscode-json-language-server`, `taplo`). `ilmek up` builds
  `localhost/ilmek-universal:local` automatically whenever this file changes.
- **`templates/<name>/`** — each folder under `~/.config/ilmek/templates/` is a
  self-contained project template (`default/` is shipped by `ilmek setup`):
  - **`template.toml`** (optional) — template metadata:
    - `description`: shown by `ilmek init --list`
    - `next`: post-init hint printed after `ilmek init`
  - **`project/`** — files copied into your project directory by `ilmek init`.
    In `default/project/`:
    - `compose.yaml`, `compose.podman.yaml`, `compose.docker.yaml`
    - `Makefile` and `justfile` (both mounted read-only in `compose.yaml`; if
      you remove one from your project or template, remove its mount line in
      `compose.yaml` too)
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
ilmek init --list                 # show available templates and languages
cd ~/projects/myapp
ilmek init go python              # scaffold from templates/default/ + sync shims
ilmek init -t work go             # scaffold from templates/work/ (--template)
make dev-up                       # or: just dev-up
ilmek run hx .                    # start your editor
```

## How placeholders work

Every file under `templates/<name>/project/` is rendered with simple,
purely-additive placeholder substitution (no control flow):

- **`{{LSPS}}`** — filled from `lsps = [...]` in each selected `lang.toml`
  (formatted as TOML array entries for `.ilmek.toml`).
- **`{{<KEY>}}`** (uppercase, e.g. `{{PACKAGES}}`) — filled from any other
  string-array key in `lang.toml` (deduplicated, sorted, space-joined).
- **`{{SNIPPET:<name>}}`** (case-insensitive, e.g. `{{SNIPPET:containerfile}}`)
  — filled from `<name>.snippet` files in the selected `langs/<lang>/` folders,
  joined with a blank line. When placed on its own line, leading indentation is
  preserved across multiline snippets (so YAML/TOML/Makefiles stay valid), and
  the line is omitted cleanly if no selected language provides that snippet.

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

## Updating templates selectively (`--diff` / `--tool`)

`ilmek setup` and `ilmek init` never overwrite existing files. To see what
changed in newer binary defaults—or to compare a project against your current
`~/.config/ilmek/templates/`—use `--diff` (or `--tool <cmd>` / `ILMEK_DIFF_TOOL`
to merge interactively):

```sh
ilmek setup --diff                       # unified diff vs binary defaults
ilmek setup --tool "nvim -d"             # merge differing files interactively
ilmek init --diff go python              # diff project vs templates/default/
ilmek init -t work --diff go             # diff project vs templates/work/
ilmek init --tool vimdiff go python      # merge selectively into this project
```

`ilmek doctor` also checks `config_version` in `~/.config/ilmek/config.toml`
and lets you know when a newer `ilmek` version ships updated defaults to review
with `ilmek setup --diff`.
