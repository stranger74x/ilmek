# Editor setup

ilmek does not ship an in-container IDE server or editor UI extensions. It
exposes containerized language servers as plain stdio binaries (shims) on the
host, plus an optional formatting server (`ilmek format-lsp`). Any editor that
can launch a language server from `PATH` or an explicit binary path works with
ilmek.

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

Every shim in `~/.config/ilmek/shims/` dispatches on its filename (`gopls`,
`clangd`, `yaml-language-server`, ...). Your editor just needs to start the
shim instead of a host binary:

1. **Via `ilmek run <editor>` (simplest):** prepends `~/.config/ilmek/shims` to
   the editor's `PATH` without modifying your shell's `PATH`.
   - **Single-instance GUI editors (Zed, VS Code):** if an instance is already
     running (for example, launched earlier from a desktop menu without
     `ilmek run`), `ilmek run zed .` or `ilmek run code .` hands off to the
     existing process and keeps that process's original `PATH` without the
     shims directory. Either close existing windows before launching with
     `ilmek run`, or use explicit shim paths below.
2. **Via an explicit shim path:** configure the editor to launch
   `~/.config/ilmek/shims/<server>` directly (use an absolute path if the editor
   does not expand `~`). This is useful when starting a GUI editor from a
   desktop launcher or managing multiple projects from one window (see
   [Editors that manage more than one project](projects.md#editors-that-manage-more-than-one-project)).

Remember to run `ilmek sync` after adding new LSP names to `definitions.toml`
or `.ilmek.toml` so the corresponding shims exist.

## Helix

Helix is the zero-config baseline: it has a built-in generic LSP client that
launches servers directly from `PATH`.

- **Regular LSPs:** start Helix with `ilmek run hx .`. No Helix configuration
  changes are needed.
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
  `ignore_system_version` is not set to `true`).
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

### Known Zed gap: `ilmek format-lsp`

Zed only configures LSP servers that are built into Zed or registered by an
installed Zed extension — you cannot invent a brand-new LSP name purely in
`settings.json`. Because of that, `ilmek format-lsp` cannot be attached with a
config snippet alone yet (it requires a small Zed extension to register
`format-lsp` as a language server).

## VS Code

VS Code does not include a built-in generic LSP client, so connecting it to
arbitrary stdio language servers requires an extension.

- **Generic stdio LSP client (recommended if you stay on VS Code):** install a
  minimal generic LSP client extension (or build a thin wrapper on Microsoft's
  `vscode-languageclient`) that spawns the shim names on `PATH` (launch with
  `ilmek run code .`) or by absolute path (`~/.config/ilmek/shims/<server>`).
  Tools or scripts that want to discover configured shims automatically can
  query `ilmek status --project <dir> --all --json`.
- **Full language extensions (unsupported / best-effort):** you can try
  disabling auto-download in a language extension and pointing its server path
  setting at `~/.config/ilmek/shims/<server>`, but expect non-LSP buttons
  (Run, Test, Debug/DAP) to fail on OS or container mismatches.
- **Fit note:** if you want a zero-plugin lean workflow out of the box, editors
  with built-in LSP support (Helix, Neovim, Emacs, Zed) align much more
  naturally with ilmek. If you rely on VS Code's full extension ecosystem and
  integrated container debugging, Dev Containers is a better fit.

## Neovim, Emacs, and other LSP editors

Any editor that launches stdio LSP servers from `PATH` follows the same model
as Helix:

- **Neovim:** native `vim.lsp.config` / `nvim-lspconfig` works out of the box
  with `ilmek run nvim .` (for example, `vim.lsp.enable("gopls")`). If you use
  Mason or another auto-installer, disable it for servers managed by ilmek so
  it does not shadow `~/.config/ilmek/shims`.
- **Emacs:** `eglot` (built in) and `lsp-mode` work out of the box with
  `ilmek run emacs .` as long as they resolve server executables from `PATH`
  rather than downloading their own copies.
- **Other editors:** as long as the editor starts the shim over stdio and sends
  a workspace folder in its LSP `initialize` request (not single-file mode with
  no folder; see [Projects](projects.md#how-the-project-is-found)), it works
  without any ilmek-specific integration.
