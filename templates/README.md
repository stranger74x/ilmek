# Templates

These files are embedded into the `ilmek` binary and extracted into
`~/.config/ilmek/` on `ilmek setup` (never overwriting files you have already
edited). Edit the copies in `~/.config/ilmek/` to customize your defaults.

## Layout

- **`universal/Containerfile`** — extracted to `~/.config/ilmek/universal/Containerfile`.
  Installs the LSPs listed in the default `definitions.toml`
  (`yaml-language-server`, `bash-language-server` + `shellcheck`,
  `vscode-json-language-server`, `taplo`). `ilmek up` builds
  `localhost/ilmek-universal:local` automatically whenever this file changes.
- **`project/`** — extracted to `~/.config/ilmek/templates/project/`.
  Copied into your project directory by `ilmek init`:
  - `compose.yaml`, `compose.podman.yaml`, `compose.docker.yaml`
  - `Makefile` and `justfile` (both mounted read-only in `compose.yaml`; if you
    remove one from your project or template, remove its mount line in
    `compose.yaml` too)
  - `.ilmek.toml` (using `{name}` for container and mount)
  - `dev/Containerfile` (Debian base with `{{PACKAGES}}` and `{{SNIPPETS}}`
    placeholders)
- **`langs/<lang>/`** — extracted to `~/.config/ilmek/templates/langs/<lang>/`.
  Baseline language presets (`go`, `python`, `rust`, `ts`, `cpp`, `zig`, `lua`,
  `java`, `ruby`, `csharp`). Each folder holds:
  - `lang.toml` — `packages` (merged into one system package install step) and
    `lsps` (merged into `.ilmek.toml`)
  - `Containerfile.snippet` — toolchain and LSP installation block

## Usage

```sh
ilmek setup                  # one-time: extract config, templates, and shims
cd ~/projects/myapp
ilmek init go python         # scaffold project files + sync shims
make dev-up                  # or: just dev-up
ilmek run hx .               # start your editor
```

To add your own language preset, create `~/.config/ilmek/templates/langs/<name>/`
with a `lang.toml` and `Containerfile.snippet`, then run `ilmek init <name>`.

## Updating templates selectively (`--diff` / `--tool`)

`ilmek setup` and `ilmek init` never overwrite existing files. To see what
changed in newer binary defaults—or to compare a project against your current
`~/.config/ilmek/templates/`—use `--diff` (or `--tool <cmd>` / `ILMEK_DIFF_TOOL`
to merge interactively):

```sh
ilmek setup --diff                       # unified diff vs binary defaults
ilmek setup --tool "nvim -d"             # merge differing files interactively
ilmek init --diff go python              # diff project vs your current templates
ilmek init --tool vimdiff go python      # merge selectively into this project
```
