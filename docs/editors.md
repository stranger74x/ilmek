# Editor setup

ilmek does not ship an in-container IDE server or editor UI extensions. It
exposes containerized language servers as plain stdio binaries (shims) on the
host, plus an optional formatting server (`ilmek format-lsp`). Any editor that
can launch a language server from `PATH` or an explicit binary path works with
ilmek.

## At a glance

| Editor | Regular LSPs | `ilmek format-lsp` | Companion needed? |
|---|---|---|---|
| **Helix** | `ilmek run hx .` (zero config) | Built-in (`languages.toml`) | None |
| **Neovim** | `ilmek run nvim .` (`vim.lsp.config`) | Native LSP config | None |
| **Emacs** | `ilmek run emacs .` (`eglot` / `lsp-mode`) | Native LSP config | None |
| **Kate** | `ilmek run kate .` or User Server Settings JSON | User Server Settings JSON | None |
| **Zed** | `ilmek run zed .` or explicit `binary.path` in `settings.json` | Via `ilmek-zed` companion | Only for `format-lsp` |
| **VS Code** | Via `ilmek-vscode` companion | Automatic via `ilmek-vscode` | Yes (`ilmek-vscode`) |

*(Both optional companions — `ilmek-vscode` and `ilmek-zed` — are installed
directly from their GitHub repositories; they are not currently published on
extension marketplaces.)*

## Generic LSP + terminal (and why not full language extensions)

ilmek is built around a clean split:

- **Your editor handles LSP:** diagnostics, completion, hover, go-to-definition,
  references, rename, code actions, and formatting.
- **Your shell handles everything else:** builds, tests, cross-compilation (for
  example, building a Windows binary from Linux), migrations, git, and
  debugging.

Putting build/test/run workflows in plain scripts or a task runner (`Makefile`,
`justfile`, CI scripts) makes them readable, scriptable, and reusable across
every editor, platform, CI pipeline, and coding agent. Hardcoded editor buttons
cannot pass arbitrary arguments or flags cleanly, and they duplicate logic that
already belongs in your project's tooling.

**A warning about language-specific IDE extensions:** full language extensions
(especially in VS Code) are built assuming a local, matching OS and toolchain.
They frequently bundle or auto-download their own language server instead of
reading `PATH`, hardcode build/test commands (`go build`, `go test`) instead of
running your `Makefile`/`justfile`, and wire up DAP debuggers that fail with
OS or path mismatches against Linux containers.

Pointing a language extension's server-path setting at an ilmek shim *may* work
for basic LSP features, but it is unsupported and fragile — expect non-LSP
buttons (Run, Test, Debug/DAP) to misbehave. If you want remote GUI panels,
extension hosts, and integrated container debugging, use Dev Containers instead
(see [Limits](limits.md)).

## Two ways to launch shims

