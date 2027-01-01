# Formatting through a language server

`ilmek format-lsp` is a small language server that only formats. Your editor
attaches to it like any other LSP; when you format a buffer, it runs the
configured formatter inside the target container and returns minimal line-level
edits so your cursor stays put. (The historical design record is in
[design-formatter-lsp.md](design-formatter-lsp.md).)

## Configuring formatters

Declare formatters in `.ilmek.toml` (project) or `~/.config/ilmek/definitions.toml`
(universal) by adding a `[<container>.format]` table under the container's block
form (`mount` and `lsps` are required; use `lsps = []` for a formatter-only
container):

```toml
[my-project-dev]
mount = "/workspaces/my-project"
lsps = ["gopls"]
format-timeout = "10s"            # optional; default is 5s (valid: 1ms–10m)

[my-project-dev.format]
"*.go" = ["goimports"]
"*.py" = ["black", "-q", "--stdin-filename", "{path}", "-"]
```

Key rules:

- **Patterns match the filename only** (not directories): `*`, `?`, and `[a-z]`
  work; `**` does not, and `/` in a pattern is an error.
- **Commands are argument arrays, never shell strings.** By default, the
  formatter reads the buffer from stdin and prints the formatted result to
  stdout, running in the container's project root (`mount`).
- **`{path}`** expands to the file's path inside the container.
- **Ambiguity is an error:** if two patterns match the same file (or none match),
  formatting fails with an error naming the conflict. A project rule overrides a
  universal rule with the exact same pattern.

## Chaining formatters

Run multiple formatters sequentially by listing an array of command arrays:

```toml
"*.ts" = [
  ["eslint_d", "--fix-to-stdout", "--stdin"],
  ["prettier", "--stdin-filepath", "{path}"],
]
```

Each step receives the previous step's stdout as stdin, and the final step's
output is returned to the editor. Unlike a shell pipe, each step runs to
completion before the next begins: if any step fails (non-zero exit, invalid
UTF-8, or empty output for a non-empty buffer), the chain stops, your file is
untouched, and the error names the failing step (`step 2 of 3`).
`format-timeout` applies to the whole chain, and `{path}` works in every step.

## In-place formatters (`{file}`)

For tools that only edit files in place (no stdin/stdout mode), pass `{file}`:

```toml
"*.xyz" = ["xyz-fmt", "-i", "{file}"]
```

The in-container agent writes the buffer to a temporary copy **next to the real
file**, runs the tool on the copy, reads the result back, and deletes the copy.
It can appear anywhere in a chain.

Details:

- **Location & name:** created in the same directory as the target file (so the
  tool discovers project config files naturally), named
  `.ilmek-tmp-<random>-<filename>`. Add `.ilmek-tmp-*` to `.gitignore` so
  `git status` never catches a transient file (it never matches `.ilmek.toml`).
- **Permissions & safety:** mode `0600` (owner-only, since it may contain
  unsaved buffer contents), and the real file is never touched. If the directory
  is read-only, formatting fails loudly rather than falling back to `/tmp`
  (where project config discovery would silently differ).
- **Cleanup:** removed on success, failure, timeout, or cancel; leftovers from a
  killed agent are cleaned up by the next agent started in that container.
- **Caveats:** the tool receives empty stdin and its stdout is ignored;
  filename-exact rules like `Dockerfile` or `Makefile` won't match the temp
  name (prefer stdin mode with `--stdin-filepath {path}` when supported);
  disable backup files (like `.orig`) in the tool's flags.

## Editor setup

- **Helix** (`~/.config/helix/languages.toml`):

  ```toml
  [language-server.lsp-format]
  command = "ilmek"
  args = ["format-lsp"]

  [[language]]
  name = "go"
  language-servers = ["lsp-format", "gopls"]
  auto-format = true
  ```

  If `languages.toml` already has a `[[language]]` block for that language, edit
  it in place and remove any `formatter = ...` key (Helix prefers `formatter`
  over LSP formatting).
- **Zed:** install the minimal `ilmek-zed` companion and opt in per language —
  see [Formatting in Zed](editors.md#formatting-in-zed-ilmek-format-lsp).
- **VS Code:** `ilmek-vscode` attaches `ilmek format-lsp` automatically when
  `[<container>.format]` rules exist — see [VS Code](editors.md#vs-code).

## Inspecting and debugging

- `ilmek status` (add `--all` for universal rules) lists active formatter
  patterns, target container state, and commands (chains shown with `|`), plus
  any config errors (with typo hints like `unknown key "lsp" ... did you mean "lsps"?`).
- Run with `ILMEK_DEBUG=1` to see per-request timing and errors in your editor's
  LSP log (e.g. `:log-open` in Helix, searching for `format-lsp`).

## How it runs and limits

- **Lazy in-container agent:** the first format in a container injects and
  starts [the agent](agent.md). Subsequent formats cost a single pipe round trip
  instead of spawning `podman exec` each time. If the agent cannot start (e.g.
  read-only or `noexec` `/tmp`), `format-lsp` fails loudly with the reason. In
  broker mode ([Host broker](broker.md)), the broker supplies its own embedded
  agent so `format-lsp` works even if the sandboxed client binary was built
  without embedded agents.
- **Line endings:** pure CRLF buffers are preserved when a Linux formatter emits
  LF (lone `\r` is rejected).
- **Timeouts & cancellation:** a formatter that exceeds `format-timeout` — or is
  still running when the buffer changes, closes, or the editor disconnects — is
  killed together with its process group.
- **Errors leave your buffer untouched:** failures return an error message to
  the editor (stderr snippet, timeout, pattern mismatch, outside-project file,
  or stopped container).
- **Scope limits:** one project per server process (same as shims), one
  formatter run per request (a slow formatter only holds up its own file), whole
  buffer only (no range formatting or incremental sync), and formatting only (no
  diagnostics or linters — see [Limits](limits.md)).
