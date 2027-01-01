# ilmek Documentation Index

*ilmek* is a single static Go binary that bridges language servers and
formatters running inside Linux containers to your host editor over stdio
(`podman exec` / `docker exec`). Your editor, git, SSH keys, and shell stay on
the host; no plugin is required for editors with a built-in generic LSP client
(thin optional companions cover VS Code and Zed `format-lsp`).

New to ilmek? Start with `ilmek help quickstart` ([Quick Start](quickstart.md)).
Something not working? Start with `ilmek help debugging`
([Troubleshooting & debugging](debugging.md)).

## Mental model

One binary acts as two faces depending on `argv[0]`:

- **`ilmek <command>`**: manages config, templates, shims, and the universal
  container (`setup`, `init`, `sync`, `up`, `down`, `status`, `doctor`, `run`,
  `clean`, `broker`, `version`, `format-lsp`, `completion`, `help`).
- **Any other name** (a shim in `~/.config/ilmek/shims/`, e.g. `gopls`,
  `clangd`, `yaml-language-server`): reads the project root from the editor's
  LSP `initialize` request, runs the real language server inside its container,
  and translates `file://` URIs in both directions.

An embedded static Linux helper (`ilmek-agent`) is streamed into containers on
demand to fetch out-of-project files (stdlib headers, dependencies) and execute
`format-lsp` commands quickly.

## Offline documentation topics

Run `ilmek help <topic>` to read any guide offline. Set `ILMEK_PAGER` or
`help_pager` in `~/.config/ilmek/config.toml` to open topics in a pager (such as
`bat --paging=always`, `glow -p`, or `less`).

### Getting started

| Topic | Covers |
|---|---|
| `index` | This mental model and offline documentation map |
| `philosophy` | Why ilmek keeps the human on the host and containers lean |
| `quickstart` | Step-by-step guide from install to a working containerized LSP |
| `install` | Release binaries, Windows/macOS notes, Docker/compose, shell completions, building from source |
| `editors` | Generic LSP model, extension caveats, and Helix, Zed, VS Code, Neovim, Emacs, and Kate setup |

### Guides & reference

| Topic | Covers |
|---|---|
| `configuration` | `config.toml`, `definitions.toml`, `.ilmek.toml`, upgrading defaults (`--diff`/`--to`), and validation |
| `templates` | Universal `Containerfile`, project templates, language presets, and `ilmek init` |
| `multi-container` | Routing multiple containers in `.ilmek.toml`, Compose profiles, and per-directory subprojects |
| `formatting` | Running containerized formatters via `ilmek format-lsp` |
| `projects` | How the project root is discovered, multi-project editors, and `ilmek status --json` |
| `debugging` | `ilmek doctor`, common fixes, `ILMEK_DEBUG=1` traces, and engine scope boundary |

### Architecture, internals & scope

| Topic | Covers |
|---|---|
| `paths` | Bidirectional `file://` URI translation (H/C/R model) and `initialize` rewriting |
| `agent` | The embedded in-container agent and out-of-project file cache |
| `broker` | Opt-in host-side Unix socket broker for sandboxed editors |
| `shutdown` | Process lifecycle, grace periods, and clean teardown guarantees |
| `limits` | Scope boundaries and what ilmek intentionally does not do |