Every shim in `~/.config/ilmek/shims/` (or `%LOCALAPPDATA%\ilmek\shims\` on
Windows) dispatches on its filename (`gopls`, `clangd`, `yaml-language-server`,
...). Your editor just needs to start the shim instead of a host binary:

1. **Via `ilmek run <editor>` (simplest for terminal editors):** prepends the
   shims directory to the editor's `PATH` without modifying your host `PATH`,
   keeping plain non-coding edits (`hx`, `zed`) completely untouched.
   - **Single-instance GUI editors (Zed, VS Code):** if an instance is already
     running (for example, launched earlier from a desktop menu without
     `ilmek run`), `ilmek run zed .` or `ilmek run code .` hands off to the
     existing process and keeps that process's original `PATH` without the
     shims directory. Either close existing windows before launching with
     `ilmek run`, or use explicit shim paths below.
2. **Via explicit shim paths (recommended for desktop-launched GUI editors):**
   configure the editor to launch `~/.config/ilmek/shims/<server>` (or
   `%LOCALAPPDATA%\ilmek\shims\<server>.exe` on Windows) directly using
   absolute paths. Works identically from desktop launchers on Linux, macOS,
   and Windows, avoids single-instance `PATH` issues, and never touches your
   shell `PATH` (see
   [Editors that manage more than one project](projects.md#editors-that-manage-more-than-one-project)).
   You can generate editor snippets directly from `ilmek status --all --json`
   instead of writing entries by hand.

Remember to run `ilmek sync` after adding new LSP names to `definitions.toml`
or `.ilmek.toml` so the corresponding shims exist.

### Trade-offs to expect (GUI-first startup & host-only projects)

- **Opening a GUI editor before starting containers:** Because ilmek never
  auto-starts your project's `compose.yaml`, the terminal-first flow
  (`make dev-up && ilmek run hx .`) is the smoothest path. If you prefer opening
  a project directly from a desktop GUI launcher first, expect a small extra
  step when containers are still stopped:
  - **Zed / Kate** (with explicit `binary.path` shims) will find the shims
    immediately and report `"container <name> is not running"` errors until you
    start the container (for example from the editor's integrated terminal) and
    restart LSPs (`lsp: restart` in Zed).
  - **VS Code** (`ilmek-vscode`, with default `onlyRunning: true`) quietly skips
    stopped containers on startup (logged in `ilmek: Show Output`); once you
    start the container in the integrated terminal, run
    **`ilmek: Restart Language Servers`**.
- **No automatic fallback to host LSPs:** Shims are strictly container-only and
  fail loudly when a project has no route for a shimmed binary (see
  [Limits](limits.md)). If you mix host-native projects with containerized ones,
  launch host-only repos without `ilmek run`, put Zed `binary.path` overrides in
  per-project `.zed/settings.json` instead of global `settings.json`, or use
  `ilmek-vscode` (which only launches servers routed for the open project).

## Helix

Helix is the zero-config baseline: it has a built-in generic LSP client that
launches servers directly from `PATH`.

- **Regular LSPs:** start Helix with `ilmek run hx .`. No Helix configuration
  changes are needed for servers whose binary name matches Helix's built-in
  defaults.
- **Docker / Compose (`docker-language-server`):** Helix's built-in defaults
  still look for the older split `docker-langserver` and
  `docker-compose-langserver` binaries. To use the unified
  `docker-language-server` shipped in the universal container, add this to
  `~/.config/helix/languages.toml`:

```toml
[language-server.docker-language-server]
command = "docker-language-server"
args = ["start", "--stdio"]

[[language]]
name = "dockerfile"
language-servers = ["docker-language-server"]

[[language]]
name = "docker-compose"
language-servers = ["docker-language-server", "yaml-language-server"]
```

- **Formatting (`ilmek format-lsp`):** register `ilmek format-lsp` in
  `~/.config/helix/languages.toml` and attach it to the languages you want
  formatted (see [Formatting](formatting.md)):

```toml
[language-server.lsp-format]
command = "ilmek"
args = ["format-lsp"]

[[language]]
name = "go"
language-servers = ["lsp-format", "gopls"]
auto-format = true
```

## Zed

Zed speaks plain LSP natively and checks `PATH` for language server binaries,
while letting you override binary lookup per server in `settings.json`.

- **Zero-config path:** start Zed with `ilmek run zed .`. For languages Zed
  knows about, it finds the shim on `PATH` automatically (as long as
  `ignore_system_version` is not set to `true` and the language adapter checks
  `PATH`; some adapters such as `rust-analyzer` default to downloading their
  own binary unless `"binary": { "path": ... }` or `"path_lookup": true` is
  configured).
- **Explicit `settings.json` snippet** (useful if you want to pin lookup
  behavior, pass extra server arguments, or launch Zed from a desktop menu
  without `ilmek run`):

```json
{
  "lsp": {
    "gopls": {
      "binary": {
        "path_lookup": true,
        "ignore_system_version": false
      }
    },
    "clangd": {
      "binary": {
        "path": "/home/you/.config/ilmek/shims/clangd"
      }
    }
  }
}
```

Use an absolute path in `"path"` — tilde expansion (`~/...`) is not guaranteed.
Note that `"ignore_system_version": true` tells Zed to *skip* `PATH` and
download its own binary, so leave it `false` or omitted.

### Generating a Zed `settings.json` snippet from `ilmek status --json`

Instead of writing `"binary": { "path": ... }` entries by hand, generate the
`"lsp"` block from `ilmek status --all --json` (omit `--all` for project-only
routes) and paste it into Zed's settings file — `~/.config/zed/settings.json`
on Linux/macOS, `%APPDATA%\Zed\settings.json` on Windows, or per-project
`.zed/settings.json` if you only want containerized LSPs in that repository:

**Linux / macOS (`jq`):**

```sh
ilmek status --all --json | jq '{lsp: (.routes | map({(.name): {binary: {path: .shim_path}}}) | add // {})}'
```

**Windows (PowerShell):**

```powershell
$lsp = [ordered]@{}
(ilmek status --all --json | ConvertFrom-Json).routes | ForEach-Object { $lsp[$_.name] = @{ binary = @{ path = $_.shim_path } } }
@{ lsp = $lsp } | ConvertTo-Json -Depth 4
```

Most Zed server keys match the binary name (`gopls`, `clangd`, `rust-analyzer`,
`jdtls`, `yaml-language-server`); if a server uses a different Zed key name
(for example, Zed calls `vscode-json-language-server`
`"json-language-server"`, and Zed's Dockerfile extension still registers
`"dockerfile-language-server"` unless overridden with
`docker-language-server` + `["start", "--stdio"]`), adjust that key before
pasting.

### Zed language extensions (e.g. Java / `jdtls`)

Unlike heavy VS Code extensions, Zed language extensions are thin and
structurally compatible with ilmek. A Zed language extension provides two
things:

1. A **Tree-sitter grammar** that runs locally on the host for syntax
   highlighting, folding, and indentation.
2. A **small LSP launcher hook** that registers the server name for that
   language and spawns it over stdio, still respecting `PATH` and `binary.path`.

So for non-core languages like Java, install Zed's Java extension so Zed
recognizes `.java` files and knows about `jdtls`, then route `jdtls` to your
ilmek shim via `ilmek run zed .` or a `settings.json` entry:

```json
{
  "lsp": {
    "jdtls": {
      "binary": {
        "path_lookup": true,
        "ignore_system_version": false
      }
    }
  }
}
```

### Formatting in Zed (`ilmek format-lsp`)

Zed only configures LSP servers that are built into Zed or registered by an
installed Zed extension — you cannot invent a brand-new LSP name purely in
`settings.json`. To use `ilmek format-lsp` in Zed, install the minimal
[ilmek-zed](https://github.com/stranger74x/ilmek-zed) companion extension
(registers `ilmek-format` as an opt-in language server across common languages;
supports both Zed's **Install Dev Extension** with host `rustup` and a
containerized `make dev-up && make install-zed` build with no host Rust).

Then opt in per language in `~/.config/zed/settings.json` (or per-project
`.zed/settings.json`):

```json
{
  "languages": {
    "Go": {
      "language_servers": ["ilmek-format", "..."],
      "formatter": {
        "language_server": {
          "name": "ilmek-format"
        }
      },
      "format_on_save": "on"
    }
  }
}
```

By default `ilmek-format` resolves `ilmek` from `PATH` and runs
`ilmek format-lsp`. You can override the binary path, arguments, or environment
variables (such as `"ILMEK_DEBUG": "1"`) under `"lsp": { "ilmek-format": { "binary": { ... } } }`,
and inspect formatter requests via `dev: open language server logs` →
`ilmek-format`.

## VS Code

VS Code does not include a built-in generic LSP client, so connecting it to
arbitrary stdio language servers requires an extension.

- **Companion extension (recommended if you stay on VS Code):** install the
  minimal, auditable [ilmek-vscode](https://github.com/stranger74x/ilmek-vscode)
  extension (built on Microsoft's official `vscode-languageclient` over stdio;
  no task-runner UI, no DAP wrapper, and no remote server inside containers).
  - Queries `ilmek status --project <workspace> --all --json` and launches
    configured shims by explicit `shim_path` (no global `PATH` injection and no
    single-instance `ilmek run code .` `PATH` caveat).
  - Automatically attaches `ilmek format-lsp` when `[<container>.format]` rules
    are configured and suppresses competing LSP formatting providers for covered
    file patterns so `ilmek format-lsp` acts as the single formatter. If another
    extension or built-in VS Code formatter also handles a language, set
    `"editor.defaultFormatter": "stranger74x.ilmek"` for that language in
    `settings.json`.
  - Install a prebuilt `ilmek-<version>.vsix` from GitHub Releases (or build and
    package inside its own Node/TypeScript dev container with no host Node.js
    required: `make dev-up && make deps && make package`, then
    `code --install-extension ilmek-*.vsix`).
  - **Key settings & commands:** set `ilmek.binary` (for example
    `"~/.local/bin/ilmek"`) if launching VS Code from a desktop menu without
    `~/.local/bin` on `PATH`; override or add custom LSP mappings under
    `ilmek.servers` (`languages`, `patterns`, `args`, `enabled`,
    `initializationOptions` — built-in defaults already include
    `docker-language-server` with `["start", "--stdio"]` for `dockerfile`,
    `dockercompose`, and `dockerbake`); run **`ilmek: Restart Language Servers`**
    (`ilmek.restart`) after starting containers or running `ilmek sync`, and
    **`ilmek: Show Output`** (`ilmek.showOutput`, optionally with
    `"ilmek.debug": true`) to inspect started/skipped servers and shim traces.
- **Full language extensions (unsupported / best-effort):** you can try
  disabling auto-download in a language extension and pointing its server path
  setting at `~/.config/ilmek/shims/<server>`, but expect non-LSP buttons
  (Run, Test, Debug/DAP) to fail on OS or container mismatches.
- **Fit note:** if you want a zero-plugin lean workflow out of the box, editors
  with built-in LSP support (Helix, Neovim, Emacs, Zed) align much more
  naturally with ilmek. If you rely on VS Code's full extension ecosystem and
  integrated container debugging, Dev Containers is a better fit.

## Neovim, Emacs, Kate, and other LSP editors

Any editor that launches stdio LSP servers from `PATH` follows the same model
as Helix:

- **Neovim:** native `vim.lsp.config` / `nvim-lspconfig` works out of the box
  with `ilmek run nvim .` (for example, `vim.lsp.enable("gopls")`). If you use
  Mason or another auto-installer, disable it for servers managed by ilmek so
  it does not shadow `~/.config/ilmek/shims`.
- **Emacs:** `eglot` (built in) and `lsp-mode` work out of the box with
  `ilmek run emacs .` as long as they resolve server executables from `PATH`
  rather than downloading their own copies.
- **Kate:** KDE's built-in LSP Client plugin works out of the box with
  `ilmek run kate .`, or with explicit shim paths in Kate's LSP Client *User
  Server Settings* JSON (which you can also derive from
  `ilmek status --all --json`).
- **Other editors:** as long as the editor starts the shim over stdio and sends
  a workspace folder in its LSP `initialize` request (not single-file mode with
  no folder; see [Projects](projects.md#how-the-project-is-found)), it works
  without any ilmek-specific integration.

## Sandboxed editors (Flatpak / containers)

If your editor runs inside a sandbox without `podman` or `docker` on `PATH`
(such as a hardened Flatpak or containerized editor), run `ilmek broker` on the
host and expose its socket directory (`$XDG_RUNTIME_DIR/ilmek`) into the
sandbox rather than exposing `podman.sock`, `docker.sock`, or `flatpak-spawn`.
When no local engine is on `PATH`, ilmek auto-detects the default broker socket
(or you can set `ILMEK_BROKER=<path>` / `ILMEK_BROKER=off`). See
[Host broker](broker.md) for details.
