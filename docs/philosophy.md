# Philosophy

ilmek is small on purpose. Its design follows one rule: **keep the human on the
host, and keep containers dumb appliances.** Understanding that split makes the
rest of ilmek obvious — and tells you right away whether it fits how you work.

## Keep the human on the host; keep containers dumb appliances

Your shell, terminal emulator, dotfiles, Git, SSH keys, clipboard, and editor
belong on the host. A project container should hold only the project's
toolchain, language servers, and formatters — nothing else.

- **No human-interaction bloat in containers:** no dotfiles injection, no shell
  personalization features, no forwarded `SSH_AUTH_SOCK`, and `.git` stays
  mounted read-only so container processes cannot rewrite repository history or
  hide changes from `git status` on the host.
- **Contrast with Dev Containers:** the Dev Containers model moves your entire
  development environment *inside* the container — extracting `vscode-server`,
  extensions, and dotfiles into the writable layer at runtime, running serial
  `install.sh` feature scripts per base image, and coupling the workflow to one
  editor's remote server. ilmek takes the opposite side: containers are plain
  `Containerfile` + `compose.yaml` appliances with sub-second startup and zero
  IDE server inside.

## Keep the editor just an editor

In ilmek's model, an editor does text editing, LSP, and formatting. Everything
else — builds, tests, migrations, debugging, Git — runs through plain CLI
workflows (`Makefile`, `justfile`, shell scripts, or direct toolchain commands
in the container).

Plain CLI workflows are explicit, composable, and identical for humans, CI
pipelines, and AI agents. Editor-specific Command Palette actions and GUI
wrappers tend to be implicit, fragile across updates, and locked to one editor.
Because the editor never has to live inside the container's context, **any**
LSP editor (Helix, Neovim, Emacs, Kate, Zed, VS Code) works over plain stdio
with no in-container server.

## One container per concern, not one giant kitchen sink

General-purpose tools — YAML, JSON, TOML, Bash, Docker/Compose — belong in one
reusable `universal` container, baked once and shared across projects. Language
toolchains (Go, Python, Rust, TypeScript, C++, ...) live in lean per-project
containers (or separate service containers in a monorepo).

Because ilmek routes per language server rather than attaching an entire editor
window to one container, a single editor session talks to `universal` for
`compose.yaml`, to `api-dev` for `gopls`, and to `web-dev` for
`typescript-language-server` at the same time — without turning any image into
a kitchen sink. See [Multi-container setups](multi-container.md).

## Honest boundaries: when not to use ilmek

ilmek works best when you lean into this model. Trying to force it to behave
like Dev Containers produces the worst of both worlds.

Use Dev Containers (or a unified container) instead if you rely on:

- **In-container editor extension hosts** — VS Code sidebar test explorers,
  integrated visual debuggers (DAP), framework panels, or notebook/GUI plugins
  that execute inside the remote container.
- **Editor extensions that expect local compilers or SDKs** inside the editor's
  own process environment rather than speaking standard LSP over stdio.

For concrete technical boundaries and deliberate non-goals (DAP, linters,
daemonless default, Windows/macOS status), see [Limits](limits.md).
